package cli

// `forge db advise <env>` — the query & schema advisor on an environment's
// database: foreign keys no index serves, duplicate, invalid and unused
// indexes, large tables read in full, slow statements, bloat. The rules, the
// snapshot they read and the document are forge/pkg/dbanalyze's (Advise,
// StatsSnapshot, forge.db-analyze/v1 with summary.kind "advise"); this file
// decides where the snapshot comes from, grades the findings by the
// database's forge.DatabaseAdvisor, and prints them. `--fix` writes the
// migrations (db_advise_fix.go); `ignore` writes an accepted finding into
// the database's KCL (db_advise_ignore.go).
//
// WHERE THE SNAPSHOT COMES FROM. Two sources, one report:
//
//	--live   a snapshot taken now, through the route `forge db query` reads
//	         the env's database by (db_query.go: the workload's
//	         DATABASE_URL, a port-forward to a cluster or external
//	         database, --addr), as the same read-only role, under the same
//	         data_access policy and recorded in the same audit file. A
//	         --baseline snapshot an earlier run --save'd gives the runtime
//	         rules their window.
//	(none)   the report Reliant Cloud's advisor sampler stores for the env
//	         (design G, control-plane PRs 1-3). It is not built yet:
//	         readStoredAdviseReport is the seam, and refuses (exit 2)
//	         until it is.
//
// A hosted env's database is read by the control plane alone, which takes no
// advisor snapshot yet, so --live refuses one (exit 2) instead of reaching
// it another way.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/spf13/cobra"

	"github.com/reliant-labs/forge/internal/atomicfile"
	"github.com/reliant-labs/forge/internal/cli/lint"
	"github.com/reliant-labs/forge/internal/config"
	"github.com/reliant-labs/forge/pkg/dbanalyze"
)

// dbAdviseSnapshotAuditSQL is what the audit record says was run: a fixed
// set of catalog and statistics reads (dbanalyze.StatsSnapshot), never a
// statement of the user's.
const dbAdviseSnapshotAuditSQL = "-- forge db advise: read the catalog and statistics counters (pkg/dbanalyze StatsSnapshot)"

// defaultAdviseTimeout bounds each statement of the snapshot.
const defaultAdviseTimeout = 30 * time.Second

type dbAdviseOptions struct {
	env     string
	live    bool
	jsonOut bool
	// rules narrows the report to these rule ids (--rule).
	rules []string
	// failOn is the lowest severity that fails the run: error, warning or
	// info.
	failOn string
	// baseline and save are snapshot files: an earlier one the runtime
	// rules diff against, and where to keep this one.
	baseline string
	save     string
	timeout  time.Duration
	// fix writes the migrations of the reported findings (--fix), or of
	// fixFindings only (--finding) when any are named.
	fix         bool
	fixFindings []string
	// The route to the database, as `forge db query` takes it.
	workload          string
	workloadSet       bool
	database          string
	confirmEnv        string
	reason            string
	addr              string
	sslmode           string
	appRole           bool
	allowWritableRole bool
}

// queryOptions is the route as `forge db query` resolves it.
func (o dbAdviseOptions) queryOptions(progress io.Writer) dbQueryOptions {
	return dbQueryOptions{
		env: o.env, workload: o.workload, workloadSet: o.workloadSet, database: o.database,
		timeout: o.timeout, confirmEnv: o.confirmEnv, reason: o.reason, addr: o.addr, sslmode: o.sslmode,
		appRole: o.appRole, allowWritableRole: o.allowWritableRole, progress: progress,
	}
}

