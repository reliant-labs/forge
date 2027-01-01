package codemod

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/reliant-labs/forge/internal/releasekey"
	"github.com/reliant-labs/forge/internal/templates"
)

// templatefix_workspace_jest.go — Jest loads a workspace project's generated
// clients.
//
// protoc-gen-es runs with import_extension=.js, so packages/api's files import
// each other as "./x_pb.js" while only x_pb.ts exists. metro.config.js already
// handles that; Jest did not, so every Expo test that reached the generated
// clients through packages/hooks failed with "Cannot find module".
// jest.config.cjs is the project's from birth, so this adds the mapping the
// scaffold now writes.

const (
	workspaceJestTemplate = "react-native/jest.config.cjs.tmpl"
	workspaceJestAnchor   = "\n  transformIgnorePatterns,\n"
	workspaceJestPlaybook = "`forge skill load frontend-workspaces`"
)

func init() {
	registerTemplateFix(templateFix{
		name:    "workspace-jest-generated-imports",
		version: releasekey.Next,
		short:   "Let Jest load the generated clients in a workspace project's Expo app",
		long: `Map the generated clients' "./x_pb.js" imports to their .ts sources in the
jest.config.cjs of a workspace project's Expo app.

packages/api is generated with .js import specifiers, which TypeScript and Metro
resolve to the .ts file and Jest does not: a test that reaches a generated client
through packages/hooks fails with "Cannot find module '.../x_pb.js'".

A jest.config.cjs that still has the scaffold's shape gains the moduleNameMapper
the scaffold now writes. Anything else is listed, with the edit to make.`,
		candidates: workspaceJestCandidates,
		ready:      templateContains(templates.FrontendTemplates(), workspaceJestTemplate, "moduleNameMapper"),
		rewrite:    rewriteWorkspaceJestConfig,
	})
}

// workspaceJestCandidates is every Expo app's jest.config.cjs, in a project
// with a shared clients package only.
func workspaceJestCandidates(dir string) ([]string, error) {
	if _, err := os.Stat(filepath.Join(dir, "pnpm-workspace.yaml")); err != nil {
		return nil, nil
	}
	if _, err := os.Stat(filepath.Join(dir, "packages", "api", "package.json")); err != nil {
		return nil, nil
	}
	return frontendFileCandidates([]string{"react-native"}, "jest.config.cjs")(dir)
}

func rewriteWorkspaceJestConfig(_ string, src []byte) (out []byte, note, next string) {
	text := string(src)
	// A config that already maps .js specifiers, or resolves modules itself,
	// has made its own choice.
	if strings.Contains(text, `\\.js$`) || strings.Contains(text, "resolver:") {
		return nil, "", ""
	}
	block := workspaceJestBlock()
	if block == "" {
		return nil, "", ""
	}
	if strings.Contains(text, "moduleNameMapper") || !strings.Contains(text, `preset: "jest-expo"`) ||
		strings.Count(text, workspaceJestAnchor) != 1 {
		return nil, "", "tests that reach packages/api fail with \"Cannot find module '.../x_pb.js'\", because its files import each other with .js specifiers that only Jest cannot resolve: add \"^(\\\\.{1,2}/.*_pb)\\\\.js$\": \"$1\" to moduleNameMapper (" + workspaceJestPlaybook + ")"
	}
	return []byte(strings.Replace(text, workspaceJestAnchor, workspaceJestAnchor+block, 1)),
		"resolve the generated clients' .js imports to their .ts sources", ""
}

// workspaceJestBlock is the block as the current scaffold renders it, so the
// fix and the scaffold cannot drift apart.
func workspaceJestBlock() string {
	rendered, err := templates.FrontendTemplates().Render(workspaceJestTemplate, templates.FrontendTemplateData{
		FrontendName: "mobile", Workspaces: true,
	})
	if err != nil {
		return ""
	}
	_, after, found := strings.Cut(string(rendered), workspaceJestAnchor)
	if !found {
		return ""
	}
	block, _, found := strings.Cut(after, "  testMatch:")
	if !found {
		return ""
	}
	return block
}
