package generator

import (
	"encoding/json"
	"fmt"
	"io/fs"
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

// seededFile is one file of a shared package forge seeds, rendered from a
// frontend template. A module of packages/core whose app file can be the
// module as it stands renders from that same shared template, so the two
// cannot drift; everything else lives under frontend/core/.
type seededFile struct {
	rel      string // below the package directory
	template string // below the frontend template category
	data     templates.FrontendTemplateData
}

func (f seededFile) render() ([]byte, error) {
	return templates.FrontendTemplates().Render(f.template, f.data)
}

// coreModules is what packages/core exports: "./format" is src/format.ts.
func coreModules() map[string]string {
	return map[string]string{
		"event-bus":    "shared/src/lib/events.ts.tmpl",
		"event-hooks":  "core/package/event-hooks.ts",
		"format":       "shared/src/lib/format-utils.ts.tmpl",
		"query-key":    "shared/src/lib/query-client.ts.tmpl",
		"query-policy": "core/package/query-policy.ts",
	}
}

// coreModuleNames is coreModules' keys, sorted.
func coreModuleNames() []string {
	names := make([]string, 0, len(coreModules()))
	for name := range coreModules() {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// coreFiles is everything forge seeds packages/core with.
func coreFiles(layout FrontendWorkspaceLayout) []seededFile {
	data := templates.FrontendTemplateData{CorePackage: layout.CorePackage}
	var files []seededFile
	for _, rel := range []string{"package.json.tmpl", "tsconfig.json", "portable-globals.d.ts", "portable-guard.ts", "README.md.tmpl"} {
		files = append(files, seededFile{rel: strings.TrimSuffix(rel, ".tmpl"), template: "core/package/" + rel, data: data})
	}
	for _, name := range coreModuleNames() {
		data := data
		data.CoreModule = name
		files = append(files, seededFile{rel: "src/" + name + ".ts", template: coreModules()[name], data: data})
	}
	return files
}

// coreFacadeTemplates are the shared templates whose app render imports from
// packages/core when the app depends on it.
var coreFacadeTemplates = map[string]bool{
	"shared/src/lib/events.ts.tmpl":       true,
	"shared/src/lib/format-utils.ts.tmpl": true,
	"shared/src/lib/query-client.ts.tmpl": true,
	"shared/src/lib/use-event.ts.tmpl":    true,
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

// writePackageFiles writes each file that is missing under dir.
func writePackageFiles(dir string, files []seededFile) error {
	for _, f := range files {
		content, err := f.render()
		if err != nil {
			return fmt.Errorf("render %s: %w", f.rel, err)
		}
		dest := filepath.Join(dir, filepath.FromSlash(f.rel))
		if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
			return err
		}
		if err := writeIfMissing(dest, string(content)); err != nil {
			return err
		}
	}
	return nil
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
	return writePackageFiles(filepath.Join(projectDir, filepath.FromSlash(corePackageRel)), coreFiles(layout))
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
		if holdsOtherFiles(dir, coreFiles(layout)) {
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
	for _, name := range coreModuleNames() {
		if _, ok := manifest.Exports["./"+name]; !ok {
			missing = append(missing, "./"+name)
		}
	}
	if len(missing) > 0 {
		return "its package.json exports no " + strings.Join(missing, ", ")
	}
	return ""
}

// holdsOtherFiles reports whether dir holds a file that is not one of files.
// Some of packages/core without its package.json is an adoption done one
// `--force` at a time, and the rest still has to be offered.
func holdsOtherFiles(dir string, files []seededFile) bool {
	seeded := map[string]bool{}
	for _, f := range files {
		seeded[f.rel] = true
	}
	other := false
	// A directory that is not there holds nothing.
	_ = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || strings.HasPrefix(d.Name(), ".") {
			return nil
		}
		if rel, relErr := filepath.Rel(dir, path); relErr != nil || !seeded[filepath.ToSlash(rel)] {
			other = true
			return filepath.SkipAll
		}
		return nil
	})
	return other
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

// sharedPackageAdvisoryFiles are the upgrade advisory rows for the shared
// packages, which is how an existing workspace project learns of, and adopts,
// what a newer forge puts in them:
//
//   - packages/core: every file, whether the project has the package (as
//     forge's) or could take it. A packages/core of the project's own, or a
//     root that does not list it, gets no row.
//   - packages/hooks: the DOM-free typecheck (tsconfig.json and the two
//     portable-* files), for a hooks package under the name forge gives it.
func sharedPackageAdvisoryFiles(projectDir string, layout FrontendWorkspaceLayout, hasFrontends bool) []AdvisoryFile {
	var rows []AdvisoryFile
	add := func(pkgRel string, files []seededFile) {
		for _, f := range files {
			rows = append(rows, AdvisoryFile{
				Path:     filepath.Join(filepath.FromSlash(pkgRel), filepath.FromSlash(f.rel)),
				Render:   f.render,
				Template: templates.FrontendTemplates().SourcePath(f.template),
			})
		}
	}
	if hasFrontends && corePackageBlocker(projectDir, layout) == "" {
		add(corePackageRel, coreFiles(layout))
	}
	hooks := filepath.Join(projectDir, "packages", "hooks", "package.json")
	if frontendManifestName(hooks) == layout.HooksPackage {
		add("packages/hooks", hooksTypecheckFiles())
	}
	return rows
}

// hooksTypecheckFiles is packages/hooks' DOM-free typecheck: its own
// tsconfig.json, and the globals and guard packages/core has too.
func hooksTypecheckFiles() []seededFile {
	return []seededFile{
		{rel: "tsconfig.json", template: "core/hooks/tsconfig.json"},
		{rel: "portable-globals.d.ts", template: "core/package/portable-globals.d.ts"},
		{rel: "portable-guard.ts", template: "core/package/portable-guard.ts"},
	}
}

// PortablePackages lists the packages/<dir> (slash-separated, relative to
// projectDir) whose typecheck forge set up to refuse browser-only globals:
// those whose tsconfig.json includes portable-guard.ts. `forge lint`
// typechecks them; a package from before the check is not on the list.
func PortablePackages(projectDir string) []string {
	matches, err := filepath.Glob(filepath.Join(projectDir, "packages", "*", "tsconfig.json"))
	if err != nil {
		return nil
	}
	var out []string
	for _, path := range matches {
		dir := filepath.Dir(path)
		body, err := os.ReadFile(path)
		if err != nil || !strings.Contains(string(body), `"portable-guard.ts"`) {
			continue
		}
		if _, err := os.Stat(filepath.Join(dir, "package.json")); err != nil {
			continue
		}
		out = append(out, "packages/"+filepath.Base(dir))
	}
	return out
}