func newDBAdviseCommand() *cobra.Command {
	var o dbAdviseOptions
	cmd := &cobra.Command{
		Use:   "advise <env> --live [--json] [--fix]",
		Short: "Advise on an environment's database: missing, duplicate, invalid and unused indexes, full scans, slow queries, bloat",
		Long: `Judge an environment's database as it is: its catalog (which indexes exist and
which foreign keys they serve) and how it has been used (which indexes are
read, which tables are scanned in full, which statements are slow). The rules
are forge db analyze's engine (pkg/dbanalyze Advise); the database's
forge.DatabaseAdvisor (deploy/kcl) sets their thresholds and severities and
lists the findings accepted on purpose.

  ` + dbanalyze.RuleAdviseFKWithoutIndex + `  a foreign key no index leads with
  ` + dbanalyze.RuleAdviseDuplicateIndex + `   an index another one makes redundant
  ` + dbanalyze.RuleAdviseInvalidIndex + `     an index a failed CONCURRENTLY build left invalid
  ` + dbanalyze.RuleAdviseUnusedIndex + `      an index no scan read over unused_window_days
  ` + dbanalyze.RuleAdviseLargeSeqScan + `     a large table read in full, over and over
  ` + dbanalyze.RuleAdviseSlowQuery + `        a statement whose mean time reaches slow_query_mean_ms
  ` + dbanalyze.RuleAdviseBloat + `            dead rows a large share of a table's rows

--live takes a snapshot of the database now, read-only, through the route
` + "`" + Name() + ` db query` + "`" + ` reads it by: the workload's DATABASE_URL (--workload,
default "api"), a port-forward to a cluster or external database (--database),
or your own route (--addr). It reads as the same read-only role, under the
env's data_access policy (an audited env needs --confirm-env <env> and
--reason), and records the read in .forge/audit/<env>.jsonl. A hosted env's
database is refused (exit 2): the control plane reads it, and takes no
advisor snapshot yet. Without --live the command reads the report Reliant
Cloud's advisor sampler stores; that sampler is not built yet, so it refuses
(exit 2).

The runtime rules (unused-index, large-seqscan) compare counters over a
window: --save <file> keeps this snapshot, and a later run's --baseline <file>
judges the change since it. Without a baseline the window starts at the
counters' last reset, when the server knows it. Statement counters need
pg_stat_statements (spec.extensions.pgStatStatements on a ManagedDatabase).

Findings carry suggested_sql where one statement per migration file resolves
them. --fix writes each into its own migration under the database's
migrations directory (CREATE / DROP INDEX CONCURRENTLY, alone in its file,
declared backward-compatible; a drop also marked forge:allow-destructive),
then lints the files with the migration-safety rules and removes them all if
any fails. --finding <fingerprint> (repeatable) fixes only the findings named,
and refuses one with no suggested SQL.

` + "`" + Name() + ` db advise ignore <fingerprint> --reason "<why>"` + "`" + ` accepts a finding: it
writes a forge.DatabaseAdvisorIgnore into the database's KCL declaration.

Output: a table, or --json: forge.db-analyze/v1 with summary.kind "advise",
the advise block (snapshot, window, accepted findings), scope, fixes and ok.
Every run also keeps that document in .forge/db-advise/<env>/<database>.json,
where ignore resolves a fingerprint.

Exit codes: 0 no finding at or above --fail-on (default error); 1 a finding
at or above it, or the request is wrong (a flag, the policy, a --fix the
migration-safety lint refuses); 2 forge could not look (no stored report, a
hosted env, the database unreachable, the snapshot failed).

Examples:
  ` + Name() + ` db advise dev --live
  ` + Name() + ` db advise dev --live --save /tmp/dev-base.json
  ` + Name() + ` db advise dev --live --baseline /tmp/dev-base.json --json
  ` + Name() + ` db advise dev --live --fix --finding 3f9c0a1e2b4d
  ` + Name() + ` db advise prod --live --database ledger --confirm-env prod --reason "ISS-7f3a"`,
		Args: func(cmd *cobra.Command, args []string) error {
			if len(args) != 1 {
				return fmt.Errorf("use: %s db advise <env> --live", Name())
			}
			return nil
		},
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			if f := cmd.Flags().Lookup("db"); f != nil && f.Changed {
				return fmt.Errorf("forge db advise reads an env's database: name it with --database <name>, not --db")
			}
			o.env = args[0]
			o.workloadSet = cmd.Flags().Changed("workload")
			return runDBAdvise(cmd.Context(), cmd.OutOrStdout(), cmd.ErrOrStderr(), o)
		},
	}
	f := cmd.Flags()
	f.BoolVar(&o.live, "live", false, "Take a snapshot of the env's database now (read-only), instead of reading a stored report")
	f.BoolVar(&o.jsonOut, "json", false, "Print the forge.db-analyze/v1 document (summary.kind \"advise\")")
	f.StringArrayVar(&o.rules, "rule", nil, "Report only this rule's findings (repeatable)")
	f.StringVar(&o.failOn, "fail-on", "error", "Lowest severity that fails the run (exit 1): error, warning or info")
	f.StringVar(&o.baseline, "baseline", "", "An earlier snapshot (from --save) the runtime rules judge the change since")
	f.StringVar(&o.save, "save", "", "Write this snapshot to `file`, for a later run's --baseline")
	f.DurationVar(&o.timeout, "timeout", defaultAdviseTimeout, "Statement timeout of each read of the snapshot")
	f.BoolVar(&o.fix, "fix", false, "Write a migration for each reported finding's suggested SQL, one statement per file")
	f.StringArrayVar(&o.fixFindings, "finding", nil, "With --fix: fix only the finding with this fingerprint (repeatable)")
	f.StringVar(&o.workload, "workload", "api", "Workload whose database to read")
	f.StringVar(&o.database, "database", "", "ManagedDatabase or ExternalDatabase to read, when the env declares several")
	f.StringVar(&o.confirmEnv, "confirm-env", "", "Required on a real env: the env name again")
	f.StringVar(&o.reason, "reason", "", "Required on a real env: why you are reading it (at most 500 characters)")
	f.StringVar(&o.addr, "addr", "", "Dial host:port directly (your VPN, kubectl port-forward or bastion) instead of forge's own transport")
	f.StringVar(&o.sslmode, "sslmode", "", "With --addr on a cluster database: verify-full (default), require or disable")
	f.BoolVar(&o.appRole, "app-role", false, "On a local env reached by the workload's DATABASE_URL, read as the app's own role instead of the read-only one")
	f.BoolVar(&o.allowWritableRole, "allow-writable-role", false, "On a real env, read as a role that can do more than read")
	cmd.AddCommand(newDBAdviseIgnoreCommand())
	return cmd
}

