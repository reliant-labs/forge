package generator

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"

	"github.com/reliant-labs/forge/internal/config"
	"github.com/reliant-labs/forge/internal/templates"
)

// SharedImports names the workspace packages that hold the TypeScript a
// frontend otherwise keeps under its own src/. The zero value is the
// per-frontend layout, where every module is app-local.
//
// The page, dashboard-tile and mock templates name a protobuf module as
// "@/gen/…" and a service's hooks as "@/hooks/<svc>-hooks_gen". In the
// pnpm-workspaces layout neither directory exists: buf and the hooks
// generator write to packages/api and packages/hooks, so a render that kept
// those specifiers fails `next build` with "Module not found".
type SharedImports struct {
	// API is the package exporting the protobuf-es modules ("@shop/api").
	API string
	// Hooks is the package exporting the service hooks ("@shop/hooks").
	Hooks string
}

// SharedImportsFor is the SharedImports of the frontend in feDir. A package is
// named only when the layout has it AND the frontend's package.json depends on
// it: a project that adopted the layout after its frontend was scaffolded
// declares neither, and its app-local modules are still the ones that resolve.
func SharedImportsFor(cfg *config.ProjectConfig, feDir string) SharedImports {
	if !cfg.IsFrontendWorkspacesEnabled() {
		return SharedImports{}
	}
	var manifest struct {
		Dependencies    map[string]string `json:"dependencies"`
		DevDependencies map[string]string `json:"devDependencies"`
	}
	body, err := os.ReadFile(filepath.Join(feDir, "package.json"))
	if err != nil || json.Unmarshal(body, &manifest) != nil {
		return SharedImports{}
	}
	layout := NewFrontendWorkspaceLayout(cfg.Name)
	declared := func(name string) string {
		if manifest.Dependencies[name] == "" && manifest.DevDependencies[name] == "" {
			return ""
		}
		return name
	}
	return SharedImports{API: declared(layout.APIPackage), Hooks: declared(layout.HooksPackage)}
}

// serviceHooksSpecifier matches a generated service-hooks module only: the
// other modules under @/hooks (use-query-resource, use-join) are the
// frontend's own in both layouts.
var serviceHooksSpecifier = regexp.MustCompile(`"@/hooks/([a-z0-9-]+-hooks_gen)"`)

// Repoint rewrites src's app-local generated-module specifiers to the shared
// packages. A changed file is re-sorted, because a package specifier belongs
// to a different import group than an "@/" one.
func (s SharedImports) Repoint(src []byte) []byte {
	out := src
	if s.API != "" {
		out = bytes.ReplaceAll(out, []byte(`"@/gen/`), []byte(`"`+s.API+`/`))
	}
	if s.Hooks != "" {
		out = serviceHooksSpecifier.ReplaceAll(out, []byte(`"`+s.Hooks+`/generated/${1}"`))
	}
	if bytes.Equal(out, src) {
		return src
	}
	return templates.CanonicalTSImportOrder(out)
}
