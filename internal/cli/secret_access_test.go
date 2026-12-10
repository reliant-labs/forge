package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/reliant-labs/forge/internal/cloud"
	"github.com/reliant-labs/forge/pkg/testkit"
)

const (
	procAllow  = "controlplane.v1.SecretStoreService/AllowSecretUse"
	procDeny   = "controlplane.v1.SecretStoreService/DenySecretUse"
	procAccess = "controlplane.v1.SecretStoreService/ListSecretAccess"
)

// runSecretCLI drives the real cobra group, as TestHostedSecretCLIEndToEnd does.
func runSecretCLI(t *testing.T, args ...string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	cmd := newSecretCmd()
	cmd.SetArgs(args)
	cmd.SetIn(strings.NewReader(""))
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	err := cmd.ExecuteContext(context.Background())
	return out.String(), err
}

func principalOf(t *testing.T, c recordedCall) map[string]any {
	t.Helper()
	p, ok := c.Body["principal"].(map[string]any)
	if !ok {
		t.Fatalf("request has no principal object: %s", c.Bytes)
	}
	return p
}

func TestSecretAllowSendsWorkflowPrincipal(t *testing.T) {
	fake, token := hostedFixture(t, []cloudEnvironment{{ID: "env-1", Name: "prod"}})
	out, err := runSecretCLI(t, "allow", "--env", "prod", "--workflow", "trader-bot", "--project", "proj-1", "TRADER_KEY")
	if err != nil {
		t.Fatalf("allow: %v\n%s", err, out)
	}
	calls := fake.callsTo(procAllow)
	if len(calls) != 1 {
		t.Fatalf("AllowSecretUse calls = %d, want 1", len(calls))
	}
	c := calls[0]
	if c.Auth != "Bearer "+token || c.Body["environmentId"] != "env-1" || c.Body["secretName"] != "TRADER_KEY" {
		t.Errorf("call = %+v", c)
	}
	p := principalOf(t, c)
	if p["kind"] != "workflow" || p["projectId"] != "proj-1" || p["workflowName"] != "trader-bot" {
		t.Errorf("principal = %v, want workflow proj-1/trader-bot", p)
	}
	if !strings.Contains(out, "trader-bot") || !strings.Contains(out, "TRADER_KEY") {
		t.Errorf("output does not say what was allowed: %q", out)
	}
	// Idempotent: a second allow succeeds and the list still has one entry.
	if _, err := runSecretCLI(t, "allow", "--env", "prod", "--workflow", "trader-bot", "--project", "proj-1", "TRADER_KEY"); err != nil {
		t.Fatalf("second allow: %v", err)
	}
	if len(fake.access) != 1 {
		t.Errorf("access entries = %d after repeat allow, want 1", len(fake.access))
	}
}

func TestSecretAllowCreatesFreshEnvByName(t *testing.T) {
	fake, _ := hostedFixture(t, nil)
	if _, err := runSecretCLI(t, "allow", "--env", "prod", "--workflow", "w", "--project", "p", "K"); err != nil {
		t.Fatalf("allow on an unseen env: %v", err)
	}
	if n := len(fake.callsTo("controlplane.v1.DeployService/EnsureEnvironment")); n != 1 {
		t.Errorf("EnsureEnvironment calls = %d, want 1", n)
	}
	if c := fake.callsTo(procAllow); len(c) != 1 || c[0].Body["environmentId"] != "env-prod-created" {
		t.Errorf("AllowSecretUse = %+v, want one into the created env", c)
	}
}

func TestSecretDenyRevokesEntry(t *testing.T) {
	fake, _ := hostedFixture(t, []cloudEnvironment{{ID: "env-1", Name: "prod"}})
	for _, wf := range []string{"trader-bot", "other"} {
		if _, err := runSecretCLI(t, "allow", "--env", "prod", "--workflow", wf, "--project", "proj-1", "K"); err != nil {
			t.Fatal(err)
		}
	}
	out, err := runSecretCLI(t, "deny", "--env", "prod", "--workflow", "trader-bot", "--project", "proj-1", "K")
	if err != nil {
		t.Fatalf("deny: %v\n%s", err, out)
	}
	calls := fake.callsTo(procDeny)
	if len(calls) != 1 || calls[0].Body["environmentId"] != "env-1" || calls[0].Body["secretName"] != "K" ||
		principalOf(t, calls[0])["workflowName"] != "trader-bot" || principalOf(t, calls[0])["kind"] != "workflow" {
		t.Fatalf("DenySecretUse calls = %+v", calls)
	}
	if len(fake.access) != 1 || fake.access[0]["principal"].(map[string]any)["workflowName"] != "other" {
		t.Errorf("remaining access = %v, want only 'other'", fake.access)
	}
	// Idempotent.
	if _, err := runSecretCLI(t, "deny", "--env", "prod", "--workflow", "trader-bot", "--project", "proj-1", "K"); err != nil {
		t.Errorf("repeat deny: %v", err)
	}
}

func TestSecretDenyOnUnseenEnvDoesNotCreateIt(t *testing.T) {
	fake, _ := hostedFixture(t, nil)
	if _, err := runSecretCLI(t, "deny", "--env", "prod", "--workflow", "w", "--project", "p", "K"); err != nil {
		t.Fatalf("deny on an unseen env: %v", err)
	}
	if n := len(fake.callsTo("controlplane.v1.DeployService/EnsureEnvironment")) + len(fake.callsTo(procDeny)); n != 0 {
		t.Errorf("made %d create/deny calls for an env the control plane has not seen", n)
	}
}

func TestSecretAccessListsEntries(t *testing.T) {
	fake, _ := hostedFixture(t, []cloudEnvironment{{ID: "env-1", Name: "prod"}})
	for _, a := range [][2]string{{"B_KEY", "wf-b"}, {"A_KEY", "wf-z"}, {"A_KEY", "wf-a"}} {
		if _, err := runSecretCLI(t, "allow", "--env", "prod", "--workflow", a[1], "--project", "proj-1", a[0]); err != nil {
			t.Fatal(err)
		}
	}

	out, err := runSecretCLI(t, "access", "--env", "prod", "A_KEY")
	if err != nil {
		t.Fatalf("access: %v\n%s", err, out)
	}
	if c := fake.callsTo(procAccess); len(c) != 1 || c[0].Body["secretName"] != "A_KEY" || c[0].Body["environmentId"] != "env-1" {
		t.Fatalf("ListSecretAccess calls = %+v", c)
	}
	if !strings.Contains(out, "wf-a") || !strings.Contains(out, "wf-z") || strings.Contains(out, "wf-b") {
		t.Errorf("A_KEY access output:\n%s", out)
	}
	if strings.Index(out, "wf-a") > strings.Index(out, "wf-z") {
		t.Errorf("entries not sorted:\n%s", out)
	}

	// No name: the whole env, secret names included.
	out, err = runSecretCLI(t, "access", "--env", "prod", "--json")
	if err != nil {
		t.Fatal(err)
	}
	var report secretAccessReport
	if err := json.Unmarshal([]byte(out), &report); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, out)
	}
	if report.Env != "prod" || len(report.Entries) != 3 {
		t.Fatalf("report = %+v, want 3 entries", report)
	}
	first := report.Entries[0]
	if first.SecretName != "A_KEY" || first.WorkflowName != "wf-a" || first.ProjectID != "proj-1" || first.Kind != "workflow" ||
		first.CreatedBy != "owner@example.com" || first.CreatedAt == "" {
		t.Errorf("first entry = %+v", first)
	}
	if c := fake.callsTo(procAccess); len(c) != 2 || c[1].Body["secretName"] != "" {
		t.Errorf("an unnamed access must ask for every secret; calls = %+v", c)
	}
}

