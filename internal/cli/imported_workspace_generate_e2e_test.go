//go:build e2e

package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Exercises the real command and frontend discovery, rather than an assembled
// pipeline context. The frontend and its routing seam are adopted, not scaffolded.
func TestE2ENightlyImportedWorkspaceAdoptedVite(t *testing.T) {
	forgeBin := buildforgeBinary(t)
	// The spawned scaffold must honor its own source bridge even if the test
	// was built outside the parent checkout's Go workspace.
	t.Setenv("GOWORK", "auto")
	dir := t.TempDir()
	runCmd(t, dir, forgeBin, "project", "new", "adoptws", "--mod", "example.com/adoptws", "--service", "users", "--frontend-workspaces")
	projectDir := filepath.Join(dir, "adoptws")
	addCorpusForgePkgReplace(t, projectDir)
	// A project scaffolded without a frontend has no workspace root yet.
	writeFileE2E(t, filepath.Join(projectDir, "pnpm-workspace.yaml"), "packages:\n  - 'frontends/*'\n  - 'packages/*'\n")
	app := filepath.Join(projectDir, "frontends/web")
	if err := os.MkdirAll(app, 0o755); err != nil {
		t.Fatal(err)
	}
	deps := filepath.Join(findRepoRoot(t), "web-runtime/node_modules")
	if _, err := os.Stat(filepath.Join(deps, ".bin/protoc-gen-es")); err != nil {
		t.Fatalf("run npm ci in web-runtime before this test: %v", err)
	}
	if err := os.Symlink(deps, filepath.Join(app, "node_modules")); err != nil {
		t.Fatal(err)
	}
	writeFileE2E(t, filepath.Join(app, "vite.config.ts"), "export default {};\n")
	writeFileE2E(t, filepath.Join(app, "package.json"), `{"name":"adopted-web","private":true,"forge":{"imported_hooks":[{"proto_root":"../../vendor/other","gen_dir":"other","services":["other.v1.FooService"]}]}}`)
	writeFileE2E(t, filepath.Join(projectDir, "vendor/other/buf.yaml"), "version: v2\n")
	writeFileE2E(t, filepath.Join(projectDir, "vendor/other/other/v1/foo.proto"), `syntax = "proto3";
package other.v1;
message GetThingRequest { string id = 1; }
message GetThingResponse { string name = 1; }
service FooService { rpc GetThing(GetThingRequest) returns (GetThingResponse); }
`)
	seam := filepath.Join(app, "src/lib/connect.ts")
	writeFileE2E(t, seam, runtimeFixtureConnect)
	starter := filepath.Join(app, "src/hooks/other/foo-service-hooks.test.tsx")
	for i := 0; i < 2; i++ {
		runCmd(t, projectDir, forgeBin, "generate", "--no-cache")
		hooks := readFileE2E(t, filepath.Join(app, "src/hooks/other/foo-service-hooks_gen.ts"))
		if !strings.Contains(hooks, `serviceKeys("other.v1.FooService")`) {
			t.Fatalf("missing imported hooks: %s", hooks)
		}
		if got := readFileE2E(t, seam); got != runtimeFixtureConnect {
			t.Fatal("owned connect seam changed")
		}
		if _, err := os.Stat(starter); !os.IsNotExist(err) {
			t.Fatalf("unexpected scaffolded imported starter: %v", err)
		}
	}
	if _, err := os.Stat(filepath.Join(projectDir, "packages/hooks/src/generated/other")); !os.IsNotExist(err) {
		t.Fatalf("imported shared hooks exist: %v", err)
	}
}
