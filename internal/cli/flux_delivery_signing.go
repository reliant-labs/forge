package cli

// A SELF-HOSTED ENV'S BUNDLE, SIGNED: delivery_policy.flux_verify on an
// `applier = "flux"` env whose delivery_policy.signing names a key the user
// controls (a customer key or keyless Sigstore).
//
// WHERE IT IS SIGNED. Where the bundle is published. A self-hosted env's
// bundle is recorded in this machine's OCI layout, which neither cosign nor
// Flux can read, and reaches a registry only when the deploy pushes it to the
// env's delivery repository (beforeRecordFluxDelivery). So the deploy signs
// it there, by digest, right after the push and before the record, with the
// key or identity the env's images are signed with (pkg/imagesign: the same
// key flags, the same privacy rule for a customer key), and then verifies it
// exactly as the env's Flux will. A bundle that already verifies (a redeploy,
// a rollback) is not signed again. Keyless, the signer is the identity the
// DEPLOY runs as, so delivery_policy.signing's subject must trust it.
//
// WHAT FLUX CHECKS. With flux_verify = enforce the pointer's source carries a
// verify block (fluxBundleSigning.verify), which the bootstrap's ResourceSet
// renders as the OCIRepository's spec.verify: provider cosign with the
// customer key's PUBLIC half, from the Secret this deploy writes into the
// delivery namespace (fluxdelivery.SelfHostedVerifySecret), or keyless with
// matchOIDCIdentity. Flux then refuses a bundle that is unsigned, signed by
// another key or identity, or not the bytes that were signed, whoever wrote
// the pointer.
//
//   - enforce: a bundle the deploy could not sign, or whose signature does
//     not verify, refuses the deploy before the record (signature_missing,
//     signature_invalid; undetermined when the verification could not run).
//     Pointing an enforcing Flux at it would leave the env stuck on a source
//     it refuses.
//   - audit: the deploy records its verdict as the `flux_verify` gate on the
//     promotion, warns on a failure and admits. No spec.verify is rendered.
//
// With signing off, or signing with the org's key (only a control plane holds
// it), nothing signs a self-hosted bundle: flux_verify stays capped at audit
// by the render and nothing here runs.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/reliant-labs/forge/internal/cluster"
	"github.com/reliant-labs/forge/internal/toolfetch"
	"github.com/reliant-labs/forge/pkg/fluxdelivery"
	"github.com/reliant-labs/forge/pkg/imagesign"
	"github.com/reliant-labs/forge/pkg/release"
)

// fluxBundleSigning is how a flux env's bundles are signed and verified: the
// effective flux_verify mode (audit or enforce) and the signing policy.
type fluxBundleSigning struct {
	mode   string
	policy imagesign.Policy
}

// fluxDeliveryBundleSigning is the env's bundle signing, and whether forge
// signs its bundles at all: flux_verify in effect at audit or enforce, and
// delivery_policy.signing with a customer key or keyless.
func fluxDeliveryBundleSigning(fd FluxDeliveryEntity, e *KCLEntities) (*fluxBundleSigning, bool) {
	mode := fd.FluxVerify.Effective
	if mode != fluxdelivery.VerifyAudit && mode != fluxdelivery.VerifyEnforce {
		return nil, false
	}
	// A flux env delivers without a control plane: forge signs for it.
	_, policy, ok := envImageSigning(e, false)
	if !ok {
		return nil, false
	}
	return &fluxBundleSigning{mode: mode, policy: policy}, true
}

// fluxDeployGates names the gates a deploy of the env records itself, after
// the approval and before the record (beforeRecordFluxDelivery): flux_verify,
// when the deploy follows through to a flux env whose bundles it signs.
func fluxDeployGates(ledger envLedger, follows bool) []string {
	if !follows || !ledger.flux() {
		return nil
	}
	if _, ok := fluxDeliveryBundleSigning(*ledger.FluxEntities.FluxDelivery, ledger.FluxEntities); !ok {
		return nil
	}
	return []string{release.FluxVerifyGateName}
}

// verify is the source's verify block for s (nil s: no verification). Only
// enforce renders spec.verify; audit is this deploy's to record.
func (s *fluxBundleSigning) verify() fluxdelivery.Verify {
	if s == nil {
		return fluxdelivery.Verify{Mode: fluxdelivery.VerifyOff}
	}
	if s.mode != fluxdelivery.VerifyEnforce {
		return fluxdelivery.Verify{Mode: s.mode}
	}
	v := fluxdelivery.Verify{Mode: fluxdelivery.VerifyEnforce, Provider: "cosign"}
	if s.policy.Key == release.SigningKeyCustomer {
		v.SecretRef = fluxdelivery.SelfHostedVerifySecret
		return v
	}
	issuer, subject := s.policy.MatchOIDCIdentity()
	v.OIDC = []fluxdelivery.OIDCIdentity{{Issuer: issuer, Subject: subject}}
	return v
}

