package cli

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/reliant-labs/forge/pkg/release"
)

type planOwners []string

func (p planOwners) NamespaceObjects(context.Context, string, string) ([]map[string]any, error) {
	out := make([]map[string]any, len(p))
	for i, d := range p {
		if err := json.Unmarshal([]byte(d), &out[i]); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// In secret_checks = "declared" the plan's presence answers come from owners:
// proven is present, not written by the owner is missing, and anything else is
// left out as unverifiable.
func TestOwnerKeyGetterPresence(t *testing.T) {
	ready := func(name, key string) string {
		return `{"apiVersion":"external-secrets.io/v1","kind":"ExternalSecret","metadata":{"name":"` + name + `","generation":1},
			"spec":{"data":[{"secretKey":"` + key + `"}]},"status":{"syncedResourceVersion":"1-a","conditions":[{"type":"Ready","status":"True"}]}}`
	}
	at := []secretLocation{{Context: "prod", Namespace: "app"}}
	checks := []secretCheck{
		{Name: "ok", AnyOf: at, Keys: []string{"token"}},
		{Name: "short", AnyOf: at, Keys: []string{"token"}},
		{Name: "unknown", AnyOf: at},
	}
	got := clusterSecretPresence(context.Background(), checks,
		newOwnerKeyGetter(planOwners{ready("ok", "token"), ready("short", "other")}, checks))
	if present, ok := got["ok"]; !ok || !present {
		t.Errorf("ok: %v", got)
	}
	if present, ok := got["short"]; !ok || present {
		t.Errorf("short: %v", got)
	}
	if _, ok := got["unknown"]; ok {
		t.Errorf("unknown must be unverifiable: %v", got)
	}
}

func TestPinnedStoreReads(t *testing.T) {
	got := pinnedStoreReads(&StoreSourceEntity{RenderedStoreSource: release.RenderedStoreSource{
		Store: release.RenderedStore{Type: "openbao"},
		Data:  map[string]string{"pinned": "A", "floating": "B"},
		Pin:   map[string]int{"A": 2},
	}})
	if len(got) != 1 || got["pinned"] != "openbao//A@2" {
		t.Errorf("reads = %v", got)
	}
}
