package cli

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/reliant-labs/forge/pkg/testkit"
)

// The scaffolded binary's own `db migrate force`, the only repair a hosted
// database can be reached with, run as its dirty refusal and --help say.
func TestScaffoldedForceRepairsAStoppedMigration(t *testing.T) {
	testkit.Slow(t, "builds the scaffolded db.go with go build, and needs a real postgres",
		testkit.Inputs("internal/templates/project/cmd-tree-db.go.tmpl", "pkg/migratekit/**"))

	bin := filepath.Join(buildScaffoldedMigrator(t, map[string]string{
		"1_accounts.up.sql": "CREATE TABLE accounts (id INT PRIMARY KEY);",
		"2_ledger.up.sql":   "CREATE TABLE ledger (id INT PRIMARY KEY);\nINSERT INTO no_such_table VALUES (1);",
	}), "demo")
	dsn := scratchDatabase(t)
	db := openScratch(t, dsn)
	// step runs `demo db migrate <args>` and wants it to pass, or fail, saying want.
	step := func(ok bool, want string, args ...string) {
		t.Helper()
		cmd := exec.Command(bin, append([]string{"db", "migrate"}, args...)...)
		cmd.Env = append(os.Environ(), "DATABASE_URL="+dsn)
		out, err := cmd.CombinedOutput()
		if (err == nil) != ok || !strings.Contains(string(out), want) {
			t.Fatalf("db migrate %s: err = %v, want passing = %v and %q in:\n%s", strings.Join(args, " "), err, ok, want, out)
		}
	}

	step(false, "no_such_table", "up")
	step(false, "demo db migrate force 2 --applied", "up")
	step(false, "INSERT INTO no_such_table", "force", "2", "--applied")
	step(false, "nothing was recorded", "force", "2", "--applied")
	step(true, "version=2 dirty=true", "status")

	step(false, "--reason goes with --applied", "force", "2", "--reason", "looked")
	step(false, "take the version of a migration", "force", "--applied", "--", "-1")
	step(false, "if any flags in the group", "force", "1", "--applied", "--stopped-at", "2")
	step(false, "the schema is stopped at 2, not at 1", "force", "1", "--applied", "--reason", "looked")
	step(true, "version=2 dirty=true", "status")

	step(true, "forced version 1", "force", "1", "--stopped-at", "2")
	step(true, "version=1 dirty=false", "status")
	step(false, "no_such_table", "up")

	if _, err := db.Exec("CREATE TABLE ledger (id INT PRIMARY KEY)"); err != nil {
		t.Fatal(err)
	}
	step(true, "forced version 2", "force", "2", "--applied", "--reason", "ledger is there")
	step(true, "no pending migrations (version=2)", "up")
	step(true, "forced without checking", "force", "2")
}
