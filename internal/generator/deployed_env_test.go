package generator

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/reliant-labs/forge/internal/config"
	"github.com/reliant-labs/forge/internal/templates"
	"github.com/reliant-labs/forge/pkg/testkit"
)

// TestRenderDeployedEnvIsWhatProjectNewWrites: the deployed env `forge env
// new` renders from a dev-only project's tree is byte for byte the env
// `forge project new` writes for the same project with every env — main.k,
// its ingress overrides and the shared base — so a project born with
// `--envs dev` gets back exactly what it opted out of.
//
// The projects have no service: the tree lane finds services through the
// proto descriptor, which the generate pipeline `project new` runs next
// extracts, and this test scaffolds without it. TestE2EScaffoldDevOnlyProject
// covers a project with a service, after a real `forge project new`.
func TestRenderDeployedEnvIsWhatProjectNewWrites(t *testing.T) {
	testkit.Slow(t, "scaffolds four projects")
	for _, tc := range []struct {
		name     string
		service  string
		frontend string
	}{
		{"migrations only", "", ""},
		{"frontend with sign-in", "", "web"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			scaffold := func(deployed []string) string {
				root := filepath.Join(t.TempDir(), "shop")
				g := NewProjectGenerator("shop", root, "example.com/shop")
				g.ServiceName, g.FrontendName = tc.service, tc.frontend
				g.DeployedEnvs = deployed
				if err := g.Generate(); err != nil {
					t.Fatalf("Generate: %v", err)
				}
				return root
			}
			full, devOnly := scaffold(nil), scaffold([]string{})
			cfg, err := ReadProjectConfig(filepath.Join(devOnly, "forge.yaml"))
			if err != nil {
				t.Fatal(err)
			}
			var frontends []templates.EnvFrontend
			if tc.frontend != "" {
				frontends = []templates.EnvFrontend{{Name: tc.frontend, Ident: tc.frontend, Path: "frontends/" + tc.frontend, Type: "nextjs", PublicDir: "out"}}
			}
			files, err := RenderDeployedEnv(devOnly, cfg, "prod", frontends...)
			if err != nil {
				t.Fatalf("RenderDeployedEnv: %v", err)
			}
			got := map[string]string{}
			for _, f := range files {
				got[filepath.ToSlash(f.Rel)] = string(f.Content)
				if f.Shared != (filepath.ToSlash(f.Rel) == "base/env.k") {
					t.Errorf("%s Shared = %v", f.Rel, f.Shared)
				}
			}
			for _, rel := range []string{"prod/main.k", "prod/ingress.k", "base/env.k"} {
				want, err := os.ReadFile(filepath.Join(full, "deploy", "kcl", filepath.FromSlash(rel)))
				if err != nil {
					t.Fatal(err)
				}
				if got[rel] != string(want) {
					t.Errorf("%s differs from what project new writes:\n--- got\n%s\n--- want\n%s", rel, got[rel], want)
				}
			}
			if LocalEnvLifecycle(got["prod/main.k"]) {
				t.Error("the deployed env declares the local lifecycle")
			}
			dev, err := os.ReadFile(filepath.Join(devOnly, "deploy", "kcl", "dev", "main.k"))
			if err != nil {
				t.Fatal(err)
			}
			if !LocalEnvLifecycle(string(dev)) {
				t.Error("the scaffolded dev env no longer declares lifecycle = \"local\", which env new keys on")
			}
		})
	}
}

func TestRenderDeployedEnvPreservesFrontendTopology(t *testing.T) {
	root := t.TempDir()
	cfg := &config.ProjectConfig{Name: "shop", ModulePath: "example.com/shop"}
	files, err := RenderDeployedEnv(root, cfg, "prod",
		templates.EnvFrontend{Name: "web", Ident: "web", Path: "apps/client", Type: "vite", PublicDir: "build/site", Routes: []string{"none"}},
		templates.EnvFrontend{Name: "docs", Ident: "docs", Type: "nextjs", PublicDir: "export", SourceRepo: "github.com/acme/docs", SourceRef: "v1", SourceSubdir: "site"},
	)
	if err != nil {
		t.Fatal(err)
	}
	main := string(files[0].Content)
	for _, want := range []string{`path = "apps/client"`, `type = "vite"`, `public_dir = "build/site"`, `public_dir = "export"`, `source = forge.GitSource`, `repo = "github.com/acme/docs"`, `ref = "v1"`, `subdir = "site"`, `_hosted_frontend(_web_frontend)`, `_hosted_frontend(_docs_frontend)`} {
		if !strings.Contains(main, want) {
			t.Errorf("render lost %q:\n%s", want, main)
		}
	}
	if strings.Contains(main, `path = "frontends/`) {
		t.Fatal("invented frontend path")
	}
}

func TestRenderDeployedEnvRefusesDev(t *testing.T) {
	if _, err := RenderDeployedEnv(t.TempDir(), nil, "dev"); err == nil || !strings.Contains(err.Error(), "local loop") {
		t.Fatalf("err = %v", err)
	}
}

func TestLocalEnvLifecycle(t *testing.T) {
	for body, want := range map[string]bool{
		"    lifecycle = \"local\"\n":     true,
		"lifecycle=\"local\"":             true,
		"    lifecycle = \"ephemeral\"\n": false,
		"    # lifecycle = \"local\"\n":   false,
		"":                                false,
	} {
		if got := LocalEnvLifecycle(body); got != want {
			t.Errorf("LocalEnvLifecycle(%q) = %v, want %v", body, got, want)
		}
	}
}
