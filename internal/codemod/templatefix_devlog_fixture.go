package codemod

import (
	"strings"

	"github.com/reliant-labs/forge/internal/releasekey"
	"github.com/reliant-labs/forge/internal/templates"
)

// templatefix_devlog_fixture.go — a made-up JWT no longer reads as a leak.
//
// The Expo app's tests/devlog.test.ts wrote the token it redacts as one
// literal. gitleaks cannot tell it from a real one, so `forge ci secret-scan`,
// and with it a fresh project's CI, failed on a file forge wrote. The test is
// the project's from birth, so this joins the same value from its parts in an
// existing one.

const (
	devLogTestTemplate = "react-native/tests/devlog.test.ts"
	// devLogFixtureAnchor follows the declaration in the template.
	devLogFixtureAnchor = "const realConsole = { ...console };\n"
	// devLogFixtureStart opens the declaration's comment.
	devLogFixtureStart = "// A JWT-shaped value to redact"
	// devLogFixtureToken is the value, spelled in halves so that this file
	// does not carry the literal either.
	devLogFixtureToken = "eyJhbGciOiJIUzI1NiJ9." + "eyJzdWIiOiIxMjM0NTY3ODkwIn0." + "abcdefghijk"
)

// devLogFixtureLines are the two lines forge wrote the literal on, each with
// what the scaffold writes now.
var devLogFixtureLines = [][2]string{
	{"    const jwt = \"" + devLogFixtureToken + "\";\n", "    const jwt = fakeJWT;\n"},
	{"    [\"jwt\", \"t=" + devLogFixtureToken + "\", `t=${masked}`],\n", "    [\"jwt\", `t=${fakeJWT}`, `t=${masked}`],\n"},
}

func init() {
	registerTemplateFix(templateFix{
		name:    "devlog-test-jwt-literal",
		version: releasekey.Next,
		short:   "Keep the Expo dev-log test's made-up JWT out of the secret scan",
		long: `Join the made-up JWT in an Expo app's tests/devlog.test.ts from its parts.

The test wrote the token it redacts as one literal, which gitleaks reports as a
leaked secret, so ` + "`forge ci secret-scan`" + ` fails.

Only the lines forge wrote are changed. A commit that already holds the literal
is still in the history: a scan of every commit reports it until its
fingerprint is added to .gitleaksignore.`,
		candidates: frontendFileCandidates([]string{"react-native"}, "tests/devlog.test.ts"),
		ready:      templateContains(templates.FrontendTemplates(), devLogTestTemplate, devLogFixtureStart),
		rewrite:    rewriteDevLogFixture,
	})
}

func rewriteDevLogFixture(_ string, src []byte) (out []byte, note, next string) {
	text := string(src)
	if !strings.Contains(text, devLogFixtureToken) {
		return nil, "", ""
	}
	fixed := text
	for _, line := range devLogFixtureLines {
		fixed = strings.ReplaceAll(fixed, line[0], line[1])
	}
	declaration := devLogFixtureDeclaration()
	if declaration == "" || strings.Contains(fixed, devLogFixtureToken) ||
		strings.Contains(text, "fakeJWT") || strings.Count(text, devLogFixtureAnchor) != 1 {
		return nil, "", "holds a whole made-up JWT, which the secret scan reports as a leak: join it from its parts, e.g. [header, payload, signature].join(\".\")"
	}
	fixed = strings.Replace(fixed, devLogFixtureAnchor, declaration+devLogFixtureAnchor, 1)
	return []byte(fixed), "join the made-up JWT from its parts, so the secret scan does not report it", ""
}

// devLogFixtureDeclaration is the declaration as the current scaffold writes
// it, so the fix and the scaffold cannot drift apart.
func devLogFixtureDeclaration() string {
	src, err := templates.FrontendTemplates().Get(devLogTestTemplate)
	if err != nil {
		return ""
	}
	_, after, found := strings.Cut(string(src), devLogFixtureStart)
	if !found {
		return ""
	}
	body, _, found := strings.Cut(after, devLogFixtureAnchor)
	if !found {
		return ""
	}
	return devLogFixtureStart + body
}
