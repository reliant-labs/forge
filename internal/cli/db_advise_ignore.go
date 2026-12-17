package cli

// `forge db advise ignore <fingerprint | rule:relation> --reason "<why>"`:
// accept one advisor finding on purpose, as a forge.DatabaseAdvisorIgnore in
// the database's KCL declaration (design G decision 5: the KCL ignore is the
// reviewed one, and it wins).
//
// WHICH DECLARATION. A database's advisor is a fact of the project, declared
// identically in every env (unionDeclaredDatabases refuses envs that
// disagree), so the entry goes into EVERY literal declaration of the
// database under deploy/kcl: one per env's main.k, or one in a module they
// share. Each literal is edited where it can be read exactly, as `forge vuln
// exempt` edits a vuln_gate (vuln_exempt_kcl.go, whose AST helpers this
// reuses): the database literal's `advisor` gains `ignore = [...]`, its
// `ignore` list gains the entry, a literal entry of the same rule and
// relation is replaced, or a database with no advisor gains `advisor =
// forge.DatabaseAdvisor {ignore = [...]}`.
//
// FAIL CLOSED. Anything forge cannot read exactly refuses, prints the entry
// to add by hand, and writes nothing: an advisor or ignore list that is
// computed (a variable, a function call, a union), an ignore element that is
// not a plain DatabaseAdvisorIgnore literal (it could already be this
// entry), a database literal that unpacks a value. After writing, every env
// is rendered: unless each env declaring the database carries the entry and
// the envs still agree, every file is restored.
//
// A FINGERPRINT names a finding a `forge db advise` run reported (or
// accepted) in this checkout: the run keeps its document under
// .forge/db-advise/, and ignore reads the rule and the relation from it.
// rule:relation names one without a run.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/reliant-labs/forge/internal/atomicfile"
	"github.com/reliant-labs/forge/internal/config"
	"github.com/reliant-labs/forge/pkg/dbanalyze"
)

type dbAdviseIgnoreOptions struct {
	reason   string
	until    string
	database string
}

func newDBAdviseIgnoreCommand() *cobra.Command {
	var o dbAdviseIgnoreOptions
	cmd := &cobra.Command{
		Use:   `ignore <fingerprint | rule:relation> --reason "<why>" [--until YYYY-MM-DD] [--database NAME]`,
		Short: "Accept one advisor finding on purpose, declared in the database's KCL",
		Long: `Accept one advisor finding: write a forge.DatabaseAdvisorIgnore into the
database's declaration under deploy/kcl, so the acceptance is a reviewed,
committed change. From then on the finding is listed as accepted, not
reported, and gates nothing.

Name the finding by its fingerprint, as a ` + "`" + Name() + ` db advise <env> --live` + "`" + ` run in
this checkout printed it (the run keeps its report in .forge/db-advise/), or as
<rule>:<relation>, the rule id and the table or index ("schema.name" outside
public). --database picks the database when the project has several.

A database's advisor is a fact of the project, declared the same in every env,
so every literal declaration of the database under deploy/kcl gains the entry.
The envs are rendered after the edit, and the files are restored unless every
env declaring the database carries it. Running it again with the same values
changes nothing; with a new reason or --until it replaces the entry.

--until YYYY-MM-DD is the last day the finding is accepted; from the day
after, it is reported again.

Examples:
  ` + Name() + ` db advise ignore 3f9c0a1e2b4d --reason "the month-end report reads it"
  ` + Name() + ` db advise ignore db-advise-fk-without-index:audit_log --reason "append-only; parents are never deleted"
  ` + Name() + ` db advise ignore db-advise-bloat:events --reason "pruned nightly" --until 2027-03-31 --database ledger`,
		Args:         cobra.ExactArgs(1),
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runDBAdviseIgnore(cmd.Context(), cmd.OutOrStdout(), projectDirForKCL(), args[0], o, time.Now())
		},
	}
	cmd.Flags().StringVar(&o.reason, "reason", "", "Why the finding stays: the claim a reviewer checks (required)")
	cmd.Flags().StringVar(&o.until, "until", "", "The last day the finding is accepted, YYYY-MM-DD (default: no end)")
	cmd.Flags().StringVar(&o.database, "database", "", "The database the finding is about, when the project declares several")
	return cmd
}

