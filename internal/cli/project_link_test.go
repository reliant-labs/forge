package cli

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/reliant-labs/forge/internal/checksums"
	"github.com/reliant-labs/forge/internal/cli/cmdutil"
	"github.com/reliant-labs/forge/pkg/testkit"
)

// A project can be reached by its own path, below a symlink further up, and
// through a symlink that is the project directory itself. Every command has to
// see the same project from all three.

type spelledDir struct{ name, dir string }

func linkedProject(t *testing.T) (root string, paths []spelledDir) {
	t.Helper()
	tmp, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root = filepath.Join(tmp, "parent", "shop")
	writeTreeFileT(t, filepath.Join(root, "forge.yaml"), "name: shop\nmodule_path: example.com/shop\n")
	above, link := filepath.Join(tmp, "above"), filepath.Join(tmp, "link")
	for name, target := range map[string]string{above: filepath.Dir(root), link: root} {
		if err := os.Symlink(target, name); err != nil {
			t.Skipf("no symlinks here: %v", err)
		}
	}
	return root, []spelledDir{
		{"no link", root},
		{"a link above the project", filepath.Join(above, "shop")},
		{"the project is a link", link},
	}
}

// enterProject is what the root command does before any other.
func enterProject(t *testing.T, dir string) string {
	t.Helper()
	t.Chdir(dir)
	if err := cmdutil.UseRealProjectDir(); err != nil {
		t.Fatal(err)
	}
	root, err := cmdutil.FindProjectRoot()
	if err != nil {
		t.Fatal(err)
	}
	return root
}

// TestGenerate_FailedRunRestoresThroughLinks runs the command itself: steps
// that write under the project directory they are given and under its absolute
// path, then the real compile check, which fails on generated code.
func TestGenerate_FailedRunRestoresThroughLinks(t *testing.T) {
	testkit.Slow(t, "execs git and go build")
	root, paths := linkedProject(t)
	writeTreeFileT(t, filepath.Join(root, "go.mod"), "module example.com/shop\n\ngo 1.24\n")
	writeTreeFileT(t, filepath.Join(root, "internal", "a", "a.go"), "package a\n")
	writeTreeFileT(t, filepath.Join(root, "internal", "a", "old_gen.go"), "package a // before\n")

	steps := []GenStep{{
		Name: "writers",
		Gate: always,
		Tag:  "codegen",
		Run: func(ctx *pipelineContext) error {
			joined := filepath.Join(ctx.ProjectDir, "internal", "a", "born.go")
			checksums.RecordPreWriteAbs(joined)
			if err := os.WriteFile(joined, []byte("package a\n"), 0o644); err != nil {
				return err
			}
			if err := checksums.RemoveJournaled(filepath.Join(ctx.AbsPath, "internal", "a", "old_gen.go")); err != nil {
				return err
			}
			_, err := checksums.WriteGeneratedFile(ctx.ProjectDir, "internal/a/new_gen.go", []byte("package a\n\nvar _ int = \"broken\"\n"), &checksums.FileChecksums{}, false)
			return err
		},
	}, productionStep(t, goBuildValidateStep)}

	for _, p := range paths {
		for _, how := range []string{"working directory", "root passed in"} {
			t.Run(p.name+", "+how, func(t *testing.T) {
				withPipelineSteps(t, steps)
				before := snapshotTree(t, root)
				var runErr error
				stdout, stderr := captureStdoutAndStderr(t, func() {
					if how == "root passed in" {
						runErr = runGeneratePipelineFlags(p.dir, pipelineFlags{})
						return
					}
					t.Chdir(p.dir)
					cmd := newTestRootCmd(t)
					cmd.SetArgs([]string{"generate", "--no-cache"})
					runErr = cmd.Execute()
				})
				out := stdout + stderr
				if runErr == nil || !strings.Contains(runErr.Error(), "go build") {
					t.Fatalf("the compile check must fail the run, got %v\n%s", runErr, out)
				}
				if diffs := diffTrees(before, snapshotTree(t, root)); len(diffs) > 0 {
					t.Errorf("not restored:\n  %s\n%s", strings.Join(diffs, "\n  "), out)
				}
				if !strings.Contains(out, "your tree is back to its pre-run state") {
					t.Errorf("the report must say the tree is restored:\n%s", out)
				}
			})
		}
	}
}

