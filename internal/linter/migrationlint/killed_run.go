package migrationlint

import (
	"fmt"
	"path/filepath"
	"regexp"
	"slices"

	"github.com/reliant-labs/forge/internal/migrationver"
	"github.com/reliant-labs/forge/pkg/migratekit"
)

// A KILLED RUN SHOULD LEAVE NOTHING TO REPAIR.
//
// forge's migrator commits a migration together with its version, so a migrate
// job that is killed (a node that goes away, a deploy that is cancelled) leaves
// the schema with both or neither, and the next run goes on. It can do so only
// for a file that is one transaction. Any other file is marked dirty while it
// runs: killed there, every later run is refused until a person has found out
// whether it was applied.
//
// Which files those are is the migrator's own answer (migratekit.SurvivesKill),
// so the two cannot disagree. This rule only says why, and what to write
// instead. It reads the migrations the default branch does not have: one that
// ran somewhere stays as it is.

// RuleKilledRunNeedsRepair is the rule ID for a new migration that leaves the
// schema dirty when its run is killed.
const RuleKilledRunNeedsRepair = "killed-run-needs-repair"

// KilledRunNeedsRepairRemediation is the fix text for a killed-run-needs-repair
// finding; the finding's message names the statement.
const KilledRunNeedsRepairRemediation = "write the migration so that it runs in one transaction: no BEGIN, COMMIT or ROLLBACK of its own, in a DO block neither, and no CALL, EXECUTE or exception handler in a DO block. Build or drop an index CONCURRENTLY with IF [NOT] EXISTS, alone in its file: it is then run again. If the statement has to be as it is, give it a migration file of its own, so that nothing else is in doubt with it, and mark the file with a \"-- forge:allow-killed-run-repair: <why>\" comment"

// allowKilledRunPragmaRe matches the in-file opt-out. It takes a reason: the
// next person to find the schema dirty reads it there. The group is the pragma
// without the reason.
var allowKilledRunPragmaRe = regexp.MustCompile(`(?im)^([ \t]*--[ \t]*forge:allow-killed-run-repair\b)[ \t:—–-]*[^\s:—–-]`)

// lintKilledRuns reports the new migrations of dir a killed run leaves marked
// dirty, once per file and cause. A baseline (`-- forge:adopts`) is left out:
// it only ever runs on an empty database, where the repair is a new one.
func lintKilledRuns(dir string, files []compatFile, adopting []adoptingFile, defaultBranch map[uint64]string) []Finding {
	var findings []Finding
	for _, f := range files {
		base := filepath.Base(f.path)
		v, ok := migrationver.ParseVersion(base)
		if !ok || filepath.Dir(f.path) != filepath.Clean(dir) {
			continue
		}
		if merged, found := defaultBranch[v]; found && filepath.Base(merged) == base {
			continue
		}
		if slices.ContainsFunc(adopting, func(a adoptingFile) bool { return a.version == v }) ||
			allowKilledRunPragmaRe.MatchString(f.content) || migratekit.SurvivesKill([]byte(f.content)) {
			continue
		}
		findings = append(findings, killedRunFindings(f)...)
	}
	return findings
}

func killedRunFindings(f compatFile) []Finding {
	stmts := lexStatements(f.content)
	if len(stmts) == 0 {
		return nil // marked dirty like the others, but nothing in it is in doubt
	}
	var findings []Finding
	seen := map[string]bool{}
	for _, s := range stmts {
		if len(stmts) > 1 && nonTransactional(s.Words) != "" {
			// The file fails as it is: non-transactional-statement says so,
			// and its fix, a file of its own, comes first.
			return nil
		}
		if migratekit.SurvivesKill([]byte(f.content[s.Start:s.End])) {
			continue
		}
		cause := killedRunCause(s.Words)
		if seen[cause] {
			continue
		}
		seen[cause] = true
		findings = append(findings, killedRunFinding(f.path, s.Line, cause))
	}
	if len(findings) == 0 {
		return []Finding{killedRunFinding(f.path, 1, "the file is not provably one transaction")}
	}
	return findings
}

func killedRunFinding(file string, line int, cause string) Finding {
	return Finding{File: file, Line: line, Rule: RuleKilledRunNeedsRepair, Severity: SeverityWarn,
		Message: fmt.Sprintf("%s: a migrate run that is killed in this file leaves the schema marked dirty, and every later run is refused until a person has found out whether the file was applied", cause)}
}

// killedRunCause says why a statement keeps its file out of one transaction
// with its version, as the start of a finding's message.
func killedRunCause(w []string) string {
	at := func(i int, word string) bool { return len(w) > i && w[i] == word }
	index := at(1, "index") && at(2, "concurrently") || at(1, "unique") && at(2, "index") && at(3, "concurrently")
	switch {
	case at(0, "do"):
		return "the DO block ends a transaction, or may hide that it does (CALL, EXECUTE, a handler, a body not in dollar quotes)"
	case at(0, "call"):
		return "a procedure can commit inside"
	case at(0, "begin"), at(0, "start"), at(0, "commit"), at(0, "end"), at(0, "rollback"), at(0, "abort"), at(0, "savepoint"), at(0, "release"):
		return "the file controls its own transaction"
	case at(0, "drop") && index:
		return "DROP INDEX CONCURRENTLY without IF EXISTS cannot be run again"
	case at(0, "create") && index:
		return "CREATE INDEX CONCURRENTLY without IF NOT EXISTS and a name cannot be run again"
	}
	if label := nonTransactional(w); label != "" {
		return label + " cannot run in a transaction"
	}
	if slices.Contains(w, "schema_migrations") || slices.Contains(w, `"schema_migrations"`) {
		return "the file names the migrator's version table"
	}
	if len(w) == 0 {
		return "a statement is not provably part of one transaction"
	}
	return fmt.Sprintf("a statement that starts with %q is not provably part of one transaction", w[0])
}
