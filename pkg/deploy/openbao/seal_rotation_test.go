package openbao

import (
	"strings"
	"testing"
)

// Outside a rotation the render is what it always was: the pod reads one
// variable and the ExternalSecret one key. A rotation must not be something a
// store pays for by declaring nothing.
func TestSealEnv_NoRotationIsOneVariable(t *testing.T) {
	env := raftSpec().sealEnv()
	if len(env) != 1 || env[0].Name != "BAO_STATIC_KEY" || env[0].ValueFrom.SecretKeyRef.Key != StaticKeyKey {
		t.Fatalf("seal env without a previous key = %+v, want BAO_STATIC_KEY from %s alone", env, StaticKeyKey)
	}
}

// During a rotation every id is paired with its own key, in the pod's
// environment: config.hcl is not versioned and must not be what pairs them.
func TestSealEnv_RotationPairsEachIDWithItsKey(t *testing.T) {
	s := raftSpec()
	s.Seal = Seal{KeyID: "prod-2", PreviousKeyID: "prod-1"}
	if err := s.Validate(); err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, e := range s.sealEnv() {
		if e.ValueFrom != nil {
			got[e.Name] = e.ValueFrom.SecretKeyRef.Name + "/" + e.ValueFrom.SecretKeyRef.Key
		} else {
			got[e.Name] = e.Value
		}
	}
	want := map[string]string{
		"BAO_STATIC_KEY":                  "openbao-unseal/static-key-prod-2",
		"BAO_STATIC_SEAL_CURRENT_KEY_ID":  "prod-2",
		"BAO_STATIC_SEAL_PREVIOUS_KEY":    "openbao-unseal/static-key-prod-1",
		"BAO_STATIC_SEAL_PREVIOUS_KEY_ID": "prod-1",
	}
	if len(got) != len(want) {
		t.Fatalf("seal env = %v, want %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %q, want %q", k, got[k], v)
		}
	}
}

func TestValidate_SealRotationRefusals(t *testing.T) {
	bootstrap := func(previous string) *Bootstrap {
		return &Bootstrap{
			Project: "acme-prod", ReaderServiceAccount: "openbao-bootstrap-reader",
			ReaderGSA:    "openbao-bootstrap-reader@acme-prod.iam.gserviceaccount.com",
			EscrowGSA:    "openbao-escrow-writer@acme-prod.iam.gserviceaccount.com",
			ESONamespace: "external-secrets", SealSecretID: "unseal", EscrowSecretID: "recovery",
			PreviousSealSecretID: previous,
		}
	}
	for name, tc := range map[string]struct {
		seal      Seal
		bootstrap *Bootstrap
		want      string
	}{
		"one id for both keys":       {Seal{KeyID: "prod-1", PreviousKeyID: "prod-1"}, nil, "need different ids"},
		"an id that is no key name":  {Seal{KeyID: "prod-2", PreviousKeyID: "prod/1"}, nil, "seal key id"},
		"a previous id and no value": {Seal{KeyID: "prod-2", PreviousKeyID: "prod-1"}, bootstrap(""), "declared together"},
		"a value and no previous id": {Seal{KeyID: "prod-2"}, bootstrap("unseal-1"), "declared together"},
		"one secret for both keys":   {Seal{KeyID: "prod-2", PreviousKeyID: "prod-1"}, bootstrap("unseal"), "each bootstrap value is its own secret"},
	} {
		s := raftSpec()
		s.Seal, s.Bootstrap = tc.seal, tc.bootstrap
		if err := s.WithDefaults().Validate(); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: Validate() = %v, want an error saying %q", name, err, tc.want)
		}
	}
}