// A step that writes where the journal cannot restore it fails the run.
func TestGenerate_WriteOutsideTheProjectFailsTheRun(t *testing.T) {
	testkit.Slow(t, "execs git")
	dir := t.TempDir()
	writeTreeFileT(t, filepath.Join(dir, "internal", "x.go"), "package internal\n")
	outside := filepath.Join(t.TempDir(), "elsewhere.go")
	withPipelineSteps(t, []GenStep{{
		Name: "stray writer",
		Gate: always,
		Tag:  "codegen",
		Run: func(*pipelineContext) error {
			checksums.RecordPreWriteAbs(outside)
			return nil
		},
	}, laterWriter()})
	out, runErr := runPipelineCapturingOutput(t, dir)
	if runErr == nil || !strings.Contains(runErr.Error(), "elsewhere.go") || !strings.Contains(runErr.Error(), "stray writer") {
		t.Fatalf("the run must fail and name the step and the file, got %v\n%s", runErr, out)
	}
	if _, err := os.Stat(filepath.Join(dir, "internal", "later_gen.go")); !os.IsNotExist(err) {
		t.Errorf("the run must stop after that step, stat err = %v", err)
	}
}

// An absolute path names the same file whichever way it and the project are
// spelled.
func TestTypedPathsThroughLinks(t *testing.T) {
	root, paths := linkedProject(t)
	mustMkdirAllT(t, filepath.Join(root, "db", "migrations"))
	mustMkdirAllT(t, filepath.Join(root, "legacy"))
	writeTreeFileT(t, filepath.Join(root, "legacy", "Dockerfile"), "FROM scratch\n")
	writeTreeFileT(t, filepath.Join(root, "internal", "alpha", "contract.go"), "package alpha\n\ntype Service interface{ Do() }\n")

	for _, at := range paths {
		for _, typed := range paths {
			t.Run("at "+at.name+", typed "+typed.name, func(t *testing.T) {
				project := enterProject(t, at.dir)
				if got, err := selectMigrationsDir(filepath.Join(typed.dir, "db", "migrations")); err != nil || got != filepath.Join(project, "db", "migrations") {
					t.Errorf("forge db --dir = %q, %v; want the project's own db/migrations", got, err)
				}
				if got, err := normalizeGenerateScope(".", []string{filepath.Join(typed.dir, "internal", "alpha")}); err != nil || !slices.Equal(got, contractScope{"internal/alpha"}) {
					t.Errorf("forge generate --scope = %v, %v", got, err)
				}
				if got, err := normalizeRescaffoldPaths(project, []string{filepath.Join(typed.dir, "cmd", "gone.go")}); err != nil || !slices.Equal(got, []string{"cmd/gone.go"}) {
					t.Errorf("forge project rescaffold = %v, %v", got, err)
				}
				var out strings.Builder
				if err := declineScaffolds(&out, project, []string{filepath.Join(typed.dir, "cmd", "gone.go")}, "x", true); err != nil || !strings.Contains(out.String(), "cmd/gone.go") {
					t.Errorf("forge project disown --absent: %v\n%s", err, out.String())
				}
				if _, err := detectBeside(project, filepath.Join(typed.dir, "legacy"), "shop"); err != nil {
					t.Errorf("forge project new --beside: %v", err)
				}
			})
		}
	}
}

// docker compose names a project after its directory. Resolving the link must
// not rename what is already running under the link's name.
func TestComposeKeepsTheLinksName(t *testing.T) {
	root, paths := linkedProject(t)
	for _, p := range paths {
		t.Run(p.name, func(t *testing.T) {
			project := enterProject(t, p.dir)
			spec := composeSpecFor(project, "dev", &ComposeRuntime{Service: "db", Shared: true})
			if got, want := filepath.Base(spec.ProjectDirectory), filepath.Base(p.dir); got != want {
				t.Errorf("shared compose project directory is named %q, want %q", got, want)
			}
			own := composeSpecFor(project, "dev", &ComposeRuntime{Service: "db"})
			if want := "forge-" + projectIDForDir(root) + "-dev"; own.Env["COMPOSE_PROJECT_NAME"] != want {
				t.Errorf("COMPOSE_PROJECT_NAME = %q, want %q", own.Env["COMPOSE_PROJECT_NAME"], want)
			}
		})
	}
}

// An app adopted from a linked directory is named after the link.
func TestClaimableAdoptionIsNamedAfterTheLink(t *testing.T) {
	link := filepath.Join(t.TempDir(), "my-shop")
	if err := os.Symlink(t.TempDir(), link); err != nil {
		t.Skipf("no symlinks here: %v", err)
	}
	t.Chdir(link)
	_, err := adoptBeforeClaimableDeploy(context.Background(), &strings.Builder{})
	if err == nil || !strings.Contains(err.Error(), "project new my-shop ") {
		t.Errorf("adopting an empty directory = %v, want a refusal that names my-shop", err)
	}
}
