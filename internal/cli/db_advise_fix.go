package cli

// `forge db advise --fix`: each statement a finding's suggested_sql holds,
// written into a migration of its own under the database's migrations
// directory.
//
// ONE STATEMENT PER FILE. CREATE and DROP INDEX CONCURRENTLY cannot run in a
// transaction block, and forge's migrator runs a file in one unless its only
// statement is such a statement (migrationlint's transaction_block.go). So
// each element of suggested_sql, which dbanalyze already makes one statement
// that must be alone, is one file; a finding with two (an invalid index:
// drop, then rebuild) gets two, versioned in order.
//
// THE MARKERS migration-safety reads are written by forge, not left to the
// reviewer: every file declares itself backward-compatible (an index added
// or dropped changes no result the previous release reads, only how fast it
// is read), and a drop is marked `forge:allow-destructive` with the finding
// it resolves, so `forge project audit` lists it with the other deliberate
// drops.
//
// SELF-LINT. The files are linted with the database's migration-safety rules
// before the command returns; if any written file has an error, every file
// this run wrote is removed and the run fails (exit 1): forge never leaves a
// migration it would refuse.

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/reliant-labs/forge/internal/config"
	"github.com/reliant-labs/forge/internal/linter/migrationlint"
	"github.com/reliant-labs/forge/internal/migrationgit"
	"github.com/reliant-labs/forge/pkg/dbanalyze"
	"github.com/reliant-labs/forge/pkg/migratekit/compat"
)

// adviseFix is what --fix did for one finding.
type adviseFix struct {
	Fingerprint string `json:"fingerprint"`
	Rule        string `json:"rule"`
	// Files are the migrations written for it, project-relative, in the
	// order they apply.
	Files []string `json:"files,omitempty"`
	// Skipped says why nothing was written for it.
	Skipped string `json:"skipped,omitempty"`
	// Lint are the migration-safety warnings on its files.
	Lint []string `json:"lint,omitempty"`
}

// adviseMigrations is where a database's fix migrations go and how they
// are linted.
type adviseMigrations struct {
	dir  string
	tool string
	lint migrationlint.RuleConfig
}

// adviseMigrationsFor is the migrations directory of the database the report
// is about: the declared database of that name, or, in a project whose env
// declaration names no database schema, forge.yaml's one database.
func adviseMigrationsFor(projectDir, database string) (adviseMigrations, error) {
	dbs, err := config.ProjectDatabases(projectDir)
	if err != nil {
		return adviseMigrations{}, exitCodeError{code: exitUndetermined, msg: fmt.Sprintf("--fix: which databases the project declares: %v", err)}
	}
	name := ""
	switch {
	case len(dbs) == 1 && dbs[0].Source == config.DatabaseSourceForgeYAML:
		// forge.yaml's database is the only one the project owns the
		// schema of, whatever the env calls the database it runs.
	case slices.ContainsFunc(dbs, func(d config.DeclaredDatabase) bool { return d.Name == database }):
		name = database
	default:
		return adviseMigrations{}, exitCodeError{code: exitWrong, msg: fmt.Sprintf("--fix: database %q declares no migrations in this project, so there is no directory to write its fix into (forge writes a fix only into the migrations of a database whose schema the project owns)", database)}
	}
	dc, _, err := config.DatabaseFor(projectDir, name)
	if err != nil {
		return adviseMigrations{}, exitCodeError{code: exitWrong, msg: fmt.Sprintf("--fix: %v", err)}
	}
	tool := dc.MigrationTool()
	return adviseMigrations{
		dir:  filepath.Join(projectDir, filepath.FromSlash(dc.MigrationsPath())),
		tool: tool,
		lint: migrationlint.ConfigFromProject(dc.MigrationSafety).ForTool(tool),
	}, nil
}

