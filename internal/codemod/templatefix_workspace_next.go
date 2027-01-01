package codemod

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"

	"github.com/reliant-labs/forge/internal/releasekey"
	"github.com/reliant-labs/forge/internal/templates"
)

// templatefix_workspace_next.go — one copy of React Query in a workspace
// Next.js app.
//
// pnpm links each packages/* member against its own copies of its
// dependencies. As soon as another member needs a different React than the
// Next app (an Expo app pins one exactly), packages/hooks holds a second
// @tanstack/react-query, and a hook from it reads a context the app's
// <QueryClientProvider> never wrote: "No QueryClient set", on a tree that
// typechecks. The scaffolded next.config.ts now resolves those libraries from
// the app; next.config.ts is the project's from birth, so this carries the
// same block to an existing one.

const (
	workspaceNextConfigTemplate = "nextjs/next.config.ts.tmpl"
	// workspaceNextBlockStart opens the block the template adds for a
	// workspace project, and workspaceNextReturn follows it.
	workspaceNextBlockStart = "\n    // packages/* is compiled as part of this app"
	workspaceNextReturn     = "\n    return config;\n  },\n"
	workspaceNextSignature  = "  webpack: (config) => {\n"
	workspaceNextPlaybook   = "`forge skill load frontend-workspaces`, \"One copy of React and React Query\""
)

func init() {
	registerTemplateFix(templateFix{
		name:    "workspace-next-single-react",
		version: releasekey.Next,
		short:   "Bundle one copy of React and React Query in a workspace project's Next.js app",
		long: `Resolve React, React Query and the other web-runtime peers from the app when
packages/* imports them, in a workspace project's Next.js next.config.ts.

pnpm links each shared package against its own copies of its dependencies. When
another workspace member needs a different React (an Expo app pins one exactly),
packages/hooks gets a second @tanstack/react-query, and a hook from it fails with
"No QueryClient set" although the project typechecks and may even build.

A next.config.ts whose webpack function still has the scaffold's shape gains the
block the scaffold now writes. Anything else is listed, with the edit to make.`,
		candidates: workspaceNextConfigCandidates,
		ready:      templateContains(templates.FrontendTemplates(), workspaceNextConfigTemplate, "sharedPackages"),
		rewrite:    rewriteWorkspaceNextConfig,
	})
}

// workspaceNextConfigCandidates is every Next.js app's next.config.ts, in a
// project on the shared-packages layout only.
func workspaceNextConfigCandidates(dir string) ([]string, error) {
	if _, err := os.Stat(filepath.Join(dir, "pnpm-workspace.yaml")); err != nil {
		return nil, nil
	}
	if _, err := os.Stat(filepath.Join(dir, "packages", "hooks", "package.json")); err != nil {
		return nil, nil
	}
	return frontendFileCandidates([]string{"nextjs"}, "next.config.ts")(dir)
}

func rewriteWorkspaceNextConfig(_ string, src []byte) (out []byte, note, next string) {
	text := string(src)
	if strings.Contains(text, "sharedPackages") || !strings.Contains(text, "nextConfig") {
		return nil, "", ""
	}
	block := workspaceNextBlock()
	if block == "" {
		return nil, "", ""
	}
	if bytes.Count(src, []byte(workspaceNextSignature)) != 1 ||
		bytes.Count(src, []byte(workspaceNextReturn)) != 1 ||
		!strings.Contains(text, "const appModules = nodeModulesChain();") {
		return nil, "", "bundles packages/* with the shared packages' own copies of React and React Query when another member pins a different React (\"No QueryClient set\"): resolve them from this app in the webpack function (" + workspaceNextPlaybook + ")"
	}
	text = strings.Replace(text, workspaceNextSignature, "  webpack: (config, { webpack }) => {\n", 1)
	text = strings.Replace(text, workspaceNextReturn, block+workspaceNextReturn, 1)
	return []byte(text), "resolve React, React Query and the runtime's other peers from this app when packages/* imports them", ""
}

// workspaceNextBlock is the block as the current scaffold renders it, so the
// fix and the scaffold cannot drift apart.
func workspaceNextBlock() string {
	rendered, err := templates.FrontendTemplates().Render(workspaceNextConfigTemplate, templates.FrontendTemplateData{
		FrontendName: "web", Output: "static", Workspaces: true,
	})
	if err != nil {
		return ""
	}
	_, after, found := strings.Cut(string(rendered), workspaceNextBlockStart)
	if !found {
		return ""
	}
	body, _, found := strings.Cut(after, workspaceNextReturn)
	if !found {
		return ""
	}
	return workspaceNextBlockStart + body
}