func TestSecretAccessEmptyAndUnseenEnv(t *testing.T) {
	hostedFixture(t, nil)
	out, err := runSecretCLI(t, "access", "--env", "prod", "--json")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `"entries": []`) {
		t.Errorf("empty report must carry an empty array, got:\n%s", out)
	}
	out, err = runSecretCLI(t, "access", "--env", "prod", "K")
	if err != nil || !strings.Contains(out, "no workflow may use it") || !strings.Contains(out, "forge secret allow") {
		t.Errorf("empty text output (err %v):\n%s", err, out)
	}
}

func TestSecretListShowsAccessEntries(t *testing.T) {
	fake, _ := hostedFixture(t, []cloudEnvironment{{ID: "env-1", Name: "prod"}})
	fake.stored["TRADER_KEY"] = 3
	fake.stored["PLAIN"] = 1
	fake.stored["OLD"] = 1
	for _, a := range [][2]string{{"TRADER_KEY", "trader-bot"}, {"PLAIN", "x"}} {
		if _, err := runSecretCLI(t, "allow", "--env", "prod", "--workflow", a[1], "--project", "proj-1", a[0]); err != nil {
			t.Fatal(err)
		}
	}
	e, _ := renderEntitiesForSecrets(context.Background(), "prod")
	e.Workloads = []WorkloadEntity{hostWL("api", withSecretRef("TRADER_KEY", "s", ""))}

	report, err := collectSecretListFacts(context.Background(), "prod")
	if err != nil {
		t.Fatal(err)
	}
	if got := fake.callsTo(procAccess); len(got) != 1 || got[0].Body["secretName"] != "" {
		t.Fatalf("list should read the whole env's access in one call, got %+v", got)
	}
	if len(report.Secrets) != 1 || report.Secrets[0].Name != "TRADER_KEY" ||
		len(report.Secrets[0].Access) != 1 || report.Secrets[0].Access[0].WorkflowName != "trader-bot" {
		t.Errorf("declared secret access = %+v", report.Secrets)
	}
	// PLAIN is undeclared but workflow-used: reported with its access, not as inert.
	if containsString(report.Inert, "PLAIN") || len(report.AccessOnly["PLAIN"]) != 1 {
		t.Errorf("PLAIN: inert=%v access_only=%v", report.Inert, report.AccessOnly)
	}
	if !containsString(report.Inert, "OLD") {
		t.Errorf("OLD, with no access entry, must stay inert: %v", report.Inert)
	}

	out, err := runSecretCLI(t, "list", "--env", "prod")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"allowed: workflow \"trader-bot\" (project proj-1)", "allowed: workflow \"x\""} {
		if !strings.Contains(out, want) {
			t.Errorf("list output missing %q:\n%s", want, out)
		}
	}
}

// A control plane that predates access lists must not break `secret list`.
func TestSecretListToleratesControlPlaneWithoutAccessLists(t *testing.T) {
	fake, _ := hostedFixture(t, []cloudEnvironment{{ID: "env-1", Name: "prod"}})
	fake.stored["API_KEY"] = 1
	old := newHostedSecretWriter
	newHostedSecretWriter = func(ctx context.Context, env string, e *KCLEntities, ensure bool) (hostedSecretWriter, cloud.Endpoint, error) {
		w, ep, err := old(ctx, env, e, ensure)
		if err != nil {
			return w, ep, err
		}
		return unimplementedAccess{w.(cloudSecretWriter)}, ep, nil
	}
	t.Cleanup(func() { newHostedSecretWriter = old })
	report, err := collectSecretListFacts(context.Background(), "prod")
	if err != nil || !containsString(report.Inert, "API_KEY") {
		t.Fatalf("list = %+v, %v", report, err)
	}
}

type unimplementedAccess struct{ cloudSecretWriter }

func (u unimplementedAccess) Access(context.Context, string) ([]secretAccessEntry, error) {
	return nil, &cloud.Error{Code: cloud.CodeUnimplemented}
}

func TestSecretAccessErrorsSurfaceVerbatim(t *testing.T) {
	fake, _ := hostedFixture(t, []cloudEnvironment{{ID: "env-1", Name: "prod"}})
	const msg = "only an org owner or admin may edit a secret's access list; step-up required for protected env prod"
	fake.refuse = msg
	for _, args := range [][]string{
		{"allow", "--env", "prod", "--workflow", "w", "--project", "p", "K"},
		{"deny", "--env", "prod", "--workflow", "w", "--project", "p", "K"},
		{"access", "--env", "prod", "K"},
	} {
		_, err := runSecretCLI(t, args...)
		if err == nil || !strings.Contains(err.Error(), msg) {
			t.Errorf("forge secret %s: err = %v, want the control plane's message verbatim", args[0], err)
		}
	}
}

func TestSecretAccessRequiresFlagsWithFix(t *testing.T) {
	fake, _ := hostedFixture(t, []cloudEnvironment{{ID: "env-1", Name: "prod"}})
	cases := []struct {
		args []string
		want string
	}{
		{[]string{"allow", "--workflow", "w", "--project", "p", "K"}, "--env is required"},
		{[]string{"allow", "--env", "prod", "--project", "p", "K"}, "--workflow is required"},
		{[]string{"allow", "--env", "prod", "--workflow", "w", "K"}, "reliant project list"},
		{[]string{"deny", "--env", "prod", "--workflow", "w", "K"}, "--project is required"},
		{[]string{"access", "K"}, "--env is required"},
	}
	for _, tc := range cases {
		_, err := runSecretCLI(t, tc.args...)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%v: err = %v, want %q", tc.args, err, tc.want)
		}
	}
	if len(fake.calls) != 0 {
		t.Errorf("a usage error reached the control plane: %+v", fake.calls)
	}
}