// bundleSigner signs and verifies one published bundle, and reads a customer
// key's public half.
type bundleSigner interface {
	Verify(ctx context.Context, ref string, p imagesign.Policy) (imagesign.Identity, error)
	SignArtifact(ctx context.Context, ref string, p imagesign.Policy) (imagesign.Signed, error)
	PublicKey(ctx context.Context, p imagesign.Policy) (string, error)
}

// newBundleSigner is the pinned cosign, fetched (sha256-verified) on first
// use. A var so tests sign with a fake.
var newBundleSigner = func(ctx context.Context) (bundleSigner, error) {
	bin, version, err := toolfetch.Ensure(ctx, toolfetch.Cosign)
	if err != nil {
		return nil, fmt.Errorf("install cosign: %w", err)
	}
	return imagesign.Cosign{Bin: bin, Version: version, Getenv: os.Getenv}, nil
}

// writeFluxDeliveryVerifySecret writes the Secret an enforcing source's
// spec.verify names: the customer key's public half, in the delivery
// namespace. A var so the deploy is testable without a cluster.
var writeFluxDeliveryVerifySecret = func(ctx context.Context, fd FluxDeliveryEntity, publicKey string) error {
	secret := map[string]any{
		"apiVersion": "v1", "kind": "Secret", "type": "Opaque",
		"metadata": map[string]any{
			"name": fluxdelivery.SelfHostedVerifySecret, "namespace": fd.Namespace,
			"labels": fluxDeliveryLabels(fd.Env),
		},
		"stringData": map[string]any{fluxdelivery.SelfHostedVerifyKey: publicKey},
	}
	return kubectlApplyJSON(ctx, fd.Cluster, secret)
}

// signFluxDeliveryBundle is the signing half of step 2, after the push:
// verify the published bundle, sign it when it does not verify, write the
// public key an enforcing Flux reads, and decide. It returns the gate the
// promotion records, or the refusal.
func signFluxDeliveryBundle(ctx context.Context, env string, rel *fluxDeliveryRelease, notice func(string, ...any)) (*release.Gate, error) {
	s := rel.signing
	if s == nil {
		return nil, nil
	}
	ref := rel.pushTo + "@" + rel.digest
	why, signed, verdict := publishBundleSignature(ctx, ref, s.policy)
	if verdict == nil && s.mode == fluxdelivery.VerifyEnforce && s.policy.Key == release.SigningKeyCustomer {
		if verdict = writeVerifyKey(ctx, rel.fd, s.policy); verdict != nil {
			why = verdict.Error()
		}
	}
	gate := fluxVerifyGate(env, ref, rel.digest, s, signed)
	if verdict == nil {
		if signed {
			notice("Signed release %s's bundle %s with %s\n", rel.version, shortDigest(rel.digest), s.policy)
		}
		return &gate, nil
	}

	summary := fmt.Sprintf("release %s's bundle %s is not verified under %s: %s", rel.version, shortDigest(rel.digest), s.policy, why)
	if s.mode == fluxdelivery.VerifyEnforce {
		return nil, fluxVerifyRefusal(env, summary, verdict)
	}
	gate.Status = release.GateStatusFailed
	if !errors.Is(verdict, imagesign.ErrInvalidSignature) && !errors.Is(verdict, imagesign.ErrNoSignature) {
		gate.Status = release.GateStatusError
	}
	gate.Summary = "AUDIT (would refuse): " + summary
	gate.Details["outcome"] = "audit"
	notice("Note: %s's delivery_policy.flux_verify would refuse this deploy: %s (mode audit records it and admits)\n", env, summary)
	return &gate, nil
}

// fluxVerifyGate is the passed flux_verify gate for the bundle at ref.
func fluxVerifyGate(env, ref, digest string, s *fluxBundleSigning, signed bool) release.Gate {
	gate := release.Gate{
		Name: release.FluxVerifyGateName, Status: release.GateStatusPassed,
		Summary: fmt.Sprintf("bundle %s signed by %s, as env %s's Flux verifies it", shortDigest(digest), s.policy, env),
		Details: map[string]any{
			"mode": s.mode, "key": s.policy.Key, "bundle": ref, "signed_now": signed, "outcome": "passed",
		},
	}
	if s.policy.Key == release.SigningKeyCustomer {
		gate.Details["key_ref"] = s.policy.KeyRef
	} else {
		gate.Details["oidc_issuer"], gate.Details["oidc_subject"] = s.policy.OIDCIssuer, s.policy.OIDCSubject
	}
	return gate
}

