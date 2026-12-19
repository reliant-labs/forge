package cli

// A database's advisor (forge.DatabaseAdvisor) as pkg/dbanalyze reads it:
// the options Advise runs with, and the severity and acceptance a finding
// gets afterwards. `forge db analyze` reads the table sizes from it today;
// `forge db advise` and the Reliant Cloud sampler read the rest.

import (
	"path/filepath"
	"time"

	"github.com/reliant-labs/forge/internal/config"
	"github.com/reliant-labs/forge/pkg/dbanalyze"
)

// adviseOptions are the AdviseOptions a database's advisor declares, with
// baseline the earlier snapshot the runtime rules diff against (nil for
// none).
func adviseOptions(a config.DatabaseAdvisorConfig, baseline *dbanalyze.StatsSnapshot) dbanalyze.AdviseOptions {
	return dbanalyze.AdviseOptions{
		Config:        analyzeTableConfig(a),
		Baseline:      baseline,
		UnusedWindow:  a.UnusedWindow,
		SlowQueryMean: time.Duration(a.SlowQueryMeanMS) * time.Millisecond,
		BloatRatio:    a.BloatRatio,
	}
}

// analyzeTableConfig is how the advisor sizes tables, as dbanalyze.Config.
func analyzeTableConfig(a config.DatabaseAdvisorConfig) dbanalyze.Config {
	small := a.SmallTableRows
	if small == 0 {
		// Advisor defaults (including legacy zero) are already resolved;
		// a declared zero disables the cutoff, unlike dbanalyze's zero.
		small = -1
	}
	return dbanalyze.Config{TableRows: a.TableRows, SmallTableRows: small, LargeTableRows: a.LargeTableRows}
}

// gradeAdvice applies a database's advisor to findings: a finding of a rule
// set "off", or one an ignore entry accepts on day now, is dropped; any
// other takes the severity its rule is set to. The rest are returned in
// order, the accepted ones with the entry that accepted them.
func gradeAdvice(a config.DatabaseAdvisorConfig, findings []dbanalyze.Finding, now time.Time) (kept []dbanalyze.Finding, accepted []acceptedFinding) {
	kept = []dbanalyze.Finding{}
	for _, f := range findings {
		sev := a.Severity(f.Rule, f.Severity)
		if sev == "off" {
			continue
		}
		if ig, ok := acceptedBy(a, f, now); ok {
			accepted = append(accepted, acceptedFinding{Finding: f, By: ig})
			continue
		}
		f.Severity = advisorSeverity(sev)
		kept = append(kept, f)
	}
	return kept, accepted
}

// acceptedFinding is a finding an ignore entry accepted.
type acceptedFinding struct {
	Finding dbanalyze.Finding
	By      config.DatabaseAdvisorIgnore
}

// acceptedBy matches a finding against the ignore entries by what it is
// about: its index, else its table (Relation for a finding of another pass).
func acceptedBy(a config.DatabaseAdvisorConfig, f dbanalyze.Finding, now time.Time) (config.DatabaseAdvisorIgnore, bool) {
	var names []string
	if f.FindingAdvice != nil {
		names = append(names, f.Index, f.Table)
	}
	names = append(names, f.Relation)
	for _, n := range names {
		if n == "" {
			continue
		}
		if ig, ok := a.Accepts(f.Rule, n, now); ok {
			return ig, true
		}
	}
	return config.DatabaseAdvisorIgnore{}, false
}

// advisorSeverity spells a declared severity as a Finding does.
func advisorSeverity(s string) string {
	switch s {
	case "error":
		return dbanalyze.SeverityError
	case "warn":
		return dbanalyze.SeverityWarning
	default:
		return s
	}
}

// databaseAdvisorFor is the advisor the database whose migrations are in
// migDir is judged by: its declared forge.DatabaseAdvisor, else forge.yaml's
// deprecated `database.analyze` table sizes over the defaults. A declaration
// that cannot be read falls back to forge.yaml: the migrations directory is
// resolved, and its errors reported, by the command itself.
func databaseAdvisorFor(projectDir, migDir string, legacy config.AnalyzeConfig) config.DatabaseAdvisorConfig {
	dir := migDir
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(projectDir, dir)
	}
	db, err := config.MigrationsDirDatabase(projectDir, dir)
	if err != nil {
		return config.EffectiveDatabaseAdvisor(nil, legacy)
	}
	return config.EffectiveDatabaseAdvisor(db.Advisor, legacy)
}
