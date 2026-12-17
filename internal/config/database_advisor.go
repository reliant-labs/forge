package config

// A DATABASE'S ADVISOR: forge.DatabaseAdvisor (kcl/schema.k), declared on a
// database of the env declaration. It is the long-term home of the table
// sizes `forge db analyze` judges by, which forge.yaml's `database.analyze`
// (large_table_rows, small_table_rows, table_rows) also holds: those keys
// keep working under semver 1, and a declared advisor wins over them.

import (
	"strings"
	"time"
)

// Defaults of forge.DatabaseAdvisor: kcl/schema.k holds the same numbers,
// and TestDatabaseAdvisorDefaultsAgreeWithKCL keeps the two from drifting.
const (
	DefaultAdvisorLargeTableRows   int64   = 1_000_000
	DefaultAdvisorSmallTableRows   int64   = 10_000
	DefaultAdvisorSlowQueryMeanMS  int64   = 100
	DefaultAdvisorUnusedWindowDays int64   = 14
	DefaultAdvisorBloatRatio       float64 = 0.3
)

// DatabaseAdvisorConfig is forge.DatabaseAdvisor: the query & schema
// advisor's thresholds, rule severities and accepted findings for one
// database. A declared one carries every threshold (KCL spells the defaults).
type DatabaseAdvisorConfig struct {
	// Enabled is false when the database opts out of the advisor.
	Enabled         bool
	LargeTableRows  int64
	SmallTableRows  int64
	TableRows       map[string]int64
	SlowQueryMeanMS int64
	UnusedWindow    time.Duration
	BloatRatio      float64
	// Rules maps a rule id to error, warn, info or off.
	Rules map[string]string
	// Ignore are the findings accepted on purpose.
	Ignore []DatabaseAdvisorIgnore
}

// DatabaseAdvisorIgnore is forge.DatabaseAdvisorIgnore: one accepted
// finding.
type DatabaseAdvisorIgnore struct {
	// Rule is a rule id, or "*" for every rule.
	Rule string
	// Relation is the table or index, "schema.name" outside public.
	Relation string
	Reason   string
	// Until is the date (YYYY-MM-DD) past which the finding is reported
	// again; "" for never.
	Until string
}

// DefaultDatabaseAdvisor is the advisor of a database that declares none:
// enabled, with forge's thresholds.
func DefaultDatabaseAdvisor() DatabaseAdvisorConfig {
	return DatabaseAdvisorConfig{
		Enabled:         true,
		LargeTableRows:  DefaultAdvisorLargeTableRows,
		SmallTableRows:  DefaultAdvisorSmallTableRows,
		SlowQueryMeanMS: DefaultAdvisorSlowQueryMeanMS,
		UnusedWindow:    time.Duration(DefaultAdvisorUnusedWindowDays) * 24 * time.Hour,
		BloatRatio:      DefaultAdvisorBloatRatio,
	}
}

// EffectiveDatabaseAdvisor is the advisor a database is judged by: the
// declared one (forge.DatabaseAdvisor) when there is one, which wins
// outright; else forge's defaults with forge.yaml's deprecated
// `database.analyze` table sizes laid over them.
func EffectiveDatabaseAdvisor(declared *DatabaseAdvisorConfig, legacy AnalyzeConfig) DatabaseAdvisorConfig {
	if declared != nil {
		return *declared
	}
	out := DefaultDatabaseAdvisor()
	if legacy.LargeTableRows > 0 {
		out.LargeTableRows = legacy.LargeTableRows
	}
	if legacy.SmallTableRows != 0 {
		out.SmallTableRows = legacy.SmallTableRows
	}
	out.TableRows = legacy.TableRows
	return out
}

// Accepts reports whether a finding of rule about relation (a table or an
// index, as the finding names it) is accepted by an ignore entry on day now,
// and that entry when it is.
func (a DatabaseAdvisorConfig) Accepts(rule, relation string, now time.Time) (DatabaseAdvisorIgnore, bool) {
	day := now.UTC().Format(time.DateOnly)
	for _, ig := range a.Ignore {
		if ig.Rule != "*" && ig.Rule != rule {
			continue
		}
		if !sameRelation(ig.Relation, relation) {
			continue
		}
		// Until is the last day accepted.
		if ig.Until != "" && day > ig.Until {
			continue
		}
		return ig, true
	}
	return DatabaseAdvisorIgnore{}, false
}

// sameRelation compares relation names as findings spell them: bare in
// public, so "public.orders" and "orders" are one table.
func sameRelation(a, b string) bool {
	norm := func(s string) string { return strings.TrimPrefix(strings.TrimSpace(s), "public.") }
	return norm(a) == norm(b)
}

// Severity is the severity a rule's findings are reported at: the declared
// one (error, warn, info or off), else def.
func (a DatabaseAdvisorConfig) Severity(rule, def string) string {
	if s, ok := a.Rules[rule]; ok && s != "" {
		return s
	}
	return def
}

// DeprecatedAnalyzeThresholds lists the forge.yaml `database.analyze` keys
// a declared advisor replaces that the block sets, in a stable order:
// large_table_rows, small_table_rows, table_rows.
func (c AnalyzeConfig) DeprecatedAnalyzeThresholds() []string {
	var out []string
	if c.LargeTableRows != 0 {
		out = append(out, "large_table_rows")
	}
	if c.SmallTableRows != 0 {
		out = append(out, "small_table_rows")
	}
	if len(c.TableRows) > 0 {
		out = append(out, "table_rows")
	}
	return out
}
