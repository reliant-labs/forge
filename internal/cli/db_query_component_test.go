package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	authnv1 "k8s.io/api/authentication/v1"
	authzv1 "k8s.io/api/authorization/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"
	k8stesting "k8s.io/client-go/testing"

	"github.com/reliant-labs/forge/internal/forgequery"
	"github.com/reliant-labs/forge/pkg/pgtest"
	"github.com/reliant-labs/forge/pkg/queryapi"
	"github.com/reliant-labs/forge/pkg/testkit"
)

func queryComponentFixture(controlPlane string) string {
	return `{"output":{"project":"shop","env":"prod",` + controlPlane + `
"data_access":{"db_query":"audited","component":{"cluster":"prod-cluster","namespace":"shop-prod","service":"forge-query"}},
"query_component":{"members":{
  "ana":{"kind":"User","name":"ana@acme.test"},
  "triage":{"kind":"ServiceAccount","name":"triage","namespace":"bots"},
  "oncall":{"kind":"Group","name":"sre"}}},
"external_databases":[{"name":"ledger","cluster":"prod-cluster","namespace":"shop-prod","host":"db.example","database":"ledger","username":"ledger_ro","password_secret":"ledger-db-credential"}]}}`
}

// fakeQueryAPIServer is the part of a Kubernetes API server `db query` talks
// to: who am I, a member's token, and the proxy to the component, which is the
// real one.
type fakeQueryAPIServer struct {
	user      string
	groups    []string
	mayMint   bool
	component http.Handler
	audiences []string
	minted    []string
}

func (f *fakeQueryAPIServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	reply := func(status int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(v)
	}
	const accounts = "/api/v1/namespaces/shop-prod/serviceaccounts/"
	const proxy = "/api/v1/namespaces/shop-prod/services/https:forge-query:8443/proxy"
	switch {
	case r.URL.Path == "/apis/authentication.k8s.io/v1/selfsubjectreviews":
		reply(http.StatusCreated, &authnv1.SelfSubjectReview{Status: authnv1.SelfSubjectReviewStatus{UserInfo: authnv1.UserInfo{Username: f.user, Groups: f.groups}}})
	case strings.HasPrefix(r.URL.Path, accounts) && strings.HasSuffix(r.URL.Path, "/token"):
		if !f.mayMint {
			reply(http.StatusForbidden, map[string]any{"apiVersion": "v1", "kind": "Status", "status": "Failure", "reason": "Forbidden", "code": 403, "message": "no"})
			return
		}
		var tr authnv1.TokenRequest
		if err := json.NewDecoder(r.Body).Decode(&tr); err != nil {
			reply(http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		f.audiences = tr.Spec.Audiences
		account := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, accounts), "/token")
		f.minted = append(f.minted, account)
		tr.Status.Token = "token-of-" + account
		reply(http.StatusCreated, &tr)
	case strings.HasPrefix(r.URL.Path, proxy):
		// As the API server does: the caller's Authorization stays here.
		r.Header.Del("Authorization")
		r.URL.Path = strings.TrimPrefix(r.URL.Path, proxy)
		f.component.ServeHTTP(w, r)
	default:
		reply(http.StatusNotFound, map[string]string{"error": r.URL.Path})
	}
}