// writeAdviseFixes writes the migrations of findings: every one with
// suggested SQL, or only those fingerprints selected names. A selected
// fingerprint no reported finding has, or one with no suggested SQL, is
// refused before anything is written.
func writeAdviseFixes(projectDir, env, database string, findings []dbanalyze.Finding, selected []string) ([]adviseFix, error) {
	wrong := func(format string, a ...any) error {
		return exitCodeError{code: exitWrong, msg: fmt.Sprintf(format, a...)}
	}
	var todo []dbanalyze.Finding
	var fixes []adviseFix
	if len(selected) > 0 {
		for _, fp := range selected {
			i := slices.IndexFunc(findings, func(f dbanalyze.Finding) bool { return f.FindingAdvice != nil && f.Fingerprint == fp })
			if i < 0 {
				return nil, wrong("--finding %s: no finding this run reports has that fingerprint (an accepted finding is not reported; run without --fix to list them)", fp)
			}
			f := findings[i]
			if len(f.SuggestedSQL) == 0 {
				return nil, wrong("--finding %s (%s on %s) has no suggested SQL: no statement resolves it safely on its own. %s", fp, f.Rule, adviseSubject(f), f.Fix)
			}
			if !slices.ContainsFunc(todo, func(x dbanalyze.Finding) bool { return x.Fingerprint == fp }) {
				todo = append(todo, f)
			}
		}
	} else {
		for _, f := range findings {
			if f.FindingAdvice == nil {
				continue
			}
			if len(f.SuggestedSQL) == 0 {
				fixes = append(fixes, adviseFix{Fingerprint: f.Fingerprint, Rule: f.Rule, Skipped: "no suggested SQL: " + firstNonEmptyString(f.Fix, "no statement resolves it on its own")})
				continue
			}
			todo = append(todo, f)
		}
	}
	if len(todo) == 0 {
		return fixes, nil
	}
	mig, err := adviseMigrationsFor(projectDir, database)
	if err != nil {
		return fixes, err
	}
	if mig.tool != "" && mig.tool != config.MigrationToolForge {
		return fixes, wrong("--fix writes forge migrations (<version>_<name>.up.sql), and database %s's migrations are applied by %s: write the statements in its format by hand", database, mig.tool)
	}
	if err := os.MkdirAll(mig.dir, 0o755); err != nil {
		return fixes, wrong("--fix: %v", err)
	}

	// One file per distinct statement, in the findings' order.
	type planned struct {
		finding int
		stmt    string
	}
	var plan []planned
	byStmt := map[string]int{}
	for i, f := range todo {
		for _, stmt := range f.SuggestedSQL {
			stmt = strings.TrimRight(strings.TrimSpace(stmt), ";")
			if _, dup := byStmt[stmt]; dup {
				continue
			}
			byStmt[stmt] = len(plan)
			plan = append(plan, planned{finding: i, stmt: stmt})
		}
	}
	versions, err := migrationgit.NextN(mig.dir, len(plan))
	if err != nil {
		return fixes, wrong("--fix: allocate migration versions: %v", err)
	}
	written := make([]string, len(plan))
	removeAll := func() {
		for _, p := range written {
			if p != "" {
				_ = os.Remove(p)
			}
		}
	}
	for i, p := range plan {
		f := todo[p.finding]
		path := filepath.Join(mig.dir, versions[i]+"_"+adviseMigrationName(p.stmt, f)+".up.sql")
		if _, err := os.Stat(path); err == nil {
			removeAll()
			return fixes, wrong("--fix: %s already exists", path)
		}
		if err := os.WriteFile(path, []byte(adviseMigrationBody(env, f, p.stmt)), 0o644); err != nil { //nolint:gosec // a migration, as `forge db migration new` writes it
			removeAll()
			return fixes, wrong("--fix: %v", err)
		}
		written[i] = path
	}

	res, err := migrationlint.LintMigrationsDir(mig.dir, mig.lint)
	if err != nil {
		removeAll()
		return fixes, wrong("--fix: lint the written migrations: %v", err)
	}
	mine := map[string]int{}
	for i, p := range written {
		mine[filepath.Clean(p)] = i
	}
	lintOf := map[int][]string{}
	var refused []string
	for _, lf := range res.Findings {
		i, ok := mine[filepath.Clean(lf.File)]
		if !ok {
			continue
		}
		line := fmt.Sprintf("%s:%d: %s [%s] %s", relOrAbs(projectDir, lf.File), lf.Line, lf.Severity, lf.Rule, lf.Message)
		if lf.Severity == migrationlint.SeverityError {
			refused = append(refused, line)
		}
		lintOf[plan[i].finding] = append(lintOf[plan[i].finding], line)
	}
	if len(refused) > 0 {
		removeAll()
		return fixes, wrong("--fix: the migration-safety lint refuses what forge wrote, so it removed every file it wrote:\n  %s", strings.Join(refused, "\n  "))
	}
	for fi, f := range todo {
		fx := adviseFix{Fingerprint: f.Fingerprint, Rule: f.Rule, Lint: lintOf[fi]}
		for _, stmt := range f.SuggestedSQL {
			i := byStmt[strings.TrimRight(strings.TrimSpace(stmt), ";")]
			rel := filepath.ToSlash(relOrAbs(projectDir, written[i]))
			if !slices.Contains(fx.Files, rel) {
				fx.Files = append(fx.Files, rel)
			}
		}
		fixes = append(fixes, fx)
	}
	return fixes, nil
}