// adviseIgnoreRender renders every env of the project: the check that the
// edit reached each env's declaration. A variable so tests can stand in for
// the KCL runtime.
var adviseIgnoreRender = func(_ context.Context, projectDir string) (map[string]*KCLEntities, error) {
	return renderEnvDeclarations(projectDir)
}

func runDBAdviseIgnore(ctx context.Context, out io.Writer, projectDir, name string, o dbAdviseIgnoreOptions, now time.Time) error {
	wrong := func(format string, a ...any) error {
		return exitCodeError{code: exitWrong, msg: fmt.Sprintf(format, a...)}
	}
	reason := strings.TrimSpace(o.reason)
	switch {
	case reason == "":
		return wrong("--reason is required: why the finding stays, the claim a reviewer checks")
	case strings.ContainsAny(reason, "\r\n"):
		return wrong("--reason must be one line")
	case strings.Contains(reason, "${"):
		return wrong("--reason may not contain `${` (KCL would read it as interpolation)")
	}
	if o.until != "" {
		until, err := time.Parse(time.DateOnly, o.until)
		if err != nil {
			return wrong("--until %q is not a YYYY-MM-DD date", o.until)
		}
		if today, _ := time.Parse(time.DateOnly, now.UTC().Format(time.DateOnly)); until.Before(today) {
			return wrong("--until %s is in the past: an entry that has ended accepts nothing", o.until)
		}
	}
	rule, relation, database, err := resolveAdviseIgnoreTarget(projectDir, name, o.database)
	if err != nil {
		return err
	}
	for _, v := range []string{rule, relation, database} {
		if strings.ContainsAny(v, "\r\n\t") || strings.Contains(v, "${") {
			return wrong("%q cannot be written into KCL as it is", v)
		}
	}
	entry := config.DatabaseAdvisorIgnore{Rule: rule, Relation: relation, Reason: reason, Until: o.until}
	e := advisorIgnoreEdit{database: database, entry: entry}

	files, err := deployKCLFiles(projectDir)
	if err != nil {
		return exitCodeError{code: exitUndetermined, msg: err.Error()}
	}
	type edit struct {
		path       string
		orig, next string
		mode       os.FileMode
	}
	var edits []edit
	found := 0
	for _, path := range files {
		src, err := os.ReadFile(path) //nolint:gosec // a .k file of the project's own deploy tree
		if err != nil {
			return exitCodeError{code: exitUndetermined, msg: err.Error()}
		}
		next, n, err := e.apply(string(src))
		if err != nil {
			return wrong("%s db advise ignore: %s: %v", Name(), filepath.ToSlash(relOrAbs(projectDir, path)), err)
		}
		found += n
		if next != string(src) {
			info, err := os.Stat(path)
			if err != nil {
				return exitCodeError{code: exitUndetermined, msg: err.Error()}
			}
			edits = append(edits, edit{path: path, orig: string(src), next: next, mode: info.Mode().Perm()})
		}
	}
	if found == 0 {
		return wrong("%s db advise ignore: no literal declaration of database %q under deploy/kcl (a forge.ManagedDatabase, ExternalDatabase or Database with name = %q). Nothing was written; add the entry to its advisor by hand:\n\n%s",
			Name(), database, database, e.snippet("forge"))
	}
	if len(edits) == 0 {
		_, _ = fmt.Fprintf(out, "database %s already accepts %s on %s with this reason; nothing changed\n", database, rule, relation)
		return nil
	}
	restore := func() error {
		var errs []string
		for _, ed := range edits {
			if err := atomicfile.WriteFile(ed.path, []byte(ed.orig), ed.mode); err != nil {
				errs = append(errs, err.Error())
			}
		}
		if len(errs) > 0 {
			return fmt.Errorf("restoring failed: %s", strings.Join(errs, "; "))
		}
		return nil
	}
	for _, ed := range edits {
		if err := atomicfile.WriteFile(ed.path, []byte(ed.next), ed.mode); err != nil {
			if rerr := restore(); rerr != nil {
				return fmt.Errorf("%s db advise ignore: %v; and %v", Name(), err, rerr)
			}
			return err
		}
	}
	if verr := verifyAdviseIgnore(ctx, projectDir, database, entry); verr != nil {
		if rerr := restore(); rerr != nil {
			return fmt.Errorf("%s db advise ignore: %v; and %v", Name(), verr, rerr)
		}
		return wrong("%s db advise ignore: %v\n  Every file is unchanged. Add the entry to database %s's advisor where its envs declare it:\n\n%s", Name(), verr, database, e.snippet("forge"))
	}
	until := ""
	if o.until != "" {
		until = " until " + o.until
	}
	_, _ = fmt.Fprintf(out, "accepted %s on %s for database %s%s:\n", rule, relation, database, until)
	for _, ed := range edits {
		_, _ = fmt.Fprintf(out, "  %s\n", filepath.ToSlash(relOrAbs(projectDir, ed.path)))
	}
	_, _ = fmt.Fprintf(out, "review and commit it; `%s db advise <env> --live` lists it as accepted\n", Name())
	return nil
}

