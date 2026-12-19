package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/reliant-labs/forge/internal/config"
	"github.com/reliant-labs/forge/internal/linter/migrationlint"
	"github.com/reliant-labs/forge/pkg/dbanalyze"
	"github.com/reliant-labs/forge/pkg/pgtest"
	"github.com/reliant-labs/forge/pkg/testkit"
)

// runDBAdviseCmd runs `forge db advise args...` and returns stdout and the
// error.
func runDBAdviseCmd(t *testing.T, args ...string) (string, error) {
	t.Helper()
	cmd := newDBCmd()
	var out, errout bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&errout)
	cmd.SetArgs(append([]string{"advise"}, args...))
	err := cmd.Execute()
	return out.String(), err
}

// adviseDoc is the --json document as a consumer reads it.
type adviseDoc struct {
	OK       bool                    `json:"ok"`
	ExitCode int                     `json:"exit_code"`
	Error    string                  `json:"error"`
	Schema   string                  `json:"schema"`
	Target   dbanalyze.TargetInfo    `json:"target"`
	Findings []dbanalyze.Finding     `json:"findings"`
	Summary  dbanalyze.Summary       `json:"summary"`
	Advise   *dbanalyze.AdviseReport `json:"advise"`
	Scope    *dbQueryScope           `json:"scope"`
	Fixes    []adviseFix             `json:"fixes"`
}

func decodeAdviseDoc(t *testing.T, out string) adviseDoc {
	t.Helper()
	var doc adviseDoc
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("not one JSON document: %v\n%s", err, out)
	}
	return doc
}

func TestValidateDBAdviseFlags(t *testing.T) {
	base := dbAdviseOptions{env: "dev", live: true, failOn: "error", timeout: time.Second}
	for name, mut := range map[string]func(*dbAdviseOptions){
		"bad fail-on":          func(o *dbAdviseOptions) { o.failOn = "fatal" },
		"save without live":    func(o *dbAdviseOptions) { o.live, o.save = false, "s.json" },
		"baseline w/o live":    func(o *dbAdviseOptions) { o.live, o.baseline = false, "b.json" },
		"fix without live":     func(o *dbAdviseOptions) { o.live, o.fix = false, true },
		"finding without fix":  func(o *dbAdviseOptions) { o.fixFindings = []string{"abc"} },
		"not an advisor rule":  func(o *dbAdviseOptions) { o.rules = []string{"db-analyze-table-rewrite"} },
		"no timeout":           func(o *dbAdviseOptions) { o.timeout = 0 },
		"sslmode without addr": func(o *dbAdviseOptions) { o.sslmode = "require" },
	} {
		o := base
		mut(&o)
		if err := validateDBAdviseFlags(o); exitCodeForError(err) != exitWrong {
			t.Errorf("%s: err = %v, want exit 1", name, err)
		}
	}
	ok := base
	ok.rules, ok.fix, ok.fixFindings, ok.failOn = []string{dbanalyze.RuleAdviseBloat}, true, []string{"abc"}, "info"
	if err := validateDBAdviseFlags(ok); err != nil {
		t.Errorf("valid flags refused: %v", err)
	}
}

func TestAdviseVerdict(t *testing.T) {
	fs := []dbanalyze.Finding{{Severity: dbanalyze.SeverityInfo}, {Severity: dbanalyze.SeverityWarning}}
	for failOn, want := range map[string]int{"error": exitOK, "warning": exitWrong, "info": exitWrong} {
		if got := exitCodeForError(adviseVerdict(fs, failOn)); got != want {
			t.Errorf("--fail-on %s: exit %d, want %d", failOn, got, want)
		}
	}
	if err := adviseVerdict(nil, "info"); err != nil {
		t.Errorf("no findings: %v", err)
	}
}

// Without --live the command reads the stored report, which Reliant Cloud's
// sampler does not keep yet: exit 2, nothing read, said in the envelope.
func TestDBAdviseStoredReportIsNotBuiltYet(t *testing.T) {
	out, err := runDBAdviseCmd(t, "dev", "--json")
	if exitCodeForError(err) != exitUndetermined {
		t.Fatalf("err = %v, want exit 2", err)
	}
	doc := decodeAdviseDoc(t, out)
	if doc.OK || doc.ExitCode != exitUndetermined || doc.Schema != dbanalyze.SchemaVersion || doc.Summary.Kind != dbanalyze.SummaryKindAdvise ||
		!strings.Contains(doc.Error, "--live") || doc.Advise != nil {
		t.Errorf("doc %+v", doc)
	}
}

