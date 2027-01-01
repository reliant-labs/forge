package generator

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/reliant-labs/forge/internal/config"
	"github.com/reliant-labs/forge/internal/templates"
)

// scaffoldCoreWorkspace is what scaffolding a frontend into a workspace does.
func scaffoldCoreWorkspace(t *testing.T, dir, name, kind string) {
	t.Helper()
	if err := WriteFrontendWorkspaceFilesForFrontend(dir, "demo", true, false); err != nil {
		t.Fatal(err)
	}
	if err := GenerateFrontendFilesWithOptions(dir, "example.com/demo", "demo", name, 8080, kind, FrontendGenOptions{Workspaces: true}); err != nil {
		t.Fatal(err)
	}
}

func appFile(t *testing.T, dir, app, rel string) string {
	t.Helper()
	return mustRead(t, filepath.Join(dir, "frontends", app, filepath.FromSlash(rel)))
}

// assertSelfContained is an app that does not consume packages/core.
func assertSelfContained(t *testing.T, dir, app string) {
	t.Helper()
	for _, rel := range []string{"package.json", "src/lib/events.ts", "src/lib/use-event.ts", "src/lib/format-utils.ts", "src/lib/query-client.ts"} {
		if body := appFile(t, dir, app, rel); strings.Contains(body, "@demo/core") {
			t.Errorf("%s/%s must not depend on packages/core:\n%s", app, rel, body)
		}
	}
	if body := appFile(t, dir, app, "src/lib/format-utils.ts"); !strings.Contains(body, "export function formatValue(") {
		t.Errorf("%s/src/lib/format-utils.ts lost its formatters", app)
	}
}

func TestFrontendCore_EveryWorkspaceAppKindConsumesIt(t *testing.T) {
	dir := t.TempDir()
	apps := map[string]string{"web": "", "admin": "vite-spa", "mobile": "mobile"}
	for name, kind := range apps {
		scaffoldCoreWorkspace(t, dir, name, kind)
	}

	manifest := mustRead(t, filepath.Join(dir, "packages", "core", "package.json"))
	for _, want := range []string{`"name": "@demo/core"`, `"private": true`, `"./format": "./src/format.ts"`, `"./query-key": "./src/query-key.ts"`} {
		if !strings.Contains(manifest, want) {
			t.Errorf("packages/core/package.json lacks %s:\n%s", want, manifest)
		}
	}
	for _, name := range coreModuleNames() {
		rel := "src/" + name + ".ts"
		if !strings.Contains(manifest, `"./`+name+`": "./`+rel+`"`) {
			t.Errorf("packages/core/package.json does not export ./%s", name)
		}
		body := mustRead(t, filepath.Join(dir, "packages", "core", filepath.FromSlash(rel)))
		if strings.Contains(body, "{{") {
			t.Errorf("packages/core/%s was not rendered:\n%s", rel, body)
		}
		// A module may import its siblings and React's types, nothing else:
		// a value import could bring a second copy of a library into an app.
		for _, line := range strings.Split(body, "\n") {
			if strings.HasPrefix(line, "import ") && !strings.HasPrefix(line, "import type ") && !strings.Contains(line, `from "./`) {
				t.Errorf("packages/core/%s imports a library: %s", rel, line)
			}
		}
	}

	for name := range apps {
		if !strings.Contains(appFile(t, dir, name, "package.json"), `"@demo/core": "workspace:*"`) {
			t.Errorf("%s does not depend on @demo/core", name)
		}
		format := appFile(t, dir, name, "src/lib/format-utils.ts")
		for _, want := range []string{`export * from "@demo/core/format";`, `export const { registerStatusVariants, enumBadgeVariant } = createStatusVariants();`} {
			if !strings.Contains(format, want) {
				t.Errorf("%s format-utils lacks %s:\n%s", name, want, format)
			}
		}
		// The state stays in the app: its EventMap seam and bus singleton,
		// its React context and its QueryClient.
		events := appFile(t, dir, name, "src/lib/events.ts")
		for _, want := range []string{`export interface EventMap {`, `export class EventBus extends CoreEventBus<EventMap> {}`, `let _bus: EventBus | null = null;`, `export function emitToast(`} {
			if !strings.Contains(events, want) {
				t.Errorf("%s events lacks %s", name, want)
			}
		}
		if hooks := appFile(t, dir, name, "src/lib/use-event.ts"); !strings.Contains(hooks, "createEventHooks<EventMap, EventBus>({") {
			t.Errorf("%s use-event does not bind its own hooks:\n%s", name, hooks)
		}
		client := appFile(t, dir, name, "src/lib/query-client.ts")
		for _, want := range []string{`export { bigintSafeHashKey, bigintSafeReplacer } from "@demo/core/query-key";`, `createQueryPolicy({ Code, ConnectError, normalizeError, onToast: emitToast })`, `export const queryClient = new QueryClient(`} {
			if !strings.Contains(client, want) {
				t.Errorf("%s query-client lacks %s", name, want)
			}
		}
		if strings.Contains(client, "function bigintSafeReplacer") {
			t.Errorf("%s query-client still carries its own hasher", name)
		}
	}
}

