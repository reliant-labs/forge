package cli

import (
	"context"
	"errors"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/reliant-labs/forge/pkg/fluxdelivery"
	"github.com/reliant-labs/forge/pkg/imagesign"
	"github.com/reliant-labs/forge/pkg/release"
)

const testBundlePEM = "-----BEGIN PUBLIC KEY-----\nMFkwEwYHKoZIzj0CAQYIKoZIzj0DAQcDQgAE\n-----END PUBLIC KEY-----\n"

// fakeBundleSigner answers Verify from verify (by call: verify[0] for the
// first, the last one repeated), records what it signed, and fails a sign
// with signErr.
type fakeBundleSigner struct {
	verify  []error
	signErr error
	pem     string
	calls   int
	signed  []string
}

func (f *fakeBundleSigner) Verify(_ context.Context, ref string, _ imagesign.Policy) (imagesign.Identity, error) {
	i := f.calls
	if i >= len(f.verify) {
		i = len(f.verify) - 1
	}
	f.calls++
	if i < 0 {
		return imagesign.Identity{}, nil
	}
	return imagesign.Identity{}, f.verify[i]
}

func (f *fakeBundleSigner) SignArtifact(_ context.Context, ref string, _ imagesign.Policy) (imagesign.Signed, error) {
	f.signed = append(f.signed, ref)
	if f.signErr != nil {
		return imagesign.Signed{}, f.signErr
	}
	return imagesign.Signed{}, nil
}

func (f *fakeBundleSigner) PublicKey(context.Context, imagesign.Policy) (string, error) {
	return f.pem, nil
}

// useBundleSigner points the deploy at signer, and records the verify Secret
// it would write instead of writing it, for one test.
func useBundleSigner(t *testing.T, signer bundleSigner) *[]string {
	t.Helper()
	prevSigner, prevWrite := newBundleSigner, writeFluxDeliveryVerifySecret
	t.Cleanup(func() { newBundleSigner, writeFluxDeliveryVerifySecret = prevSigner, prevWrite })
	newBundleSigner = func(context.Context) (bundleSigner, error) { return signer, nil }
	var written []string
	writeFluxDeliveryVerifySecret = func(_ context.Context, fd FluxDeliveryEntity, pem string) error {
		written = append(written, fd.Namespace+"/"+pem)
		return nil
	}
	return &written
}

// signedFluxRelease is fluxRelease with flux_verify in effect at mode and
// signing with key.
func signedFluxRelease(t *testing.T, mode string, key string) *fluxDeliveryRelease {
	t.Helper()
	rel := fluxRelease(true)
	rel.fd.FluxVerify = FluxDeliveryControl{Requested: mode, Effective: mode}
	s, ok := fluxDeliveryBundleSigning(rel.fd, signingEntities(release.DeliveryEnforce, key))
	if !ok {
		t.Fatalf("flux_verify %s with a %s key signs nothing", mode, key)
	}
	rel.signing = s
	return rel
}

// Bundles are signed only where forge holds the signing key or identity and
// flux_verify asks for it: never with flux_verify off, never with the org's
// key (only a control plane holds it) or with signing off.
func TestFluxDeliveryBundleSigningResolves(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, verify string
		entities     *KCLEntities
		want         bool
	}{
		{"enforce, customer key", "enforce", signingEntities(release.DeliveryEnforce, release.SigningKeyCustomer), true},
		{"audit, keyless", "audit", signingEntities(release.DeliveryAudit, release.SigningKeyKeyless), true},
		{"off", "off", signingEntities(release.DeliveryEnforce, release.SigningKeyCustomer), false},
		{"org key", "audit", signingEntities(release.DeliveryAudit, release.SigningKeyOrgKMS), false},
		{"signing off", "audit", signingEntities(release.DeliveryOff, release.SigningKeyCustomer), false},
		{"no policy", "audit", &KCLEntities{}, false},
	} {
		fd := FluxDeliveryEntity{FluxVerify: FluxDeliveryControl{Requested: c.verify, Effective: c.verify}}
		if _, ok := fluxDeliveryBundleSigning(fd, c.entities); ok != c.want {
			t.Errorf("%s: signs = %t, want %t", c.name, ok, c.want)
		}
	}
}

// An ENFORCING signed delivery renders the OCIRepository's spec.verify through
// the bootstrap's own ResourceSet template: provider cosign with the customer
// key's Secret, or keyless with the policy's identity anchored at both ends;
// audit renders none.
func TestFluxDeliverySignedSourceRendersVerify(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		mode, key string
		want      map[string]any
	}{
		{"enforce", release.SigningKeyCustomer, map[string]any{
			"provider": "cosign", "secretRef": map[string]any{"name": fluxdelivery.SelfHostedVerifySecret},
		}},
		{"enforce", release.SigningKeyKeyless, map[string]any{
			"provider": "cosign", "matchOIDCIdentity": []any{map[string]any{
				"issuer":  `^https://token\.actions\.githubusercontent\.com$`,
				"subject": "^(?:https://github.com/acme/api/.*)$",
			}},
		}},
		{"audit", release.SigningKeyCustomer, nil},
	} {
		rel := signedFluxRelease(t, c.mode, c.key)
		in, err := rel.input("3", "promo-3")
		if err != nil {
			t.Fatal(err)
		}
		if err := checkFluxDeliveryInput(in, rel.fd); err != nil {
			t.Fatalf("%s %s: the input fails the writer's checks: %v", c.mode, c.key, err)
		}
		objs, err := renderFluxDeliveryInput(in, rel.fd)
		if err != nil {
			t.Fatal(err)
		}
		var source *unstructured.Unstructured
		for _, o := range objs {
			if o.GetKind() == "OCIRepository" {
				source = o
			}
		}
		if source == nil {
			t.Fatalf("%s %s: no OCIRepository rendered", c.mode, c.key)
		}
		got, found, _ := unstructured.NestedMap(source.Object, "spec", "verify")
		if c.want == nil {
			if found {
				t.Errorf("%s %s: spec.verify = %v, want none", c.mode, c.key, got)
			}
			continue
		}
		if !jsonEqual(got, c.want) {
			t.Errorf("%s %s: spec.verify = %v, want %v", c.mode, c.key, got, c.want)
		}
	}
}

