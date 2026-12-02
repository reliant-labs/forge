package cli

import (
	"context"
	"fmt"
	"github.com/reliant-labs/forge/internal/config"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/reliant-labs/forge/internal/generator"
	"github.com/reliant-labs/forge/pkg/testkit"
)

// devOnlyProject scaffolds `forge project new --envs dev` (no service, so
// the env binds the migration job alone) and returns its root.
func devOnlyProject(t *testing.T) string {
	t.Helper()
	root := filepath.Join(t.TempDir(), "shop")
	g := generator.NewProjectGenerator("shop", root, "example.com/shop")
	g.DeployedEnvs = []string{}
	if err := g.Generate(); err != nil {
		t.Fatalf("Generate: %v", err)
	}
	return root
}

func readEnvFile(t *testing.T, root, rel string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(root, "deploy", "kcl", filepath.FromSlash(rel)))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// From a local env, `forge env new` renders the deployed shape: no local
// lifecycle, no k3d cluster, no host-process infra; hosted by default, with
// --bind moving a workload onto a cluster whose facts are placeholders.
func TestNewEnv_FromLocalEnvRendersTheDeployedShape(t *testing.T) {
	testkit.Slow(t, "scaffolds a project")
	root := devOnlyProject(t)
	withCwd(t, root, func() {
		// No --from: dev is the only env to derive from.
		if err := runNewEnvShaped(context.Background(), "staging", "", envShapeDeployed, false, false, nil); err != nil {
			t.Fatalf("env new (auto-picked dev): %v", err)
		}
		if err := runNewEnvShaped(context.Background(), "prod", "dev", envShapeDeployed, false, false, []string{"migrate=cluster"}); err != nil {
			t.Fatalf("env new: %v", err)
		}
	})
	prod := readEnvFile(t, root, "prod/main.k")
	if generator.LocalEnvLifecycle(prod) || strings.Contains(prod, "forge.HostInfra {") || strings.Contains(prod, "_k3d") {
		t.Errorf("prod carries dev's local shape:\n%s", prod)
	}
	for _, want := range []string{"_on_cluster(wl.migrate)", `cluster = "REPLACE_ME_CLUSTER_CONTEXT"`, "control_plane = forge.ControlPlane {}", "import ..base.env as envbase"} {
		if !strings.Contains(prod, want) {
			t.Errorf("prod/main.k lacks %q", want)
		}
	}
	staging := readEnvFile(t, root, "staging/main.k")
	if !strings.Contains(staging, "_hosted(wl.migrate)") || generator.LocalEnvLifecycle(staging) {
		t.Errorf("staging is not the hosted deployed shape:\n%s", staging)
	}
	for _, rel := range []string{"base/env.k", "prod/ingress.k", "staging/ingress.k"} {
		readEnvFile(t, root, rel)
	}
	if readEnvFile(t, root, "dev/main.k") == "" {
		t.Error("dev/main.k emptied")
	}
}

// The shared base is the project's once it exists: a second deployed env
// binds through it and never rewrites it.
func TestNewEnv_DeployedShapeKeepsTheProjectsBase(t *testing.T) {
	testkit.Slow(t, "scaffolds a project")
	root := devOnlyProject(t)
	base := filepath.Join(root, "deploy", "kcl", "base", "env.k")
	if err := os.MkdirAll(filepath.Dir(base), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(base, []byte("# mine\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	withCwd(t, root, func() {
		if err := runNewEnvShaped(context.Background(), "prod", "dev", envShapeDeployed, false, false, nil); err != nil {
			t.Fatalf("env new: %v", err)
		}
	})
	if got := readEnvFile(t, root, "base/env.k"); got != "# mine\n" {
		t.Errorf("base/env.k rewritten:\n%s", got)
	}
}

// --shape copy keeps today's copy of a local env.
func TestNewEnv_ShapeCopyCopiesALocalEnv(t *testing.T) {
	testkit.Slow(t, "scaffolds a project")
	root := devOnlyProject(t)
	withCwd(t, root, func() {
		if err := runNewEnvShaped(context.Background(), "dev2", "dev", envShapeCopy, false, false, nil); err != nil {
			t.Fatalf("env new: %v", err)
		}
	})
	if !generator.LocalEnvLifecycle(readEnvFile(t, root, "dev2/main.k")) {
		t.Error("--shape copy of dev did not copy it")
	}
}

// From a deployable env, nothing changed: unnamed --shape is the copy, byte
// for byte what --shape copy writes.
func TestNewEnv_DeployableSourceStillCopies(t *testing.T) {
	render := func(shape string) string {
		dir := writeProjectFixture(t, "staging")
		withCwd(t, dir, func() {
			if err := runNewEnvShaped(context.Background(), "preview", "staging", shape, false, false, nil); err != nil {
				t.Fatalf("env new: %v", err)
			}
		})
		return readEnvFile(t, dir, "preview/main.k")
	}
	if auto, copied := render(""), render(envShapeCopy); auto != copied {
		t.Errorf("unnamed --shape from a deployable env is no longer the copy:\n--- auto\n%s\n--- copy\n%s", auto, copied)
	}
}

func TestNewEnv_DefaultCopiesLocalSource(t *testing.T) {
	for _, site := range []bool{false, true} {
		t.Run(fmt.Sprintf("site=%v", site), func(t *testing.T) {
			root := writeProjectFixture(t, "dev")
			if site {
				if err := generator.WriteSiteScaffold(root, "landing", generator.HarnessNone, generator.SiteFrontend{Name: "web", Type: "vite", PublicDir: "dist"}); err != nil {
					t.Fatal(err)
				}
			} else {
				path := filepath.Join(root, "deploy", "kcl", "dev", "main.k")
				if err := os.WriteFile(path, []byte("lifecycle = \"local\"\ncustom = \"keep me\"\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			withCwd(t, root, func() {
				if err := runNewEnv(context.Background(), "preview", "dev", false, false); err != nil {
					t.Fatal(err)
				}
			})
			got := readEnvFile(t, root, "preview/main.k")
			if !generator.LocalEnvLifecycle(got) {
				t.Fatal("default invocation lost the local lifecycle")
			}
			for _, want := range []string{`custom = "keep me"`} {
				if site {
					want = `path = "."`
				}
				if !strings.Contains(got, want) {
					t.Fatalf("copy lost %q:\n%s", want, got)
				}
			}
		})
	}
}

func TestDeployedFrontendTopology(t *testing.T) {
	got := deployedFrontendTopology([]FrontendEntity{
		{Name: "web", Path: "apps/client", Type: "vite", PublicDir: "build/site"},
		{Name: "docs", Type: "nextjs", PublicDir: "out", Source: &config.GitSource{Repo: "github.com/acme/docs", Ref: "v1", Subdir: "site"}},
	})
	if len(got) != 2 || got[0].Path != "apps/client" || got[0].Type != "vite" || got[0].PublicDir != "build/site" || got[1].SourceRef != "v1" || got[1].SourceSubdir != "site" || got[1].Path != "" {
		t.Fatalf("lost frontend topology: %+v", got)
	}
}

func TestValidateEnvShape(t *testing.T) {
	for shape, ok := range map[string]bool{"": true, "deployed": true, "copy": true, "hosted": false, "Deployed": false} {
		if err := validateEnvShape(shape); (err == nil) != ok {
			t.Errorf("validateEnvShape(%q) = %v", shape, err)
		}
	}
}
