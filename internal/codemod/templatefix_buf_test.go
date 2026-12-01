package codemod

import (
	"strings"
	"testing"

	"github.com/reliant-labs/forge/internal/templates"
)

// The scaffolded buf.yaml, reverted to its pre-v1.19.0 breaking: section,
// converges back to the render byte for byte, with and without api.rest.
func TestTemplateFix_BufBreakingIdempotency(t *testing.T) {
	t.Parallel()
	for _, rest := range []bool{false, true} {
		out, err := templates.ProjectTemplates().Render("buf.yaml.tmpl", map[string]any{"RESTEnabled": rest})
		if err != nil {
			t.Fatal(err)
		}
		render := string(out)
		old := oldify(t, render, bufBreakingIdempotencyExcept, "")
		assertConverges(t, "buf-breaking-idempotency", "buf.yaml", old, render)
	}

	// A section with a key after it, and blank lines before that key: the
	// block lands at the end of breaking:, before the blank lines.
	const withIgnore = "version: v2\nbreaking:\n  use:\n    - FILE\n  ignore:\n    - proto/internal\n\nlint:\n  use:\n    - STANDARD\n"
	got, _, next := rewriteBufBreakingIdempotency("buf.yaml", []byte(withIgnore))
	want := strings.Replace(withIgnore, "    - proto/internal\n", "    - proto/internal\n"+bufBreakingIdempotencyExcept, 1)
	if next != "" || string(got) != want {
		t.Fatalf("unexpected rewrite (next %q): %s", next, firstDiff(string(got), want))
	}

	for name, src := range map[string]string{
		// ranger's: the rule is already exempted, per file.
		"names the rule already": "version: v2\nbreaking:\n  use:\n    - FILE\n  ignore_only:\n    RPC_SAME_IDEMPOTENCY_LEVEL:\n      - proto/a.proto\n",
	} {
		if out, _, next := rewriteBufBreakingIdempotency("buf.yaml", []byte(src)); out != nil || next != "" {
			t.Errorf("%s: must be left alone, got %q next %q", name, out, next)
		}
	}
	for name, src := range map[string]string{
		"has an except list":   "version: v2\nbreaking:\n  use:\n    - FILE\n  except:\n    - FIELD_NO_DELETE\n",
		"has no breaking:":     "version: v2\nmodules:\n  - path: proto\n",
		"another indent style": "version: v2\nbreaking:\n    use:\n        - FILE\n",
	} {
		if out, _, next := rewriteBufBreakingIdempotency("buf.yaml", []byte(src)); out != nil || next == "" {
			t.Errorf("%s: must be listed with the line to add, got %q next %q", name, out, next)
		}
	}
}
