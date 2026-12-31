package generator

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// This test alone opts into the internal installer. Default scaffolding remains
// unchanged and owns its existing Metro config and dependency manifest.
func TestNativeCandidateInstallerGeneratedLayouts(t *testing.T) {
	for _, workspace := range []bool{false, true} {
		name := "standalone"
		if workspace {
			name = "workspace"
		}
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			frontend := filepath.Join(root, "frontends", "mobile")
			if workspace {
				if err := WriteFrontendWorkspaceFiles(root, "demo", true); err != nil {
					t.Fatal(err)
				}
				if err := WriteUINativePackageFiles(root, NewFrontendWorkspaceLayout("demo")); err != nil {
					t.Fatal(err)
				}
			}
			if err := generateFrontendFiles(root, "example.com/demo", "demo", "mobile", 8080, "mobile", FrontendGenOptions{Workspaces: workspace}, ""); err != nil {
				t.Fatal(err)
			}
			metro := filepath.Join(frontend, "metro.config.js")
			manifest := filepath.Join(frontend, "package.json")
			beforeMetro, beforeManifest := mustRead(t, metro), mustRead(t, manifest)
			if strings.Contains(beforeMetro, "withUniwindConfig") || strings.Contains(beforeManifest, `"uniwind"`) {
				t.Fatal("default unexpectedly enables candidate")
			}
			workspaceRoot := ""
			if workspace {
				workspaceRoot = root
			}
			if err := installNativeCandidate(frontend, workspaceRoot); err != nil {
				t.Fatal(err)
			}
			if mustRead(t, metro) != beforeMetro || mustRead(t, manifest) != beforeManifest {
				t.Fatal("installer rewrote authored integration files")
			}
			source := filepath.Join(frontend, "src/forge-native-candidate")
			if workspace {
				source = filepath.Join(root, "packages/ui-native/src/forge-native-candidate")
			}
			for _, path := range []string{"components/button.tsx", "components/input.tsx", "components/confirmation-dialog.ts", "tokens.ts"} {
				if _, err := os.Stat(filepath.Join(source, path)); err != nil {
					t.Fatal(err)
				}
			}
			cssPath := filepath.Join(frontend, "styles/forge-native-candidate/global.css")
			css := mustRead(t, cssPath)
			rel, err := filepath.Rel(filepath.Dir(cssPath), source)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(css, "source(none)") || !strings.Contains(css, "@source '"+filepath.ToSlash(rel)+"';") {
				t.Fatalf("wrong isolated CSS source: %s", css)
			}
			example := mustRead(t, filepath.Join(frontend, "src/forge-native-candidate-example/example.tsx"))
			for _, want := range []string{"components/button", "components/input", "components/confirmation-dialog", "<Button", "<Input", "showConfirmationDialog"} {
				if !strings.Contains(example, want) {
					t.Errorf("example missing %s", want)
				}
			}
			owned := []string{filepath.Join(source, "components/button.tsx"), filepath.Join(source, "tokens.ts"), cssPath, filepath.Join(frontend, "src/forge-native-candidate-example/example.tsx")}
			for _, path := range owned {
				if err := os.WriteFile(path, []byte("user-owned\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if err := installNativeCandidate(frontend, workspaceRoot); err != nil {
				t.Fatal(err)
			}
			for _, path := range owned {
				if got := mustRead(t, path); got != "user-owned\n" {
					t.Errorf("overwrote %s", path)
				}
			}
		})
	}
}