func TestSecretAccessRefusesNonHostedEnv(t *testing.T) {
	prev := renderEntitiesForSecrets
	renderEntitiesForSecrets = func(context.Context, string) (*KCLEntities, error) {
		return &KCLEntities{SecretProvider: &SecretProviderEntity{Type: "file"}}, nil
	}
	t.Cleanup(func() { renderEntitiesForSecrets = prev })
	for _, args := range [][]string{
		{"allow", "--env", "dev", "--workflow", "w", "--project", "p", "K"},
		{"deny", "--env", "dev", "--workflow", "w", "--project", "p", "K"},
		{"access", "--env", "dev"},
	} {
		_, err := runSecretCLI(t, args...)
		if err == nil || !strings.Contains(err.Error(), "access lists are a control-plane feature") {
			t.Errorf("forge secret %s on a FileSecrets env: err = %v", args[0], err)
		}
	}
}

// externalProviderFixture is hostedFixture for an env whose deploys read an
// external store (control-plane/prod: OpenBao) while its control-plane
// environment also holds workflow secrets.
func externalProviderFixture(t *testing.T, envs []cloudEnvironment) *fakeControlPlane {
	t.Helper()
	fake, _ := hostedFixture(t, envs)
	hosted, err := renderEntitiesForSecrets(context.Background(), "prod")
	if err != nil {
		t.Fatal(err)
	}
	entities := &KCLEntities{SecretProvider: &SecretProviderEntity{Type: "external"}, ControlPlane: hosted.ControlPlane}
	prev := renderEntitiesForSecrets
	renderEntitiesForSecrets = func(context.Context, string) (*KCLEntities, error) { return entities, nil }
	t.Cleanup(func() { renderEntitiesForSecrets = prev })
	return fake
}

// Access lists belong to the env's control-plane environment, not to its
// secret_provider (forge bug report 0557bd68: control-plane/prod's external
// OpenBao provider made `forge secret allow` refuse, though the env's
// workflow secrets live on the control plane).
func TestSecretAccessWorksForAnExternalProviderEnvWithAControlPlane(t *testing.T) {
	fake := externalProviderFixture(t, []cloudEnvironment{{ID: "env-1", Name: "prod"}})
	if out, err := runSecretCLI(t, "allow", "--env", "prod", "--workflow", "w", "--project", "p", "VULTR_KEY"); err != nil {
		t.Fatalf("allow: %v\n%s", err, out)
	}
	if c := fake.callsTo(procAllow); len(c) != 1 || c[0].Body["environmentId"] != "env-1" {
		t.Errorf("AllowSecretUse = %+v, want one into env-1", c)
	}
	if _, err := runSecretCLI(t, "access", "--env", "prod"); err != nil {
		t.Errorf("access: %v", err)
	}
}

// Only a forge.HostedSecrets env is created by name on allow; an env whose
// secrets live elsewhere must already be known to the control plane.
func TestSecretAllowDoesNotCreateAnExternalProviderEnv(t *testing.T) {
	fake := externalProviderFixture(t, nil)
	if _, err := runSecretCLI(t, "allow", "--env", "prod", "--workflow", "w", "--project", "p", "K"); err == nil {
		t.Fatal("allow on an unseen external-provider env succeeded; want it refused")
	}
	if n := len(fake.callsTo("controlplane.v1.DeployService/EnsureEnvironment")); n != 0 {
		t.Errorf("EnsureEnvironment calls = %d, want 0", n)
	}
}

