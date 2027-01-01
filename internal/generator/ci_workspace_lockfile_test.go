package generator

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/reliant-labs/forge/internal/config"
	"github.com/reliant-labs/forge/internal/templates"
	"github.com/reliant-labs/forge/internal/toolpin"
)

// A pnpm workspace has one lockfile, at the project root. A workflow that
// names frontends/<name>/pnpm-lock.yaml fails its Node setup, and the project
// being scaffolded has no lockfile yet for anything to discover.
func TestCIWorkflowsUseTheWorkspaceLockfile(t *testing.T) {
	t.Parallel()
	frontends := []templates.FrontendCIConfig{
		{Name: "web", Path: "frontends/web"},
		{Name: "mobile", Path: "frontends/mobile"},
	}
	render := func(t *testing.T, workspace bool) map[string]string {
		t.Helper()
		root := t.TempDir()
		write := func(rel, content string) {
			p := filepath.Join(root, filepath.FromSlash(rel))
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if workspace {
			write("pnpm-workspace.yaml", "packages:\n  - \"packages/*\"\n  - \"frontends/*\"\n")
		}
		for _, env := range []string{"staging", "prod"} {
			write("deploy/kcl/"+env+"/main.k", "")
		}
		write("e2e/e2e_test.go", "package e2e\n")
		out := map[string]string{}
		for _, f := range CIWorkflowsFor(root, &config.ProjectConfig{Name: "demo"}, CIInputs{Frontends: frontends, Buf: &toolpin.Buf{}}) {
			body, err := f.Render()
			if err != nil {
				t.Fatalf("render %s: %v", f.Dest, err)
			}
			out[filepath.Base(f.Dest)] = string(body)
		}
		return out
	}

	t.Run("workspace", func(t *testing.T) {
		t.Parallel()
		files := render(t, true)
		for _, name := range []string{"ci.yml", "deploy.yml", "e2e.yml"} {
			body, ok := files[name]
			if !ok {
				t.Fatalf("no %s", name)
			}
			if strings.Contains(body, "/pnpm-lock.yaml") {
				t.Errorf("%s names a member's lockfile, which does not exist:\n%s", name, body)
			}
			if !strings.Contains(body, "pnpm-lock.yaml") {
				t.Errorf("%s caches on no lockfile", name)
			}
		}
		// One install serves every member, and it runs at the root.
		ci := files["ci.yml"]
		if strings.Contains(ci, "working-directory: frontends/") {
			t.Errorf("ci.yml installs from a member directory:\n%s", ci)
		}
		// Each of the checks and test jobs installs once.
		if got, want := strings.Count(ci, "run: pnpm install --frozen-lockfile"), strings.Count(ci, "uses: actions/setup-node"); got != want {
			t.Errorf("ci.yml installs %d times for %d Node setups", got, want)
		}
		if strings.Contains(files["deploy.yml"], "working-directory: frontends/") {
			t.Errorf("deploy.yml installs from a member directory")
		}
	})

	t.Run("no workspace", func(t *testing.T) {
		t.Parallel()
		ci := render(t, false)["ci.yml"]
		for _, want := range []string{
			"frontends/web/pnpm-lock.yaml", "frontends/mobile/pnpm-lock.yaml",
			"working-directory: frontends/web", "working-directory: frontends/mobile",
		} {
			if !strings.Contains(ci, want) {
				t.Errorf("ci.yml lost %q", want)
			}
		}
	})
}