// newQueryComponentServer serves the real component over a real database.
func newQueryComponentServer(t *testing.T) *fakeQueryAPIServer {
	t.Helper()
	testkit.Slow(t, "boots a real postgres (pgtest)")
	dsn, cleanup, err := pgtest.NewURL()
	if err != nil {
		t.Fatalf("pgtest.NewURL: %v", err)
	}
	t.Cleanup(cleanup)
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(ctx) })
	role := fmt.Sprintf("fq_cli_%d_%d", os.Getpid(), time.Now().UnixNano()%1_000_000_000)
	ident := pgx.Identifier{role}.Sanitize()
	if _, err := conn.Exec(ctx, `CREATE TABLE entries (id int PRIMARY KEY, note text); INSERT INTO entries VALUES (1, 'rent');
		CREATE ROLE `+ident+` LOGIN PASSWORD 'ro-pass'; GRANT SELECT ON entries TO `+ident); err != nil {
		t.Fatalf("fixture: %v", err)
	}
	t.Cleanup(func() { _, _ = conn.Exec(ctx, "DROP OWNED BY "+ident+"; DROP ROLE "+ident) })
	password := filepath.Join(t.TempDir(), "password")
	if err := os.WriteFile(password, []byte("ro-pass"), 0o600); err != nil {
		t.Fatal(err)
	}

	cs := fake.NewClientset()
	cs.PrependReactor("create", "tokenreviews", func(a k8stesting.Action) (bool, runtime.Object, error) {
		tr := a.(k8stesting.CreateAction).GetObject().(*authnv1.TokenReview)
		account, ok := strings.CutPrefix(tr.Spec.Token, "token-of-")
		tr.Status.Authenticated = ok
		if ok {
			tr.Status.User = authnv1.UserInfo{Username: "system:serviceaccount:shop-prod:" + account}
			tr.Status.Audiences = tr.Spec.Audiences
		}
		return true, tr, nil
	})
	cs.PrependReactor("create", "subjectaccessreviews", func(a k8stesting.Action) (bool, runtime.Object, error) {
		sar := a.(k8stesting.CreateAction).GetObject().(*authzv1.SubjectAccessReview)
		sar.Status.Allowed = sar.Spec.ResourceAttributes.Verb == queryapi.VerbQuery
		return true, sar, nil
	})
	cfg := conn.Config()
	handler, err := forgequery.New(forgequery.Options{
		Config: forgequery.Config{
			Schema: forgequery.ConfigSchema, Project: "shop", Env: "prod", Policy: "audited",
			Databases: []forgequery.Database{{
				Name: "ledger", Host: cfg.Host, Port: int(cfg.Port), Database: cfg.Database,
				Username: role, PasswordFile: password, SSLMode: "disable",
			}},
		},
		Kube: cs, Namespace: "shop-prod", Audit: io.Discard,
	})
	if err != nil {
		t.Fatal(err)
	}
	return &fakeQueryAPIServer{user: "ana@acme.test", mayMint: true, component: handler}
}

// useQueryAPIServer points the command's kube context at f.
func useQueryAPIServer(t *testing.T, f *fakeQueryAPIServer) {
	t.Helper()
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	prev := queryComponentConfig
	queryComponentConfig = func(kubeContext string) (*rest.Config, error) {
		if kubeContext != "prod-cluster" {
			return nil, fmt.Errorf("unexpected context %q", kubeContext)
		}
		return &rest.Config{Host: srv.URL, ContentConfig: rest.ContentConfig{ContentType: "application/json"}}, nil
	}
	t.Cleanup(func() { queryComponentConfig = prev })
}