// fluxVerifyRefusal is an enforcing flux_verify's refusal of a bundle whose
// verdict is not verified.
func fluxVerifyRefusal(env, summary string, verdict error) error {
	detail := fmt.Sprintf("%s's delivery_policy.flux_verify is enforce, so its Flux would refuse this bundle, and %s. "+
		"Nothing was recorded: env %s's binding did not move", env, summary, env)
	switch {
	case errors.Is(verdict, imagesign.ErrInvalidSignature):
		return &promoteRefusedError{Reason: reasonSignatureInvalid, Detail: detail}
	case errors.Is(verdict, imagesign.ErrNoSignature):
		return &promoteRefusedError{Reason: reasonSignatureMissing, Detail: detail}
	}
	return undeterminedf("%s. Could not determine is never a pass: retry once the registry (and, keyless, Sigstore) "+
		"is reachable and the signing key or identity is usable from this machine", detail)
}

// publishBundleSignature makes ref carry a signature that verifies under p:
// a nil verdict when it already did or now does (signed reports a signature
// written by this run), else the verdict (imagesign.ErrNoSignature,
// ErrInvalidSignature, or an error that is no verdict) and why.
func publishBundleSignature(ctx context.Context, ref string, p imagesign.Policy) (why string, signed bool, verdict error) {
	signer, err := newBundleSigner(ctx)
	if err != nil {
		return err.Error(), false, err
	}
	_, err = signer.Verify(ctx, ref, p)
	if err == nil {
		return "", false, nil
	}
	if !errors.Is(err, imagesign.ErrNoSignature) && !errors.Is(err, imagesign.ErrInvalidSignature) {
		// The registry (or Sigstore) did not answer: signing would not
		// reach it either.
		return err.Error(), false, err
	}
	if _, serr := signer.SignArtifact(ctx, ref, p); serr != nil {
		switch {
		case errors.Is(serr, imagesign.ErrInvalidSignature):
			return serr.Error(), false, imagesign.ErrInvalidSignature
		case errors.Is(err, imagesign.ErrInvalidSignature):
			return err.Error() + "; signing it failed: " + serr.Error(), false, err
		}
		return "unsigned, and signing it failed: " + serr.Error(), false, imagesign.ErrNoSignature
	}
	return "", true, nil
}

// writeVerifyKey writes the customer key's public half where the env's
// enforcing Flux reads it. An error is no verdict: the signature verified.
func writeVerifyKey(ctx context.Context, fd FluxDeliveryEntity, p imagesign.Policy) error {
	signer, err := newBundleSigner(ctx)
	if err != nil {
		return err
	}
	pem, err := signer.PublicKey(ctx, p)
	if err == nil {
		err = writeFluxDeliveryVerifySecret(ctx, fd, pem)
	}
	if err != nil {
		return fmt.Errorf("write the public key env %s's Flux verifies bundles with (%s/%s): %w", fd.Env, fd.Namespace, fluxdelivery.SelfHostedVerifySecret, err)
	}
	return nil
}

// refuseReservedFluxVerifyGate refuses a caller's gate named for the verdict
// a signing flux deploy records itself.
func refuseReservedFluxVerifyGate(env string, rel *fluxDeliveryRelease, gates []release.Gate) error {
	if rel == nil || rel.signing == nil {
		return nil
	}
	for _, g := range gates {
		if g.Name == release.FluxVerifyGateName {
			return exitCodeError{code: exitWrong, msg: fmt.Sprintf(
				"--gate %s: %q is the name env %s's delivery policy records its bundle signature verdict under; name your check something else",
				g.Name, g.Name, env)}
		}
	}
	return nil
}

// kubectlApplyJSON server-side applies one object on kubeContext as forge's
// delivery field manager.
func kubectlApplyJSON(ctx context.Context, kubeContext string, obj map[string]any) error {
	body, err := json.Marshal(obj)
	if err != nil {
		return err
	}
	cmd := cluster.KubectlCommand(ctx, "--context", kubeContext, "apply", "--server-side", "--force-conflicts",
		"--field-manager", fluxDeliveryFieldManager, "-f", "-")
	cmd.Stdin = bytes.NewReader(body)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return nil
}