// dbAdviseDocument is the --json document: forge.db-analyze/v1 (its
// exit_code and error are the process's) with ok, the route it read, and
// the migrations --fix wrote.
type dbAdviseDocument struct {
	OK bool `json:"ok"`
	*dbanalyze.Document
	Scope *dbQueryScope `json:"scope,omitempty"`
	Fixes []adviseFix   `json:"fixes,omitempty"`
}

// adviseRun is what one run read and judged.
type adviseRun struct {
	doc      *dbanalyze.Document
	scope    *dbQueryScope
	fixes    []adviseFix
	database string
}

func runDBAdvise(ctx context.Context, out, errOut io.Writer, o dbAdviseOptions) error {
	run := &adviseRun{doc: dbanalyze.NewDocument()}
	run.doc.Summary.Kind = dbanalyze.SummaryKindAdvise
	err := adviseInto(ctx, errOut, o, run)
	if err == nil {
		err = adviseVerdict(run.doc.Findings, o.failOn)
	}
	run.doc.ExitCode, run.doc.Error = exitCodeForError(err), ""
	if err != nil {
		run.doc.Error = err.Error()
	}
	doc := dbAdviseDocument{OK: err == nil, Document: run.doc, Scope: run.scope, Fixes: run.fixes}
	if run.doc.Advise != nil {
		if cerr := saveAdviseReport(projectDirForKCL(), o.env, run.database, doc); cerr != nil {
			fmt.Fprintf(errOut, "note: could not keep the report for `%s db advise ignore` (%v)\n", Name(), cerr)
		}
	}
	if o.jsonOut {
		if werr := writeJSONDocument(out, doc); werr != nil {
			return werr
		}
		return err
	}
	if run.doc.Advise != nil {
		writeDBAdviseText(out, o, run)
	}
	return err
}

