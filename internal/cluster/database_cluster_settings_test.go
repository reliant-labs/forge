package cluster

import (
	"strings"
	"testing"
)

// A database record's clusterSettings reaches the renderer's Context: a
// declared backup store renders an ObjectStore beside the Cluster, and a
// declared placement pins it.
func TestExpandTierDeclarationsAppliesDatabaseClusterSettings(t *testing.T) {
	rec := databaseRecord("orders", "shop-data")
	rec["clusterSettings"] = map[string]any{
		"placement": map[string]any{"nodeSelector": map[string]any{"pool": "db"}, "storageClass": "fast"},
		"backup":    map[string]any{"bucket": "gs://acme-db-backups/prod", "retentionPolicy": "14d"},
	}
	out, err := expandTierDeclarations([]any{rec}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]map[string]any{}
	for _, o := range out {
		m := o.(map[string]any)
		got[m["kind"].(string)], _ = m["spec"].(map[string]any)
	}
	if got["ObjectStore"] == nil {
		t.Fatalf("a declared backup store rendered no ObjectStore: %v", got)
	}
	storage, _ := got["Cluster"]["storage"].(map[string]any)
	if storage["storageClass"] != "fast" {
		t.Errorf("Cluster storage = %v, want storageClass fast", storage)
	}
	affinity, _ := got["Cluster"]["affinity"].(map[string]any)
	if affinity["nodeSelector"] == nil {
		t.Errorf("Cluster affinity = %v, want the declared nodeSelector", affinity)
	}
}

// A setting nothing reads is refused, never dropped.
func TestExpandTierDeclarationsRefusesAnUnknownDatabaseClusterSetting(t *testing.T) {
	rec := databaseRecord("orders", "shop-data")
	rec["clusterSettings"] = map[string]any{"replicas": 3}
	_, err := expandTierDeclarations([]any{rec}, nil, nil)
	if err == nil || !strings.Contains(err.Error(), `unknown field "replicas"`) {
		t.Fatalf("expand = %v, want the unknown field refused", err)
	}
}
