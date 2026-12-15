package deploytarget

import (
	"context"
	"strings"
	"testing"

	"github.com/reliant-labs/forge/pkg/release"
)

func imageSigningShape(mode release.DeliveryMode) release.Shape {
	return release.Shape{DeliveryPolicy: &release.ShapeDeliveryPolicy{
		Signing: release.ShapeSigning{Mode: mode, Key: release.SigningKeyCustomer, KeyRef: "gcpkms://projects/p/locations/l/keyRings/r/cryptoKeys/k",
			PublicKey: "-----BEGIN PUBLIC KEY-----\nMFkw\n-----END PUBLIC KEY-----\n"},
	}}
}

// THE SAFETY PROPERTY. A control plane that does not verify image signatures
// would record an enforcing customer key and admit every promotion it
// refuses: the environment declaration refuses, naming the capability.
func TestLimitDeclaredShapeRefusesImageSigningTheControlPlaneDoesNotJudge(t *testing.T) {
	for name, features := range map[string][]string{
		"predates it":                      nil,
		"a pin bump: every decode feature": release.BundleDocFeatures(),
	} {
		t.Run(name, func(t *testing.T) {
			cp := &sleepCP{fakeCP: &fakeCP{}, features: features}
			_, err := limitDeclaredShape(context.Background(), cp, "prod", imageSigningShape(release.DeliveryEnforce))
			if err == nil || !strings.Contains(err.Error(), `does not advertise "enforces-image-signing"`) {
				t.Fatalf("limitDeclaredShape = %v, want a refusal naming enforces-image-signing", err)
			}
		})
	}
}

// A control plane that judges it is sent the control with its public key; an
// audit control goes to any control plane, without the key where it cannot
// decode it.
func TestLimitDeclaredShapeSendsImageSigning(t *testing.T) {
	judges := append(release.BundleDocFeatures(), release.CapabilityEnforcesImageSigning)
	got, err := limitDeclaredShape(context.Background(), &sleepCP{fakeCP: &fakeCP{}, features: judges}, "prod", imageSigningShape(release.DeliveryEnforce))
	if err != nil {
		t.Fatalf("limitDeclaredShape: %v", err)
	}
	if s := got.DeliveryPolicy.Signing; s.Mode != release.DeliveryEnforce || s.PublicKey == "" {
		t.Fatalf("signing sent as %+v", s)
	}
	got, err = limitDeclaredShape(context.Background(), &sleepCP{fakeCP: &fakeCP{}}, "prod", imageSigningShape(release.DeliveryAudit))
	if err != nil {
		t.Fatalf("an audit control was refused: %v", err)
	}
	if s := got.DeliveryPolicy.Signing; s.Mode != release.DeliveryAudit || s.PublicKey != "" {
		t.Fatalf("audit signing sent to an old control plane as %+v", s)
	}
}