// The external-provider env, rendered from real KCL rather than constructed:
// a bundle declaring `secret_provider = forge.ExternalSecrets {}` beside
// `control_plane = forge.ControlPlane {...}` — control-plane/prod's shape
// (deploy/kcl/prod/main.k) — renders to the entities the access-list gate
// reads, and `forge secret allow` then reaches AllowSecretUse on that env's
// control-plane environment.
func TestSecretAllowOnARenderedExternalProviderEnv(t *testing.T) {
	testkit.Slow(t, "renders KCL")
	fake, _ := hostedFixture(t, []cloudEnvironment{{ID: "env-prod", Name: "prod"}})
	hosted, err := renderEntitiesForSecrets(context.Background(), "prod")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	for rel, body := range map[string]string{
		"forge.yaml":         "name: acme\nmodule_path: github.com/example/acme\n",
		"deploy/kcl/kcl.mod": "[package]\nname = \"acme_deploy\"\nedition = \"v0.11.0\"\nversion = \"0.0.1\"\n",
		"deploy/kcl/prod/main.k": "import forge\n\n" +
			"output = forge.render(forge.Bundle {\n" +
			"    project = \"acme\"\n" +
			"    secret_provider = forge.ExternalSecrets {}\n" +
			"    control_plane = forge.ControlPlane {endpoint = \"" + hosted.ControlPlane.Endpoint + "\"}\n" +
			"})\n",
	} {
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	rendered, err := RenderKCL(context.Background(), dir, "prod")
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	if rendered.SecretProvider == nil || rendered.SecretProvider.Type != "external" || rendered.ControlPlane == nil {
		t.Fatalf("rendered provider/control plane = %+v / %+v, want external beside a control plane", rendered.SecretProvider, rendered.ControlPlane)
	}
	prev := renderEntitiesForSecrets
	renderEntitiesForSecrets = func(context.Context, string) (*KCLEntities, error) { return rendered, nil }
	t.Cleanup(func() { renderEntitiesForSecrets = prev })

	if out, err := runSecretCLI(t, "allow", "--env", "prod", "--workflow", "w", "--project", "p", "VULTR_KEY"); err != nil {
		t.Fatalf("allow: %v\n%s", err, out)
	}
	if c := fake.callsTo(procAllow); len(c) != 1 || c[0].Body["environmentId"] != "env-prod" {
		t.Errorf("AllowSecretUse = %+v, want one into env-prod", c)
	}
	if n := len(fake.callsTo("controlplane.v1.DeployService/EnsureEnvironment")); n != 0 {
		t.Errorf("EnsureEnvironment calls = %d, want 0 for an external-provider env", n)
	}
}

// runSecretCLISplit is runSecretCLI with stdout and stderr kept apart.
func runSecretCLISplit(t *testing.T, args ...string) (stdout, stderr string, err error) {
	t.Helper()
	var out, errBuf bytes.Buffer
	cmd := newSecretCmd()
	cmd.SetArgs(args)
	cmd.SetIn(strings.NewReader(""))
	cmd.SetOut(&out)
	cmd.SetErr(&errBuf)
	err = cmd.ExecuteContext(context.Background())
	return out.String(), errBuf.String(), err
}

// testDigest builds a digest at run time, so no digest-shaped literal sits in
// the source.
func testDigest(hex2 string) string { return "wfc1:" + strings.Repeat(hex2, 32) }

func allowArgs(extra ...string) []string {
	return append([]string{"allow", "--env", "prod", "--workflow", "gtm", "--project", "proj-1"}, append(extra, "K")...)
}

func TestSecretAllowRequestShape(t *testing.T) {
	digest := testDigest("ab")
	cases := []struct {
		name  string
		extra []string
		want  map[string]any
	}{
		{"legacy: no binding", nil,
			map[string]any{}},
		{"hosts only", []string{"--host", "api.example.com", "--host", "eu.example.com"},
			map[string]any{"allowedHosts": []any{"api.example.com", "eu.example.com"}}},
		{"account source", []string{"--source", "account", "--workflow-id", "draft-9", "--host", "api.example.com"},
			map[string]any{"workflowSource": "account", "workflowRef": "draft-9", "allowedHosts": []any{"api.example.com"}}},
		{"project source", []string{"--source", "project", "--path", ".reliant/workflows/gtm.yaml", "--host", "api.example.com"},
			map[string]any{"workflowSource": "project", "workflowRef": ".reliant/workflows/gtm.yaml", "allowedHosts": []any{"api.example.com"}}},
		{"account source and digest", []string{"--source", "account", "--workflow-id", "draft-9", "--digest", digest, "--host", "api.example.com"},
			map[string]any{"workflowSource": "account", "workflowRef": "draft-9", "definitionDigest": digest, "allowedHosts": []any{"api.example.com"}}},
		{"project source and digest, no host", []string{"--source", "project", "--path", "wf/gtm.yaml", "--digest", digest},
			map[string]any{"workflowSource": "project", "workflowRef": "wf/gtm.yaml", "definitionDigest": digest}},
		{"source without digest or host", []string{"--source", "account", "--workflow-id", "draft-9"},
			map[string]any{"workflowSource": "account", "workflowRef": "draft-9"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fake, _ := hostedFixture(t, []cloudEnvironment{{ID: "env-1", Name: "prod"}})
			if out, err := runSecretCLI(t, allowArgs(tc.extra...)...); err != nil {
				t.Fatalf("allow: %v\n%s", err, out)
			}
			calls := fake.callsTo(procAllow)
			if len(calls) != 1 {
				t.Fatalf("AllowSecretUse calls = %d, want 1", len(calls))
			}
			p := principalOf(t, calls[0])
			want := map[string]any{"kind": "workflow", "projectId": "proj-1", "workflowName": "gtm"}
			for k, v := range tc.want {
				want[k] = v
			}
			if fmt.Sprint(p) != fmt.Sprint(want) {
				t.Errorf("principal = %v\nwant        %v", p, want)
			}
		})
	}
}

func TestSecretAllowValidationErrors(t *testing.T) {
	digest := testDigest("ab")
	cases := []struct {
		name  string
		extra []string
		want  string
	}{
		{"unknown source", []string{"--source", "repo", "--path", "a.yaml"}, "--source must be"},
		{"source without ref", []string{"--source", "account"}, "needs --workflow-id"},
		{"project without path", []string{"--source", "project"}, "needs --path"},
		{"workflow-id without source", []string{"--workflow-id", "d1"}, "--workflow-id needs --source account"},
		{"path without source", []string{"--path", "a.yaml"}, "--path needs --source project"},
		{"digest without source", []string{"--digest", digest}, "--digest needs --source"},
		{"workflow-id with project", []string{"--source", "project", "--workflow-id", "d1", "--path", "a.yaml"}, "--workflow-id is for --source account"},
		{"path with account", []string{"--source", "account", "--workflow-id", "d1", "--path", "a.yaml"}, "--path is for --source project"},
		{"bad digest prefix", []string{"--source", "account", "--workflow-id", "d1", "--digest", "sha256:" + strings.Repeat("ab", 32)}, "--digest"},
		{"short digest", []string{"--source", "account", "--workflow-id", "d1", "--digest", "wfc1:abcd"}, "--digest"},
		{"path leading slash", []string{"--source", "project", "--path", "/etc/wf.yaml"}, "no leading /"},
		{"path dotdot", []string{"--source", "project", "--path", "a/../../b.yaml"}, "must not contain a .. segment"},
		{"path dot", []string{"--source", "project", "--path", "."}, "clean path"},
		{"path leading ./", []string{"--source", "project", "--path", "./wf/x.yaml"}, "clean path"},
		{"path double slash", []string{"--source", "project", "--path", "wf//x.yaml"}, "clean path"},
		{"path trailing slash", []string{"--source", "project", "--path", "wf/x.yaml/"}, "clean path"},
		{"path inner dot", []string{"--source", "project", "--path", "wf/./x"}, "clean path"},
		{"path backslash", []string{"--source", "project", "--path", `a\b.yaml`}, "no \\"},
		{"wildcard host", []string{"--host", "*.example.com"}, "--host #1: wildcards"},
		{"host with port", []string{"--host", "api.example.com:8443"}, "a port or scheme is not allowed"},
		{"ip host", []string{"--host", "192.0.2.10"}, "IP addresses"},
		{"ipv6 host", []string{"--host", "[2001:db8::1]"}, "IP addresses"},
		{"single label", []string{"--host", "intranet"}, "single-label"},
		{"localhost", []string{"--host", "localhost"}, "localhost names"},
		{"localhost subdomain", []string{"--host", "app.localhost"}, "localhost names"},
		{"dot local", []string{"--host", "printer.local"}, "*.local"},
		{"dot internal", []string{"--host", "svc.internal"}, "*.internal"},
		{"bare public suffix", []string{"--host", "com"}, "single-label"},
		{"multi-label public suffix", []string{"--host", "co.uk"}, "public suffix"},
		{"private public suffix", []string{"--host", "github.io"}, "public suffix"},
		{"metadata host", []string{"--host", "metadata.google.internal"}, "metadata"},
		{"empty label", []string{"--host", "a..example.com"}, "empty label"},
		{"leading dot", []string{"--host", ".example.com"}, "empty label"},
		{"hyphen label", []string{"--host", "-a.example.com"}, "--host #1: not a valid host name"},
		{"numeric last label", []string{"--host", "10.0.0.1.example.0x7f"}, "IP addresses"},
		{"second host is the bad one", []string{"--host", "api.example.com", "--host", "intranet"}, "--host #2: single-label"},
		{"upper-case hex digest", []string{"--source", "account", "--workflow-id", "d1", "--digest", "wfc1:" + strings.Repeat("AB", 32)}, "lower-case hex"},
		{"url host", []string{"--host", "https://api.example.com"}, "a scheme is not allowed"},
		{"empty host", []string{"--host", ""}, "--host #1: empty entry"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fake, _ := hostedFixture(t, []cloudEnvironment{{ID: "env-1", Name: "prod"}})
			_, err := runSecretCLI(t, allowArgs(tc.extra...)...)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want it to contain %q", err, tc.want)
			}
			if len(fake.calls) != 0 {
				t.Errorf("a validation error reached the control plane: %+v", fake.calls)
			}
		})
	}

	t.Run("too many hosts", func(t *testing.T) {
		hostedFixture(t, []cloudEnvironment{{ID: "env-1", Name: "prod"}})
		var extra []string
		for i := 0; i < maxAllowedHosts+1; i++ {
			extra = append(extra, "--host", fmt.Sprintf("h%d.example.com", i))
		}
		if _, err := runSecretCLI(t, allowArgs(extra...)...); err == nil || !strings.Contains(err.Error(), "at most 20") {
			t.Errorf("err = %v, want the 20-host cap", err)
		}
	})
	t.Run("twenty hosts are fine", func(t *testing.T) {
		hostedFixture(t, []cloudEnvironment{{ID: "env-1", Name: "prod"}})
		var extra []string
		for i := 0; i < maxAllowedHosts; i++ {
			extra = append(extra, "--host", fmt.Sprintf("h%d.example.com", i))
		}
		if out, err := runSecretCLI(t, allowArgs(extra...)...); err != nil {
			t.Errorf("20 hosts: %v\n%s", err, out)
		}
	})
}