// resolveAdviseIgnoreTarget reads what name names: rule:relation as given,
// or a fingerprint from the reports this checkout's runs kept. The database
// is named, else the report's, else the project's only one.
func resolveAdviseIgnoreTarget(projectDir, name, database string) (rule, relation, db string, err error) {
	wrong := func(format string, a ...any) error {
		return exitCodeError{code: exitWrong, msg: fmt.Sprintf(format, a...)}
	}
	if r, rel, ok := strings.Cut(name, ":"); ok && (r == "*" || strings.HasPrefix(r, "db-advise-") || strings.HasPrefix(r, "db-analyze-")) {
		if strings.TrimSpace(rel) == "" {
			return "", "", "", wrong("%q names no relation: use <rule>:<table or index>", name)
		}
		if r != "*" && strings.HasPrefix(r, "db-advise-") && !slices.Contains(dbanalyze.AdviseRuleIDs(), r) {
			return "", "", "", wrong("%q is not an advisor rule (%s)", r, strings.Join(dbanalyze.AdviseRuleIDs(), ", "))
		}
		db = database
		if db == "" {
			db, err = onlyDeclaredDatabase(projectDir)
			if err != nil {
				return "", "", "", err
			}
		}
		return r, strings.TrimSpace(rel), db, nil
	}
	if strings.Contains(name, ":") {
		return "", "", "", wrong("%q is neither a fingerprint nor <rule>:<relation> with an advisor rule (db-advise-*, db-analyze-*, or *)", name)
	}
	type hit struct{ rule, relation, database string }
	var hits []hit
	reports, _ := filepath.Glob(filepath.Join(projectDir, ".forge", "db-advise", "*", "*.json"))
	sort.Strings(reports)
	for _, p := range reports {
		b, err := os.ReadFile(p) //nolint:gosec // a report forge kept
		if err != nil {
			continue
		}
		var doc struct {
			Findings []dbanalyze.Finding `json:"findings"`
			Advise   *struct {
				Database string                      `json:"database"`
				Accepted []dbanalyze.AcceptedFinding `json:"accepted"`
			} `json:"advise"`
		}
		if json.Unmarshal(b, &doc) != nil || doc.Advise == nil {
			continue
		}
		if database != "" && doc.Advise.Database != database {
			continue
		}
		all := doc.Findings
		for _, a := range doc.Advise.Accepted {
			all = append(all, a.Finding)
		}
		for _, f := range all {
			if f.FindingAdvice == nil || f.Fingerprint != name {
				continue
			}
			rel := f.Index
			if rel == "" {
				rel = f.Table
			}
			h := hit{f.Rule, rel, doc.Advise.Database}
			if !slices.Contains(hits, h) {
				hits = append(hits, h)
			}
		}
	}
	switch len(hits) {
	case 0:
		return "", "", "", wrong("no report a `%s db advise` run kept in this checkout (.forge/db-advise/) names finding %s: run `%s db advise <env> --live` first, or name it as <rule>:<relation>", Name(), name, Name())
	case 1:
		return hits[0].rule, hits[0].relation, hits[0].database, nil
	default:
		var dbs []string
		for _, h := range hits {
			dbs = append(dbs, h.database)
		}
		return "", "", "", wrong("finding %s is in the reports of databases %s: pick one with --database", name, strings.Join(dbs, ", "))
	}
}