// adviseInto reads the snapshot, judges it and, with --fix, writes the
// migrations, filling run.
func adviseInto(ctx context.Context, errOut io.Writer, o dbAdviseOptions, run *adviseRun) error {
	if err := validateDBAdviseFlags(o); err != nil {
		return err
	}
	if !o.live {
		return readStoredAdviseReport(ctx, o)
	}
	var baseline *dbanalyze.StatsSnapshot
	if o.baseline != "" {
		b, err := readStatsSnapshotFile(o.baseline)
		if err != nil {
			return exitCodeError{code: exitWrong, msg: fmt.Sprintf("--baseline %s: %v", o.baseline, err)}
		}
		baseline = b
	}
	projectDir := projectDirForKCL()
	cfg, err := loadProjectConfig()
	if err != nil && !errors.Is(err, ErrProjectConfigNotFound) {
		return exitCodeError{code: exitUndetermined, msg: err.Error()}
	}
	e, unstarted, err := readEnvStackEntities(ctx, projectDir, o.env)
	if err != nil {
		return exitCodeError{code: exitUndetermined, msg: err.Error()}
	}
	qo := o.queryOptions(errOut)
	if adviseReadsHosted(e, qo) {
		return exitCodeError{code: exitUndetermined, msg: fmt.Sprintf("%s's database is hosted: the control plane reads it, and takes no advisor snapshot yet (Reliant Cloud's advisor sampler is not built), so --live cannot read it. A database you can route to (an ExternalDatabase, --addr) can be read", o.env)}
	}
	target, err := resolveDBQueryTransport(ctx, qo, projectDir, e)
	if err != nil {
		return err
	}
	if target.close != nil {
		defer target.close()
	}
	if target.scope.Transport == "direct" && unstarted.previewsDSN(target.dsn) {
		return exitCodeError{code: exitUndetermined, msg: unstarted.refusal("its database", "pass --addr to name the server explicitly").Error()}
	}
	target.scratch = e.Lifecycle == lifecycleLocal || e.Lifecycle == lifecycleEphemeral
	run.scope = &target.scope
	run.database = adviseDatabaseName(e, target.scope, o.database)
	adv := advisorOfEnvDatabase(e, run.database, analyzeConfigOf(cfg))
	if !adv.Enabled {
		run.doc.Advise = dbanalyze.NewAdviseReport(nil, nil)
		run.doc.Advise.Database = run.database
		run.doc.Summary.Reason = fmt.Sprintf("database %s turns the advisor off (forge.DatabaseAdvisor.enabled = False): nothing was read", run.database)
		return nil
	}
	if err := checkDBQueryPolicy(qo, target.scope.Policy); err != nil {
		return err
	}
	snap, info, err := takeLiveSnapshot(ctx, qo, target, errOut)
	if err != nil {
		return err
	}
	if o.save != "" {
		if err := writeStatsSnapshotFile(o.save, snap); err != nil {
			return exitCodeError{code: exitWrong, msg: fmt.Sprintf("--save %s: %v", o.save, err)}
		}
	}
	run.doc.Target = info
	judgeAdvice(run.doc, snap, baseline, adv, cfg, o.rules, time.Now())
	if o.fix {
		fixes, err := writeAdviseFixes(projectDir, o.env, run.database, run.doc.Findings, o.fixFindings)
		run.fixes = fixes
		if err != nil {
			return err
		}
	}
	return nil
}

// errStoredAdviseReport is readStoredAdviseReport's answer until Reliant
// Cloud's advisor sampler stores a report forge can read.
var errStoredAdviseReport = errors.New("the stored advisor report is not built yet")

// readStoredAdviseReport is the seam for the report Reliant Cloud's advisor
// sampler will store per env and database (AppDatabaseService
// GetAdvisorReport, design G control-plane PR 3): the same document, judged
// on the sampler's snapshots. Until it exists the command refuses, exit 2:
// nothing was read.
func readStoredAdviseReport(_ context.Context, o dbAdviseOptions) error {
	return exitCodeError{code: exitUndetermined, msg: fmt.Sprintf("%v: Reliant Cloud's advisor sampler, which will keep %s's report, is not built. Pass --live to take a snapshot of the database now: %s db advise %s --live", errStoredAdviseReport, o.env, Name(), o.env)}
}

func validateDBAdviseFlags(o dbAdviseOptions) error {
	wrong := func(format string, a ...any) error {
		return exitCodeError{code: exitWrong, msg: fmt.Sprintf(format, a...)}
	}
	if _, ok := adviseSeverityRank[o.failOn]; !ok {
		return wrong("--fail-on %q: use error, warning or info", o.failOn)
	}
	if !o.live {
		for flag, set := range map[string]bool{"--baseline": o.baseline != "", "--save": o.save != "", "--fix": o.fix} {
			if set {
				return wrong("%s needs --live: it reads or keeps the snapshot a live run takes", flag)
			}
		}
	}
	if len(o.fixFindings) > 0 && !o.fix {
		return wrong("--finding selects what --fix writes: pass --fix too")
	}
	known := dbanalyze.AdviseRuleIDs()
	for _, r := range o.rules {
		if !slices.Contains(known, r) {
			return wrong("--rule %q is not an advisor rule (%s)", r, strings.Join(known, ", "))
		}
	}
	if o.timeout <= 0 {
		return wrong("--timeout must be positive")
	}
	if err := validateDBQueryAddr(o.queryOptions(nil)); err != nil {
		return err
	}
	if utf8.RuneCountInString(o.reason) > maxDBQueryReason {
		return wrong("--reason is longer than %d characters", maxDBQueryReason)
	}
	return nil
}

