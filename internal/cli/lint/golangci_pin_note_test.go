package lint

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

// golangciLane is the sweep's own golangci-lint lane.
func golangciLane(t *testing.T) linterStep {
	t.Helper()
	for _, step := range lintPipeline() {
		if step.name == "golangci-lint" {
			return step
		}
	}
	t.Fatal("no golangci-lint lane")
	return linterStep{}
}

// A golangci-lint that is not the pin is named once per run, on a red and a
// green lane, and under --quiet on a red one only. It judges all the same: the
// binary and the findings are what they were.
func TestOffPinGolangciLintIsNamed(t *testing.T) {
	const pin = "v2.14.0" // the fake's
	cases := []struct {
		name            string
		version, asked  string
		quiet, red      bool
		wantNamedAsPath string // "" = no line
	}{
		{name: "older", version: "v2.13.1", wantNamedAsPath: "v2.13.1"},
		{name: "newer", version: "v2.17.0", wantNamedAsPath: "v2.17.0"},
		{name: "equal", version: pin},
		{name: "equal, red", version: pin, red: true},
		{name: "unknown", version: "(devel)"},
		{name: "a wrapper script is asked", asked: "v2.13.1", wantNamedAsPath: "v2.13.1"},
		{name: "quiet, green", version: "v2.13.1", quiet: true},
		{name: "quiet, red", version: "v2.13.1", quiet: true, red: true, wantNamedAsPath: "v2.13.1"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			run := func(version string) (*fakeToolchain, []lintStepOutcome) {
				f := newFakeToolchain(t)
				f.builtWith[f.onPath] = "go1.27.0"
				f.versions[f.onPath] = version
				if tc.red {
					f.outputs[f.onPath] = golangciOutput{stdout: "a.go:1:1: too many (revive)\n", err: errors.New("exit status 1")}
				}
				toolchain := f.toolchainFor()
				toolchain.reportedVersion = func(string) (string, string) { return tc.asked, "" }
				rc := f.runCtx(moduleDir(t, "1.27"))
				rc.golangciMemo = newGolangciMemo(toolchain)
				rc.quiet = tc.quiet
				// The lane twice: the line is the run's, not the lane's.
				return f, collectLintOutcomesFrom(rc, []linterStep{golangciLane(t), golangciLane(t)})
			}
			f, outcomes := run(tc.version)

			if tc.wantNamedAsPath == "" {
				if len(f.notices) != 0 {
					t.Fatalf("notices = %q, want none", f.notices)
				}
			} else {
				if len(f.notices) != 1 {
					t.Fatalf("notices = %q, want one", f.notices)
				}
				for _, want := range []string{f.onPath, tc.wantNamedAsPath, "pin " + pin, "forge tools install golangci-lint"} {
					if !strings.Contains(f.notices[0], want) {
						t.Errorf("notice %q does not name %q", f.notices[0], want)
					}
				}
			}
			if len(f.runs) != 2 || f.runs[0] != f.onPath || len(f.installs) != 0 {
				t.Errorf("runs %v, installs %v: PATH's binary lints, nothing is built", f.runs, f.installs)
			}
			// What the run reports (and --json prints) is what the pin reports.
			_, onPin := run(pin)
			got, gated := flattenLintOutcomes(outcomes)
			want, wantGated := flattenLintOutcomes(onPin)
			if gated != wantGated || gated != tc.red || !reflect.DeepEqual(got, want) {
				t.Errorf("findings %v (gated %v), on the pin %v (gated %v)", got, gated, want, wantGated)
			}
		})
	}
}

// Through the command itself: `--quiet` names the binary on stderr when the
// golangci-lint lane fails and says nothing when it passes, and stdout never
// carries the line.
func TestQuietLintNamesAnOffPinGolangciLintOnlyWhenItFails(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake golangci-lint is a shell script")
	}
	for _, tc := range []struct {
		name, body string
		red        bool
	}{
		{"red", "echo 'a.go:1:1: too many (revive)'; exit 1", true},
		{"green", "echo '0 issues.'", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := lintProject(t, migrationsOffYAML)
			for name, body := range map[string]string{"go.mod": "module example.com/m\n\ngo 1.21\n", "a.go": "package m\n"} {
				if err := os.WriteFile(filepath.Join(root, name), []byte(body), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			bin := t.TempDir()
			script := "#!/bin/sh\nif [ \"$1\" = --version ]; then echo 'golangci-lint has version 1.0.0 built with go1.99.0 from x'; exit 0; fi\n" + tc.body + "\n"
			if err := os.WriteFile(filepath.Join(bin, "golangci-lint"), []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

			stopErr, stopOut := captureStderrForPin(t), captureStdout(t)
			err := runLintStructured(t.Context(), lintFlags{lanes: []string{"golangci-lint"}, quiet: true}, []string{"./..."})
			stdout, stderr := stopOut(), stopErr()
			if (err != nil) != tc.red {
				t.Fatalf("lint error = %v, red = %v\n%s%s", err, tc.red, stdout, stderr)
			}
			want := 0
			if tc.red {
				want = 1
			}
			if got := strings.Count(stderr, "not forge's pin"); got != want {
				t.Errorf("stderr names the binary %d times, want %d:\n%s", got, want, stderr)
			}
			if strings.Contains(stdout, "forge's pin") {
				t.Errorf("stdout carries the line:\n%s", stdout)
			}
		})
	}
}

// captureStderrForPin is captureStdout for stderr, where the run's notices go.
func captureStderrForPin(t *testing.T) func() string {
	t.Helper()
	orig := os.Stderr
	f, err := os.CreateTemp(t.TempDir(), "stderr")
	if err != nil {
		t.Fatal(err)
	}
	os.Stderr = f
	return func() string {
		os.Stderr = orig
		_ = f.Close()
		b, err := os.ReadFile(f.Name())
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
}
