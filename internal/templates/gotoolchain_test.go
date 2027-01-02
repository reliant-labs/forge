package templates

import (
	"io/fs"
	"os"
	"strings"
	"testing"

	"golang.org/x/mod/modfile"
)

func TestGoToolchainMatchesForgeGoMod(t *testing.T) {
	t.Parallel()
	body, err := os.ReadFile("../../go.mod")
	if err != nil {
		t.Fatal(err)
	}
	mod, err := modfile.Parse("go.mod", body, nil)
	if err != nil {
		t.Fatal(err)
	}
	if mod.Toolchain == nil || mod.Toolchain.Name != GoToolchain {
		t.Fatalf("GoToolchain = %q; it must be the toolchain line of forge's go.mod", GoToolchain)
	}
}

// Every module and workspace a project is born with names the patched
// toolchain, and keeps its own `go` line: the minimum is not raised.
func TestScaffoldedGoFilesNameThePatchedToolchain(t *testing.T) {
	t.Parallel()
	type data struct {
		Module, GoVersion, ForgeVersion string
		RESTEnabled, GenModule          bool
		ConnectV2                       bool
	}
	for _, name := range []string{"go.mod.tmpl", "go.mod.cli.tmpl", "go.mod.library.tmpl", "gen-go.mod.tmpl", "go.work.tmpl"} {
		for goVersion, want := range map[string]string{
			"1.27.3": GoToolchain,
			"1.27.5": "", // the go line already asks for it
			"1.28.0": "",
		} {
			body, err := ProjectTemplates().Render(name, data{Module: "example.com/fx", GoVersion: goVersion, GenModule: true})
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			var goLine, toolchain string
			for _, line := range strings.Split(string(body), "\n") {
				switch fields := strings.Fields(line); {
				case len(fields) == 2 && fields[0] == "go":
					goLine = fields[1]
				case len(fields) == 2 && fields[0] == "toolchain":
					toolchain = fields[1]
				}
			}
			if goLine != goVersion || toolchain != want {
				t.Errorf("%s: go %q, toolchain %q; want go %s, toolchain %q", name, goLine, toolchain, goVersion, want)
			}
		}
	}
}

// A toolchain line only counts where the Go that builds the shipped binary is
// allowed to switch to it. The official golang images set GOTOOLCHAIN=local,
// so the scaffolded builder sets auto before it first runs go; and CI's
// setup-go (which, at v5, installs the `go` line's release) must be left on
// its default.
func TestShippedBinaryIsBuiltWithTheToolchainLine(t *testing.T) {
	t.Parallel()
	body, err := ProjectTemplates().Get("Dockerfile.tmpl")
	if err != nil {
		t.Fatal(err)
	}
	dockerfile := string(body)
	// In the instructions, not the comments, which name go commands too.
	var instructions []string
	for _, line := range strings.Split(dockerfile, "\n") {
		if !strings.HasPrefix(strings.TrimSpace(line), "#") {
			instructions = append(instructions, line)
		}
	}
	code := strings.Join(instructions, "\n")
	builder := strings.Index(code, " AS builder")
	auto, firstGo := strings.Index(code, "\nENV GOTOOLCHAIN=auto\n"), strings.Index(code, "go mod download")
	if builder < 0 || auto < builder || firstGo < auto {
		t.Error("Dockerfile.tmpl must set GOTOOLCHAIN=auto in the builder stage before it runs go")
	}
	err = fs.WalkDir(templateFS, "ci", func(name string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		b, err := templateFS.ReadFile(name)
		if err != nil {
			return err
		}
		if strings.Contains(string(b), "GOTOOLCHAIN") {
			t.Errorf("%s sets GOTOOLCHAIN: CI must be free to switch to go.mod's toolchain line", name)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