// adviseReadsHosted reports whether the route `forge db query` would take to
// the env's database is the control plane's.
func adviseReadsHosted(e *KCLEntities, o dbQueryOptions) bool {
	if o.database != "" || !o.workloadSet {
		if _, ok, err := selectExternalDatabase(e, o.database); err == nil && ok {
			return false
		}
	}
	w, err := selectExecWorkload(e, o.workload)
	return err == nil && w.Runtime.Type == RuntimeHosted
}

// takeLiveSnapshot reads the snapshot through target as `forge db query`
// reads a statement: under the read-only role, with timeouts, and recorded
// in the env's audit file whether it succeeds or not.
func takeLiveSnapshot(ctx context.Context, o dbQueryOptions, target dbQueryTarget, errOut io.Writer) (*dbanalyze.StatsSnapshot, dbanalyze.TargetInfo, error) {
	auditPath, err := dbQueryAuditPath(projectDirForKCL(), o.env)
	if err != nil {
		return nil, dbanalyze.TargetInfo{}, exitCodeError{code: exitWrong, msg: err.Error()}
	}
	auditID := newDBQueryAuditID()
	conn, err := target.connect(ctx, Name()+" db advise "+auditID)
	if err != nil {
		where := fmt.Sprintf("%s's database", o.env)
		if target.scope.Database != "" {
			where = fmt.Sprintf("%s's database %q", o.env, target.scope.Database)
		}
		return nil, dbanalyze.TargetInfo{}, exitCodeError{code: exitUndetermined, msg: fmt.Sprintf("cannot connect to %s: %s", where, redactDSNError(err, target.dsn))}
	}
	identity := adviseIdentity(conn.Config().Host, conn.Config().Port, conn.Config().Database)
	if err := readAsReadOnlyRole(ctx, conn, o, target, errOut); err != nil {
		_ = conn.Close(context.WithoutCancel(ctx))
		return nil, dbanalyze.TargetInfo{}, err
	}
	role, err := checkDBQueryRole(ctx, conn, o, target)
	if err != nil {
		_ = conn.Close(context.WithoutCancel(ctx))
		return nil, dbanalyze.TargetInfo{}, err
	}
	ms := strconv.FormatInt(o.timeout.Milliseconds(), 10)
	for _, q := range []string{"SET statement_timeout = " + ms, "SET lock_timeout = " + ms} {
		if _, err := conn.Exec(ctx, q); err != nil {
			_ = conn.Close(context.WithoutCancel(ctx))
			return nil, dbanalyze.TargetInfo{}, exitCodeError{code: exitUndetermined, msg: fmt.Sprintf("%s: %v", q, err)}
		}
	}
	src, err := dbanalyze.NewSource(ctx, conn)
	if err != nil {
		return nil, dbanalyze.TargetInfo{}, exitCodeError{code: exitUndetermined, msg: err.Error()}
	}
	defer func() { _ = src.Close() }()

	started := time.Now()
	info, err := src.Info(ctx, dbanalyze.TargetLive, identity)
	var snap *dbanalyze.StatsSnapshot
	if err == nil {
		snap, err = src.StatsSnapshot(ctx)
	}
	rec := dbQueryAuditRecord{
		Schema: dbQueryAuditSchema, ID: auditID, At: started.UTC(), Env: o.env, Transport: target.scope.Transport,
		Workload: target.scope.Workload, Database: target.scope.Database, Policy: target.scope.Policy,
		Who: currentDBQueryActor(target.kubeContext), Reason: strings.TrimSpace(o.reason),
		Role: role.Name, RoleWrites: role.Writes, AllowWritableRole: o.allowWritableRole,
		SQL: dbAdviseSnapshotAuditSQL, SQLSHA256: adviseSHA256(dbAdviseSnapshotAuditSQL), Outcome: "ok",
		DurationMS: time.Since(started).Milliseconds(),
	}
	if err != nil {
		rec.Outcome, rec.Error = "error", err.Error()
	} else {
		rec.RowCount = len(snap.Tables) + len(snap.Indexes) + len(snap.Statements)
	}
	if aerr := appendDBQueryAudit(auditPath, rec); aerr != nil {
		// As `forge db query` withholds rows it cannot record, the
		// advisor withholds a report it cannot record.
		return nil, dbanalyze.TargetInfo{}, exitCodeError{code: exitUndetermined, msg: fmt.Sprintf("the read is not recorded, so its report is withheld: %v", aerr)}
	}
	if err != nil {
		if ctx.Err() != nil || isStatementTimeout(err) {
			return nil, dbanalyze.TargetInfo{}, exitCodeError{code: exitUndetermined, msg: fmt.Sprintf("snapshot of %s's database: %v", o.env, err)}
		}
		return nil, dbanalyze.TargetInfo{}, exitCodeError{code: exitUndetermined, msg: fmt.Sprintf("snapshot of %s's database: %v (the role %q may lack a grant: pg_monitor reads every counter)", o.env, err, role.Name)}
	}
	return snap, info, nil
}

