package codemod

import (
	"strings"
	"testing"

	"github.com/reliant-labs/forge/internal/templates"
)

func TestTemplateFix_DevLogTestJWTLiteral(t *testing.T) {
	t.Parallel()
	const name = "devlog-test-jwt-literal"
	const rel = "frontends/mobile/tests/devlog.test.ts"

	src, err := templates.FrontendTemplates().Get(devLogTestTemplate)
	if err != nil {
		t.Fatal(err)
	}
	current := string(src)
	// The file forge wrote before: no declaration, the literal on two lines.
	old := oldify(t, current, devLogFixtureDeclaration()+devLogFixtureAnchor, devLogFixtureAnchor)
	for _, line := range devLogFixtureLines {
		old = oldify(t, old, line[1], line[0])
	}
	project := func(t *testing.T, content string) string {
		t.Helper()
		dir := t.TempDir()
		tfWrite(t, dir, "go.mod", "module example.com/fx\n\ngo 1.24\n")
		tfWrite(t, dir, "frontends/mobile/package.json", `{"dependencies":{"expo":"~58.0.0"}}`)
		tfWrite(t, dir, "frontends/mobile/app.json", "{}\n")
		tfWrite(t, dir, rel, content)
		return dir
	}

	t.Run("the scaffolded test converges", func(t *testing.T) {
		t.Parallel()
		assertConvergesIn(t, project(t, old), name, rel, old, current)
	})

	t.Run("edits elsewhere survive", func(t *testing.T) {
		t.Parallel()
		mine := "\ndescribe(\"mine\", () => {});\n"
		assertConvergesIn(t, project(t, old+mine), name, rel, old+mine, current+mine)
	})

	t.Run("a literal on a line of the project's own is named, not rewritten", func(t *testing.T) {
		t.Parallel()
		edited := old + "const another = \"" + devLogFixtureToken + "\";\n"
		dir := project(t, edited)
		next := expectNoRewrite(t, dir, name)
		if tfRead(t, dir, rel) != edited || len(next) != 1 || !strings.Contains(next[0], "secret scan") {
			t.Fatalf("want a Next note and no rewrite, got %q", next)
		}
	})
}
