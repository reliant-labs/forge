package codemod

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/reliant-labs/forge/internal/releasekey"
	"github.com/reliant-labs/forge/internal/templates"
)

// templatefix_workspace_vitest.go — a workspace Next.js app's tests reach the
// shared packages.
//
// On the shared-packages layout two things are true of the app's build that
// were not true of its tests. tsconfig.json points `@/components/ui/*` at
// packages/ui-web, and Vitest does not read tsconfig paths, so a test reaching
// a shared component failed with "Failed to resolve import". And pnpm links
// each packages/* member against its own copies of its dependencies, so once
// another member pins a different React, a shared hook or component rendered in
// a test gets a second one. vitest.config.ts is the project's from birth, so
// this adds what the scaffold now writes.

const (
	workspaceVitestTemplate = "nextjs/vitest.config.ts.tmpl"
	workspaceVitestPlaybook = "`forge skill load frontend-workspaces`"
	// workspaceUILibraryPath is where the app's tsconfig.json sends
	// `@/components/ui/*`.
	workspaceUILibraryPath = "packages/ui-web/src/components/ui"
	// workspaceVitestPeers ends the declaration the app's own dependencies are
	// read after.
	workspaceVitestPeers = "const webRuntimePeers: string[] = readRuntimePeers();\n"
)

func init() {
	registerTemplateFix(templateFix{
		name:    "workspace-vitest-shared-packages",
		version: releasekey.Next,
		short:   "Resolve the shared packages in a workspace project's Vitest config",
		long: `Alias @/components/ui to packages/ui-web, and resolve the app's own dependencies
from the app, in the vitest.config.ts of a workspace project's Next.js app.

The app's tsconfig.json redirects @/components/ui/* to the shared UI package,
and Vitest does not read tsconfig paths, so a test that renders a shared
component fails with "Failed to resolve import".

pnpm links each shared package against its own copies of its dependencies. When
another workspace member needs a different React (an Expo app pins one exactly),
a test that renders a shared hook or component holds two Reacts and fails with
"Cannot read properties of null (reading 'useContext')".

A vitest.config.ts whose alias block and dedupe entry are still the scaffold's
gains what the scaffold now writes. Anything else is listed, with the edit to
make.`,
		candidates: workspaceVitestCandidates,
		ready:      templateContains(templates.FrontendTemplates(), workspaceVitestTemplate, "appDependencies"),
		rewriteIn:  rewriteWorkspaceVitestConfig,
	})
}

// workspaceVitestCandidates is every Next.js app's vitest.config.ts, in a
// project with a shared UI package only.
func workspaceVitestCandidates(dir string) ([]string, error) {
	if _, err := os.Stat(filepath.Join(dir, "pnpm-workspace.yaml")); err != nil {
		return nil, nil
	}
	if _, err := os.Stat(filepath.Join(dir, "packages", "ui-web", "package.json")); err != nil {
		return nil, nil
	}
	return frontendFileCandidates([]string{"nextjs"}, "vitest.config.ts")(dir)
}

func rewriteWorkspaceVitestConfig(dir, rel string, src []byte) (out []byte, note, next string) {
	scaffold, current := workspaceVitestConfig(false), workspaceVitestConfig(true)
	if scaffold == "" || current == "" {
		return nil, "", ""
	}
	text := string(src)
	var notes, todo []string

	// A config that already names the shared package, or reads tsconfig paths
	// itself, resolves the import. Only an app whose tsconfig.json redirects it
	// has anything to mirror: one that keeps its components in its own src
	// resolves them through "@".
	tsconfig, err := os.ReadFile(filepath.Join(dir, filepath.Dir(filepath.FromSlash(rel)), "tsconfig.json"))
	if err == nil && strings.Contains(string(tsconfig), workspaceUILibraryPath) &&
		!strings.Contains(text, "packages/ui-web") && !strings.Contains(text, "tsconfigPaths") {
		old, fixed := workspaceVitestAlias(scaffold), workspaceVitestAlias(current)
		if old != "" && strings.Count(text, old) == 1 {
			text = strings.Replace(text, old, fixed, 1)
			notes = append(notes, "alias @/components/ui to packages/ui-web, as tsconfig.json does")
		} else {
			todo = append(todo, "alias @/components/ui to "+workspaceUILibraryPath+" in resolve.alias, ahead of \"@\": tsconfig.json redirects the import and Vitest does not read tsconfig paths")
		}
	}

	if !strings.Contains(text, "appDependencies") {
		oldDedupe, dedupe := workspaceVitestDedupe(scaffold), workspaceVitestDedupe(current)
		_, after, _ := strings.Cut(current, workspaceVitestPeers)
		preamble, _, found := strings.Cut(after, "\nexport default defineConfig(")
		if found && oldDedupe != "" && strings.Count(text, oldDedupe) == 1 && strings.Count(text, workspaceVitestPeers) == 1 {
			text = strings.Replace(text, workspaceVitestPeers, workspaceVitestPeers+preamble, 1)
			text = strings.Replace(text, oldDedupe, dedupe, 1)
			notes = append(notes, "resolve the app's own dependencies from the app, so packages/* cannot load a second React")
		} else {
			todo = append(todo, "add this app's package.json dependencies to resolve.dedupe, so packages/* cannot load a second React in a test (\"Cannot read properties of null (reading 'useContext')\")")
		}
	}

	if len(todo) > 0 {
		next = strings.Join(todo, "; ") + " (" + workspaceVitestPlaybook + ")"
	}
	if len(notes) > 0 {
		out = []byte(text)
	}
	return out, strings.Join(notes, "; "), next
}

// workspaceVitestConfig is the config as the current scaffold renders it, so
// the fix and the scaffold cannot drift apart.
func workspaceVitestConfig(workspaces bool) string {
	rendered, err := templates.FrontendTemplates().Render(workspaceVitestTemplate, templates.FrontendTemplateData{
		FrontendName: "web", Workspaces: workspaces,
	})
	if err != nil {
		return ""
	}
	return string(rendered)
}

// workspaceVitestAlias is a rendered config's resolve.alias block.
func workspaceVitestAlias(config string) string {
	const open, closing = "\n    alias: {\n", "\n    },\n"
	_, after, found := strings.Cut(config, open)
	if !found {
		return ""
	}
	body, _, found := strings.Cut(after, closing)
	if !found {
		return ""
	}
	return open + body + closing
}

// workspaceVitestDedupe is a rendered config's resolve.dedupe line.
func workspaceVitestDedupe(config string) string {
	const open = "\n    dedupe: "
	_, after, found := strings.Cut(config, open)
	if !found {
		return ""
	}
	line, _, found := strings.Cut(after, "\n")
	if !found {
		return ""
	}
	return open + line + "\n"
}
