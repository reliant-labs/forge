package codemod

import (
	"strings"
	"testing"

	"github.com/reliant-labs/forge/internal/templates"
)

func TestTemplateFix_WorkspaceJestGeneratedImports(t *testing.T) {
	t.Parallel()
	const name = "workspace-jest-generated-imports"
	const rel = "frontends/mobile/jest.config.cjs"

	render := func(t *testing.T, workspaces bool) string {
		t.Helper()
		b, err := templates.FrontendTemplates().Render(workspaceJestTemplate, templates.FrontendTemplateData{
			FrontendName: "mobile", Workspaces: workspaces,
		})
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	project := func(t *testing.T, config string, workspaces bool) string {
		t.Helper()
		dir := t.TempDir()
		tfWrite(t, dir, "go.mod", "module example.com/fx\n\ngo 1.24\n")
		if workspaces {
			tfWrite(t, dir, "pnpm-workspace.yaml", "packages:\n  - \"packages/*\"\n  - \"frontends/*\"\n")
			tfWrite(t, dir, "packages/api/package.json", "{}\n")
		}
		tfWrite(t, dir, "frontends/mobile/package.json", `{"dependencies":{"expo":"~58.0.0"}}`)
		tfWrite(t, dir, "frontends/mobile/app.json", "{}\n")
		tfWrite(t, dir, rel, config)
		return dir
	}

	t.Run("the scaffolded config converges", func(t *testing.T) {
		t.Parallel()
		old, want := render(t, false), render(t, true)
		assertConvergesIn(t, project(t, old, true), name, rel, old, want)
	})

	t.Run("a config with its own mapper is named, not rewritten", func(t *testing.T) {
		t.Parallel()
		edited := strings.Replace(render(t, false), "  watch: false,\n", "  watch: false,\n  moduleNameMapper: {},\n", 1)
		dir := project(t, edited, true)
		next := expectNoRewrite(t, dir, name)
		if tfRead(t, dir, rel) != edited || len(next) != 1 || !strings.Contains(next[0], "_pb") {
			t.Fatalf("want a Next note and no rewrite, got %q", next)
		}
	})

	t.Run("a project without shared packages is untouched", func(t *testing.T) {
		t.Parallel()
		dir := project(t, render(t, false), false)
		if next := expectNoRewrite(t, dir, name); len(next) != 0 {
			t.Fatalf("got %q", next)
		}
	})
}
