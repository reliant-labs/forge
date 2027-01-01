package generator

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/reliant-labs/forge/internal/frontenddeps"
	"github.com/reliant-labs/forge/internal/templates"
)

// packages/core — the DOM-free logic every app in a pnpm-workspaces project
// shares. It holds pure functions and factories only: whatever has state (the
// event bus, the QueryClient, the status-colour registry, a React context)
// is created by the app, in its own src/lib, from what core exports. An app
// keeps importing "@/lib/…"; those modules are thin facades over core.
//
// Only scaffolding a frontend writes it, never `forge generate`: a member
// that appears in an existing workspace without being in pnpm-lock.yaml makes
// `pnpm install --frozen-lockfile` fail, so a project that never asked for a
// new app must not grow one. An app consumes core only when its own
// package.json depends on it.

// corePackageRel is the package's directory below the project root.
const corePackageRel = "packages/core"

// coreModule is one module of packages/core. Where an app file can be the
// module as it stands, both render from the same shared frontend template, so
// they cannot drift; the factories, which take what the app file imports, live
// under frontend/core/.
type coreModule struct {
	name     string // "format": exported as ./format from src/format.ts
	template string // below the frontend template category
}

func coreModules() []coreModule {
	return []coreModule{
		{name: "event-bus", template: "shared/src/lib/events.ts.tmpl"},
		{name: "event-hooks", template: "core/event-hooks.ts"},
		{name: "format", template: "shared/src/lib/format-utils.ts.tmpl"},
		{name: "query-key", template: "shared/src/lib/query-client.ts.tmpl"},
		{name: "query-policy", template: "core/query-policy.ts"},
	}
}

// coreFacadeTemplates are the shared templates whose app render imports from
// packages/core when the app depends on it.
var coreFacadeTemplates = map[string]bool{
	"shared/src/lib/events.ts.tmpl":       true,
	"shared/src/lib/format-utils.ts.tmpl": true,
	"shared/src/lib/query-client.ts.tmpl": true,
	"shared/src/lib/use-event.ts.tmpl":    true,
}

func (m coreModule) rel() string { return "src/" + m.name + ".ts" }

func (m coreModule) render(layout FrontendWorkspaceLayout) ([]byte, error) {
	return templates.FrontendTemplates().Render(m.template, templates.FrontendTemplateData{
		CorePackage: layout.CorePackage,
		CoreModule:  m.name,
	})
}

// renderFrontendTreeFile renders one file of a frontend's template tree. The
// facades over packages/core add a package import whose place depends on the
// project's npm scope, so their import block is sorted after rendering. Every
// other file, and every render without core, is the template's bytes.
func renderFrontendTreeFile(templatePath string, data templates.FrontendTemplateData) ([]byte, error) {
	content, err := templates.FrontendTemplates().Render(templatePath, data)
	if err != nil {
		return nil, err
	}
	if data.CorePackage != "" && coreFacadeTemplates[templatePath] {
		content = templates.CanonicalTSImportOrder(content)
	}
	return content, nil
}

// writeCorePackage writes packages/core, each file only if missing. A project
// whose layout cannot take it (see corePackageBlocker) is left untouched and
// told why; the frontend being scaffolded then keeps its own copies under
// src/lib, as every frontend did before core.
func writeCorePackage(projectDir string, layout FrontendWorkspaceLayout) error {
	if reason := corePackageBlocker(projectDir, layout); reason != "" {
		fmt.Printf("ℹ️  %s is not used: %s. A new frontend keeps its own copies under src/lib.\n", corePackageRel, reason)
		return nil
	}
	dir := filepath.Join(projectDir, filepath.FromSlash(corePackageRel))
	if err := os.MkdirAll(filepath.Join(dir, "src"), 0o755); err != nil {
		return fmt.Errorf("create %s: %w", corePackageRel, err)
	}

	var exports []string
	for _, m := range coreModules() {
		exports = append(exports, fmt.Sprintf("    %q: %q", "./"+m.name, "./"+m.rel()))
		content, err := m.render(layout)
		if err != nil {
			return fmt.Errorf("render %s/%s: %w", corePackageRel, m.rel(), err)
		}
		if err := writeIfMissing(filepath.Join(dir, filepath.FromSlash(m.rel())), string(content)); err != nil {
			return err
		}
	}

	pkg := fmt.Sprintf(`{
  "name": "%s",
  "version": "0.0.0",
  "private": true,
  "type": "module",
  "prettier": {
    "printWidth": 100
  },
  "exports": {
%s
  },
  "scripts": {
    "typecheck": "tsc --noEmit"
  },
  "devDependencies": {
    "@types/react": "^19.1.0",
    "typescript": "^5.8.0"
  }
}
`, layout.CorePackage, strings.Join(exports, ",\n"))
	if err := writeIfMissing(filepath.Join(dir, "package.json"), pkg); err != nil {
		return err
	}
	if err := writeIfMissing(filepath.Join(dir, "tsconfig.json"), coreTSConfig); err != nil {
		return err
	}
	return writeIfMissing(filepath.Join(dir, "README.md"), coreREADME(layout))
}