// A hosted env's database is the control plane's to read; --live refuses it
// without reaching for it.
func TestDBAdviseLiveRefusesAHostedEnv(t *testing.T) {
	withKCLFixture(t, dbQueryFixture(RuntimeHosted, ""))
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	out, err := runDBAdviseCmd(t, "dev", "--live", "--json")
	if exitCodeForError(err) != exitUndetermined {
		t.Fatalf("err = %v, want exit 2", err)
	}
	if doc := decodeAdviseDoc(t, out); doc.OK || !strings.Contains(doc.Error, "hosted") {
		t.Errorf("doc %+v", doc)
	}
}

// The database's advisor wins over forge's own grading: a severity it sets
// is the finding's, an ignore entry moves the finding to accepted, and
// --rule narrows what is left.
func TestJudgeAdviceAppliesTheDatabaseAdvisor(t *testing.T) {
	snap := &dbanalyze.StatsSnapshot{
		Schema: dbanalyze.StatsSchemaVersion, Database: "app", TakenAt: time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC),
		Tables: []dbanalyze.TableStats{
			{Schema: "public", Name: "orders", Kind: dbanalyze.TableKindTable},
			{Schema: "public", Name: "audit_log", Kind: dbanalyze.TableKindTable},
			{Schema: "public", Name: "customers", Kind: dbanalyze.TableKindTable},
		},
		ForeignKeys: []dbanalyze.ForeignKey{
			{Schema: "public", Table: "orders", Name: "orders_customer_fk", Columns: []string{"customer_id"}, RefSchema: "public", RefTable: "customers", RefColumns: []string{"id"}, OnDelete: "no action", Valid: true},
			{Schema: "public", Table: "audit_log", Name: "audit_customer_fk", Columns: []string{"customer_id"}, RefSchema: "public", RefTable: "customers", RefColumns: []string{"id"}, OnDelete: "no action", Valid: true},
		},
	}
	adv := config.DefaultDatabaseAdvisor()
	adv.Rules = map[string]string{dbanalyze.RuleAdviseFKWithoutIndex: "error"}
	adv.Ignore = []config.DatabaseAdvisorIgnore{{Rule: dbanalyze.RuleAdviseFKWithoutIndex, Relation: "public.audit_log", Reason: "append-only"}}
	doc := dbanalyze.NewDocument()
	judgeAdvice(doc, snap, nil, adv, nil, nil, snap.TakenAt)
	if len(doc.Findings) != 1 || doc.Findings[0].Table != "orders" || doc.Findings[0].Severity != dbanalyze.SeverityError {
		t.Fatalf("findings %+v", doc.Findings)
	}
	if a := doc.Advise; a == nil || a.Database != "app" || len(a.Accepted) != 1 || a.Accepted[0].Table != "audit_log" ||
		a.Accepted[0].AcceptedBy.Reason != "append-only" || a.WindowStart != nil {
		t.Fatalf("advise %+v", doc.Advise)
	}
	var skipped []string
	for _, s := range doc.Summary.Skipped {
		skipped = append(skipped, s.What)
	}
	if !slices.Contains(skipped, dbanalyze.RuleAdviseSlowQuery) || !slices.ContainsFunc(skipped, func(s string) bool { return strings.Contains(s, dbanalyze.RuleAdviseUnusedIndex) }) {
		t.Errorf("skipped %v: no window and no statements must be said", skipped)
	}

	doc = dbanalyze.NewDocument()
	judgeAdvice(doc, snap, nil, config.DefaultDatabaseAdvisor(), nil, []string{dbanalyze.RuleAdviseBloat}, snap.TakenAt)
	if len(doc.Findings) != 0 {
		t.Errorf("--rule bloat kept %+v", doc.Findings)
	}
}

