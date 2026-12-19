package config

import (
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"testing"
	"time"
)

// The Go defaults are KCL's: a project that declares `advisor =
// forge.DatabaseAdvisor {}` and one that declares none are judged alike.
func TestDatabaseAdvisorDefaultsAgreeWithKCL(t *testing.T) {
	src, err := os.ReadFile(filepath.Join("..", "..", "kcl", "schema.k"))
	if err != nil {
		t.Fatal(err)
	}
	block := regexp.MustCompile(`(?s)\nschema DatabaseAdvisor:\n.*?\n    check:`).Find(src)
	if block == nil {
		t.Fatal("kcl/schema.k has no DatabaseAdvisor schema")
	}
	field := func(name string) string {
		m := regexp.MustCompile(`\n    ` + name + `: (?:int|float) = ([0-9.]+)\n`).FindSubmatch(block)
		if m == nil {
			t.Fatalf("DatabaseAdvisor.%s has no default in kcl/schema.k", name)
		}
		return string(m[1])
	}
	d := DefaultDatabaseAdvisor()
	for name, want := range map[string]int64{
		"large_table_rows": d.LargeTableRows, "small_table_rows": d.SmallTableRows,
		"slow_query_mean_ms": d.SlowQueryMeanMS, "unused_window_days": int64(d.UnusedWindow / (24 * time.Hour)),
	} {
		if got := field(name); got != strconv.FormatInt(want, 10) {
			t.Errorf("DatabaseAdvisor.%s = %s in KCL, %d in Go", name, got, want)
		}
	}
	if got := field("bloat_ratio"); got != strconv.FormatFloat(d.BloatRatio, 'f', -1, 64) {
		t.Errorf("DatabaseAdvisor.bloat_ratio = %s in KCL, %v in Go", got, d.BloatRatio)
	}
}

func TestEffectiveDatabaseAdvisor(t *testing.T) {
	legacy := AnalyzeConfig{LargeTableRows: 500, SmallTableRows: -1, TableRows: map[string]int64{"orders": 9}}
	declared := &DatabaseAdvisorConfig{Enabled: true, LargeTableRows: 7, SmallTableRows: 3}

	if got := EffectiveDatabaseAdvisor(declared, legacy); !reflect.DeepEqual(got, *declared) {
		t.Errorf("a declared advisor wins outright: got %+v", got)
	}
	got := EffectiveDatabaseAdvisor(nil, legacy)
	if got.LargeTableRows != 500 || got.SmallTableRows != -1 || got.TableRows["orders"] != 9 ||
		got.SlowQueryMeanMS != DefaultAdvisorSlowQueryMeanMS || !got.Enabled {
		t.Errorf("forge.yaml's sizes over the defaults: got %+v", got)
	}
	if got := EffectiveDatabaseAdvisor(nil, AnalyzeConfig{}); !reflect.DeepEqual(got, DefaultDatabaseAdvisor()) {
		t.Errorf("nothing declared anywhere: got %+v, want the defaults", got)
	}
}

func TestDatabaseAdvisorAcceptsAndSeverity(t *testing.T) {
	a := DatabaseAdvisorConfig{
		Rules: map[string]string{"db-advise-bloat": "off", "db-advise-slow-query": "error"},
		Ignore: []DatabaseAdvisorIgnore{
			{Rule: "db-advise-unused-index", Relation: "public.orders_created_idx", Reason: "monthly report"},
			{Rule: "*", Relation: "legacy.events", Reason: "retiring", Until: "2027-03-31"},
		},
	}
	day := func(s string) time.Time { v, _ := time.Parse(time.DateOnly, s); return v }
	for _, tc := range []struct {
		rule, relation, on string
		want               bool
	}{
		{"db-advise-unused-index", "orders_created_idx", "2027-01-01", true}, // public. is the bare name
		{"db-advise-duplicate-index", "orders_created_idx", "2027-01-01", false},
		{"db-advise-bloat", "legacy.events", "2027-03-31", true}, // until is the last day accepted
		{"db-advise-bloat", "legacy.events", "2027-04-01", false},
		{"db-advise-bloat", "events", "2027-01-01", false}, // another schema's table
	} {
		if _, got := a.Accepts(tc.rule, tc.relation, day(tc.on)); got != tc.want {
			t.Errorf("Accepts(%s, %s, %s) = %v, want %v", tc.rule, tc.relation, tc.on, got, tc.want)
		}
	}
	if a.Severity("db-advise-slow-query", "warning") != "error" || a.Severity("db-advise-unused-index", "warning") != "warning" {
		t.Error("Severity: a declared rule takes its severity, another keeps the default")
	}
}

func TestDeprecatedAnalyzeThresholds(t *testing.T) {
	if got := (AnalyzeConfig{Target: AnalyzeTargetConfig{Kind: "dsn"}}).DeprecatedAnalyzeThresholds(); got != nil {
		t.Errorf("the target is not a table size: %v", got)
	}
	got := AnalyzeConfig{SmallTableRows: 5, TableRows: map[string]int64{"a": 1}}.DeprecatedAnalyzeThresholds()
	if !reflect.DeepEqual(got, []string{"small_table_rows", "table_rows"}) {
		t.Errorf("got %v", got)
	}
}