// onlyDeclaredDatabase is the one database the project declares, for a
// rule:relation given without --database.
func onlyDeclaredDatabase(projectDir string) (string, error) {
	dbs, err := config.ProjectDatabases(projectDir)
	if err != nil {
		return "", exitCodeError{code: exitUndetermined, msg: err.Error()}
	}
	if len(dbs) == 1 {
		return dbs[0].Name, nil
	}
	var names []string
	for _, d := range dbs {
		names = append(names, d.Name)
	}
	return "", exitCodeError{code: exitWrong, msg: fmt.Sprintf("the project declares databases %s: pick one with --database", strings.Join(names, ", "))}
}

// deployKCLFiles lists every .k file under deploy/kcl, sorted, skipping dot
// directories (`forge env preview create` stages an instance in one).
func deployKCLFiles(projectDir string) ([]string, error) {
	root := filepath.Join(projectDir, "deploy", "kcl")
	var out []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if os.IsNotExist(err) && p == root {
				return fs.SkipAll
			}
			return err
		}
		if d.IsDir() && p != root && strings.HasPrefix(d.Name(), ".") {
			return fs.SkipDir
		}
		if !d.IsDir() && filepath.Ext(p) == ".k" {
			out = append(out, p)
		}
		return nil
	})
	sort.Strings(out)
	return out, err
}

// verifyAdviseIgnore renders every env and checks the entry reached each
// one declaring the database, and that the envs still agree on it.
func verifyAdviseIgnore(ctx context.Context, projectDir, database string, entry config.DatabaseAdvisorIgnore) error {
	perEnv, err := adviseIgnoreRender(ctx, projectDir)
	if err != nil {
		return fmt.Errorf("the edited declaration does not render: %w", err)
	}
	if _, err := unionDeclaredDatabases(perEnv); err != nil {
		return err
	}
	declaring := 0
	envs := make([]string, 0, len(perEnv))
	for env := range perEnv {
		envs = append(envs, env)
	}
	sort.Strings(envs)
	for _, env := range envs {
		adv, ok := envDatabaseAdvisor(perEnv[env], database)
		if !ok {
			continue
		}
		declaring++
		if adv == nil || !slices.ContainsFunc(adv.Ignore, func(ig DatabaseAdvisorIgnoreEntity) bool {
			return ig.Rule == entry.Rule && ig.Relation == entry.Relation && ig.Reason == entry.Reason && ig.Until == entry.Until
		}) {
			return fmt.Errorf("the edit does not reach env %s's declaration of database %s (its advisor may be built in a way forge did not edit)", env, database)
		}
	}
	if declaring == 0 {
		return fmt.Errorf("no env declares database %s", database)
	}
	return nil
}

