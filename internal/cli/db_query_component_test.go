package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	authenticationv1 "k8s.io/api/authentication/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/reliant-labs/forge/pkg/queryapi"
	"github.com/reliant-labs/forge/pkg/testkit"
)

func TestDBQueryComponentCommand(t *testing.T) {
	testkit.Slow(t, "execs git")
	for _, kind := range []string{"host", "service", "managed", "denied"} {
		t.Run(kind, func(t *testing.T) {
			calls := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/apis/authentication.k8s.io/v1/selfsubjectreviews":
					fmt.Fprint(w, `{"apiVersion":"authentication.k8s.io/v1","kind":"SelfSubjectReview","status":{"userInfo":{"username":"ana"}}}`)
				case "/api/v1/namespaces/prod/serviceaccounts/dbquery-ana/token":
					var req authenticationv1.TokenRequest
					if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
						t.Error(err)
					}
					if len(req.Spec.Audiences) != 1 || req.Spec.Audiences[0] != queryapi.Audience("shop", "prod") || req.Spec.ExpirationSeconds == nil || *req.Spec.ExpirationSeconds != 600 {
						t.Errorf("token request: %+v", req.Spec)
					}
					fmt.Fprint(w, `{"apiVersion":"authentication.k8s.io/v1","kind":"TokenRequest","status":{"token":"audience-token"}}`)
				case "/api/v1/namespaces/prod/services/https:forge-query:8443/proxy/v1/query":
					calls++
					if r.Header.Get(queryapi.TokenHeader) != "audience-token" || r.Method != "POST" {
						t.Error("missing token or wrong method")
					}
					var req queryapi.Request
					if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
						t.Error(err)
					}
					if req.SQL != "select 1" || req.ConfirmEnv != "prod" || req.Reason != "ISS-1" {
						t.Errorf("query: %+v", req)
					}
					if kind == "denied" {
						w.WriteHeader(http.StatusForbidden)
						fmt.Fprint(w, `{"code":"permission_denied","message":"query denied"}`)
						return
					}
					fmt.Fprint(w, serverRouteReply)
				default:
					t.Errorf("unexpected kube request (must not read Secrets or port-forward): %s", r.URL.Path)
					http.Error(w, "forbidden", http.StatusForbidden)
				}
			}))
			defer server.Close()
			prev := dbQueryComponentClient
			dbQueryComponentClient = func(string) (kubernetes.Interface, error) {
				return kubernetes.NewForConfig(&rest.Config{Host: server.URL, ContentConfig: rest.ContentConfig{ContentType: "application/json"}})
			}
			t.Cleanup(func() { dbQueryComponentClient = prev })
			database := `"external_databases":[{"name":"ledger","host":"db.example"}]`
			if kind == "service" {
				database = `"external_databases":[{"name":"ledger","service":"pgbouncer","password_secret":"unreadable"}]`
			}
			if kind == "managed" {
				database = `"databases":[{"name":"ledger","runtime":"cluster","namespace":"prod"}]`
			}
			withKCLFixture(t, `{"output":{"project":"shop","data_access":{"db_query":"audited","component":{"cluster":"ctx","namespace":"prod","service":"forge-query"}},"query_component":{"members":{"ana":{"kind":"User","name":"ana"}}},`+database+`}}`)
			out, _, err := runDBQueryCmdStderr(t, "prod", "select 1", "--json", "--confirm-env", "prod", "--reason", "ISS-1")
			if kind == "denied" {
				if err == nil || calls != 1 {
					t.Fatalf("denied query: calls=%d error=%v", calls, err)
				}
			} else if err != nil || calls != 1 || !strings.Contains(out, `"transport": "component"`) {
				t.Fatalf("calls=%d error=%v output=%s", calls, err, out)
			}
			_, _, err = runDBQueryCmdStderr(t, "prod", "select 1", "--addr", "localhost:5432")
			if err == nil || calls != 1 {
				t.Fatalf("address override accepted: %v", err)
			}
		})
	}
}

func TestDBQueryTransportWithoutDataAccess(t *testing.T) {
	for _, tc := range []struct {
		name     string
		entities string
	}{
		{"workload", `{"output":{"workloads":[{"name":"api","kind":"service","runtime":{"type":"hosted"},"spec":{"kind":"service"}}]}}`},
		{"external database", `{"output":{"external_databases":[{"name":"ledger","query_via":"control_plane"}]}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, err := parseKCLEntities([]byte(tc.entities))
			if err != nil {
				t.Fatal(err)
			}
			if e == nil || e.DataAccess != nil {
				t.Fatalf("expected entities with absent data_access: %+v", e)
			}
			if got := dbQueryPolicy(e); got != "audited" {
				t.Fatalf("policy = %q, want audited", got)
			}
			caller := &fakeQueryDatabase{reply: serverRouteReply}
			withHostedDB(t, caller)
			target, err := resolveDBQueryTransport(context.Background(), dbQueryOptions{env: "prod", workload: "api"}, "", e)
			if err != nil {
				t.Fatal(err)
			}
			if target.scope.Transport != "control-plane" || target.remote == nil {
				t.Fatalf("wrong route: %+v", target.scope)
			}
		})
	}
}

func TestDBQueryComponentControlPlane(t *testing.T) {
	old := dbQueryComponentClient
	dbQueryComponentClient = func(string) (kubernetes.Interface, error) {
		t.Fatal("control-plane route touched kube")
		return nil, nil
	}
	t.Cleanup(func() { dbQueryComponentClient = old })
	var e KCLEntities
	if err := json.Unmarshal([]byte(`{"control_plane":{"type":"hosted"},"data_access":{"component":{"cluster":"ctx","namespace":"prod","service":"forge-query"}}}`), &e); err != nil {
		t.Fatal(err)
	}
	caller := &fakeQueryDatabase{reply: serverRouteReply}
	withHostedDB(t, caller)
	target, err := resolveDBQueryTransport(context.Background(), dbQueryOptions{env: "prod", database: "ledger"}, "", &e)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, err = target.remote(context.Background(), "select 1"); err != nil {
		t.Fatal(err)
	}
	if target.scope.Transport != "control-plane" || len(caller.bodies) != 1 || caller.bodies[0]["database"] != "ledger" {
		t.Fatalf("wrong route: %+v", target.scope)
	}
}