func TestAdviseMigrationName(t *testing.T) {
	f := dbanalyze.Finding{Rule: dbanalyze.RuleAdviseFKWithoutIndex, FindingAdvice: &dbanalyze.FindingAdvice{Table: "orders"}}
	for stmt, want := range map[string]string{
		`CREATE INDEX CONCURRENTLY IF NOT EXISTS "orders_customer_id_idx" ON "public"."orders" ("customer_id")`: "advise_create_orders_customer_id_idx",
		`DROP INDEX CONCURRENTLY IF EXISTS "public"."Orders.Dup"`:                                               "advise_drop_orders_dup",
		`DROP INDEX IF EXISTS "billing"."ix"`:                                                                   "advise_drop_ix",
		`CREATE UNIQUE INDEX CONCURRENTLY IF NOT EXISTS users_email ON public.users USING btree (email)`:        "advise_create_users_email",
		`VACUUM orders`: "advise_fk_without_index_orders",
	} {
		if got := adviseMigrationName(stmt, f); got != want {
			t.Errorf("%s: %q, want %q", stmt, got, want)
		}
	}
}

// adviseFixProject is a forge.yaml project with an empty db/migrations, the
// working directory for the test.
func adviseFixProject(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "forge.yaml"), []byte("name: demo\nmodule_path: github.com/example/demo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "db", "migrations"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	return dir
}

func fixFinding(rule, table, fp string, sql ...string) dbanalyze.Finding {
	return dbanalyze.Finding{Rule: rule, Severity: dbanalyze.SeverityWarning, Message: "m", Fix: "do it by hand",
		FindingAdvice: &dbanalyze.FindingAdvice{Table: table, Fingerprint: fp, SuggestedSQL: sql}}
}

// --fix writes one migration per statement, in order, each marked for
// migration safety; a finding without SQL is said, not written; one
// selected by fingerprint without SQL, or unknown, refuses everything.
func TestWriteAdviseFixes(t *testing.T) {
	testkit.Slow(t, "allocates migration versions through git")
	dir := adviseFixProject(t)
	findings := []dbanalyze.Finding{
		fixFinding(dbanalyze.RuleAdviseFKWithoutIndex, "orders", "fp-fk", `CREATE INDEX CONCURRENTLY IF NOT EXISTS "orders_customer_id_idx" ON "public"."orders" ("customer_id")`),
		fixFinding(dbanalyze.RuleAdviseInvalidIndex, "orders", "fp-inv", `DROP INDEX CONCURRENTLY IF EXISTS "public"."orders_x"`, `CREATE INDEX CONCURRENTLY IF NOT EXISTS orders_x ON public.orders USING btree (x)`),
		fixFinding(dbanalyze.RuleAdviseSlowQuery, "", "fp-slow"),
	}
	if _, err := writeAdviseFixes(dir, "dev", "default", findings, []string{"fp-slow"}); exitCodeForError(err) != exitWrong || !strings.Contains(err.Error(), "no suggested SQL") {
		t.Errorf("a selected finding without SQL: %v", err)
	}
	if _, err := writeAdviseFixes(dir, "dev", "default", findings, []string{"nope"}); exitCodeForError(err) != exitWrong {
		t.Errorf("an unknown fingerprint: %v", err)
	}
	if left, _ := os.ReadDir(filepath.Join(dir, "db", "migrations")); len(left) != 0 {
		t.Fatalf("a refusal wrote %d files", len(left))
	}

	fixes, err := writeAdviseFixes(dir, "dev", "default", findings, nil)
	if err != nil {
		t.Fatalf("fix: %v", err)
	}
	if len(fixes) != 3 || fixes[0].Skipped == "" || fixes[0].Rule != dbanalyze.RuleAdviseSlowQuery {
		t.Fatalf("fixes %+v", fixes)
	}
	if len(fixes[1].Files) != 1 || !strings.HasSuffix(fixes[1].Files[0], "_advise_create_orders_customer_id_idx.up.sql") ||
		len(fixes[2].Files) != 2 || !strings.HasSuffix(fixes[2].Files[0], "_advise_drop_orders_x.up.sql") || !strings.HasSuffix(fixes[2].Files[1], "_advise_create_orders_x.up.sql") ||
		fixes[2].Files[0] >= fixes[2].Files[1] {
		t.Fatalf("files %+v / %+v: one per statement, the drop before the rebuild", fixes[1], fixes[2])
	}
	drop, _ := os.ReadFile(filepath.Join(dir, fixes[2].Files[0]))
	create, _ := os.ReadFile(filepath.Join(dir, fixes[1].Files[0]))
	for _, want := range []string{"-- forge:backward-compatible — drops an index", "-- forge:allow-destructive — db-advise-invalid-index, finding fp-inv", "\nDROP INDEX CONCURRENTLY IF EXISTS \"public\".\"orders_x\";\n"} {
		if !strings.Contains(string(drop), want) {
			t.Errorf("drop migration lacks %q:\n%s", want, drop)
		}
	}
	if !strings.HasPrefix(string(create), "-- forge:backward-compatible — adds an index") || strings.Contains(string(create), "allow-destructive") {
		t.Errorf("create migration:\n%s", create)
	}
	cfg := migrationlint.DefaultConfig()
	cfg.RequireCompatDeclaration = true
	res, err := migrationlint.LintMigrationsDir(filepath.Join(dir, "db", "migrations"), cfg)
	if err != nil || res.HasErrors() || len(res.Scanned) != 3 {
		t.Errorf("the written migrations fail migration safety: %v %+v", err, res.Findings)
	}
}