// isStatementTimeout reports whether err is postgres' statement_timeout.
func isStatementTimeout(err error) bool {
	return strings.Contains(err.Error(), "SQLSTATE 57014")
}

// adviseIdentity is "host:port/database", never credentials.
func adviseIdentity(host string, port uint16, database string) string {
	return net.JoinHostPort(host, strconv.Itoa(int(port))) + "/" + database
}

// adviseDatabaseName is the database the report is about: the one the
// route reached, else the one named, else the env's only database, else the
// primary.
func adviseDatabaseName(e *KCLEntities, scope dbQueryScope, named string) string {
	switch {
	case scope.Database != "":
		return scope.Database
	case named != "":
		return named
	}
	var names []string
	for _, d := range e.Databases {
		names = append(names, d.Name)
	}
	for _, x := range e.ExternalDatabases {
		names = append(names, x.Name)
	}
	for _, s := range e.SchemaOnlyDatabases {
		names = append(names, s.Name)
	}
	slices.Sort(names)
	if names = slices.Compact(names); len(names) == 1 {
		return names[0]
	}
	return config.DefaultDatabaseName
}

// advisorOfEnvDatabase is the advisor the env declares on the database
// named, else forge's defaults under forge.yaml's deprecated
// database.analyze sizes (config.EffectiveDatabaseAdvisor).
func advisorOfEnvDatabase(e *KCLEntities, name string, legacy config.AnalyzeConfig) config.DatabaseAdvisorConfig {
	var declared *DatabaseAdvisorEntity
	for _, d := range e.Databases {
		if d.Name == name {
			declared = d.Advisor
		}
	}
	for _, x := range e.ExternalDatabases {
		if x.Name == name {
			declared = x.Advisor
		}
	}
	for _, s := range e.SchemaOnlyDatabases {
		if s.Name == name && s.Advisor != nil {
			declared = s.Advisor
		}
	}
	return config.EffectiveDatabaseAdvisor(declared.Config(), legacy)
}