// adviseIndexStmtRE reads the verb and the index a suggested statement acts
// on. Groups: 1 the verb, 2 the index (quoted or bare, maybe qualified).
var adviseIndexStmtRE = regexp.MustCompile(`(?is)^\s*(create|drop)\s+(?:unique\s+)?index\s+(?:concurrently\s+)?(?:if\s+(?:not\s+)?exists\s+)?((?:"(?:[^"]|"")+"|[a-z_][\w$]*)(?:\s*\.\s*(?:"(?:[^"]|"")+"|[a-z_][\w$]*))?)`)

// adviseMigrationName names a fix migration by what it does to which index:
// advise_create_orders_customer_id_idx; else by the finding.
func adviseMigrationName(stmt string, f dbanalyze.Finding) string {
	name := "advise_" + strings.TrimPrefix(f.Rule, "db-advise-") + "_" + f.Table
	if m := adviseIndexStmtRE.FindStringSubmatch(stmt); m != nil {
		// The index's own name: the last part of a qualified one.
		parts := adviseIdentRE.FindAllString(m[2], -1)
		ident := parts[len(parts)-1]
		if strings.HasPrefix(ident, `"`) {
			ident = strings.ReplaceAll(ident[1:len(ident)-1], `""`, `"`)
		}
		name = "advise_" + strings.ToLower(m[1]) + "_" + ident
	}
	name = strings.Trim(adviseNameUnsafe.ReplaceAllString(strings.ToLower(name), "_"), "_")
	for strings.Contains(name, "__") {
		name = strings.ReplaceAll(name, "__", "_")
	}
	if len(name) > 80 {
		name = strings.TrimRight(name[:80], "_")
	}
	return name
}

var (
	adviseIdentRE    = regexp.MustCompile(`"(?:[^"]|"")+"|[A-Za-z_][\w$]*`)
	adviseNameUnsafe = regexp.MustCompile(`[^a-z0-9_]+`)
)

// adviseMigrationBody is one fix migration: the markers migration-safety
// reads, what wrote it and why, then the statement alone.
func adviseMigrationBody(env string, f dbanalyze.Finding, stmt string) string {
	drop := strings.HasPrefix(strings.ToUpper(strings.TrimSpace(stmt)), "DROP")
	var b strings.Builder
	if drop {
		fmt.Fprintf(&b, "%s — drops an index; the previous release's queries return the same rows without it\n", compat.Directive)
		fmt.Fprintf(&b, "-- forge:allow-destructive — %s, finding %s\n", f.Rule, f.Fingerprint)
	} else {
		fmt.Fprintf(&b, "%s — adds an index; the previous release's queries return the same rows with it\n", compat.Directive)
	}
	b.WriteString("--\n")
	fmt.Fprintf(&b, "-- Written by `%s db advise %s --fix` for %s on %s (finding %s):\n", Name(), env, f.Rule, adviseSubject(f), f.Fingerprint)
	for _, l := range wrapComment(oneLine(f.Message, 600), 76) {
		fmt.Fprintf(&b, "--   %s\n", l)
	}
	if strings.Contains(strings.ToUpper(stmt), "CONCURRENTLY") {
		b.WriteString("-- CONCURRENTLY cannot run inside a transaction block, so this statement is\n")
		b.WriteString("-- alone in its file: forge's migrator runs a lone statement outside one.\n")
	}
	b.WriteString("\n")
	b.WriteString(stmt + ";\n")
	return b.String()
}

// wrapComment breaks s into lines of at most width bytes at spaces.
func wrapComment(s string, width int) []string {
	var lines []string
	line := ""
	for _, w := range strings.Fields(s) {
		if line != "" && len(line)+1+len(w) > width {
			lines = append(lines, line)
			line = ""
		}
		if line != "" {
			line += " "
		}
		line += w
	}
	if line != "" {
		lines = append(lines, line)
	}
	return lines
}