// --fix writes forge's migration format; a directory another tool applies
// is refused, with nothing written.
func TestWriteAdviseFixesRefusesAnotherMigrationTool(t *testing.T) {
	testkit.Slow(t, "reads the project's declared databases")
	dir := adviseFixProject(t)
	if err := os.WriteFile(filepath.Join(dir, "forge.yaml"), []byte("name: demo\nmodule_path: github.com/example/demo\ndatabase:\n  migrations:\n    tool: goose\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f := fixFinding(dbanalyze.RuleAdviseFKWithoutIndex, "orders", "fp", `CREATE INDEX CONCURRENTLY IF NOT EXISTS "x" ON "orders" ("a")`)
	if _, err := writeAdviseFixes(dir, "dev", "default", []dbanalyze.Finding{f}, nil); exitCodeForError(err) != exitWrong || !strings.Contains(err.Error(), "goose") {
		t.Errorf("a goose directory: %v", err)
	}
}

// End to end on a real Postgres: the workload's DATABASE_URL, findings with
// stable fingerprints, the audit record, --save / --baseline, --fail-on, and
// --fix whose migrations pass migration safety and, applied, resolve the
// findings they were written for.
func TestDBAdviseLiveAgainstPostgres(t *testing.T) {
	testkit.Slow(t, "boots a real postgres (pgtest)")
	dsn, cleanup, err := pgtest.NewURL()
	if err != nil {
		t.Fatalf("pgtest.NewURL: %v", err)
	}
	t.Cleanup(cleanup)
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	if _, err := conn.Exec(ctx, `
		CREATE TABLE customers (id int PRIMARY KEY, email text);
		CREATE TABLE orders (id int PRIMARY KEY, customer_id int REFERENCES customers (id), placed date);
		CREATE INDEX orders_placed_a ON orders (placed);
		CREATE INDEX orders_placed_b ON orders (placed);`); err != nil {
		t.Fatal(err)
	}

	withKCLFixture(t, dbQueryFixture(RuntimeHost, dsn))
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	project, _ := os.Getwd()
	if err := os.MkdirAll(filepath.Join(project, "db", "migrations"), 0o755); err != nil {
		t.Fatal(err)
	}
	base := filepath.Join(t.TempDir(), "base.json")

	out, err := runDBAdviseCmd(t, "dev", "--live", "--json", "--save", base)
	if err != nil {
		t.Fatalf("advise: %v\n%s", err, out)
	}
	doc := decodeAdviseDoc(t, out)
	if !doc.OK || doc.Schema != dbanalyze.SchemaVersion || doc.Summary.Kind != dbanalyze.SummaryKindAdvise || doc.Target.Kind != dbanalyze.TargetLive ||
		doc.Advise == nil || doc.Advise.Tables != 2 || doc.Scope == nil || doc.Scope.Transport != "direct" {
		t.Fatalf("doc %+v", doc)
	}
	byRule := map[string]dbanalyze.Finding{}
	for _, f := range doc.Findings {
		byRule[f.Rule] = f
	}
	fk, dup := byRule[dbanalyze.RuleAdviseFKWithoutIndex], byRule[dbanalyze.RuleAdviseDuplicateIndex]
	if fk.FindingAdvice == nil || fk.Table != "orders" || !slices.Equal(fk.Columns, []string{"customer_id"}) || len(fk.SuggestedSQL) != 1 || fk.Fingerprint == "" {
		t.Fatalf("fk finding %+v", fk)
	}
	if dup.FindingAdvice == nil || dup.Index != "orders_placed_b" || len(dup.SuggestedSQL) != 1 {
		t.Fatalf("duplicate finding %+v", dup)
	}
	audit, err := os.ReadFile(filepath.Join(project, ".forge", "audit", "dev.jsonl"))
	if err != nil || !strings.Contains(string(audit), `"outcome":"ok"`) || !strings.Contains(string(audit), "forge db advise") {
		t.Errorf("audit record: %v\n%s", err, audit)
	}
	if _, err := os.Stat(filepath.Join(project, ".forge", "db-advise", "dev", "default.json")); err != nil {
		t.Errorf("the run kept no report for ignore: %v", err)
	}
	if snap, err := readStatsSnapshotFile(base); err != nil || len(snap.Tables) != 2 {
		t.Fatalf("--save: %v", err)
	}

	// The same findings with the same fingerprints against a baseline,
	// which opens a counter window; --fail-on warning fails the run.
	out, err = runDBAdviseCmd(t, "dev", "--live", "--json", "--baseline", base, "--fail-on", "warning")
	if exitCodeForError(err) != exitWrong {
		t.Fatalf("--fail-on warning: err = %v, want exit 1", err)
	}
	doc = decodeAdviseDoc(t, out)
	if doc.OK || doc.Advise == nil || doc.Advise.BaselineTakenAt == nil || doc.Advise.WindowStart == nil ||
		!slices.ContainsFunc(doc.Findings, func(f dbanalyze.Finding) bool { return f.FindingAdvice != nil && f.Fingerprint == fk.Fingerprint }) {
		t.Fatalf("with a baseline: %+v", doc)
	}

	// The text report names what it found.
	out, err = runDBAdviseCmd(t, "dev", "--live")
	if err != nil || !strings.Contains(out, dbanalyze.RuleAdviseFKWithoutIndex) || !strings.Contains(out, "fingerprint "+fk.Fingerprint) {
		t.Errorf("text: %v\n%s", err, out)
	}

	// --fix the two findings by fingerprint.
	out, err = runDBAdviseCmd(t, "dev", "--live", "--json", "--fix", "--finding", fk.Fingerprint, "--finding", dup.Fingerprint)
	if err != nil {
		t.Fatalf("--fix: %v\n%s", err, out)
	}
	doc = decodeAdviseDoc(t, out)
	if len(doc.Fixes) != 2 || len(doc.Fixes[0].Files) != 1 || len(doc.Fixes[1].Files) != 1 {
		t.Fatalf("fixes %+v", doc.Fixes)
	}
	migDir := filepath.Join(project, "db", "migrations")
	res, err := migrationlint.LintMigrationsDir(migDir, migrationlint.DefaultConfig())
	if err != nil || res.HasErrors() || len(res.Scanned) != 2 {
		t.Fatalf("the fix migrations fail migration safety: %v %+v", err, res.Findings)
	}
	for _, fx := range doc.Fixes {
		body, err := os.ReadFile(filepath.Join(project, fx.Files[0]))
		if err != nil {
			t.Fatal(err)
		}
		// One statement, run outside a transaction as forge's migrator
		// runs a lone CONCURRENTLY statement.
		if _, err := conn.Exec(ctx, string(body)); err != nil {
			t.Fatalf("apply %s: %v", fx.Files[0], err)
		}
	}
	out, err = runDBAdviseCmd(t, "dev", "--live", "--json")
	if err != nil {
		t.Fatalf("after the fix: %v\n%s", err, out)
	}
	for _, f := range decodeAdviseDoc(t, out).Findings {
		if f.FindingAdvice != nil && (f.Fingerprint == fk.Fingerprint || f.Fingerprint == dup.Fingerprint) {
			t.Errorf("the applied fix left %s on %s", f.Rule, adviseSubject(f))
		}
	}
}
