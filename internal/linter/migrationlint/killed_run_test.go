package migrationlint

import (
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// killedRunRepo is a repository whose main holds merged, with a feature branch
// checked out that adds added. It returns the migrations directory.
func killedRunRepo(t *testing.T, merged, added map[string]string) string {
	t.Helper()
	if testing.Short() {
		t.Skip("runs git; skipped under -short")
	}
	repo := t.TempDir()
	dir := filepath.Join(repo, "db", "migrations")
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	git("init", "-q", "--initial-branch=main")
	git("config", "user.email", "t@example.com")
	git("config", "user.name", "t")
	for name, body := range merged {
		writeMigrationIn(t, dir, name, body)
	}
	git("add", "-A")
	git("commit", "-qm", "main migrations")
	git("checkout", "-q", "-b", "feature")
	for name, body := range added {
		writeMigrationIn(t, dir, name, body)
	}
	return dir
}

func lintKilledRunDir(t *testing.T, dir string, cfg RuleConfig) Result {
	t.Helper()
	res, err := LintMigrationsDir(dir, cfg)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

const (
	killedRunDo = "DO $$ BEGIN UPDATE a SET id = 1; COMMIT; END $$;"
	wholeDo     = "DO $$ BEGIN UPDATE a SET id = 1; END $$;"
)

var killedRunMerged = map[string]string{
	"20260101000000_a.up.sql":  "CREATE TABLE a (id INT);",
	"20260102000000_do.up.sql": killedRunDo,
}

// Each form a killed run leaves marked dirty is reported on its own line, with
// its cause; the forms that are simply run again, or commit with their
// version, are not.
func TestAKilledRunThatNeedsRepairIsReported(t *testing.T) {
	dir := killedRunRepo(t, killedRunMerged, nil)
	for name, c := range map[string]struct {
		sql  string
		want []string // "line: start of the message"
	}{
		"plain statements":                     {"ALTER TABLE a ADD COLUMN b INT;\nUPDATE a SET b = 1;", nil},
		"a comment only":                       {"-- nothing to do\n", nil},
		"DO block":                             {"ALTER TABLE a ADD COLUMN b INT;\n" + killedRunDo, []string{"2: the DO block ends"}},
		"DO block that commits nothing":        {"ALTER TABLE a ADD COLUMN b INT;\n" + wholeDo, nil},
		"DO block with EXECUTE":                {"DO $$ BEGIN EXECUTE 'UPDATE a SET id = 1'; END $$;", []string{"1: the DO block ends"}},
		"two DO blocks":                        {killedRunDo + "\n" + killedRunDo, []string{"1: the DO block ends"}},
		"CALL":                                 {"CALL backfill();", []string{"1: a procedure"}},
		"its own transaction":                  {"BEGIN;\nALTER TABLE a ADD COLUMN b INT;\nCOMMIT;", []string{"1: the file controls its own transaction"}},
		"DO inside its own transaction":        {"BEGIN;\n" + killedRunDo + "\nCOMMIT;", []string{"1: the file controls", "2: the DO block ends"}},
		"index built with IF NOT EXISTS":       {"CREATE INDEX CONCURRENTLY IF NOT EXISTS a_id ON a (id);", nil},
		"unique index built without it":        {"CREATE UNIQUE INDEX CONCURRENTLY a_id ON a (id);", []string{"1: CREATE INDEX CONCURRENTLY without"}},
		"index dropped with IF EXISTS":         {"DROP INDEX CONCURRENTLY IF EXISTS a_id;", nil},
		"index dropped without it":             {"DROP INDEX CONCURRENTLY a_id;", []string{"1: DROP INDEX CONCURRENTLY without"}},
		"VACUUM":                               {"VACUUM a;", []string{"1: VACUUM cannot run in a transaction"}},
		"the version table":                    {"SELECT 1;\nDELETE FROM schema_migrations;", []string{"2: the file names the migrator's version table"}},
		"marked, with a reason":                {"-- forge:allow-killed-run-repair: batches, each can run again\n" + killedRunDo, nil},
		"marked, without a reason":             {"-- forge:allow-killed-run-repair:\n" + killedRunDo, []string{"2: the DO block ends"}},
		"a DO in a comment and in a string":    {"-- DO $$ x $$\nUPDATE a SET id = length('DO $$ x $$');", nil},
		"a baseline, which runs on empty ones": {"-- forge:adopts goose 20250101000000\n" + killedRunDo, nil},
	} {
		t.Run(name, func(t *testing.T) {
			writeMigrationIn(t, dir, "20260103000000_new.up.sql", c.sql)
			got := findingsForRule(lintKilledRunDir(t, dir, DefaultConfig()), RuleKilledRunNeedsRepair)
			if len(got) != len(c.want) {
				t.Fatalf("findings = %+v, want %v", got, c.want)
			}
			for i, f := range got {
				line, msg, _ := strings.Cut(c.want[i], ": ")
				if filepath.Base(f.File) != "20260103000000_new.up.sql" || line != strconv.Itoa(f.Line) || !strings.HasPrefix(f.Message, msg) || f.Severity != SeverityWarn {
					t.Errorf("finding = %+v, want a warning on line %s: %s", f, line, msg)
				}
			}
		})
	}
}

// A statement that fails next to others is non-transactional-statement's: its
// fix, a file of its own, comes first.
func TestAKilledRunFindingGivesWayToTheStatementThatFails(t *testing.T) {
	dir := killedRunRepo(t, killedRunMerged, map[string]string{
		"20260103000000_new.up.sql": "ALTER TABLE a ADD COLUMN b INT;\nCREATE INDEX CONCURRENTLY a_b ON a (b);",
	})
	res := lintKilledRunDir(t, dir, DefaultConfig())
	if len(findingsForRule(res, RuleNonTransactionalStatement)) != 1 || len(findingsForRule(res, RuleKilledRunNeedsRepair)) != 0 {
		t.Fatalf("findings = %+v, want non-transactional-statement alone", res.Findings)
	}
}

// Without a default branch to compare with, which migrations are new is not
// known, and nobody is asked to rewrite history.
func TestKilledRunsNeedGitToKnowWhatIsNew(t *testing.T) {
	dir := writeMigrations(t, killedRunMerged)
	if got := findingsForRule(lintKilledRunDir(t, dir, DefaultConfig()), RuleKilledRunNeedsRepair); len(got) != 0 {
		t.Fatalf("findings = %+v, want none", got)
	}
}

// Another tool's migrator records versions its own way.
func TestKilledRunsAreForgesMigratorsAlone(t *testing.T) {
	if ok, why := RuleAppliesTo(RuleKilledRunNeedsRepair, "goose"); ok || why == "" {
		t.Fatalf("applies = %t, why = %q", ok, why)
	}
}
