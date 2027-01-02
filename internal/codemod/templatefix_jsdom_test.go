package codemod

import (
	"strings"
	"testing"
)

func TestTemplateFix_WebJSDOM(t *testing.T) {
	t.Parallel()
	const name = "web-jsdom-27"
	const rel = "frontends/web/package.json"
	manifest := func(jsdom string) string {
		return "{\n  \"dependencies\": {\"next\": \"^16.0.0\"},\n  \"devDependencies\": {\n    \"jsdom\": \"" + jsdom + "\",\n    \"vitest\": \"^5.0.4\"\n  }\n}\n"
	}
	project := func(t *testing.T, content string) string {
		t.Helper()
		dir := t.TempDir()
		tfWrite(t, dir, "go.mod", "module example.com/fx\n\ngo 1.24\n")
		tfWrite(t, dir, "frontends/web/next.config.ts", "export default {};\n")
		tfWrite(t, dir, rel, content)
		return dir
	}

	t.Run("the scaffolded range moves, and the note names the lockfile", func(t *testing.T) {
		t.Parallel()
		dir := project(t, manifest("^26.0.0"))
		rep := runFix(t, dir, name, true)
		if got := tfRead(t, dir, rel); got != manifest("^27.4.0") {
			t.Fatalf("got:\n%s", got)
		}
		if len(rep.Rewrites) != 1 || len(rep.Next) != 0 || !strings.Contains(rep.Rewrites[0], "lockfile") {
			t.Fatalf("want one rewrite naming the lockfile step, got %+v", rep)
		}
		if again := runFix(t, dir, name, true); again.Changed() || len(again.Next) != 0 {
			t.Fatalf("a second run must be a no-op, got %+v", again)
		}
	})

	t.Run("a range of the project's own is named, not rewritten", func(t *testing.T) {
		t.Parallel()
		dir := project(t, manifest("~26.1.0"))
		next := expectNoRewrite(t, dir, name)
		if tfRead(t, dir, rel) != manifest("~26.1.0") || len(next) != 1 || !strings.Contains(next[0], "GHSA-wp8c-jm64-5g84") {
			t.Fatalf("got %q", next)
		}
	})

	for _, newer := range []string{"^27.4.0", "^29.0.0", "workspace:*"} {
		t.Run("left alone: "+newer, func(t *testing.T) {
			t.Parallel()
			if next := expectNoRewrite(t, project(t, manifest(newer)), name); len(next) != 0 {
				t.Fatalf("got %q", next)
			}
		})
	}
}
