package codemod

import (
	"strings"

	"github.com/reliant-labs/forge/internal/releasekey"
	"github.com/reliant-labs/forge/internal/templates"
)

// templatefix_jest_watchman.go — an Expo app's tests cannot pass by not
// running.
//
// Jest asks Watchman for the file list when Watchman is on the machine. One
// that answers with an error, or not at all, leaves Jest waiting on a promise
// that never settles: the process either hangs, or its event loop drains and
// it exits 0 having run no test, which `pnpm test` and the CI gate read as a
// pass. jest.config.cjs is the project's from birth, so this turns Watchman off
// in an existing one.

const (
	jestWatchmanTemplate = "react-native/jest.config.cjs.tmpl"
	jestWatchOff         = "\n  watch: false,\n"
)

func init() {
	registerTemplateFix(templateFix{
		name:    "jest-watchman-off",
		version: releasekey.Next,
		short:   "Stop an Expo app's tests passing when Watchman fails",
		long: `Set "watchman: false" in an Expo app's jest.config.cjs.

A Watchman that is installed but not answering makes Jest hang, or exit 0
without running a test, so "pnpm test" and "forge ci gate" report a pass.

A jest.config.cjs that still has the scaffold's "watch: false" gains the line.
Anything else is listed, with the edit to make. A config that already sets
"watchman" keeps what it says.`,
		candidates: frontendFileCandidates([]string{"react-native"}, "jest.config.cjs"),
		ready:      templateContains(templates.FrontendTemplates(), jestWatchmanTemplate, "watchman: false"),
		rewrite:    rewriteJestWatchman,
	})
}

func rewriteJestWatchman(_ string, src []byte) (out []byte, note, next string) {
	text := string(src)
	if strings.Contains(text, "watchman:") {
		return nil, "", ""
	}
	block := jestWatchmanBlock()
	if block == "" {
		return nil, "", ""
	}
	if strings.Count(text, jestWatchOff) != 1 {
		return nil, "", "lets Jest use Watchman, and a Watchman that is not answering makes it exit 0 without running a test: add \"watchman: false\" to the config"
	}
	return []byte(strings.Replace(text, jestWatchOff, jestWatchOff+block, 1)),
		"turn Watchman off, so a run that cannot list the tests is not a pass", ""
}

// jestWatchmanBlock is the block as the current scaffold writes it, so the fix
// and the scaffold cannot drift apart.
func jestWatchmanBlock() string {
	src, err := templates.FrontendTemplates().Get(jestWatchmanTemplate)
	if err != nil {
		return ""
	}
	_, after, found := strings.Cut(string(src), jestWatchOff)
	if !found {
		return ""
	}
	block, _, found := strings.Cut(after, "  maxWorkers:")
	if !found {
		return ""
	}
	return block
}