// Without a workspace there is no packages/core, and the app files are the
// self-contained render of the same templates.
func TestFrontendCore_NonWorkspaceProjectIsSelfContained(t *testing.T) {
	dir := t.TempDir()
	if err := WriteFrontendWorkspaceFilesForFrontend(dir, "demo", false, false); err != nil {
		t.Fatal(err)
	}
	if err := GenerateFrontendFilesWithOptions(dir, "example.com/demo", "demo", "web", 8080, "", FrontendGenOptions{}); err != nil {
		t.Fatal(err)
	}
	assertSelfContained(t, dir, "web")
	if _, err := os.Stat(filepath.Join(dir, "packages")); !os.IsNotExist(err) {
		t.Errorf("a non-workspace project grew packages/: %v", err)
	}
}

// `forge generate` on a workspace project from before packages/core must not
// add a member: the lockfile would not record it, and a frozen install fails.
func TestFrontendCore_GenerateDoesNotAddThePackage(t *testing.T) {
	dir := t.TempDir()
	if err := WriteFrontendWorkspaceFiles(dir, "demo", true); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "packages", "core")); !os.IsNotExist(err) {
		t.Errorf("the generate path wrote packages/core: %v", err)
	}
}

func TestFrontendCore_EditsSurviveTheNextScaffold(t *testing.T) {
	dir := t.TempDir()
	scaffoldCoreWorkspace(t, dir, "web", "")
	mine := filepath.Join(dir, "packages", "core", "src", "format.ts")
	edited := mustRead(t, mine) + "\nexport const mine = 1;\n"
	if err := os.WriteFile(mine, []byte(edited), 0o644); err != nil {
		t.Fatal(err)
	}
	scaffoldCoreWorkspace(t, dir, "mobile", "mobile")
	if got := mustRead(t, mine); got != edited {
		t.Error("scaffolding another app rewrote an edited packages/core file")
	}
}

// A project's own packages/core, its own @demo/core elsewhere, or a root that
// does not list the member: forge writes nothing there, and the new app keeps
// its own copies instead of depending on something that will not resolve.
func TestFrontendCore_LeavesWhatIsAlreadyThere(t *testing.T) {
	for name, files := range map[string]map[string]string{
		"an unrelated packages/core":   {"packages/core/package.json": `{"name":"@acme/billing-core"}`},
		"same name, other exports":     {"packages/core/package.json": `{"name":"@demo/core","exports":{".":"./index.ts"}}`},
		"a directory with no manifest": {"packages/core/main.go": "package core\n"},
		"the name is taken":            {"packages/domain/package.json": `{"name":"@demo/core"}`},
		"the root does not list it":    {"pnpm-workspace.yaml": "packages:\n  - \"frontends/*\"\n  - \"packages/api\"\n  - \"packages/hooks\"\n  - \"packages/ui-web\"\n"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			for rel, body := range files {
				path := filepath.Join(dir, filepath.FromSlash(rel))
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			scaffoldCoreWorkspace(t, dir, "web", "")
			assertSelfContained(t, dir, "web")
			for rel, body := range files {
				if got := mustRead(t, filepath.Join(dir, filepath.FromSlash(rel))); got != body {
					t.Errorf("%s was rewritten:\n%s", rel, got)
				}
			}
			if _, err := os.Stat(filepath.Join(dir, "packages", "core", "src", "format.ts")); !os.IsNotExist(err) {
				t.Errorf("forge wrote into a packages/core it does not own: %v", err)
			}
		})
	}
}