// envDatabaseAdvisor is the advisor e declares on the database named, and
// whether e declares the database at all.
func envDatabaseAdvisor(e *KCLEntities, name string) (*DatabaseAdvisorEntity, bool) {
	if e == nil {
		return nil, false
	}
	for _, d := range e.Databases {
		if d.Name == name {
			return d.Advisor, true
		}
	}
	for _, x := range e.ExternalDatabases {
		if x.Name == name {
			return x.Advisor, true
		}
	}
	for _, s := range e.SchemaOnlyDatabases {
		if s.Name == name {
			return s.Advisor, true
		}
	}
	return nil, false
}

// ─── The KCL edit ───────────────────────────────────────────────────────────

// advisorIgnoreEdit is one ignore entry being stated on a database.
type advisorIgnoreEdit struct {
	database string
	entry    config.DatabaseAdvisorIgnore
}

// literal is the entry as KCL, on one line.
func (e advisorIgnoreEdit) literal(alias string) string {
	s := fmt.Sprintf("%s.DatabaseAdvisorIgnore {rule = %s, relation = %s, reason = %s", alias,
		kclQuote(e.entry.Rule), kclQuote(e.entry.Relation), kclQuote(e.entry.Reason))
	if e.entry.Until != "" {
		s += ", until = " + kclQuote(e.entry.Until)
	}
	return s + "}"
}

// snippet is the entry where a reader adds it by hand.
func (e advisorIgnoreEdit) snippet(alias string) string {
	return fmt.Sprintf("    advisor = %s.DatabaseAdvisor {\n        ignore = [\n            %s\n        ]\n    }\n", alias, e.literal(alias))
}

// databaseSchemas are the schemas a database is declared with.
var databaseSchemas = []string{"ManagedDatabase", "ExternalDatabase", "Database"}

// apply returns src with the entry stated on every literal declaration of
// the database in it, and how many there are. Anything it cannot place
// exactly is an error, and nothing of the file is to be written.
func (e advisorIgnoreEdit) apply(src string) (string, int, error) {
	a, err := parseKCLForEdit(src)
	if err != nil {
		if !e.mentions(src) {
			// A file that never names the database is not this edit's;
			// leave it, as unparsed as it came.
			return src, 0, nil
		}
		return "", 0, fmt.Errorf("forge cannot parse it safely (%v)", err)
	}
	lits, err := e.databaseLiterals(a)
	if err != nil {
		return "", 0, err
	}
	cur := src
	for i := range lits {
		// Each edit moves the bytes after it: read the file again and take
		// the i-th declaration anew.
		a, err := parseKCLForEdit(cur)
		if err != nil {
			return "", 0, fmt.Errorf("an edit left the file unparseable (%v)", err)
		}
		now, err := e.databaseLiterals(a)
		if err != nil || len(now) != len(lits) {
			return "", 0, fmt.Errorf("an edit changed the database declarations it found (%v)", err)
		}
		next, err := e.spliceOne(a, now[i])
		if err != nil {
			return "", 0, err
		}
		if err := e.verify(cur, next); err != nil {
			return "", 0, fmt.Errorf("the edit could not be verified (%v)", err)
		}
		cur = next
	}
	return cur, len(lits), nil
}

// mentions reports whether src names the database in a string at all.
func (e advisorIgnoreEdit) mentions(src string) bool {
	return strings.Contains(src, `"`+e.database+`"`) || strings.Contains(src, `'`+e.database+`'`)
}

// forgeAliases are the names `import forge` binds in the file.
func forgeAliases(a *kclAST) map[string]bool {
	out := map[string]bool{}
	list, _ := a.body.([]any)
	for _, v := range list {
		_, n, ok := kclNode(v)
		if !ok || kclType(n) != "Import" {
			continue
		}
		if raw, _ := n["rawpath"].(string); raw == "forge" {
			if name, _ := n["name"].(string); name != "" {
				out[name] = true
			}
		}
	}
	if len(out) == 0 {
		out["forge"] = true
	}
	return out
}

