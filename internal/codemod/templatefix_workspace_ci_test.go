package codemod

import (
	"strings"
	"testing"

	"github.com/reliant-labs/forge/internal/templates"
)

func TestTemplateFix_WorkspaceCILockfile(t *testing.T) {
	t.Parallel()
	const name = "workspace-ci-lockfile"

	project := func(t *testing.T, workflow, content string) string {
		t.Helper()
		dir := t.TempDir()
		tfWrite(t, dir, "go.mod", "module example.com/fx\n\ngo 1.24\n")
		tfWrite(t, dir, "pnpm-workspace.yaml", "packages:\n  - \"packages/*\"\n  - \"frontends/*\"\n")
		tfWrite(t, dir, "frontends/web/package.json", "{}\n")
		tfWrite(t, dir, "frontends/mobile/package.json", "{}\n")
		tfWrite(t, dir, ".github/workflows/"+workflow, content)
		return dir
	}
	// render is a workflow as the scaffold writes it: with workspace false,
	// the shape it wrote for every project before.
	render := func(t *testing.T, tmpl string, workspace bool) string {
		t.Helper()
		root := ""
		if workspace {
			root = "."
		}
		web := templates.FrontendCIConfig{Name: "web", Path: "frontends/web", InstallRoot: root}
		mobile := templates.FrontendCIConfig{Name: "mobile", Path: "frontends/mobile", InstallRoot: root}
		var data any
		switch tmpl {
		case "ci.yml.tmpl":
			data = templates.CIWorkflowData{ProjectName: "fx", HasFrontends: true, Frontends: []templates.FrontendCIConfig{web, mobile}}
		case "e2e.yml.tmpl":
			data = templates.E2EWorkflowData{ProjectName: "fx", Runtime: "docker-compose", HasFrontends: true, FrontendPath: web.Path, Frontend: web}
		default:
			data = templates.DeployWorkflowData{ProjectName: "fx", Environments: []templates.DeployEnv{{Name: "staging"}}, HasFrontends: true, FrontendPath: web.Path, Frontend: web}
		}
		b, err := templates.CITemplates("github").Render(tmpl, data)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	// cachePaths are the lines of a workflow that name a lockfile.
	cachePaths := func(workflow string) string {
		var out []string
		for _, line := range strings.Split(workflow, "\n") {
			if strings.Contains(line, "pnpm-lock.yaml") && !strings.HasPrefix(strings.TrimSpace(line), "#") {
				out = append(out, line)
			}
		}
		return strings.Join(out, "\n")
	}

	for tmpl, workflow := range map[string]string{"ci.yml.tmpl": "ci.yml", "e2e.yml.tmpl": "e2e.yml", "deploy.yml.tmpl": "deploy.yml"} {
		t.Run(workflow, func(t *testing.T) {
			t.Parallel()
			old := render(t, tmpl, false)
			dir := project(t, workflow, old)
			rel := ".github/workflows/" + workflow
			rep := runFix(t, dir, name, true)
			if len(rep.Rewrites) != 1 || len(rep.Next) != 0 {
				t.Fatalf("want one rewrite and no advice, got %+v", rep)
			}
			got := tfRead(t, dir, rel)
			if want := cachePaths(render(t, tmpl, true)); cachePaths(got) != want {
				t.Fatalf("cache paths = %q, want the scaffold's %q", cachePaths(got), want)
			}
			// Nothing but the lockfile paths moved.
			if strings.Count(old, "\n")-strings.Count(got, "\n") != strings.Count(cachePaths(old), "\n")-strings.Count(cachePaths(got), "\n") {
				t.Fatalf("the rewrite changed more than the lockfile paths:\n%s", got)
			}
			if again := runFix(t, dir, name, true); again.Changed() || len(again.Next) > 0 {
				t.Fatalf("a second run must be a no-op, got %+v", again)
			}
		})
	}

	t.Run("a mention elsewhere is named, not rewritten", func(t *testing.T) {
		t.Parallel()
		custom := "jobs:\n  x:\n    steps:\n      - uses: actions/cache@v4\n        with:\n          key: ${{ hashFiles('frontends/web/pnpm-lock.yaml') }}\n"
		dir := project(t, "ci.yml", custom)
		next := expectNoRewrite(t, dir, name)
		if tfRead(t, dir, ".github/workflows/ci.yml") != custom || len(next) != 1 || !strings.Contains(next[0], "frontends/web/pnpm-lock.yaml") {
			t.Fatalf("want a Next note and no rewrite, got %q", next)
		}
	})

	t.Run("a frontend with its own lockfile is left alone", func(t *testing.T) {
		t.Parallel()
		dir := project(t, "ci.yml", render(t, "ci.yml.tmpl", false))
		tfWrite(t, dir, "frontends/web/pnpm-lock.yaml", "")
		tfWrite(t, dir, "frontends/mobile/pnpm-lock.yaml", "")
		if next := expectNoRewrite(t, dir, name); len(next) != 0 {
			t.Fatalf("got %q", next)
		}
	})
}
