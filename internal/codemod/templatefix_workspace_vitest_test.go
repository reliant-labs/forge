package codemod

import (
	"strings"
	"testing"

	"github.com/reliant-labs/forge/internal/templates"
)

func TestTemplateFix_WorkspaceVitestSharedPackages(t *testing.T) {
	t.Parallel()
	const name = "workspace-vitest-shared-packages"
	const rel = "frontends/web/vitest.config.ts"

	render := func(t *testing.T, template string, workspaces bool) string {
		t.Helper()
		b, err := templates.FrontendTemplates().Render(template, templates.FrontendTemplateData{
			FrontendName: "web", Output: "static", Workspaces: workspaces,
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
			tfWrite(t, dir, "packages/ui-web/package.json", "{}\n")
		}
		tfWrite(t, dir, "frontends/web/package.json", `{"dependencies":{"next":"^16.0.0"}}`)
		tfWrite(t, dir, "frontends/web/next.config.ts", "export default {};\n")
		tfWrite(t, dir, "frontends/web/tsconfig.json", render(t, "nextjs/tsconfig.json.tmpl", workspaces))
		tfWrite(t, dir, rel, config)
		return dir
	}

	// A project scaffolded before the alias existed holds the non-workspace
	// render, and converges on today's.
	t.Run("the scaffolded config converges", func(t *testing.T) {
		t.Parallel()
		old := render(t, workspaceVitestTemplate, false)
		want := render(t, workspaceVitestTemplate, true)
		assertConvergesIn(t, project(t, old, true), name, rel, old, want)
	})

	t.Run("edits outside the alias block survive", func(t *testing.T) {
		t.Parallel()
		edit := func(s string) string {
			return strings.Replace(s, `environment: "jsdom"`, `environment: "happy-dom"`, 1)
		}
		old := edit(render(t, workspaceVitestTemplate, false))
		assertConvergesIn(t, project(t, old, true), name, rel, old, edit(render(t, workspaceVitestTemplate, true)))
	})

	t.Run("an edited alias block is named and the rest converges", func(t *testing.T) {
		t.Parallel()
		edit := func(s string) string {
			return strings.Replace(s, `"@": resolve(__dirname, "src"),`, "\"@\": resolve(__dirname, \"src\"),\n      \"~\": __dirname,", 1)
		}
		dir := project(t, edit(render(t, workspaceVitestTemplate, false)), true)
		rep := runFix(t, dir, name, true)
		got := tfRead(t, dir, rel)
		if strings.Contains(got, "packages/ui-web") || !strings.Contains(got, "...appDependencies],") {
			t.Fatalf("want the dedupe change only, got:\n%s", got)
		}
		if len(rep.Next) != 1 || !strings.Contains(rep.Next[0], "@/components/ui") || strings.Contains(rep.Next[0], "resolve.dedupe") {
			t.Fatalf("want a Next note for the alias alone, got %q", rep.Next)
		}
	})

	t.Run("a rewritten config is named, not rewritten", func(t *testing.T) {
		t.Parallel()
		custom := "import { defineConfig } from \"vitest/config\";\n\nexport default defineConfig({});\n"
		dir := project(t, custom, true)
		next := expectNoRewrite(t, dir, name)
		if tfRead(t, dir, rel) != custom || len(next) != 1 ||
			!strings.Contains(next[0], "@/components/ui") || !strings.Contains(next[0], "resolve.dedupe") {
			t.Fatalf("want one Next note naming both edits and no rewrite, got %q", next)
		}
	})

	t.Run("a project without shared packages is untouched", func(t *testing.T) {
		t.Parallel()
		dir := project(t, render(t, workspaceVitestTemplate, false), false)
		if next := expectNoRewrite(t, dir, name); len(next) != 0 {
			t.Fatalf("got %q", next)
		}
	})
}

// The test runner must send `@/components/ui` where the app's tsconfig.json
// sends it (Next and tsc read the tsconfig paths, Vitest does not), and must
// resolve the app's own dependencies from the app.
func TestWorkspaceVitestConfigReachesTheSharedPackages(t *testing.T) {
	t.Parallel()
	tsconfig, err := templates.FrontendTemplates().Render("nextjs/tsconfig.json.tmpl", templates.FrontendTemplateData{
		FrontendName: "web", Workspaces: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(tsconfig), `"@/components/ui/*": ["../../`+workspaceUILibraryPath+`/*"]`) {
		t.Fatalf("tsconfig.json no longer redirects @/components/ui/* to %s", workspaceUILibraryPath)
	}
	config := workspaceVitestConfig(true)
	want := `"@/components/ui": resolve(__dirname, "../../` + workspaceUILibraryPath + `"),`
	alias := workspaceVitestAlias(config)
	at, atRoot := strings.Index(alias, want), strings.Index(alias, `"@": `)
	if at < 0 || atRoot < at {
		t.Fatalf("vitest.config.ts must alias @/components/ui ahead of \"@\", got:\n%s", alias)
	}
	if dedupe := workspaceVitestDedupe(config); !strings.Contains(dedupe, "...appDependencies") {
		t.Fatalf("vitest.config.ts must dedupe the app's dependencies, got %q", dedupe)
	}
	if plain := workspaceVitestConfig(false); strings.Contains(plain, "ui-web") || strings.Contains(plain, "appDependencies") {
		t.Fatalf("a project without workspaces must keep its config, got:\n%s", plain)
	}
}