// databaseLiterals are the file's forge database literals named the
// database, in source order. One whose name cannot be read (computed, or an
// unpacked value that may set it) refuses: it may be the database.
func (e advisorIgnoreEdit) databaseLiterals(a *kclAST) ([]*kclSchemaLit, error) {
	f := collectKCLFacts(a)
	aliases := forgeAliases(a)
	var out []*kclSchemaLit
	for _, kind := range databaseSchemas {
		for _, l := range f.schemas[kind] {
			if !aliases[l.alias] {
				continue
			}
			name, plain := "", false
			for _, it := range l.items {
				if it.key == "name" {
					name, _ = it.vn["value"].(string)
					plain = kclType(it.vn) == "StringLit" && it.op == "Override"
				}
			}
			switch {
			case plain && name == e.database && l.opaque:
				return nil, fmt.Errorf("the %s of database %s at line %d unpacks a value or has conditional entries, so forge cannot see every field it sets", kind, e.database, kclLine(l.w))
			case plain && name == e.database:
				out = append(out, l)
			case !plain && l.config != nil && name == "" && slices.ContainsFunc(l.items, func(it kclItem) bool { return it.key == "name" }):
				if e.mentions(a.src) {
					return nil, fmt.Errorf("the %s at line %d has a computed name, so forge cannot tell whether it is database %s", kind, kclLine(l.w), e.database)
				}
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return kclLine(out[i].w) < kclLine(out[j].w) })
	return out, nil
}

// spliceOne states the entry on one database literal.
func (e advisorIgnoreEdit) spliceOne(a *kclAST, db *kclSchemaLit) (string, error) {
	f := collectKCLFacts(a)
	alias := db.alias
	var advItem *kclItem
	for i, it := range db.items {
		if it.key == "advisor" {
			if advItem != nil {
				return "", fmt.Errorf("database %s sets advisor twice (line %d)", e.database, kclLine(it.w))
			}
			advItem = &db.items[i]
		}
	}
	if advItem == nil {
		next, _, _, err := kclAppend(a, db.config, nodeOf(db.config), "items", "{", "}",
			fmt.Sprintf("advisor = %s.DatabaseAdvisor {ignore = [%s]}", alias, e.literal(alias)))
		return next, err
	}
	adv := schemaLitAt(f, "DatabaseAdvisor", advItem.vw)
	if advItem.op != "Override" || adv == nil {
		return "", fmt.Errorf("database %s's advisor at line %d is computed (not a DatabaseAdvisor literal assigned with =), so forge cannot see what it holds", e.database, kclLine(advItem.vw))
	}
	if adv.opaque {
		return "", fmt.Errorf("database %s's DatabaseAdvisor at line %d unpacks a value or has conditional entries", e.database, kclLine(adv.w))
	}
	var ignItem *kclItem
	for i, it := range adv.items {
		if it.key == "ignore" {
			if ignItem != nil {
				return "", fmt.Errorf("database %s's advisor sets ignore twice (line %d)", e.database, kclLine(it.w))
			}
			ignItem = &adv.items[i]
		}
	}
	if ignItem == nil {
		next, _, _, err := kclAppend(a, adv.config, nodeOf(adv.config), "items", "{", "}", "ignore = ["+e.literal(alias)+"]")
		return next, err
	}
	if ignItem.op != "Override" || kclType(ignItem.vn) != "List" {
		return "", fmt.Errorf("database %s's advisor.ignore at line %d is computed (not a list literal assigned with =), so forge cannot see what it holds", e.database, kclLine(ignItem.vw))
	}
	elts, _ := ignItem.vn["elts"].([]any)
	for _, x := range elts {
		xw, _ := x.(map[string]any)
		lit := schemaLitAt(f, "DatabaseAdvisorIgnore", xw)
		if lit == nil {
			return "", fmt.Errorf("an element of database %s's advisor.ignore at line %d is not a DatabaseAdvisorIgnore literal, so forge cannot tell whether it already accepts this finding", e.database, kclLine(xw))
		}
		vals, plain := ignoreLiteralValues(lit)
		if !plain {
			return "", fmt.Errorf("the DatabaseAdvisorIgnore at line %d is not a plain literal (rule, relation, reason and until as string literals), so forge cannot tell whether it accepts this finding", kclLine(lit.w))
		}
		if vals.Rule != e.entry.Rule || !sameAdviseRelation(vals.Relation, e.entry.Relation) {
			continue
		}
		if vals == e.entry {
			return a.src, nil
		}
		start, end, ok := a.span(lit.w)
		if !ok || !strings.HasSuffix(a.src[start:end], "}") {
			return "", fmt.Errorf("forge could not locate the DatabaseAdvisorIgnore at line %d exactly", kclLine(lit.w))
		}
		return a.src[:start] + e.literal(lit.alias) + a.src[end:], nil
	}
	next, _, _, err := kclAppend(a, ignItem.vw, ignItem.vn, "elts", "[", "]", e.literal(alias))
	return next, err
}

// sameAdviseRelation compares relations as the advisor matches them:
// "public.orders" and "orders" are one table.
func sameAdviseRelation(a, b string) bool {
	return strings.TrimPrefix(a, "public.") == strings.TrimPrefix(b, "public.")
}

// schemaLitAt is the literal of schema whose wrapper is w (by position).
func schemaLitAt(f *kclFacts, schema string, w map[string]any) *kclSchemaLit {
	if w == nil {
		return nil
	}
	for _, l := range f.schemas[schema] {
		if fmt.Sprint(l.w["line"], l.w["column"]) == fmt.Sprint(w["line"], w["column"]) {
			return l
		}
	}
	return nil
}

// ignoreLiteralValues reads a DatabaseAdvisorIgnore literal, and whether it
// is plain: rule, relation, reason and until (optional) as string literals
// assigned once with =, and nothing else.
func ignoreLiteralValues(l *kclSchemaLit) (config.DatabaseAdvisorIgnore, bool) {
	var out config.DatabaseAdvisorIgnore
	if l.opaque {
		return out, false
	}
	seen := map[string]bool{}
	for _, it := range l.items {
		v, _ := it.vn["value"].(string)
		if it.op != "Override" || kclType(it.vn) != "StringLit" || seen[it.key] {
			return out, false
		}
		seen[it.key] = true
		switch it.key {
		case "rule":
			out.Rule = v
		case "relation":
			out.Relation = v
		case "reason":
			out.Reason = v
		case "until":
			out.Until = v
		default:
			return out, false
		}
	}
	return out, seen["rule"] && seen["relation"]
}

// verify checks one edit: it parses, and every DatabaseAdvisorIgnore other
// than this entry's reads back as it did.
func (e advisorIgnoreEdit) verify(orig, next string) error {
	if orig == next {
		return nil
	}
	others := func(src string) ([]string, int, error) {
		a, err := parseKCLForEdit(src)
		if err != nil {
			return nil, 0, err
		}
		var out []string
		mine := 0
		for _, l := range collectKCLFacts(a).schemas["DatabaseAdvisorIgnore"] {
			v, plain := ignoreLiteralValues(l)
			if plain && v.Rule == e.entry.Rule && sameAdviseRelation(v.Relation, e.entry.Relation) {
				if v == e.entry {
					mine++
				}
				continue
			}
			out = append(out, fmt.Sprintf("%v|%+v", plain, v))
		}
		sort.Strings(out)
		return out, mine, nil
	}
	before, _, err := others(orig)
	if err != nil {
		return err
	}
	after, mine, err := others(next)
	if err != nil {
		return fmt.Errorf("the edited file does not parse: %v", err)
	}
	if strings.Join(before, "\n") != strings.Join(after, "\n") {
		return fmt.Errorf("it would change another ignore entry")
	}
	if mine == 0 {
		return fmt.Errorf("the entry does not read back as written")
	}
	return nil
}
