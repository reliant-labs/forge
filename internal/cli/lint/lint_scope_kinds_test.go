package lint

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/reliant-labs/forge/internal/cli/factory"
	"github.com/reliant-labs/forge/internal/linter/forgeconv"
	"github.com/reliant-labs/forge/internal/projectstore"
)

// kindsFixture is a project with a frontend component directory (no proto,
// no Go), a service's proto and handler halves, and a proto under
// node_modules that no lane lints.
func kindsFixture(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	for rel, body := range map[string]string{
		"frontends/web/src/components/Gtm/Pixel.tsx":    "export const Pixel = () => null;\n",
		"frontends/web/node_modules/pkg/vendored.proto": "syntax = \"proto3\";\n",
		"proto/services/jobs/v1/jobs.proto":             "syntax = \"proto3\";\n",
		"internal/handlers/jobs/service.go":             "package jobs\n",
		"db/migrations/0001_init.up.sql":                "CREATE TABLE t (id int);\n",
	} {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func TestLintScopeHoldsKind(t *testing.T) {
	root := kindsFixture(t)
	cases := []struct {
		scope string
		kind  fileKind
		want  bool
	}{
		{"frontends/web/src/components/Gtm", kindProto, false},
		{"frontends/web/src/components/Gtm", kindGo, false},
		// node_modules is never linted, so its protos do not count.
		{"frontends/web", kindProto, false},
		{"proto/services/jobs", kindProto, true},
		{"proto/services/jobs/v1/jobs.proto", kindProto, true},
		// The handler half of a service reports its proto half
		// (lint_scope_service.go), so it holds that proto.
		{"internal/handlers/jobs", kindProto, true},
		{"internal/handlers/jobs/service.go", kindGo, true},
		{"db", kindSQL, true},
		{"db", kindGo, false},
	}
	for _, c := range cases {
		s, err := parseLintScope(root, []string{c.scope})
		if err != nil {
			t.Fatal(err)
		}
		if got := s.holds(c.kind); got != c.want {
			t.Errorf("--scope %s holds a %s = %v, want %v", c.scope, c.kind.what, got, c.want)
		}
	}
	var whole *lintScope
	if !whole.holds(kindProto) {
		t.Error("the whole project (nil scope) must hold every kind")
	}
}

// A by-file lane that reports only on protos does not run under a scope
// holding none: `forge lint --scope frontends/web/src/components/Gtm` ran
// buf lint over every proto, which timed out and failed the scoped run
// (forge bug report ee3e9c3f).
func TestByFileLaneSkipsAScopeHoldingNoFileItReportsOn(t *testing.T) {
	root := kindsFixture(t)
	ran := 0
	steps := []linterStep{{
		name: "buf lint", gates: true, scope: scopeByFile, reportsOn: &kindProto,
		shouldRun: func(*lintRunCtx) (bool, string) { return true, "" },
		collect: func(*lintRunCtx) ([]lintJSONFinding, bool, error) {
			ran++
			return nil, false, nil
		},
	}}
	outcome := func(scope ...string) lintStepOutcome {
		t.Helper()
		s, err := parseLintScope(root, scope)
		if err != nil {
			t.Fatal(err)
		}
		return collectLintOutcomesFrom(&lintRunCtx{cwd: root, scope: s}, steps)[0]
	}

	o := outcome("frontends/web/src/components/Gtm")
	if o.ran || ran != 0 {
		t.Fatalf("buf lint ran under a scope holding no proto: %+v", o)
	}
	if want := "no proto file under --scope — skipping buf lint"; o.skipMsg != want {
		t.Errorf("skip note = %q, want %q", o.skipMsg, want)
	}
	if o.gated {
		t.Error("a lane skipped for its scope must not fail the run")
	}

	for _, scope := range []string{"proto/services/jobs", "internal/handlers/jobs"} {
		if o := outcome(scope); !o.ran {
			t.Errorf("--scope %s holds a proto, but buf lint did not run: %+v", scope, o)
		}
	}
	if o := collectLintOutcomesFrom(&lintRunCtx{cwd: root}, steps)[0]; !o.ran {
		t.Errorf("an unscoped run must run buf lint: %+v", o)
	}
}

// The lanes that read one kind of file declare it; a change here is a
// change in what a scoped lint skips.
func TestPipelineLanesThatReportOnOneKind(t *testing.T) {
	got := map[string]string{}
	for _, s := range lintPipeline() {
		if s.reportsOn == nil {
			continue
		}
		if s.scope != scopeByFile {
			t.Errorf("%s declares reportsOn but is not scopeByFile; only by-file lanes read it", s.name)
		}
		got[s.name] = s.reportsOn.what
	}
	want := map[string]string{
		"buf lint":                "proto file",
		"proto-format lint":       "proto file",
		"scaffold ownership lint": "Go file",
		"closed-sets lint":        "SQL file",
	}
	for name, what := range want {
		if got[name] != what {
			t.Errorf("%s reports on %q, want %q", name, got[name], what)
		}
	}
	for name := range got {
		if _, ok := want[name]; !ok {
			t.Errorf("%s declares reportsOn %q; add it to this table", name, got[name])
		}
	}
}

// The forge convention lane is mixed, so it runs only the rule sets whose
// files the scope holds: a frontend-only scope skips the proto and Go
// rules (2m38s of the reported scoped run) and keeps the frontend rules.
func TestConventionLaneRunsOnlyThePartsTheScopeHolds(t *testing.T) {
	root := kindsFixture(t)
	t.Chdir(root)
	factory.SetProjectStoreLoader(func() (*projectstore.Store, error) {
		return nil, ErrProjectConfigNotFound
	})

	notesFor := func(scope string) []string {
		t.Helper()
		s, err := parseLintScope(root, []string{scope})
		if err != nil {
			t.Fatal(err)
		}
		_, notes, _, err := collectConventionFindings(forgeconv.LintOptions{}, s)
		if err != nil {
			t.Fatal(err)
		}
		return notes
	}
	skipped := func(notes []string, rules string) bool {
		return slices.ContainsFunc(notes, func(n string) bool { return strings.HasSuffix(n, "skipping "+rules) && strings.HasPrefix(n, "no ") })
	}

	fe := notesFor("frontends/web/src/components/Gtm")
	for _, rules := range []string{"proto convention rules", "Go convention rules", "allocate-port spacing rule"} {
		if !skipped(fe, rules) {
			t.Errorf("a frontend-only scope did not skip the %s: notes %q", rules, fe)
		}
	}

	svc := notesFor("internal/handlers/jobs")
	for _, rules := range []string{"proto convention rules", "Go convention rules"} {
		if skipped(svc, rules) {
			t.Errorf("a handler scope (with its proto half) skipped the %s: notes %q", rules, svc)
		}
	}
}