const coreTSConfig = `{
  "compilerOptions": {
    "target": "ES2022",
    "module": "ESNext",
    "moduleResolution": "bundler",
    "lib": ["ES2022"],
    "types": [],
    "strict": true,
    "noEmit": true,
    "noUncheckedIndexedAccess": true,
    "skipLibCheck": true,
    "forceConsistentCasingInFileNames": true,
    "isolatedModules": true
  },
  "include": ["src/**/*.ts"]
}
`

func coreREADME(layout FrontendWorkspaceLayout) string {
	return fmt.Sprintf("# %[1]s\n\n"+
		"Logic every app in this workspace shares, with no DOM: it runs in a\n"+
		"browser, in React Native and in Node.\n\n"+
		"It holds pure functions and factories, never state. An app creates its\n"+
		"own instances in its `src/lib/` and keeps importing them from `@/lib/…`.\n\n"+
		"Import a module by its subpath (`%[1]s/format`); there is no barrel, so an\n"+
		"app bundles only what it names. These files are yours to edit.\n", layout.CorePackage)
}

// consumableCorePackage is the package a frontend scaffolded now depends on:
// layout.CorePackage when packages/core is present and offers every module
// the templates import, else "".
func consumableCorePackage(projectDir string, layout FrontendWorkspaceLayout) string {
	manifest := filepath.Join(projectDir, filepath.FromSlash(corePackageRel), "package.json")
	if _, err := os.Stat(manifest); err != nil || corePackageBlocker(projectDir, layout) != "" {
		return ""
	}
	return layout.CorePackage
}

// corePackageBlocker says why packages/core cannot be used in this project,
// or "" when it can (present and complete, or absent and writable). Nothing
// that is already there is ever edited to remove the reason: a packages/core
// of the project's own is a normal thing to have.
func corePackageBlocker(projectDir string, layout FrontendWorkspaceLayout) string {
	if !frontenddeps.PnpmWorkspaceIncludes(projectDir, corePackageRel) {
		return "pnpm-workspace.yaml does not list it (add \"packages/*\")"
	}
	dir := filepath.Join(projectDir, filepath.FromSlash(corePackageRel))
	body, err := os.ReadFile(filepath.Join(dir, "package.json"))
	if os.IsNotExist(err) {
		if entries, readErr := os.ReadDir(dir); readErr == nil && len(entries) > 0 {
			return "the directory holds files but no package.json"
		}
		if other := packageNamed(projectDir, layout.CorePackage); other != "" {
			return other + " is already named " + layout.CorePackage
		}
		return ""
	}
	if err != nil {
		return "its package.json cannot be read"
	}
	var manifest struct {
		Name    string                     `json:"name"`
		Exports map[string]json.RawMessage `json:"exports"`
	}
	if json.Unmarshal(body, &manifest) != nil {
		return "its package.json is not valid JSON"
	}
	if manifest.Name != layout.CorePackage {
		return fmt.Sprintf("it is named %q, not %q", manifest.Name, layout.CorePackage)
	}
	var missing []string
	for _, m := range coreModules() {
		if _, ok := manifest.Exports["./"+m.name]; !ok {
			missing = append(missing, "./"+m.name)
		}
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		return "its package.json exports no " + strings.Join(missing, ", ")
	}
	return ""
}

// packageNamed returns the packages/<dir> whose package.json is named name.
func packageNamed(projectDir, name string) string {
	matches, err := filepath.Glob(filepath.Join(projectDir, "packages", "*", "package.json"))
	if err != nil {
		return ""
	}
	for _, path := range matches {
		if frontendManifestName(path) == name {
			return "packages/" + filepath.Base(filepath.Dir(path))
		}
	}
	return ""
}

func frontendManifestName(path string) string {
	var manifest struct {
		Name string `json:"name"`
	}
	body, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(body, &manifest) != nil {
		return ""
	}
	return manifest.Name
}

// frontendDependsOn reports whether the package.json in feDir declares name.
func frontendDependsOn(feDir, name string) bool {
	var manifest struct {
		Dependencies    map[string]string `json:"dependencies"`
		DevDependencies map[string]string `json:"devDependencies"`
	}
	body, err := os.ReadFile(filepath.Join(feDir, "package.json"))
	if err != nil || json.Unmarshal(body, &manifest) != nil {
		return false
	}
	return manifest.Dependencies[name] != "" || manifest.DevDependencies[name] != ""
}

// coreAdvisoryFiles are the upgrade advisory rows for packages/core, so a
// change to shared logic reaches a project that already has the package. A
// packages/core that is not forge's (another name) gets none.
func coreAdvisoryFiles(projectDir string, layout FrontendWorkspaceLayout) []AdvisoryFile {
	dir := filepath.Join(projectDir, filepath.FromSlash(corePackageRel))
	if frontendManifestName(filepath.Join(dir, "package.json")) != layout.CorePackage {
		return nil
	}
	var rows []AdvisoryFile
	for _, m := range coreModules() {
		rows = append(rows, AdvisoryFile{
			Path:     filepath.Join(filepath.FromSlash(corePackageRel), filepath.FromSlash(m.rel())),
			Render:   func() ([]byte, error) { return m.render(layout) },
			Template: templates.FrontendTemplates().SourcePath(m.template),
		})
	}
	return rows
}
