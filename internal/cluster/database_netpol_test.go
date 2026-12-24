package cluster

import (
	"slices"
	"strings"
	"testing"
)

// databaseRecords is one namespace with a ManagedDatabase beside a workload
// and one without, under an env NetworkPolicy.
const databaseRecords = `output:
  network_policy:
    egress_ports: [443, 5432]
    telemetry_namespace: ""
    ingress_namespace: ""
%OPERATOR%  manifests:
  - apiVersion: forge.dev/v1alpha1
    kind: ManagedDatabase
    metadata:
      name: store
      namespace: shop
      labels: {forge.dev/cluster: k3d-shop, app.kubernetes.io/name: store}
    spec: {}
  - apiVersion: forge.dev/v1alpha1
    kind: Workload
    metadata:
      name: api
      namespace: shop
      labels: {app.kubernetes.io/name: api, app.kubernetes.io/part-of: shop, forge.dev/cluster: k3d-shop, forge.dev/env: dev}
    spec: {kind: service, image: "localhost:5050/shop:dev", ports: [{name: http, port: 8080}]}
  - apiVersion: forge.dev/v1alpha1
    kind: Workload
    metadata:
      name: search
      namespace: search
      labels: {app.kubernetes.io/name: search, app.kubernetes.io/part-of: shop, forge.dev/cluster: k3d-shop, forge.dev/env: dev}
    spec: {kind: worker, image: "localhost:5050/shop:dev"}
`

func databasePolicies(t *testing.T, operator string) map[string]string {
	t.Helper()
	got, err := ExtractManifests([]byte(strings.Replace(databaseRecords, "%OPERATOR%", operator, 1)))
	if err != nil {
		t.Fatalf("ExtractManifests: %v", err)
	}
	out := map[string]string{}
	for _, doc := range splitDocs(got) {
		m, ok := parseDoc(doc)
		if ok && m.Kind == "NetworkPolicy" && strings.HasPrefix(m.Metadata.Name, "allow-database-") {
			out[m.Metadata.Namespace+"/"+m.Metadata.Name] = doc
		}
	}
	return out
}

// Under default-deny, CloudNativePG's instance could not reach the API server
// (it sat in Init) and the operator could not reach the instance on 8000.
func TestExtractManifests_EnvNetworkPolicyAdmitsManagedDatabases(t *testing.T) {
	got := databasePolicies(t, "")
	var names []string
	for name := range got {
		names = append(names, name)
	}
	slices.Sort(names)
	want := []string{"shop/allow-database-apiserver", "shop/allow-database-operator"}
	if !slices.Equal(names, want) {
		t.Fatalf("database policies = %v, want %v (and none where there is no database)", names, want)
	}
	for _, fragment := range []string{"cnpg.io/cluster", "- store", "kubernetes.io/metadata.name: cnpg-system", "app.kubernetes.io/name: cloudnative-pg", "port: 8000", "port: 5432"} {
		if !strings.Contains(got["shop/allow-database-operator"], fragment) {
			t.Errorf("operator policy lacks %q:\n%s", fragment, got["shop/allow-database-operator"])
		}
	}
	for _, fragment := range []string{"cnpg.io/cluster", "- store", "port: 443", "port: 6443"} {
		if !strings.Contains(got["shop/allow-database-apiserver"], fragment) {
			t.Errorf("API server policy lacks %q:\n%s", fragment, got["shop/allow-database-apiserver"])
		}
	}
}

// An operator installed elsewhere is named; an empty namespace declares there
// is none to admit, and the instance still has to reach the API server.
func TestExtractManifests_DatabaseOperatorNamespace(t *testing.T) {
	elsewhere := databasePolicies(t, "    database_operator_namespace: db-system\n")
	if policy := elsewhere["shop/allow-database-operator"]; !strings.Contains(policy, "kubernetes.io/metadata.name: db-system") {
		t.Errorf("operator policy does not name db-system:\n%s", policy)
	}
	got := databasePolicies(t, "    database_operator_namespace: \"\"\n")
	if _, ok := got["shop/allow-database-operator"]; ok || got["shop/allow-database-apiserver"] == "" {
		t.Errorf("database policies = %v, want only the API server's", got)
	}
}
