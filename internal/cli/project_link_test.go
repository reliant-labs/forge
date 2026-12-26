package cli

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/reliant-labs/forge/internal/checksums"
	"github.com/reliant-labs/forge/internal/cli/cmdutil"
	"github.com/reliant-labs/forge/internal/codegen"
	"github.com/reliant-labs/forge/internal/config"
	"github.com/reliant-labs/forge/pkg/testkit"
)

// A project can be reached by its own path, below a symlink further up, and
// through a symlink that is the project directory itself. Every command has to
// see the same project from all three, under the name it was entered by: what lies
// beside a link (../lib) does not lie beside its target.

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

func enterProject(t *testing.T, dir string) string {
	t.Helper()
	t.Chdir(dir)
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

// siblingFixture is an env with a Go binary, and a build that runs in the
// project's sibling.
const siblingFixture = `{"output": {"workloads": [
  {"name": "api", "kind": "tool", "build": {"type": "go", "cmd": "./cmd/api", "output_name": "api"},
   "runtime": {"type": "build-only"}, "spec": {"kind": "tool"}},
  {"name": "sib", "kind": "tool", "build": {"type": "shell", "cmd": "cp lib.go ran-here", "cwd": "../lib"},
   "runtime": {"type": "build-only"}, "spec": {"kind": "tool"}}
]}}`

// A group folder links its projects side by side, wherever each one really is.
// Whatever names a sibling (a go.mod replace, a build's cwd) means the one
// beside the link.
func TestLinkedProjectKeepsItsSiblings(t *testing.T) {
	testkit.Slow(t, "execs go")
	tmp := t.TempDir()
	root, lib := filepath.Join(tmp, "real", "shop"), filepath.Join(tmp, "libs", "lib")
	writeTreeFileT(t, filepath.Join(root, "forge.yaml"), "name: shop\nmodule_path: example.com/shop\n")
	writeTreeFileT(t, filepath.Join(root, "go.mod"), "module example.com/shop\n\ngo 1.24\n\nrequire example.com/lib v0.0.0\n\nreplace example.com/lib => ../lib\n")
	writeTreeFileT(t, filepath.Join(root, "cmd", "api", "main.go"), "package main\n\nimport \"example.com/lib\"\n\nfunc main() { println(lib.Name) }\n")
	writeTreeFileT(t, filepath.Join(lib, "go.mod"), "module example.com/lib\n\ngo 1.24\n")
	writeTreeFileT(t, filepath.Join(lib, "lib.go"), "package lib\n\nconst Name = \"lib\"\n")
	mustMkdirAllT(t, filepath.Join(tmp, "group"))
	link := filepath.Join(tmp, "group", "shop")
	for name, target := range map[string]string{link: root, filepath.Join(tmp, "group", "lib"): lib} {
		if err := os.Symlink(target, name); err != nil {
			t.Skipf("no symlinks here: %v", err)
		}
	}
	fixture := filepath.Join(tmp, "render.json")
	writeTreeFileT(t, fixture, siblingFixture)
	t.Setenv("FORGE_KCL_RENDER_FIXTURE", fixture)
	t.Setenv("FORGE_LEDGER_HOME", filepath.Join(tmp, "ledger"))
	withPipelineSteps(t, []GenStep{laterWriter(), productionStep(t, goBuildValidateStep)})

	for _, args := range [][]string{
		{"generate", "--no-cache"},
		{"lint", "--contract"},
		{"build", "dev", "-t", "api", "--no-generate"},
		{"build", "dev", "-t", "sib", "--no-generate", "--tag", "t1"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			t.Chdir(link)
			var err error
			stdout, stderr := captureStdoutAndStderr(t, func() {
				cmd := newTestRootCmd(t)
				cmd.SetArgs(args)
				err = cmd.Execute()
			})
			if err != nil {
				t.Fatalf("%v\n%s%s", err, stdout, stderr)
			}
		})
	}
	if _, err := os.Stat(filepath.Join(lib, "ran-here")); err != nil {
		t.Errorf("the shell build must run in the lib beside the link: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "bin", "api")); err != nil {
		t.Errorf("the Go build must write bin/api: %v", err)
	}
}

// A frontend in another repository (path = "../reliant/web") is that
// repository's to generate into. Here every frontend step meets it beside one
// of the project's own: the run passes and the sibling is left as it was.
func TestGenerate_FrontendOutsideTheProjectIsLeftAlone(t *testing.T) {
	testkit.Slow(t, "execs git")
	tmp := t.TempDir()
	root, sibling := filepath.Join(tmp, "real", "shop"), filepath.Join(tmp, "repos", "reliant")
	writeTreeFileT(t, filepath.Join(root, "forge.yaml"), "name: shop\nmodule_path: example.com/shop\nfeatures:\n  frontend: true\n")
	writeTreeFileT(t, filepath.Join(root, "deploy", "kcl", "dev", "main.k"), "")
	writeTreeFileT(t, filepath.Join(root, "proto", "services", "users", "v1", "users.proto"), "syntax = \"proto3\";\npackage users.v1;\n")
	for _, web := range []string{filepath.Join(root, "frontends", "web"), filepath.Join(sibling, "web")} {
		writeTreeFileT(t, filepath.Join(web, "package.json"), "{\"name\": \"web\"}\n")
		writeTreeFileT(t, filepath.Join(web, "tsconfig.json"), "{}\n")
		writeTreeFileT(t, filepath.Join(web, "vite.config.ts"), "export default {}\n")
	}
	mustMkdirAllT(t, filepath.Join(tmp, "group"))
	link := filepath.Join(tmp, "group", "shop")
	links := map[string]string{filepath.Join(tmp, "real", "reliant"): sibling, filepath.Join(tmp, "group", "reliant"): sibling, link: root}
	for name, target := range links {
		if err := os.Symlink(target, name); err != nil {
			t.Skipf("no symlinks here: %v", err)
		}
	}
	fixture := filepath.Join(tmp, "render.json")
	writeTreeFileT(t, fixture, `{"output": {"frontends": [{"name": "reliant-web", "type": "vite", "path": "../reliant/web", "runtime": {"type": "host"}}]}}`)
	t.Setenv("FORGE_KCL_RENDER_FIXTURE", fixture)

	var journalErr error
	steps := []GenStep{
		productionStep(t, "load project config"),
		productionStep(t, "derive frontend inventory"),
		productionStep(t, "load checksums"),
		{Name: "a service, and the outside frontend for every step", Gate: always, Tag: "codegen", Run: func(ctx *pipelineContext) error {
			ctx.HasServices = true
			ctx.Services = []codegen.ServiceDef{fakeService("UserService", "proto/services/users/v1/users.proto")}
			ctx.Cfg.Frontends = append(ctx.Cfg.Frontends, config.FrontendConfig{Name: "reliant-web", Type: "vite-spa"}.WithDir("../reliant/web"))
			return nil
		}},
	}
	for _, name := range []string{
		"ensure frontend components", "frontend CRUD pages", "frontend nav + dashboard", "frontend hooks",
		"frontend typed config", "changes accessors (changes.yaml)", "frontend mocks + transport", "repoint renamed *_gen frontend imports",
	} {
		steps = append(steps, productionStep(t, name))
	}
	steps = append(steps, GenStep{Name: "read the journal", Gate: always, Tag: "codegen", Run: func(*pipelineContext) error {
		journalErr = checksums.JournalError()
		return nil
	}})

	for _, dir := range []string{root, link} {
		t.Run(filepath.Base(filepath.Dir(dir)), func(t *testing.T) {
			withPipelineSteps(t, steps)
			before := snapshotTree(t, sibling)
			t.Chdir(dir)
			var err error
			stdout, stderr := captureStdoutAndStderr(t, func() {
				cmd := newTestRootCmd(t)
				cmd.SetArgs([]string{"generate", "--no-cache", "--strict"})
				err = cmd.Execute()
			})
			if err != nil || journalErr != nil {
				t.Fatalf("generate = %v, JournalError() = %v\n%s%s", err, journalErr, stdout, stderr)
			}
			if diffs := diffTrees(before, snapshotTree(t, sibling)); len(diffs) > 0 {
				t.Errorf("generate changed the sibling:\n  %s", strings.Join(diffs, "\n  "))
			}
			if _, err := os.Stat(filepath.Join(root, "frontends", "web", "src", "hooks", "user-service-hooks_gen.ts")); err != nil {
				t.Errorf("the project's own frontend must get its hooks: %v", err)
			}
		})
	}
}