func TestSecretAllowAcceptsValidHosts(t *testing.T) {
	for _, h := range []string{"api.example.com", "API.Example.COM", "a-b.example.co.uk", "xn--bcher-kva.example", "bücher.example", "foo.github.io", "example.com.", "İstanbul.example"} {
		if _, err := canonicalHost(h); err != nil {
			t.Errorf("host %q refused: %v", h, err)
		}
	}
}

// The value on the wire is what the user typed: the control plane
// canonicalizes, and a client that lower-cased first would change the order
// of IDNA and case folding.
func TestSecretAllowSendsHostsAsTyped(t *testing.T) {
	fake, _ := hostedFixture(t, []cloudEnvironment{{ID: "env-1", Name: "prod"}})
	if out, err := runSecretCLI(t, allowArgs("--host", "API.Example.com")...); err != nil {
		t.Fatalf("allow: %v\n%s", err, out)
	}
	hosts, _ := principalOf(t, fake.callsTo(procAllow)[0])["allowedHosts"].([]any)
	if len(hosts) != 1 || hosts[0] != "API.Example.com" {
		t.Errorf("allowedHosts = %v, want the host exactly as typed", hosts)
	}
}

func TestSecretAllowHostlessWarning(t *testing.T) {
	t.Run("without --host warns on stderr", func(t *testing.T) {
		hostedFixture(t, []cloudEnvironment{{ID: "env-1", Name: "prod"}})
		stdout, stderr, err := runSecretCLISplit(t, allowArgs()...)
		if err != nil {
			t.Fatalf("allow without --host must still work: %v", err)
		}
		if !strings.Contains(stderr, "secret access without --host is deprecated") || !strings.Contains(stderr, "add --host") {
			t.Errorf("stderr = %q, want the deprecation warning", stderr)
		}
		if strings.Contains(stdout, "deprecated") {
			t.Errorf("the warning leaked to stdout: %q", stdout)
		}
	})
	t.Run("with --host is silent", func(t *testing.T) {
		hostedFixture(t, []cloudEnvironment{{ID: "env-1", Name: "prod"}})
		_, stderr, err := runSecretCLISplit(t, allowArgs("--host", "api.example.com")...)
		if err != nil || strings.Contains(stderr, "deprecated") {
			t.Errorf("err = %v, stderr = %q, want no warning", err, stderr)
		}
	})
	t.Run("deny does not warn", func(t *testing.T) {
		hostedFixture(t, []cloudEnvironment{{ID: "env-1", Name: "prod"}})
		_, stderr, err := runSecretCLISplit(t, "deny", "--env", "prod", "--workflow", "gtm", "--project", "proj-1", "K")
		if err != nil || strings.Contains(stderr, "deprecated") {
			t.Errorf("err = %v, stderr = %q, want no warning", err, stderr)
		}
	})
	t.Run("a refused allow warns nothing", func(t *testing.T) {
		hostedFixture(t, []cloudEnvironment{{ID: "env-1", Name: "prod"}})
		_, stderr, err := runSecretCLISplit(t, allowArgs("--source", "account")...)
		if err == nil || strings.Contains(stderr, "deprecated") {
			t.Errorf("err = %v, stderr = %q, want a validation error and no warning", err, stderr)
		}
	})
}

func TestSecretHostlessWarningText(t *testing.T) {
	if secretHostlessDeadline != "" {
		t.Fatalf("secretHostlessDeadline = %q: the deadline is not scheduled yet; update this test with the date", secretHostlessDeadline)
	}
	const unset = "warning: secret access without --host is deprecated; entries without hosts will stop resolving in a future release; add --host"
	if got := secretHostlessWarning(""); got != unset {
		t.Errorf("unscheduled warning = %q\nwant %q", got, unset)
	}
	const set = "warning: secret access without --host is deprecated; values will stop resolving for entries without hosts after 2027-01-20; add --host"
	if got := secretHostlessWarning("2027-01-20"); got != set {
		t.Errorf("scheduled warning = %q\nwant %q", got, set)
	}
}

func TestSecretDenyScoping(t *testing.T) {
	fake, _ := hostedFixture(t, []cloudEnvironment{{ID: "env-1", Name: "prod"}})
	allow := func(extra ...string) {
		t.Helper()
		if out, err := runSecretCLI(t, allowArgs(append(extra, "--host", "api.example.com")...)...); err != nil {
			t.Fatalf("allow %v: %v\n%s", extra, err, out)
		}
	}
	deny := func(extra ...string) {
		t.Helper()
		args := append([]string{"deny", "--env", "prod", "--workflow", "gtm", "--project", "proj-1"}, append(extra, "K")...)
		if out, err := runSecretCLI(t, args...); err != nil {
			t.Fatalf("deny %v: %v\n%s", extra, err, out)
		}
	}
	remaining := func() []string {
		var refs []string
		for _, e := range fake.access {
			p := e["principal"].(map[string]any)
			refs = append(refs, fmt.Sprint(p["workflowSource"], ":", p["workflowRef"]))
		}
		return refs
	}
	allow("--source", "account", "--workflow-id", "d1")
	allow("--source", "project", "--path", "wf/gtm.yaml")

	deny("--source", "account", "--workflow-id", "d1")
	calls := fake.callsTo(procDeny)
	p := principalOf(t, calls[0])
	if p["workflowSource"] != "account" || p["workflowRef"] != "d1" || p["allowedHosts"] != nil || p["definitionDigest"] != nil {
		t.Errorf("scoped deny principal = %v, want only source+ref", p)
	}
	if got := remaining(); len(got) != 1 || got[0] != "project:wf/gtm.yaml" {
		t.Errorf("after a scoped deny, remaining = %v, want only the project entry", got)
	}

	allow("--source", "account", "--workflow-id", "d1")
	deny()
	p = principalOf(t, fake.callsTo(procDeny)[1])
	if _, has := p["workflowSource"]; has {
		t.Errorf("unscoped deny sent a source: %v", p)
	}
	if got := remaining(); len(got) != 0 {
		t.Errorf("an unscoped deny must revoke every entry of the name; remaining = %v", got)
	}
}

