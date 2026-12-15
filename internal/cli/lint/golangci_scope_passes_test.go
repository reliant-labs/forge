package lint

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// `forge lint --scope internal/cli/ml_discover_human.go` ran golangci-lint
// three times over the whole of internal/cli — the default pass and the e2e
// and integration passes — though only the default pass builds that file
// (forge bug report 8e768a6e). A package reached only through named files
// gets the passes that build one of them; a scope directory keeps them all.
func TestScopedFilesPickTheirGolangciPasses(t *testing.T) {
	dir := writeTagTree(t, map[string]string{
		"go.mod":              "module example.com/m\n\ngo 1.22\n",
		"a/a.go":              "package a\n",
		"a/a_e2e_test.go":     "//go:build e2e\n\npackage a\n",
		"a/a_not_e2e_test.go": "//go:build !e2e\n\npackage a\n",
		"a/sub/s.go":          "package sub\n",
	})
	e2e := []string{"e2e"}
	for _, tc := range []struct {
		scope            []string
		defaultPass, e2e bool
	}{
		{[]string{"a/a.go"}, true, false},
		{[]string{"a/a_e2e_test.go"}, false, true},
		// Built only without the tag: the default pass lints it.
		{[]string{"a/a_not_e2e_test.go"}, true, false},
		{[]string{"a/a.go", "a/a_e2e_test.go"}, true, true},
		{[]string{"a"}, true, true},
		// A file in another package says nothing about ./a.
		{[]string{"a/sub/s.go"}, false, false},
	} {
		s, err := parseLintScope(dir, tc.scope)
		if err != nil {
			t.Fatal(err)
		}
		if got := s.passReaches(dir, "./a", nil, nil, true); got != tc.defaultPass {
			t.Errorf("--scope %v: default pass over ./a = %v, want %v", tc.scope, got, tc.defaultPass)
		}
		if got := s.passReaches(dir, "./a", nil, e2e, false); got != tc.e2e {
			t.Errorf("--scope %v: e2e pass over ./a = %v, want %v", tc.scope, got, tc.e2e)
		}
	}
	var whole *lintScope
	if !whole.passReaches(dir, "./a", nil, e2e, false) {
		t.Error("an unscoped run must run every pass")
	}
}

// The lane end to end: a scope naming one untagged file runs golangci-lint
// once, on the default tags.
func TestGolangciLaneScopedToAnUntaggedFileRunsOnlyTheDefaultPass(t *testing.T) {
	if testing.Short() {
		t.Skip("drives a fake golangci-lint through shell subprocesses; runs in task test")
	}
	dir := writeTagTree(t, map[string]string{
		"go.mod":                  "module example.com/m\n\ngo 1.22\n",
		"a/a.go":                  "package a\n",
		"a/a_integration_test.go": "//go:build integration\n\npackage a\n",
	})
	log := filepath.Join(t.TempDir(), "argv.log")
	t.Setenv("STUB_LOG", log)
	fakeGolangciLint(t, tagAwareStub)

	scope, err := parseLintScope(dir, []string{"a/a.go"})
	if err != nil {
		t.Fatal(err)
	}
	rc := testRunCtx(t, false)
	rc.cwd = dir
	rc.scope = scope
	rc.paths = scope.goPackages()
	if fs, gated := collectGolangciLintJSON(rc); gated {
		t.Fatalf("the integration pass ran for a scope with no integration file: %+v", fs)
	}
	raw, _ := os.ReadFile(log)
	calls := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(calls) != 1 || strings.Contains(calls[0], "--build-tags") || !strings.HasSuffix(calls[0], " ./a") {
		t.Fatalf("want only the default pass over ./a, got %d runs:\n%s", len(calls), raw)
	}
}