// judgeAdvice runs the rules on snap and grades their findings into doc:
// first as `forge lint` grades its own (the warn-first rollout, lint.rules),
// then by the database's advisor, which wins (design G decision 5): a rule
// it sets is not graded by lint.rules, an `off` rule is dropped, and an
// ignore entry moves its finding to advise.accepted. --rule narrows what is
// left.
func judgeAdvice(doc *dbanalyze.Document, snap, baseline *dbanalyze.StatsSnapshot, adv config.DatabaseAdvisorConfig, cfg *config.ProjectConfig, rules []string, now time.Time) {
	findings := dbanalyze.Advise(snap, adviseOptions(adv, baseline))
	linted := make([]dbanalyze.Finding, 0, len(findings))
	for _, f := range findings {
		if _, declared := adv.Rules[f.Rule]; !declared {
			sev, keep, note := lint.GradeFinding(cfg, f.Rule, f.Severity)
			if !keep {
				continue
			}
			f.Severity, f.Note = sev, note
		}
		linted = append(linted, f)
	}
	kept, accepted := gradeAdvice(adv, linted, now)
	if len(rules) > 0 {
		kept = slices.DeleteFunc(kept, func(f dbanalyze.Finding) bool { return !slices.Contains(rules, f.Rule) })
		accepted = slices.DeleteFunc(accepted, func(a acceptedFinding) bool { return !slices.Contains(rules, a.Finding.Rule) })
	}
	doc.Findings = kept
	doc.Advise = dbanalyze.NewAdviseReport(snap, baseline)
	for _, a := range accepted {
		doc.Advise.Accepted = append(doc.Advise.Accepted, dbanalyze.AcceptedFinding{Finding: a.Finding,
			AcceptedBy: dbanalyze.AdviseAcceptance{Rule: a.By.Rule, Relation: a.By.Relation, Reason: a.By.Reason, Until: a.By.Until}})
	}
	if doc.Advise.WindowStart == nil {
		doc.Summary.Skipped = append(doc.Summary.Skipped, dbanalyze.Skipped{
			What:   dbanalyze.RuleAdviseUnusedIndex + ", " + dbanalyze.RuleAdviseLargeSeqScan,
			Reason: "no counter window: no --baseline, and the server does not say when its counters were last reset",
		})
	}
	if len(snap.Statements) == 0 {
		reason := snap.StatementsNote
		if reason == "" {
			reason = "pg_stat_statements holds no statements"
		}
		doc.Summary.Skipped = append(doc.Summary.Skipped, dbanalyze.Skipped{What: dbanalyze.RuleAdviseSlowQuery, Reason: reason})
	}
}

// adviseSeverityRank orders the severities --fail-on names.
var adviseSeverityRank = map[string]int{dbanalyze.SeverityInfo: 1, dbanalyze.SeverityWarning: 2, dbanalyze.SeverityError: 3}

// adviseVerdict is the run's outcome: exit 1 when a finding is at or above
// failOn.
func adviseVerdict(findings []dbanalyze.Finding, failOn string) error {
	floor := adviseSeverityRank[failOn]
	n := 0
	for _, f := range findings {
		if adviseSeverityRank[f.Severity] >= floor {
			n++
		}
	}
	if n == 0 {
		return nil
	}
	return exitCodeError{code: exitWrong, verdict: true, msg: fmt.Sprintf("db advise: %d finding(s) at or above %s", n, failOn)}
}

// readStatsSnapshotFile reads a snapshot --save wrote.
func readStatsSnapshotFile(path string) (*dbanalyze.StatsSnapshot, error) {
	b, err := os.ReadFile(path) //nolint:gosec // a file the user named
	if err != nil {
		return nil, err
	}
	snap := &dbanalyze.StatsSnapshot{}
	if err := json.Unmarshal(b, snap); err != nil {
		return nil, fmt.Errorf("not a snapshot: %w", err)
	}
	if snap.Schema != dbanalyze.StatsSchemaVersion {
		return nil, fmt.Errorf("not a %s snapshot (schema %q): write one with --save", dbanalyze.StatsSchemaVersion, snap.Schema)
	}
	return snap, nil
}

// writeStatsSnapshotFile writes snap as JSON, readable by its owner only:
// statement text can carry literals.
func writeStatsSnapshotFile(path string, snap *dbanalyze.StatsSnapshot) error {
	b, err := json.MarshalIndent(snap, "", "  ")
	if err != nil {
		return err
	}
	if dir := filepath.Dir(path); dir != "" {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
	}
	return atomicfile.WriteFile(path, append(b, '\n'), 0o600)
}

// adviseReportPath is where a run keeps its document: in the project's
// .forge directory, per env and database, for `db advise ignore`.
func adviseReportPath(projectDir, env, database string) (string, error) {
	for _, s := range []string{env, database} {
		if s == "" || filepath.Base(s) != s || s == "." || s == ".." {
			return "", fmt.Errorf("%q is not a file name", s)
		}
	}
	return filepath.Join(projectDir, ".forge", "db-advise", env, database+".json"), nil
}

// saveAdviseReport keeps the run's document (adviseReportPath).
func saveAdviseReport(projectDir, env, database string, doc dbAdviseDocument) error {
	if database == "" {
		return errors.New("no database")
	}
	path, err := adviseReportPath(projectDir, env, database)
	if err != nil {
		return err
	}
	b, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return atomicfile.WriteFile(path, append(b, '\n'), 0o600)
}