func TestSecretDenyValidation(t *testing.T) {
	fake, _ := hostedFixture(t, []cloudEnvironment{{ID: "env-1", Name: "prod"}})
	base := []string{"deny", "--env", "prod", "--workflow", "gtm", "--project", "proj-1"}
	for _, tc := range []struct {
		extra []string
		want  string
	}{
		{[]string{"--source", "account"}, "needs --workflow-id"},
		{[]string{"--source", "project", "--path", "../x.yaml"}, "must not contain a .. segment"},
		{[]string{"--path", "a.yaml"}, "--path needs --source project"},
	} {
		_, err := runSecretCLI(t, append(append(append([]string{}, base...), tc.extra...), "K")...)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("deny %v: err = %v, want %q", tc.extra, err, tc.want)
		}
	}
	for _, flag := range []string{"--host", "--digest"} {
		if _, err := runSecretCLI(t, append(append([]string{}, base...), flag, "x", "K")...); err == nil || !strings.Contains(err.Error(), "unknown flag") {
			t.Errorf("deny %s: err = %v, want unknown flag", flag, err)
		}
	}
	if len(fake.calls) != 0 {
		t.Errorf("a validation error reached the control plane: %+v", fake.calls)
	}
}

func TestSecretReallowReplacesOnlyWhatIsGiven(t *testing.T) {
	fake, _ := hostedFixture(t, []cloudEnvironment{{ID: "env-1", Name: "prod"}})
	first, second := testDigest("ab"), testDigest("cd")
	src := []string{"--source", "account", "--workflow-id", "d1"}
	for _, extra := range [][]string{
		append(append([]string{}, src...), "--digest", first, "--host", "a.example.com"),
		append(append([]string{}, src...), "--digest", second),
	} {
		if out, err := runSecretCLI(t, allowArgs(extra...)...); err != nil {
			t.Fatalf("allow: %v\n%s", err, out)
		}
	}
	if len(fake.access) != 1 {
		t.Fatalf("entries = %d, want 1", len(fake.access))
	}
	p := fake.access[0]["principal"].(map[string]any)
	if p["definitionDigest"] != second || fmt.Sprint(p["allowedHosts"]) != "[a.example.com]" {
		t.Errorf("entry = %v, want the new digest and the old host kept", p)
	}
}

