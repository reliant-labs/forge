package codemod

import (
	"regexp"
	"strings"

	"github.com/reliant-labs/forge/internal/releasekey"
	"github.com/reliant-labs/forge/internal/templates"
)

// templatefix_jsdom.go — the web frontends' test DOM no longer pulls a
// vulnerable parse5.
//
// GHSA-wp8c-jm64-5g84 (high) is fixed in parse5 8.1.1 only, and jsdom 26 takes
// parse5 7, so `forge ci vuln-scan` failed a fresh project. jsdom 27.4 takes
// parse5 8 and asks for no newer Node than the scaffold already does.
// package.json is the project's from birth, so this raises the range forge
// wrote.

const (
	webJSDOMOld = `"jsdom": "^26.0.0"`
	webJSDOMNew = `"jsdom": "^27.4.0"`
)

// jsdomDeclarationRE is any jsdom dependency a manifest declares.
var jsdomDeclarationRE = regexp.MustCompile(`"jsdom"\s*:\s*"[~^]?(2[0-6]|1?[0-9])\.[^"]*"`)

func init() {
	registerTemplateFix(templateFix{
		name:    "web-jsdom-27",
		version: releasekey.Next,
		short:   "Move the web frontends' tests to jsdom 27, whose parse5 is patched",
		long: `Raise "jsdom": "^26.0.0" to "^27.4.0" in a Next.js or Vite SPA's package.json.

jsdom 26 takes parse5 7, which GHSA-wp8c-jm64-5g84 (high) affects and which
"forge ci vuln-scan" fails on. jsdom is a test-only dependency.

Only the range forge wrote is changed. Refresh the lockfile afterwards
(pnpm install) and commit it: a frozen install refuses a manifest the lockfile
does not match.`,
		candidates: frontendFileCandidates([]string{"nextjs", "vite-spa"}, "package.json"),
		ready:      templateContains(templates.FrontendTemplates(), "nextjs/package.json.tmpl", webJSDOMNew),
		rewrite:    rewriteWebJSDOM,
	})
}

func rewriteWebJSDOM(_ string, src []byte) (out []byte, note, next string) {
	text := string(src)
	if strings.Count(text, webJSDOMOld) == 1 {
		return []byte(strings.Replace(text, webJSDOMOld, webJSDOMNew, 1)),
			// `forge project upgrade` refreshes the lockfile itself; after
			// `forge fix` it is the reader's step.
			"jsdom ^27.4.0, whose parse5 is patched: refresh the lockfile (pnpm install) and commit it", ""
	}
	if jsdomDeclarationRE.MatchString(text) {
		return nil, "", "declares a jsdom below 27.4, whose parse5 GHSA-wp8c-jm64-5g84 affects: raise it to ^27.4.0, then refresh the lockfile"
	}
	return nil, "", ""
}
