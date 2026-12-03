package ciguard

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	yaml "gopkg.in/yaml.v3"
)

func TestChecksNpmInstallRetries(t *testing.T) {
	// Read the workflow in this process so Go's test cache tracks the input
	// even though a child shell executes the extracted step.
	raw, err := os.ReadFile(ciWorkflow)
	if err != nil {
		t.Fatal(err)
	}
	var wf stepsWorkflow
	if err := yaml.Unmarshal(raw, &wf); err != nil {
		t.Fatal(err)
	}
	var script string
	matches := 0
	for _, step := range wf.Jobs["checks"].Steps {
		if step.Name == "Install web-runtime's npm dependencies" {
			script = step.Run
			matches++
		}
	}
	if matches != 1 || script == "" {
		t.Fatal("expected exactly one npm dependency install run step in Checks")
	}

	for _, tc := range []struct {
		name      string
		succeedOn int
		attempts  int
		wantError bool
	}{
		{"immediate success", 1, 1, false},
		{"transient failure", 2, 2, false},
		{"final attempt success", 3, 3, false},
		{"exhausted retries", 0, 3, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			bin := filepath.Join(root, "bin")
			if err := os.Mkdir(bin, 0o755); err != nil {
				t.Fatal(err)
			}
			for name, body := range map[string]string{
				"npm": `#!/bin/bash
set -eu
attempt=0
if [[ -f "$ATTEMPT_FILE" ]]; then
  read -r attempt < "$ATTEMPT_FILE"
fi
attempt=$((attempt + 1))
printf '%s\n' "$attempt" > "$ATTEMPT_FILE"
printf '%s\n' "$*" >> "$NPM_LOG"
[[ "$attempt" -eq "$SUCCEED_ON" ]]
`,
				"sleep": "#!/bin/bash\nexit 0\n",
			} {
				if err := os.WriteFile(filepath.Join(bin, name), []byte(body), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			log := filepath.Join(root, "npm.log")
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			// Match GitHub Actions' default Linux shell failure semantics.
			cmd := exec.CommandContext(ctx, "bash", "-e", "-c", script)
			cmd.Dir = root
			cmd.Env = append(os.Environ(),
				"PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"),
				"ATTEMPT_FILE="+filepath.Join(root, "attempt"),
				"NPM_LOG="+log,
				fmt.Sprintf("SUCCEED_ON=%d", tc.succeedOn),
			)
			output, err := cmd.CombinedOutput()
			if ctx.Err() != nil {
				t.Fatalf("retry step timed out: %v\n%s", ctx.Err(), output)
			}
			if (err != nil) != tc.wantError {
				t.Fatalf("step error = %v, want error %v\n%s", err, tc.wantError, output)
			}
			rawLog, err := os.ReadFile(log)
			if err != nil {
				t.Fatal(err)
			}
			calls := strings.Split(strings.TrimSpace(string(rawLog)), "\n")
			if len(calls) != tc.attempts {
				t.Fatalf("npm attempts = %d, want %d: %s", len(calls), tc.attempts, rawLog)
			}
			for _, args := range calls {
				if args != "install --no-audit --no-fund --fetch-timeout=60000" {
					t.Errorf("unexpected npm arguments: %q", args)
				}
			}
		})
	}
}