func TestSecretAccessShowsBindings(t *testing.T) {
	fake, _ := hostedFixture(t, []cloudEnvironment{{ID: "env-1", Name: "prod"}})
	digest := testDigest("ab")
	for _, extra := range [][]string{
		{"--source", "project", "--path", "wf/gtm.yaml", "--digest", digest, "--host", "api.example.com", "--host", "eu.example.com"},
	} {
		if out, err := runSecretCLI(t, allowArgs(extra...)...); err != nil {
			t.Fatalf("allow: %v\n%s", err, out)
		}
	}
	if _, _, err := runSecretCLISplit(t, "allow", "--env", "prod", "--workflow", "legacy", "--project", "proj-1", "K"); err != nil {
		t.Fatal(err)
	}

	out, err := runSecretCLI(t, "access", "--env", "prod", "K")
	if err != nil {
		t.Fatalf("access: %v\n%s", err, out)
	}
	for _, want := range []string{`source project "wf/gtm.yaml"`, "digest " + digest[:len("wfc1:")+12] + "…", "hosts api.example.com,eu.example.com", "hosts none (deprecated)"} {
		if !strings.Contains(out, want) {
			t.Errorf("access output missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, digest) {
		t.Errorf("text output must show the short digest only:\n%s", out)
	}

	out, err = runSecretCLI(t, "access", "--env", "prod", "--json")
	if err != nil {
		t.Fatal(err)
	}
	var report secretAccessReport
	if err := json.Unmarshal([]byte(out), &report); err != nil || len(report.Entries) != 2 {
		t.Fatalf("report = %+v, %v\n%s", report, err, out)
	}
	var bound secretAccessEntry
	for _, e := range report.Entries {
		if e.WorkflowName == "gtm" {
			bound = e
		}
	}
	if bound.WorkflowSource != "project" || bound.WorkflowRef != "wf/gtm.yaml" || bound.DefinitionDigest != digest ||
		fmt.Sprint(bound.AllowedHosts) != "[api.example.com eu.example.com]" {
		t.Errorf("json entry = %+v, want the full binding", bound)
	}

	// `secret list` carries the same columns beside each secret.
	fake.stored["K"] = 1
	rep, err := collectSecretListFacts(context.Background(), "prod")
	if err != nil {
		t.Fatal(err)
	}
	if got := rep.AccessOnly["K"]; len(got) != 2 {
		t.Errorf("list access for K = %+v, want 2 entries", got)
	}
	var sb strings.Builder
	writeAccessEntries(&sb, rep.AccessOnly["K"], false, "")
	if !strings.Contains(sb.String(), "hosts api.example.com") {
		t.Errorf("list rendering lacks hosts:\n%s", sb.String())
	}
}

func TestSecretAllowOtherSourceCollisionIsPrintedVerbatim(t *testing.T) {
	fake, _ := hostedFixture(t, []cloudEnvironment{{ID: "env-1", Name: "prod"}})
	const msg = "an active entry of this workflow is bound to another source: deny it first"
	fake.conflict = msg
	_, err := runSecretCLI(t, allowArgs("--source", "project", "--path", "a.yaml", "--host", "api.example.com")...)
	if err == nil || !strings.Contains(err.Error(), msg) {
		t.Fatalf("err = %v, want the server's message", err)
	}
	if strings.Count(err.Error(), "deny it first") != 1 {
		t.Errorf("the CLI repeated the server's advice: %v", err)
	}
}

func TestSecretAllowServerInvalidArgumentIsPrintedVerbatim(t *testing.T) {
	fake, _ := hostedFixture(t, []cloudEnvironment{{ID: "env-1", Name: "prod"}})
	fake.invalid = "allowed_hosts: host \"example.com\" is not allowed"
	_, err := runSecretCLI(t, allowArgs("--host", "example.com")...)
	if err == nil || !strings.Contains(err.Error(), "allowed_hosts: host") {
		t.Errorf("err = %v, want the server's field message", err)
	}
}

const bindingNotRecorded = "the server did not record the binding; the entry, if any, is unpinned"

func TestSecretAllowFailsWhenOldServerDropsTheBinding(t *testing.T) {
	digest := testDigest("ab")
	for _, tc := range []struct {
		name    string
		extra   []string
		lost    string
		denyCmd string
	}{
		{"hosts", []string{"--host", "api.example.com"}, "hosts", "forge secret deny --env prod --workflow gtm --project proj-1 K"},
		{"source", []string{"--source", "account", "--workflow-id", "d1"}, "source", "forge secret deny --env prod --workflow gtm --project proj-1 K"},
		{"source, digest and hosts", []string{"--source", "project", "--path", "wf/gtm.yaml", "--digest", digest, "--host", "api.example.com"}, "source", "forge secret deny --env prod --workflow gtm --project proj-1 K"},
		{"non-ASCII host", []string{"--host", "bücher.example"}, "hosts", "forge secret deny --env prod --workflow gtm --project proj-1 K"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake, _ := hostedFixture(t, []cloudEnvironment{{ID: "env-1", Name: "prod"}})
			fake.oldServer = true
			out, err := runSecretCLI(t, allowArgs(tc.extra...)...)
			if err == nil || !strings.Contains(err.Error(), bindingNotRecorded) || !strings.Contains(err.Error(), tc.lost) {
				t.Fatalf("err = %v, want the binding-not-recorded refusal naming %q", err, tc.lost)
			}
			if strings.Contains(err.Error(), "was created") {
				t.Errorf("the message claims the entry was created, which may not be true: %v", err)
			}
			if !strings.Contains(err.Error(), tc.denyCmd) {
				t.Errorf("err = %v\nwant the exact deny command %q", err, tc.denyCmd)
			}
			if strings.Contains(out, "allowed workflow") {
				t.Errorf("a failed guard must not print the success line:\n%s", out)
			}
			if n := len(fake.callsTo(procDeny)); n != 0 {
				t.Errorf("the guard auto-denied (%d deny calls); it must leave the entry for the user", n)
			}
			if len(fake.access) != 1 {
				t.Errorf("entries = %d, want the unpinned entry left in place", len(fake.access))
			}
		})
	}
}

func TestSecretAllowOldServerIsFineWithoutABinding(t *testing.T) {
	fake, _ := hostedFixture(t, []cloudEnvironment{{ID: "env-1", Name: "prod"}})
	fake.oldServer = true
	if out, err := runSecretCLI(t, allowArgs()...); err != nil {
		t.Fatalf("a legacy allow asks for nothing, so there is nothing to verify: %v\n%s", err, out)
	}
	if n := len(fake.callsTo(procAccess)); n != 0 {
		t.Errorf("a legacy allow read the list back (%d calls); only a bound allow does", n)
	}
}

func TestSecretAllowVerifiesCanonicalHosts(t *testing.T) {
	fake, _ := hostedFixture(t, []cloudEnvironment{{ID: "env-1", Name: "prod"}})
	// The fake server lower-cases, sorts and de-duplicates, as the real one does.
	out, err := runSecretCLI(t, allowArgs("--host", "Z.Example.com", "--host", "a.example.com", "--host", "z.example.com")...)
	if err != nil {
		t.Fatalf("allow: %v\n%s", err, out)
	}
	if n := len(fake.callsTo(procAccess)); n != 1 {
		t.Errorf("read-back calls = %d, want 1", n)
	}
	hosts := fake.access[0]["principal"].(map[string]any)["allowedHosts"]
	if fmt.Sprint(hosts) != "[a.example.com z.example.com]" {
		t.Errorf("stored hosts = %v, want the canonical sorted set", hosts)
	}
	// A non-ASCII host passes on a non-empty list of the right count.
	if out, err := runSecretCLI(t, allowArgs("--host", "bücher.example", "--host", "api.example.com")...); err != nil {
		t.Errorf("non-ASCII allow on a current server: %v\n%s", err, out)
	}
}

func TestHostsRecorded(t *testing.T) {
	for _, tc := range []struct {
		name     string
		asked    []string
		got      []string
		recorded bool
	}{
		{"same set, other order and case", []string{"B.example.com", "a.example.com"}, []string{"a.example.com", "b.example.com"}, true},
		{"duplicate input collapses", []string{"a.example.com", "A.example.com"}, []string{"a.example.com"}, true},
		{"empty result", []string{"a.example.com"}, nil, false},
		{"different host", []string{"a.example.com"}, []string{"b.example.com"}, false},
		{"missing one", []string{"a.example.com", "b.example.com"}, []string{"a.example.com"}, false},
		{"extra one", []string{"a.example.com"}, []string{"a.example.com", "b.example.com"}, false},
		{"non-ASCII: same set", []string{"bücher.example", "a.example.com"}, []string{"a.example.com", "xn--bcher-kva.example"}, true},
		{"non-ASCII: upper-case spelling", []string{"BÜCHER.example"}, []string{"xn--bcher-kva.example"}, true},
		{"non-ASCII: empty", []string{"bücher.example"}, nil, false},
		{"non-ASCII: count differs", []string{"bücher.example", "a.example.com"}, []string{"xn--bcher-kva.example"}, false},
		{"non-ASCII: same count, a different host", []string{"bücher.example"}, []string{"xn--other-kva.example"}, false},
		{"trailing dot is trimmed", []string{"a.example.com."}, []string{"a.example.com"}, true},
	} {
		if got := hostsRecorded(tc.asked, tc.got); got != tc.recorded {
			t.Errorf("%s: hostsRecorded(%v, %v) = %v, want %v", tc.name, tc.asked, tc.got, got, tc.recorded)
		}
	}
}

// A project ref is stored cleaned, so the CLI refuses any path the server
// would rewrite: what is sent must equal what is stored.
func TestSecretAllowRefusesUncleanProjectPaths(t *testing.T) {
	for _, p := range []string{"./wf/x.yaml", "wf//x.yaml", "wf/x.yaml/", "wf/./x", "."} {
		fake, _ := hostedFixture(t, []cloudEnvironment{{ID: "env-1", Name: "prod"}})
		for _, verb := range []string{"allow", "deny"} {
			args := []string{verb, "--env", "prod", "--workflow", "gtm", "--project", "proj-1", "--source", "project", "--path", p, "K"}
			if _, err := runSecretCLI(t, args...); err == nil || !strings.Contains(err.Error(), "clean path") {
				t.Errorf("%s --path %q: err = %v, want a clean-path refusal", verb, p, err)
			}
		}
		if len(fake.calls) != 0 {
			t.Errorf("--path %q reached the control plane: %+v", p, fake.calls)
		}
	}
	for _, p := range []string{"wf/x.yaml", ".reliant/workflows/gtm.yaml", "x.yaml"} {
		if err := validateWorkflowPath(p); err != nil {
			t.Errorf("--path %q refused: %v", p, err)
		}
	}
}

// The path the CLI sends is the path the server stores, so the read-back
// finds the entry.
func TestSecretAllowProjectPathRoundTrips(t *testing.T) {
	fake, _ := hostedFixture(t, []cloudEnvironment{{ID: "env-1", Name: "prod"}})
	if out, err := runSecretCLI(t, allowArgs("--source", "project", "--path", "wf/x.yaml", "--host", "api.example.com")...); err != nil {
		t.Fatalf("allow: %v\n%s", err, out)
	}
	if got := fake.access[0]["principal"].(map[string]any)["workflowRef"]; got != "wf/x.yaml" {
		t.Errorf("stored ref = %v, want exactly what was sent", got)
	}
}

func TestSecretScopedDenyWithNoMatchIsRefused(t *testing.T) {
	fake, _ := hostedFixture(t, []cloudEnvironment{{ID: "env-1", Name: "prod"}})
	if out, err := runSecretCLI(t, allowArgs("--source", "account", "--workflow-id", "d1", "--host", "api.example.com")...); err != nil {
		t.Fatalf("allow: %v\n%s", err, out)
	}
	_, err := runSecretCLI(t, "deny", "--env", "prod", "--workflow", "gtm", "--project", "proj-1", "--source", "account", "--workflow-id", "other", "K")
	if err == nil || !strings.Contains(err.Error(), "no active entry with that source") {
		t.Fatalf("err = %v, want the server's refusal", err)
	}
	if len(fake.access) != 1 {
		t.Errorf("a refused deny changed the list: %v", fake.access)
	}
	// Unscoped deny stays idempotent.
	for i := 0; i < 2; i++ {
		if _, err := runSecretCLI(t, "deny", "--env", "prod", "--workflow", "nothing-here", "--project", "proj-1", "K"); err != nil {
			t.Errorf("unscoped deny #%d: %v", i+1, err)
		}
	}
}

// A flag value can be a pasted credential: no validation error may repeat one.
func TestSecretAllowValidationNeverEchoesInput(t *testing.T) {
	canary := "canary" + strings.Repeat("Zq9", 6) // built at run time; shaped like nothing a scanner knows
	cases := [][]string{
		{"--host", canary},
		{"--host", canary + ".example.com:99"},
		{"--host", canary + "/path"},
		{"--host", "https://" + canary + ".example.com"},
		{"--host", canary + "@example.com"},
		{"--host", canary + ".example.com", "--host", "bad host " + canary},
		{"--host", "*." + canary + ".example.com"},
		{"--host", canary + ".local"},
		{"--host", canary + ".internal"},
		{"--host", canary + ".localhost"},
		{"--host", strings.Repeat("a", 70) + ".example.com"},
		{"--host", "\u0130" + canary},
		{"--host", "a b" + canary},
		{"--host", canary + "..example.com"},
		{"--host", canary + ".-bad.example.com"},
		{"--host", canary + "_x.example.com"},
		{"--source", canary},
		{"--source", "account", "--workflow-id", " " + canary},
		{"--source", "project", "--path", "/" + canary},
		{"--source", "project", "--path", canary + "/../x"},
		{"--source", "project", "--path", canary + `\x`},
		{"--source", "project", "--path", canary + "//x"},
		{"--source", "project", "--path", "./" + canary},
		{"--source", "account", "--workflow-id", canary, "--digest", canary},
		{"--source", "account", "--workflow-id", canary, "--digest", "wfc1:" + canary},
		{"--source", "account", "--workflow-id", canary, "--digest", "wfc1:" + strings.Repeat("AB", 32)},
		{"--workflow-id", canary},
		{"--path", canary},
		{"--digest", canary},
		{"--source", "project", "--workflow-id", canary, "--path", "a.yaml"},
		{"--source", "account", "--workflow-id", "d1", "--path", canary},
	}
	for _, extra := range cases {
		hostedFixture(t, []cloudEnvironment{{ID: "env-1", Name: "prod"}})
		out, errOut, err := runSecretCLISplit(t, allowArgs(extra...)...)
		if err == nil {
			t.Errorf("%q: no error", extra)
			continue
		}
		for _, text := range []string{err.Error(), out, errOut} {
			if strings.Contains(text, canary) || strings.Contains(text, "xn--") {
				t.Errorf("%q: output repeats the input: %q", extra, text)
			}
		}
	}
}

func TestSecretAllowRepeatedFlagErrorsNamePosition(t *testing.T) {
	hostedFixture(t, []cloudEnvironment{{ID: "env-1", Name: "prod"}})
	_, err := runSecretCLI(t, allowArgs("--host", "api.example.com", "--host", "a_b.example.com", "--host", "x.example.com")...)
	if err == nil || !strings.Contains(err.Error(), "--host #2: not a valid host name") {
		t.Errorf("err = %v, want --host #2 and the rule", err)
	}
}

// stubAccess serves a fixed access list to verifyRecordedBinding.
type stubAccess struct {
	hostedSecretAccess
	entries []secretAccessEntry
}

func (s stubAccess) Access(context.Context, string) ([]secretAccessEntry, error) {
	return s.entries, nil
}

// With no entry for the requested source a scoped deny would match nothing, so
// the guard prints the unscoped deny; with the entry present but unpinned, the
// scoped one is exact.
func TestBindingGuardDenySuggestion(t *testing.T) {
	scope := accessScope{Source: workflowSourceAccount, WorkflowID: "d1", Hosts: []string{"api.example.com"}}
	const scoped = "--source account --workflow-id d1"
	base := secretAccessEntry{SecretName: "K", ProjectID: "proj-1", WorkflowName: "gtm"}

	err := verifyRecordedBinding(context.Background(), stubAccess{entries: []secretAccessEntry{base}}, "prod", "K", "proj-1", "gtm", scope)
	if err == nil || strings.Contains(err.Error(), scoped) || !strings.Contains(err.Error(), "forge secret deny --env prod --workflow gtm --project proj-1 K") {
		t.Errorf("no entry for the source: err = %v, want the unscoped deny", err)
	}

	bound := base
	bound.WorkflowSource, bound.WorkflowRef = workflowSourceAccount, "d1"
	err = verifyRecordedBinding(context.Background(), stubAccess{entries: []secretAccessEntry{bound}}, "prod", "K", "proj-1", "gtm", scope)
	if err == nil || !strings.Contains(err.Error(), "not recorded: hosts") || !strings.Contains(err.Error(), scoped) {
		t.Errorf("entry present without hosts: err = %v, want the source-scoped deny", err)
	}
}
