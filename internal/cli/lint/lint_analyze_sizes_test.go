package lint

import (
	"strings"
	"testing"

	"github.com/reliant-labs/forge/internal/config"
)

// forge.yaml's database.analyze sizes warn: deprecated while no advisor is
// declared (still read), ignored once the primary database declares one.
// The target is not a size and never warns.
func TestAnalyzeSizesDeprecation(t *testing.T) {
	legacy := []config.DeclaredDatabase{{Name: config.DefaultDatabaseName, Source: config.DatabaseSourceForgeYAML}}
	if got := analyzeSizesDeprecation(config.AnalyzeConfig{Target: config.AnalyzeTargetConfig{Kind: "dsn"}}, legacy); got != nil {
		t.Errorf("a target alone warned: %+v", got)
	}
	sizes := config.AnalyzeConfig{LargeTableRows: 5_000_000, TableRows: map[string]int64{"orders": 1}}
	got := analyzeSizesDeprecation(sizes, legacy)
	if len(got) != 1 || got[0].Rule != ruleAnalyzeSizesDeprecated || got[0].Severity != "warning" || got[0].File != "forge.yaml" ||
		!strings.Contains(got[0].Message, "database.analyze.large_table_rows, database.analyze.table_rows is deprecated") ||
		!strings.Contains(got[0].Message, "forge still reads it") {
		t.Errorf("deprecated sizes = %+v", got)
	}
	declared := []config.DeclaredDatabase{{Name: "app", Source: config.DatabaseSourceKCL, Advisor: &config.DatabaseAdvisorConfig{Enabled: true}}}
	got = analyzeSizesDeprecation(sizes, declared)
	if len(got) != 1 || !strings.Contains(got[0].Message, "is ignored: database app declares forge.DatabaseAdvisor") {
		t.Errorf("sizes beside a declared advisor = %+v", got)
	}
}
