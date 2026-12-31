package generator

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Test-only preparation of real scaffold trees for an explicit Metro export.
// Nothing is downloaded or exported by go test; the operator supplies an empty
// scratch destination and provisions its dependencies separately.
func TestNativeCandidatePrepareExports(t *testing.T) {
	root := os.Getenv("FORGE_NATIVE_CANDIDATE_EXPORT_ROOT")
	if root == "" {
		t.Skip("set FORGE_NATIVE_CANDIDATE_EXPORT_ROOT to an empty scratch directory")
	}
	for _, tc := range []struct {
		name      string
		workspace bool
	}{{"standalone", false}, {"workspace", true}} {
		t.Run(tc.name, func(t *testing.T) {
			dir := filepath.Join(root, tc.name)
			if _, err := os.Stat(dir); !os.IsNotExist(err) {
				t.Fatalf("fixture path must not exist: %s", dir)
			}
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			if tc.workspace {
				if err := WriteFrontendWorkspaceFiles(dir, "demo", true); err != nil {
					t.Fatal(err)
				}
				if err := WriteUINativePackageFiles(dir, NewFrontendWorkspaceLayout("demo")); err != nil {
					t.Fatal(err)
				}
			}
			if err := generateFrontendFiles(dir, "example.com/demo", "demo", "mobile", 8080, "mobile", FrontendGenOptions{Workspaces: tc.workspace}, ""); err != nil {
				t.Fatal(err)
			}
			app := filepath.Join(dir, "frontends/mobile")
			workspaceRoot := ""
			if tc.workspace {
				workspaceRoot = dir
			}
			if err := installNativeCandidate(app, workspaceRoot); err != nil {
				t.Fatal(err)
			}
			manifestPath := filepath.Join(app, "package.json")
			var manifest map[string]any
			if err := json.Unmarshal([]byte(mustRead(t, manifestPath)), &manifest); err != nil {
				t.Fatal(err)
			}
			deps := manifest["dependencies"].(map[string]any)
			deps["uniwind"] = "1.14.1"
			deps["tailwindcss"] = "4.3.5"
			body, err := json.MarshalIndent(manifest, "", "  ")
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(manifestPath, append(body, '\n'), 0o644); err != nil {
				t.Fatal(err)
			}
			metro := filepath.Join(app, "metro.config.js")
			old := mustRead(t, metro)
			const end = "module.exports = config;"
			if strings.Count(old, end) != 1 {
				t.Fatal("stock Metro export changed")
			}
			replacement := `const { withUniwindConfig } = require("uniwind/metro");
module.exports = withUniwindConfig(config, { cssEntryFile: "./styles/forge-native-candidate/global.css" });`
			if err := os.WriteFile(metro, []byte(strings.Replace(old, end, replacement, 1)), 0o644); err != nil {
				t.Fatal(err)
			}
			layout := filepath.Join(app, "app/_layout.tsx")
			if err := os.WriteFile(layout, []byte("import \"../styles/forge-native-candidate/global.css\";\n"+mustRead(t, layout)), 0o644); err != nil {
				t.Fatal(err)
			}
			// The fixture-only index imports all three candidate components via Example.
			route := `export { default } from "../src/forge-native-candidate-example/example";` + "\n"
			if err := os.WriteFile(filepath.Join(app, "app/index.tsx"), []byte(route), 0o644); err != nil {
				t.Fatal(err)
			}
		})
	}
}
