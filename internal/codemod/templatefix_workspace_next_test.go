package codemod

import (
	"strings"
	"testing"

	"github.com/reliant-labs/forge/internal/templates"
)

func renderNextConfig(t *testing.T, output string, workspaces bool) string {
	t.Helper()
	b, err := templates.FrontendTemplates().Render(workspaceNextConfigTemplate, templates.FrontendTemplateData{
		FrontendName: "web", Output: output, Workspaces: workspaces,
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func workspaceNextProject(t *testing.T, config string) (dir, rel string) {
	t.Helper()
	dir = t.TempDir()
	rel = "frontends/web/next.config.ts"
	tfWrite(t, dir, "go.mod", "module example.com/fx\n\ngo 1.24\n")
	tfWrite(t, dir, "pnpm-workspace.yaml", "packages:\n  - \"packages/*\"\n  - \"frontends/*\"\n")
	tfWrite(t, dir, "packages/hooks/package.json", "{}\n")
	tfWrite(t, dir, "frontends/web/package.json", `{"dependencies":{"next":"^16.0.0"}}`)
	tfWrite(t, dir, rel, config)
	return dir, rel
}

func TestTemplateFix_WorkspaceNextSingleReact(t *testing.T) {
	t.Parallel()
	const name = "workspace-next-single-react"

	// A project scaffolded before the block existed holds exactly the
	// non-workspace render's webpack function, and converges on today's.
	for _, output := range []string{"static", "standalone", "server"} {
		t.Run(output, func(t *testing.T) {
			t.Parallel()
			old := renderNextConfig(t, output, false)
			dir, rel := workspaceNextProject(t, old)
			assertConvergesIn(t, dir, name, rel, old, renderNextConfig(t, output, true))
		})
	}

	t.Run("an edited webpack function is named, not rewritten", func(t *testing.T) {
		t.Parallel()
		edited := strings.Replace(renderNextConfig(t, "static", false),
			"    return config;\n  },\n", "    return { ...config };\n  },\n", 1)
		dir, rel := workspaceNextProject(t, edited)
		next := expectNoRewrite(t, dir, name)
		if tfRead(t, dir, rel) != edited || len(next) != 1 || !strings.Contains(next[0], "No QueryClient set") {
			t.Fatalf("want a Next note and no rewrite, got %q", next)
		}
	})

	t.Run("a project without shared packages is untouched", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		tfWrite(t, dir, "go.mod", "module example.com/fx\n\ngo 1.24\n")
		tfWrite(t, dir, "frontends/web/package.json", `{"dependencies":{"next":"^16.0.0"}}`)
		tfWrite(t, dir, "frontends/web/next.config.ts", renderNextConfig(t, "static", false))
		if next := expectNoRewrite(t, dir, name); len(next) != 0 {
			t.Fatalf("got %q", next)
		}
	})
}