// The deploy signs an unsigned bundle where it published it, verifies it, and
// (enforcing a customer key) writes the public key the env's Flux verifies
// with; a bundle that already verifies is not signed again.
func TestSignFluxDeliveryBundleSignsWhatItPublished(t *testing.T) {
	rel := signedFluxRelease(t, "enforce", release.SigningKeyCustomer)
	f := &fakeBundleSigner{verify: []error{imagesign.ErrNoSignature, nil}, pem: testBundlePEM}
	written := useBundleSigner(t, f)
	var notices strings.Builder
	gate, err := signFluxDeliveryBundle(context.Background(), "prod", rel, func(format string, a ...any) { notices.WriteString(format) })
	if err != nil {
		t.Fatal(err)
	}
	ref := rel.pushTo + "@" + rel.digest
	if len(f.signed) != 1 || f.signed[0] != ref {
		t.Fatalf("signed %v, want the published bundle %s", f.signed, ref)
	}
	if gate == nil || gate.Name != release.FluxVerifyGateName || gate.Status != release.GateStatusPassed || gate.Details["signed_now"] != true {
		t.Fatalf("gate = %+v", gate)
	}
	if len(*written) != 1 || (*written)[0] != rel.fd.Namespace+"/"+testBundlePEM {
		t.Fatalf("verify Secret writes = %q", *written)
	}

	again := &fakeBundleSigner{verify: []error{nil}, pem: testBundlePEM}
	useBundleSigner(t, again)
	if gate, err := signFluxDeliveryBundle(context.Background(), "prod", rel, func(string, ...any) {}); err != nil || gate.Details["signed_now"] != false || len(again.signed) != 0 {
		t.Fatalf("a bundle that verifies was signed again: %v, %+v, %v", err, gate, again.signed)
	}
}

// Under enforce, a bundle the deploy cannot get verified refuses the deploy
// before the record, as its Flux would refuse the source; under audit the
// verdict is recorded on the flux_verify gate and the deploy goes on.
func TestSignFluxDeliveryBundleVerdicts(t *testing.T) {
	unreachable := errors.New("cosign verify: dial tcp: no such host")
	for _, c := range []struct {
		name       string
		signer     *fakeBundleSigner
		wantReason string
		wantExit   int
		wantStatus release.GateStatus
	}{
		{"signing fails", &fakeBundleSigner{verify: []error{imagesign.ErrNoSignature}, signErr: errors.New("permission denied on key")},
			reasonSignatureMissing, 0, release.GateStatusFailed},
		{"signed by another identity", &fakeBundleSigner{verify: []error{imagesign.ErrNoSignature}, signErr: imagesign.ErrInvalidSignature},
			reasonSignatureInvalid, 0, release.GateStatusFailed},
		{"registry unreachable", &fakeBundleSigner{verify: []error{unreachable}},
			"", exitUndetermined, release.GateStatusError},
	} {
		t.Run(c.name+"/enforce", func(t *testing.T) {
			written := useBundleSigner(t, c.signer)
			_, err := signFluxDeliveryBundle(context.Background(), "prod", signedFluxRelease(t, "enforce", release.SigningKeyCustomer), func(string, ...any) {})
			var refused *promoteRefusedError
			switch {
			case c.wantReason != "":
				if !errors.As(err, &refused) || refused.Reason != c.wantReason || !strings.Contains(refused.Detail, "Nothing was recorded") {
					t.Fatalf("err = %v, want refusal %s", err, c.wantReason)
				}
			default:
				var exit interface{ ExitCode() int }
				if !errors.As(err, &exit) || exit.ExitCode() != c.wantExit {
					t.Fatalf("err = %v, want exit %d", err, c.wantExit)
				}
			}
			if len(*written) != 0 {
				t.Fatalf("a refused deploy wrote the verify Secret: %q", *written)
			}
		})
		t.Run(c.name+"/audit", func(t *testing.T) {
			c.signer.calls = 0
			useBundleSigner(t, c.signer)
			gate, err := signFluxDeliveryBundle(context.Background(), "prod", signedFluxRelease(t, "audit", release.SigningKeyCustomer), func(string, ...any) {})
			if err != nil || gate == nil || gate.Status != c.wantStatus || gate.Details["outcome"] != "audit" || !strings.HasPrefix(gate.Summary, "AUDIT (would refuse)") {
				t.Fatalf("gate = %+v, err = %v, want a %s audit gate", gate, err, c.wantStatus)
			}
		})
	}
}

// A caller's gate cannot take the name the deploy records its verdict under.
func TestRefuseReservedFluxVerifyGate(t *testing.T) {
	t.Parallel()
	rel := signedFluxRelease(t, "audit", release.SigningKeyKeyless)
	gates := []release.Gate{{Name: release.FluxVerifyGateName, Status: release.GateStatusPassed}}
	if err := refuseReservedFluxVerifyGate("prod", rel, gates); err == nil || !strings.Contains(err.Error(), "name your check something else") {
		t.Fatalf("err = %v", err)
	}
	if err := refuseReservedFluxVerifyGate("prod", fluxRelease(true), gates); err != nil {
		t.Fatalf("a delivery that signs nothing reserves nothing: %v", err)
	}
}
