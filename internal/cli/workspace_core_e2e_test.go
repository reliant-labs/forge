//go:build e2e

package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/reliant-labs/forge/pkg/testkit"
)

// A web + Vite + mobile workspace whose apps share packages/core: each app
// typechecks with its own event map and behaves as a self-contained app does,
// and the shared packages refuse browser-only code that every bundler would
// have accepted.
func TestE2EWorkspaceAppsShareCore(t *testing.T) {
	testkit.Slow(t, "installs a web + vite + mobile workspace, typechecks and tests it")
	t.Parallel()
	requireTool(t, "go", "node", "pnpm")
	bin := buildforgeBinary(t)
	r := newMobileConsumerRunner(t)
	dir := t.TempDir()
	r.run(t, dir, bin, "project", "new", "shop", "--mod", "example.com/shop",
		"--frontend", "web", "--frontend-workspaces", "--auth-mode", "none", "--envs", "dev", "--harness", "none")
	project := filepath.Join(dir, "shop")
	addCorpusForgePkgReplace(t, project)
	r.run(t, project, bin, "scaffold", "frontend", "admin", "--kind", "vite-spa", "--auth-mode", "none")
	r.run(t, project, bin, "scaffold", "frontend", "mobile", "--kind", "mobile", "--auth-mode", "none")

	// Each app merges the same event name with a different payload, so a map
	// shared through packages/core would fail one of them.
	fixtures := filepath.Join("testdata", "workspace_core")
	eventTypes := readFileE2E(t, filepath.Join(fixtures, "event-types.ts"))
	for app, types := range map[string]string{
		"web":    "type NodeID = string;\ntype OtherNodeID = number;\n",
		"admin":  "type NodeID = number;\ntype OtherNodeID = string;\n",
		"mobile": "type NodeID = bigint;\ntype OtherNodeID = string;\n",
	} {
		writeFileE2E(t, filepath.Join(project, "frontends", app, "src", "event-types.ts"), types+eventTypes)
	}
	r.run(t, project, "pnpm", "install", "--no-frozen-lockfile")

	shared := []string{"packages/core", "packages/hooks"}
	for _, member := range append([]string{"frontends/web", "frontends/admin", "frontends/mobile"}, shared...) {
		r.run(t, filepath.Join(project, filepath.FromSlash(member)), "pnpm", "run", "typecheck")
	}

	behaviour := readFileE2E(t, filepath.Join(fixtures, "behaviour.test.tsx"))
	for _, app := range []string{"web", "admin"} {
		writeFileE2E(t, filepath.Join(project, "frontends", app, "src", "core-facades.test.tsx"), behaviour)
		r.run(t, filepath.Join(project, "frontends", app), "pnpm", "exec", "vitest", "run", "src/core-facades.test.tsx")
	}

	// What all three runtimes have, and what only a browser has.
	const portable = `export async function portableProbe(url: string): Promise<number> {
  const signal = AbortSignal.timeout(1_000);
  const response = await fetch(new URL(url), { signal, headers: new Headers() });
  return response.status;
}
`
	const browserOnly = `export const leak = () => [window, document, location, indexedDB];
`
	lint := []string{"lint", "--lane", "frontend-typecheck"}
	for _, member := range shared {
		writeFileE2E(t, filepath.Join(project, filepath.FromSlash(member), "src", "portable-probe.ts"), portable)
	}
	r.run(t, project, bin, lint...)
	// The lockfile lane records core as it was installed. Only core is
	// asserted: the lane also reads packages/hooks' peer dependency.
	if out, _, _ := r.runExit(t, project, bin, "lint", "--lane", "frontend-lockfile"); strings.Contains(out, "packages/core/package.json") {
		t.Errorf("a fresh install leaves packages/core out of step with the lockfile:\n%s", out)
	}

	for _, member := range shared {
		t.Run(member, func(t *testing.T) {
			pkg := filepath.Join(project, filepath.FromSlash(member))
			leak := filepath.Join(pkg, "src", "leak.ts")
			writeFileE2E(t, leak, browserOnly)
			t.Cleanup(func() {
				if err := os.Remove(leak); err != nil {
					t.Error(err)
				}
			})
			for command, args := range map[string][]string{"pnpm": {"run", "typecheck"}, bin: lint} {
				cwd := pkg
				if command == bin {
					cwd = project
				}
				out, exit, _ := r.runExit(t, cwd, command, args...)
				if exit == 0 {
					t.Fatalf("%s %v accepted browser-only globals in %s:\n%s", command, args, member, out)
				}
				for _, name := range []string{"window", "document", "location", "indexedDB"} {
					if !strings.Contains(out, "Cannot find name '"+name+"'") {
						t.Errorf("%s %v did not refuse %s:\n%s", command, args, name, out)
					}
				}
			}
		})
	}
}
