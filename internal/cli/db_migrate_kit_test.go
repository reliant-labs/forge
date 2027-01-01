package cli

import (
	"bytes"
	"strings"
	"testing"
)

// A DSN nothing listens on: these refusals must come before any connection.
const unreachableDSN = "postgres://nobody:nothing@127.0.0.1:1/none?sslmode=disable&connect_timeout=1"

// A project that has not written its first migration has nothing to apply,
// which is success — the same answer the scaffolded binary gives.
func TestRunMigrateUp_EmptyDirectoryIsNothingToApply(t *testing.T) {
	var out bytes.Buffer
	if err := runMigrateUp(&out, unreachableDSN, t.TempDir()); err != nil {
		t.Fatalf("migrate up over an empty directory: %v", err)
	}
	if !strings.Contains(out.String(), "nothing to apply") {
		t.Errorf("output = %q; want it to say there is nothing to apply", out.String())
	}
}

func TestRunMigrateForce_RefusesANonVersion(t *testing.T) {
	for _, arg := range []string{"latest", "-2", "1.5"} {
		err := runMigrateForce(&bytes.Buffer{}, unreachableDSN, t.TempDir(), arg, migrateForceOptions{})
		if err == nil || !strings.Contains(err.Error(), "is not a migration version") {
			t.Errorf("force %q: err = %v; want a refusal naming the argument", arg, err)
		}
	}
}

// With --stopped-at the version is one to step back to, so -1 ("no version")
// is not one either. Refused before any connection.
func TestRunMigrateForce_StoppedAtRefusesANonVersion(t *testing.T) {
	stoppedAt := uint(3)
	for _, arg := range []string{"latest", "-1", "1.5"} {
		err := runMigrateForce(&bytes.Buffer{}, unreachableDSN, t.TempDir(), arg, migrateForceOptions{stoppedAt: &stoppedAt})
		if err == nil || !strings.Contains(err.Error(), "is not a migration version to step back to") {
			t.Errorf("force %q --stopped-at 3: err = %v; want a refusal naming the argument", arg, err)
		}
	}
}

// Flags that don't go together are refused before the database is opened.
func TestMigrateForceOptions(t *testing.T) {
	stoppedAt := uint(3)
	for name, c := range map[string]struct {
		opts migrateForceOptions
		want string
	}{
		"none":                 {migrateForceOptions{}, ""},
		"step back":            {migrateForceOptions{stoppedAt: &stoppedAt}, ""},
		"applied":              {migrateForceOptions{applied: true}, ""},
		"applied, with reason": {migrateForceOptions{applied: true, reason: "looked"}, ""},
		"both":                 {migrateForceOptions{applied: true, stoppedAt: &stoppedAt}, "pass one of them"},
		"reason alone":         {migrateForceOptions{reason: "looked"}, "--reason goes with --applied"},
	} {
		err := c.opts.validate()
		if (err == nil) != (c.want == "") || err != nil && !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}
	for _, arg := range []string{"-1", "x"} {
		if err := runMigrateForce(&bytes.Buffer{}, unreachableDSN, t.TempDir(), arg, migrateForceOptions{applied: true}); err == nil || !strings.Contains(err.Error(), "is not the version of a stopped migration") {
			t.Errorf("force %s --applied: %v; want a refusal naming the argument", arg, err)
		}
	}
}
