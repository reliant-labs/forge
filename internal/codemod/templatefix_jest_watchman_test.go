package codemod

import (
	"strings"
	"testing"

	"github.com/reliant-labs/forge/internal/templates"
)

func TestTemplateFix_JestWatchmanOff(t *testing.T) {
	t.Parallel()
	const name = "jest-watchman-off"
	const rel = "frontends/mobile/jest.config.cjs"

	project := func(t *testing.T, content string) string {
		t.Helper()
		dir := t.TempDir()
		tfWrite(t, dir, "go.mod", "module example.com/fx\n\ngo 1.24\n")
		tfWrite(t, dir, "frontends/mobile/package.json", `{"dependencies":{"expo":"~58.0.0"}}`)
		tfWrite(t, dir, "frontends/mobile/app.json", "{}\n")
		tfWrite(t, dir, rel, content)
		return dir
	}

	for _, workspaces := range []bool{false, true} {
		rendered, err := templates.FrontendTemplates().Render(jestWatchmanTemplate, templates.FrontendTemplateData{
			FrontendName: "mobile", Workspaces: workspaces,
		})
		if err != nil {
			t.Fatal(err)
		}
		current := string(rendered)
		old := oldify(t, current, jestWatchOff+jestWatchmanBlock(), jestWatchOff)
		if !strings.Contains(current, "\n  watchman: false,\n") || strings.Contains(old, "watchman") {
			t.Fatalf("workspaces=%v: the scaffold's block moved:\n%s", workspaces, current)
		}
		t.Run("converges", func(t *testing.T) {
			t.Parallel()
			assertConvergesIn(t, project(t, old), name, rel, old, current)
		})
	}

	t.Run("a config that already chooses is left alone", func(t *testing.T) {
		t.Parallel()
		src := "module.exports = {\n  watch: false,\n  watchman: true,\n};\n"
		dir := project(t, src)
		if next := expectNoRewrite(t, dir, name); len(next) != 0 || tfRead(t, dir, rel) != src {
			t.Fatalf("got %q", next)
		}
	})

	t.Run("a reshaped config is named", func(t *testing.T) {
		t.Parallel()
		src := "module.exports = { preset: \"jest-expo\" };\n"
		dir := project(t, src)
		next := expectNoRewrite(t, dir, name)
		if tfRead(t, dir, rel) != src || len(next) != 1 || !strings.Contains(next[0], "watchman: false") {
			t.Fatalf("got %q", next)
		}
	})
}