// adviseSHA256 is the hex sha256 the audit record carries of its statement.
func adviseSHA256(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func writeDBAdviseText(w io.Writer, o dbAdviseOptions, run *adviseRun) {
	doc, a := run.doc, run.doc.Advise
	fmt.Fprintf(w, "%s db advise %s — database %s", Name(), o.env, a.Database)
	if doc.Target.ServerVersion != "" {
		fmt.Fprintf(w, " (postgres %s)", doc.Target.ServerVersion)
	}
	if !a.TakenAt.IsZero() {
		fmt.Fprintf(w, ", snapshot %s", a.TakenAt.UTC().Format(time.RFC3339))
	}
	fmt.Fprintln(w)
	if doc.Summary.Reason != "" {
		fmt.Fprintln(w, doc.Summary.Reason)
		return
	}
	switch {
	case a.BaselineIgnored != "":
		fmt.Fprintf(w, "baseline not used: %s\n", a.BaselineIgnored)
	case a.WindowStart != nil:
		fmt.Fprintf(w, "counter window: since %s (%s)\n", a.WindowStart.UTC().Format(time.RFC3339), humanSince(a.TakenAt.Sub(*a.WindowStart)))
	}
	for _, s := range doc.Summary.Skipped {
		fmt.Fprintf(w, "not judged: %s — %s\n", s.What, s.Reason)
	}
	fmt.Fprintf(w, "read %d tables, %d indexes, %d statements\n", a.Tables, a.Indexes, a.Statements)
	for _, f := range doc.Findings {
		fmt.Fprintf(w, "\n%-7s %s  %s\n", f.Severity, f.Rule, adviseSubject(f))
		fmt.Fprintf(w, "        %s\n", oneLine(f.Message, 400))
		if f.Note != "" {
			fmt.Fprintf(w, "        note: %s\n", f.Note)
		}
		for _, q := range f.SuggestedSQL {
			fmt.Fprintf(w, "        fix: %s\n", q)
		}
		if len(f.SuggestedSQL) == 0 && f.Fix != "" {
			fmt.Fprintf(w, "        fix: %s\n", oneLine(f.Fix, 400))
		}
		fmt.Fprintf(w, "        fingerprint %s\n", f.Fingerprint)
	}
	for _, x := range a.Accepted {
		until := ""
		if x.AcceptedBy.Until != "" {
			until = " until " + x.AcceptedBy.Until
		}
		fmt.Fprintf(w, "\naccepted %s  %s%s: %s\n", x.Rule, adviseSubject(x.Finding), until, x.AcceptedBy.Reason)
	}
	for _, fx := range run.fixes {
		switch {
		case len(fx.Files) > 0:
			for _, f := range fx.Files {
				fmt.Fprintf(w, "\nwrote %s (%s)\n", f, fx.Rule)
			}
		case fx.Skipped != "":
			fmt.Fprintf(w, "\nnot fixed %s %s: %s\n", fx.Rule, fx.Fingerprint, fx.Skipped)
		}
		for _, l := range fx.Lint {
			fmt.Fprintf(w, "  lint: %s\n", l)
		}
	}
	counts := map[string]int{}
	for _, f := range doc.Findings {
		counts[f.Severity]++
	}
	fmt.Fprintf(w, "\n%d finding(s): %d error, %d warning, %d info; %d accepted (fail on %s)\n",
		len(doc.Findings), counts[dbanalyze.SeverityError], counts[dbanalyze.SeverityWarning], counts[dbanalyze.SeverityInfo], len(a.Accepted), o.failOn)
}

// adviseSubject names what a finding is about: its index, else its table,
// with its columns.
func adviseSubject(f dbanalyze.Finding) string {
	if f.FindingAdvice == nil {
		return f.Relation
	}
	s := f.Table
	if f.Index != "" {
		s = f.Index + " on " + f.Table
	}
	if len(f.Columns) > 0 {
		s += " (" + strings.Join(f.Columns, ", ") + ")"
	}
	return s
}

// humanSince renders a window's length in days or hours.
func humanSince(d time.Duration) string {
	if d >= 48*time.Hour {
		return fmt.Sprintf("%.0f days", d.Hours()/24)
	}
	return fmt.Sprintf("%.1f hours", d.Hours())
}