// The advisory lane renders each app's files in the shape the app declares:
// silent on a fresh workspace, and an app from before core is not told to
// import a package it does not depend on.
func TestFrontendCore_AdvisoriesFollowTheAppsDependency(t *testing.T) {
	dir := t.TempDir()
	scaffoldCoreWorkspace(t, dir, "web", "")
	old := filepath.Join(dir, "frontends", "old")
	if err := os.MkdirAll(filepath.Join(old, "src", "lib"), 0o755); err != nil {
		t.Fatal(err)
	}
	standalone, err := templates.FrontendTemplates().Render("shared/src/lib/format-utils.ts.tmpl", templates.FrontendTemplateData{})
	if err != nil {
		t.Fatal(err)
	}
	for rel, body := range map[string][]byte{"package.json": []byte(`{"name":"old"}`), "src/lib/format-utils.ts": standalone} {
		if err := os.WriteFile(filepath.Join(old, filepath.FromSlash(rel)), body, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	base := config.ProjectConfig{Name: "demo", ModulePath: "example.com/demo"}
	for _, name := range []string{"web", "old"} {
		base.Frontends = append(base.Frontends, config.FrontendConfig{Name: name, Type: "nextjs", Output: config.FrontendOutputScaffoldDefault}.WithDir(filepath.Join("frontends", name)))
	}
	cfg := base.WithFrontendWorkspaces(true)

	results := inspect(t, dir, &cfg, ForceNone(), true)
	for _, path := range []string{
		"frontends/web/src/lib/format-utils.ts", "frontends/web/src/lib/query-client.ts",
		"frontends/web/src/lib/events.ts", "frontends/web/src/lib/use-event.ts",
		"frontends/old/src/lib/format-utils.ts", "packages/core/src/format.ts", "packages/core/src/query-key.ts",
		"packages/core/src/event-bus.ts", "packages/core/src/query-policy.ts",
	} {
		r, ok := results[filepath.FromSlash(path)]
		switch {
		case !ok:
			t.Errorf("%s has no advisory row", path)
		case r.Behind():
			t.Errorf("%s reported %s (+%d/-%d)\n%s", path, r.Status, r.Missing, r.Local, r.Diff)
		}
	}
}

// The DOM-free typecheck is three files that only work together, so they are
// written with a tsconfig.json that is new and never beside a project's own.
func TestFrontendCore_HooksTypecheckComesWithANewTSConfigOnly(t *testing.T) {
	for name, own := range map[string]bool{"a new package": false, "a project's own tsconfig": true} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			const mine = `{"compilerOptions":{"lib":["ES2022","DOM"]}}`
			hooks := filepath.Join(dir, "packages", "hooks")
			if own {
				if err := os.MkdirAll(hooks, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(hooks, "tsconfig.json"), []byte(mine), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if err := WriteFrontendWorkspaceFiles(dir, "demo", true); err != nil {
				t.Fatal(err)
			}
			for _, rel := range []string{"portable-globals.d.ts", "portable-guard.ts"} {
				_, err := os.Stat(filepath.Join(hooks, rel))
				if own != os.IsNotExist(err) {
					t.Errorf("packages/hooks/%s: exists = %v, want %v", rel, err == nil, !own)
				}
			}
			if own {
				if got := mustRead(t, filepath.Join(hooks, "tsconfig.json")); got != mine {
					t.Errorf("the project's tsconfig.json was rewritten:\n%s", got)
				}
			}
		})
	}
}

// Only a package whose tsconfig includes the guard is typechecked by
// `forge lint`, so a workspace from before the check gains no new gate.
func TestPortablePackages(t *testing.T) {
	dir := t.TempDir()
	scaffoldCoreWorkspace(t, dir, "web", "")
	if got, want := strings.Join(PortablePackages(dir), " "), "packages/core packages/hooks"; got != want {
		t.Errorf("fresh workspace: %q, want %q", got, want)
	}
	tsconfig := filepath.Join(dir, "packages", "hooks", "tsconfig.json")
	if err := os.WriteFile(tsconfig, []byte(WorkspaceHooksWebWorkerTSConfig()), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, want := strings.Join(PortablePackages(dir), " "), "packages/core"; got != want {
		t.Errorf("with the earlier hooks tsconfig: %q, want %q", got, want)
	}
}

// How an existing workspace learns of the shared packages: every file of
// packages/core it could take and the hooks typecheck it has not got are
// listed as absent, and none of them is written without being asked for.
func TestFrontendCore_AdvisoriesOfferThePackagesToAnEarlierWorkspace(t *testing.T) {
	dir := t.TempDir()
	scaffoldCoreWorkspace(t, dir, "web", "")
	if err := os.RemoveAll(filepath.Join(dir, "packages", "core")); err != nil {
		t.Fatal(err)
	}
	hooks := filepath.Join(dir, "packages", "hooks")
	if err := os.WriteFile(filepath.Join(hooks, "tsconfig.json"), []byte(WorkspaceHooksWebWorkerTSConfig()), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{"portable-globals.d.ts", "portable-guard.ts"} {
		if err := os.Remove(filepath.Join(hooks, rel)); err != nil {
			t.Fatal(err)
		}
	}
	base := config.ProjectConfig{Name: "demo", ModulePath: "example.com/demo"}
	base.Frontends = append(base.Frontends, config.FrontendConfig{Name: "web", Type: "nextjs", Output: config.FrontendOutputScaffoldDefault}.WithDir(filepath.Join("frontends", "web")))
	cfg := base.WithFrontendWorkspaces(true)

	results := inspect(t, dir, &cfg, ForceNone(), false)
	want := map[string]AdvisoryStatus{"packages/hooks/tsconfig.json": AdvisoryDiverged}
	for _, f := range coreFiles(NewFrontendWorkspaceLayout("demo")) {
		want["packages/core/"+f.rel] = AdvisoryAbsent
	}
	want["packages/hooks/portable-globals.d.ts"] = AdvisoryAbsent
	want["packages/hooks/portable-guard.ts"] = AdvisoryAbsent
	for path, status := range want {
		r, ok := results[filepath.FromSlash(path)]
		if !ok || r.Status != status {
			t.Errorf("%s: status %q (listed %v), want %q", path, r.Status, ok, status)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "packages", "core")); !os.IsNotExist(err) {
		t.Errorf("the advisory pass wrote packages/core unasked: %v", err)
	}
}

// upgrade prints one --force command per file, so adoption can stop halfway,
// before package.json. The rest must still be offered.
func TestFrontendCore_AHalfAdoptedPackageKeepsItsRows(t *testing.T) {
	dir := t.TempDir()
	if err := WriteFrontendWorkspaceFiles(dir, "demo", true); err != nil {
		t.Fatal(err)
	}
	base := config.ProjectConfig{Name: "demo", ModulePath: "example.com/demo"}
	base.Frontends = append(base.Frontends, config.FrontendConfig{Name: "web", Type: "nextjs", Output: config.FrontendOutputScaffoldDefault}.WithDir(filepath.Join("frontends", "web")))
	cfg := base.WithFrontendWorkspaces(true)

	files := coreFiles(NewFrontendWorkspaceLayout("demo"))
	last := files[0]
	if last.rel != "package.json" {
		t.Fatalf("coreFiles starts with %s; this test adopts package.json last", last.rel)
	}
	for _, f := range append(files[1:], last) {
		path := filepath.FromSlash("packages/core/" + f.rel)
		results := inspect(t, dir, &cfg, ForcePaths(path), false)
		if r, ok := results[path]; !ok || !r.Adopted {
			t.Fatalf("%s was not offered for adoption (listed %v)", path, ok)
		}
	}
	if got := consumableCorePackage(dir, NewFrontendWorkspaceLayout("demo")); got != "@demo/core" {
		t.Errorf("the adopted package is not consumable: %q", got)
	}
}