func TestDBQueryThroughTheQueryComponent(t *testing.T) {
	f := newQueryComponentServer(t)
	useQueryAPIServer(t, f)
	withKCLFixture(t, queryComponentFixture(""))
	args := []string{"prod", "select id, note from entries", "--confirm-env", "prod", "--reason", "ISS-9"}

	out, err := runDBQueryCmd(t, append(args, "--json")...)
	if err != nil {
		t.Fatalf("query: %v\n%s", err, out)
	}
	var doc struct {
		OK    bool          `json:"ok"`
		Scope dbQueryScope  `json:"scope"`
		Rows  [][]any       `json:"rows"`
		Audit *dbQueryAudit `json:"audit"`
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("json: %v\n%s", err, out)
	}
	if !doc.OK || len(doc.Rows) != 1 || doc.Rows[0][1] != "rent" || doc.Audit == nil || !strings.HasPrefix(doc.Audit.ID, "dbq_") || doc.Audit.Record != "" {
		t.Errorf("document %s", out)
	}
	if doc.Scope.Transport != "query-component" || doc.Scope.Database != "ledger" || doc.Scope.Policy != "audited" {
		t.Errorf("scope %+v", doc.Scope)
	}
	// The token is for the component alone.
	if len(f.audiences) != 1 || f.audiences[0] != "forge-query:shop/prod" || f.minted[0] != "dbquery-ana" {
		t.Errorf("minted %v for %v", f.minted, f.audiences)
	}

	// The component judges the policy, not forge; its refusal keeps its
	// reason and exit code.
	out, err = runDBQueryCmd(t, "prod", "select 1", "--json")
	if exitCodeForError(err) != exitWrong || !strings.Contains(out, `"reason": "confirmation_required"`) {
		t.Errorf("unconfirmed: %v\n%s", err, out)
	}
	out, err = runDBQueryCmd(t, "prod", "delete from entries", "--confirm-env", "prod", "--reason", "x", "--json")
	if exitCodeForError(err) != exitWrong || !strings.Contains(out, `"reason": "not_read_only"`) {
		t.Errorf("write: %v\n%s", err, out)
	}

	// Who the caller is picks the member.
	for user, want := range map[string]string{"system:serviceaccount:bots:triage": "dbquery-triage", "bo@acme.test": "dbquery-oncall"} {
		f.user, f.groups, f.minted = user, []string{"sre"}, nil
		if _, err := runDBQueryCmd(t, args...); err != nil || len(f.minted) != 1 || f.minted[0] != want {
			t.Errorf("%s: minted %v, %v", user, f.minted, err)
		}
	}
	// By name beats by group; --member picks otherwise.
	f.user, f.minted = "ana@acme.test", nil
	if _, err := runDBQueryCmd(t, append(args, "--member", "oncall")...); err != nil || f.minted[0] != "dbquery-oncall" {
		t.Errorf("--member: %v %v", f.minted, err)
	}

	for name, tc := range map[string]struct {
		user    string
		mayMint bool
		extra   []string
		want    string
	}{
		"not a member":              {"eve@acme.test", true, nil, "no member of data_access.component (members: ana, oncall, triage)"},
		"an undeclared --member":    {"ana@acme.test", true, []string{"--member", "eve"}, "is not a member"},
		"may not mint":              {"ana@acme.test", false, nil, "you may not sign in as query member"},
		"a route of the user's own": {"ana@acme.test", true, []string{"--addr", "localhost:5432"}, "--addr cannot be used"},
		"a writable role":           {"ana@acme.test", true, []string{"--allow-writable-role"}, "cannot write"},
	} {
		f.user, f.groups, f.mayMint = tc.user, nil, tc.mayMint
		_, err := runDBQueryCmd(t, append(args, tc.extra...)...)
		if exitCodeForError(err) != exitWrong || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: want exit 1 naming %q, got %v", name, tc.want, err)
		}
	}
}

// With a control plane, the control plane asks the component: forge touches no
// kube API, and never falls back to reading a Secret.
func TestDBQueryComponentEnvWithAControlPlaneAsksIt(t *testing.T) {
	prevConfig, prevOpen := queryComponentConfig, dbQueryCloudOpen
	t.Cleanup(func() { queryComponentConfig, dbQueryCloudOpen = prevConfig, prevOpen })
	queryComponentConfig = func(string) (*rest.Config, error) {
		t.Error("the kube API was used")
		return nil, fmt.Errorf("unreachable")
	}
	asked := ""
	dbQueryCloudOpen = func(_ context.Context, env string, _ time.Duration) (dbQueryCaller, string, error) {
		asked = env
		return nil, "", exitCodeError{code: exitUndetermined, msg: "control plane down"}
	}
	withKCLFixture(t, queryComponentFixture(`"control_plane":{"type":"control_plane","endpoint":"https://cp.example"},`))
	_, err := runDBQueryCmd(t, "prod", "select 1", "--confirm-env", "prod", "--reason", "x")
	if asked != "prod" || exitCodeForError(err) != exitUndetermined || !strings.Contains(err.Error(), "control plane down") {
		t.Errorf("asked %q, %v", asked, err)
	}
}
