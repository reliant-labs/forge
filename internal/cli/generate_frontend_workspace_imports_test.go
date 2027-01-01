package cli

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/reliant-labs/forge/internal/checksums"
	"github.com/reliant-labs/forge/internal/config"
)

// In the pnpm-workspaces layout protobuf modules and service hooks are
// generated into packages/, so a frontend file naming "@/gen/…" or a
// "@/hooks/…-hooks_gen" module does not build: `next build` stops on "Module
// not found", on a host and in the image alike.
func TestFrontendGenerators_WorkspaceImportsNameTheSharedPackages(t *testing.T) {
	projectDir := t.TempDir()
	cfg, services, entities := determinismFixture()
	workspace := cfg.WithFrontendWorkspaces(true)
	for _, dir := range []string{"frontends/web", "frontends/admin"} {
		writeSharedImportFile(t, projectDir, dir+"/package.json",
			`{"dependencies":{"@demo/api":"workspace:*","@demo/hooks":"workspace:*"}}`)
	}
	cs := &checksums.FileChecksums{}
	if err := generateFrontendHooks(&workspace, services, projectDir, cs); err != nil {
		t.Fatal(err)
	}
	if err := generateFrontendPages(&workspace, services, projectDir, entities, cs); err != nil {
		t.Fatal(err)
	}
	if err := generateFrontendNav(&workspace, services, projectDir, entities, cs); err != nil {
		t.Fatal(err)
	}
	if err := generateFrontendMocks(&workspace, services, entities, projectDir, cs); err != nil {
		t.Fatal(err)
	}

	hookImport := regexp.MustCompile(`from "@demo/hooks/generated/([^"]+)"`)
	localHooks := regexp.MustCompile(`"@/hooks/[a-z0-9-]+-hooks_gen"`)
	var hookImports, apiImports int
	err := filepath.WalkDir(filepath.Join(projectDir, "frontends"), func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		body, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		src := string(body)
		if strings.Contains(src, `"@/gen/`) {
			t.Errorf("%s imports the app-local @/gen, which the workspace layout does not generate", path)
		}
		if localHooks.MatchString(src) {
			t.Errorf("%s imports app-local service hooks, which the workspace layout does not generate", path)
		}
		apiImports += strings.Count(src, `"@demo/api/`)
		for _, m := range hookImport.FindAllStringSubmatch(src, -1) {
			hookImports++
			if _, err := os.Stat(filepath.Join(projectDir, "packages", "hooks", "src", "generated", m[1]+".ts")); err != nil {
				t.Errorf("%s imports a hooks module that was not generated: %v", path, err)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if hookImports == 0 || apiImports == 0 {
		t.Fatalf("rendered %d hooks and %d api imports from the shared packages; the check covered nothing", hookImports, apiImports)
	}
}

// Pages an earlier forge scaffolded into a workspace frontend import modules
// that are generated nowhere near them. generate repoints those, and only
// those: a module the app holds itself keeps its import.
func TestRewriteRenamedFrontendImports_WorkspaceSharedModules(t *testing.T) {
	t.Parallel()
	projectDir := t.TempDir()
	cfg := (&config.ProjectConfig{
		Name:      "demo",
		Frontends: []config.FrontendConfig{config.FrontendConfig{Name: "web", Type: "nextjs"}.WithDir("frontends/web")},
	}).WithFrontendWorkspaces(true)
	writeSharedImportFile(t, projectDir, "frontends/web/package.json",
		`{"dependencies":{"@demo/api":"workspace:*","@demo/hooks":"workspace:*"}}`)
	writeSharedImportFile(t, projectDir, "packages/api/src/gen/services/item/v1/item_pb.ts", "")
	writeSharedImportFile(t, projectDir, "packages/hooks/src/generated/item-service-hooks_gen.ts", "")
	writeSharedImportFile(t, projectDir, "frontends/web/src/gen/vendor/v1/vendor_pb.ts", "")
	writeSharedImportFile(t, projectDir, "frontends/web/src/app/items/page.tsx",
		`import { useListItems } from "@/hooks/item-service-hooks_gen";
import { useQueryResource } from "@/hooks/use-query-resource";
import type { Item } from "@/gen/services/item/v1/item_pb";
import type { Vendor } from "@/gen/vendor/v1/vendor_pb";
`)

	rewriteRenamedFrontendImports(&cfg, projectDir, nil)

	got, err := os.ReadFile(filepath.Join(projectDir, "frontends", "web", "src", "app", "items", "page.tsx"))
	if err != nil {
		t.Fatal(err)
	}
	want := `import { useListItems } from "@demo/hooks/generated/item-service-hooks_gen";
import { useQueryResource } from "@/hooks/use-query-resource";
import type { Item } from "@demo/api/services/item/v1/item_pb";
import type { Vendor } from "@/gen/vendor/v1/vendor_pb";
`
	if string(got) != want {
		t.Errorf("repointed page:\n%s\nwant:\n%s", got, want)
	}
}

func writeSharedImportFile(t *testing.T, root, rel, body string) {
	t.Helper()
	path := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}
