package deploy

import (
	"reflect"
	"strings"
	"testing"

	"github.com/reliant-labs/forge/pkg/deploy/v1alpha1"
)

func TestRenderManagedDatabaseServer(t *testing.T) {
	connections := int32(100)
	ctx := goldenCtx
	ctx.DatabaseServer = &DatabaseServer{
		Image:          "ghcr.io/cloudnative-pg/postgresql:17.6",
		Resources:      &v1alpha1.Resources{CPURequestMillicores: 2000, MemoryRequestBytes: 7 << 30},
		Locale:         "en_US.UTF8",
		FailoverQuorum: true,
		Parameters:     &PostgresParameters{MaxConnections: &connections, SharedBuffers: "2GB"},
	}
	spec := v1alpha1.ManagedDatabaseSpec{Instances: 3, Synchronous: &v1alpha1.DatabaseSynchronous{}}
	objs, err := RenderManagedDatabase("orders", spec, ctx)
	if err != nil {
		t.Fatal(err)
	}
	cluster := objects(t, objs)["Cluster/orders"]
	for _, c := range []struct {
		path []any
		want any
	}{
		{[]any{"spec", "imageName"}, "ghcr.io/cloudnative-pg/postgresql:17.6"},
		{[]any{"spec", "resources", "requests", "cpu"}, "2"},
		{[]any{"spec", "resources", "limits", "memory"}, "7Gi"},
		{[]any{"spec", "bootstrap", "initdb", "localeCollate"}, "en_US.UTF8"},
		{[]any{"spec", "bootstrap", "initdb", "localeCType"}, "en_US.UTF8"},
		{[]any{"spec", "postgresql", "synchronous", "failoverQuorum"}, true},
		{[]any{"spec", "postgresql", "synchronous", "method"}, "any"},
		{[]any{"spec", "postgresql", "parameters"}, map[string]any{"max_connections": "100", "shared_buffers": "2GB"}},
	} {
		if got := get(cluster, c.path...); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%v = %#v, want %#v", c.path, got, c.want)
		}
	}
}

// An empty server declaration renders what no declaration renders.
func TestRenderManagedDatabaseEmptyServerChangesNothing(t *testing.T) {
	spec := v1alpha1.ManagedDatabaseSpec{}
	plain, err := RenderManagedDatabase("orders", spec, goldenCtx)
	if err != nil {
		t.Fatal(err)
	}
	ctx := goldenCtx
	ctx.DatabaseServer = &DatabaseServer{Parameters: &PostgresParameters{}}
	declared, err := RenderManagedDatabase("orders", spec, ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(plain, declared) {
		t.Errorf("an empty DatabaseServer changed the render:\n%v\n%v", plain, declared)
	}
}

func TestRenderManagedDatabaseFailoverQuorumNeedsSynchronous(t *testing.T) {
	ctx := goldenCtx
	ctx.DatabaseServer = &DatabaseServer{FailoverQuorum: true}
	_, err := RenderManagedDatabase("orders", v1alpha1.ManagedDatabaseSpec{}, ctx)
	if err == nil || !strings.Contains(err.Error(), "failoverQuorum needs spec.synchronous") {
		t.Fatalf("render = %v, want failoverQuorum refused without spec.synchronous", err)
	}
}
