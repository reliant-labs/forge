package identity

import "testing"

// TestIdPSecretDigestEntry pins the KeyStore name a social provider's secret
// digest lives under: the control plane deletes it by this name to force a
// re-apply, so it must not drift.
func TestIdPSecretDigestEntry(t *testing.T) {
	if got := IdPSecretDigestEntry(IdPName(IdPGoogle)); got != "idp-secret-digest:forge:google" {
		t.Fatalf("IdPSecretDigestEntry = %q", got)
	}
}
