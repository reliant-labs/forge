package cli

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/reliant-labs/forge/internal/config"
	"github.com/reliant-labs/forge/pkg/dbanalyze"
	"github.com/reliant-labs/forge/pkg/querycapture"
	"github.com/reliant-labs/forge/pkg/testkit"
)

// The render's advisor lowers into config's model, and from there into the
// options Advise runs with.
func TestDatabaseAdvisorLowers(t *testing.T) {
	e := &DatabaseAdvisorEntity{
		Enabled: true, LargeTableRows: 5_000_000, SmallTableRows: 100, TableRows: map[string]int64{"orders": 9},
		SlowQueryMeanMS: 250, UnusedWindowDays: 30, BloatRatio: 0.5,
		Rules:  map[string]string{"db-advise-bloat": "info"},
		Ignore: []DatabaseAdvisorIgnoreEntity{{Rule: "*", Relation: "audit_log", Reason: "append-only", Until: "2027-01-01"}},
	}
	c := e.Config()
	if c.UnusedWindow != 30*24*time.Hour || c.Ignore[0].Until != "2027-01-01" || c.Rules["db-advise-bloat"] != "info" {
		t.Errorf("lowered = %+v", c)
	}
	base := &dbanalyze.StatsSnapshot{}
	o := adviseOptions(*c, base)
	want := dbanalyze.AdviseOptions{
		Config:   dbanalyze.Config{TableRows: map[string]int64{"orders": 9}, SmallTableRows: 100, LargeTableRows: 5_000_000},
		Baseline: base, UnusedWindow: 30 * 24 * time.Hour, SlowQueryMean: 250 * time.Millisecond, BloatRatio: 0.5,
	}
	if !reflect.DeepEqual(o, want) {
		t.Errorf("adviseOptions = %+v, want %+v", o, want)
	}
	if (*DatabaseAdvisorEntity)(nil).Config() != nil {
		t.Error("no advisor lowers to nil")
	}
}

func TestAnalyzeTableConfigCutoff(t *testing.T) {
	for _, tt := range []struct {
		name     string
		declared *config.DatabaseAdvisorConfig
		legacy   config.AnalyzeConfig
		want     int64
	}{
		{"declared zero", &config.DatabaseAdvisorConfig{SmallTableRows: 0}, config.AnalyzeConfig{}, -1},
		{"declared positive", &config.DatabaseAdvisorConfig{SmallTableRows: 100}, config.AnalyzeConfig{}, 100},
		{"default", nil, config.AnalyzeConfig{}, dbanalyze.DefaultSmallTableRows},
		{"legacy zero", nil, config.AnalyzeConfig{SmallTableRows: 0}, dbanalyze.DefaultSmallTableRows},
		{"legacy negative", nil, config.AnalyzeConfig{SmallTableRows: -5}, -5},
		{"legacy positive", nil, config.AnalyzeConfig{SmallTableRows: 100}, 100},
	} {
		t.Run(tt.name, func(t *testing.T) {
			a := config.EffectiveDatabaseAdvisor(tt.declared, tt.legacy)
			if got := analyzeTableConfig(a).SmallTableRows; got != tt.want {
				t.Errorf("SmallTableRows = %d, want %d", got, tt.want)
			}
		})
	}
}

func TestDatabaseAdvisorZeroCutoffRetainsQueryFinding(t *testing.T) {
	testkit.Slow(t, "boots postgres to plan a query")
	ctx := context.Background()
	dsn, cleanup, err := dbanalyze.PrepareScratch(ctx, []dbanalyze.MigrationFile{{
		File: "1_orders.up.sql", Version: 1, SQL: queriesBaseSQL,
	}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)
	s, err := dbanalyze.Open(ctx, dsn, dbanalyze.SessionOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	info, err := s.Info(ctx, dbanalyze.TargetScratch, "scratch")
	if err != nil {
		t.Fatal(err)
	}
	st := querycapture.Normalize(byCustomerSQL)
	shapes := []querycapture.Shape{{Fingerprint: st.Fingerprint, SQL: st.SQL, Operation: st.Operation, Tables: st.Tables}}
	for _, small := range []int64{0, config.DefaultAdvisorSmallTableRows} {
		a := (&DatabaseAdvisorEntity{SmallTableRows: small, TableRows: map[string]int64{"orders": 100}}).Config()
		_, findings, err := dbanalyze.AnalyzeQueries(ctx, s, info, shapes, analyzeTableConfig(*a))
		if err != nil {
			t.Fatal(err)
		}
		want := 0
		if small == 0 {
			want = 1
		}
		if len(findings) != want {
			t.Errorf("small_table_rows = %d: findings = %+v, want %d", small, findings, want)
		}
	}
}

// A database's advisor drops the findings it turns off or accepts, and
// grades the rest by its rules.
func TestGradeAdvice(t *testing.T) {
	a := config.DatabaseAdvisorConfig{
		Rules:  map[string]string{"db-advise-bloat": "off", "db-advise-fk-without-index": "error"},
		Ignore: []config.DatabaseAdvisorIgnore{{Rule: "db-advise-unused-index", Relation: "orders_created_idx", Reason: "monthly report"}},
	}
	adv := func(rule, table, index string) dbanalyze.Finding {
		return dbanalyze.Finding{Rule: rule, Severity: dbanalyze.SeverityWarning, Relation: table,
			FindingAdvice: &dbanalyze.FindingAdvice{Table: table, Index: index}}
	}
	kept, accepted := gradeAdvice(a, []dbanalyze.Finding{
		adv("db-advise-bloat", "events", ""),
		adv("db-advise-unused-index", "orders", "orders_created_idx"),
		adv("db-advise-unused-index", "orders", "orders_status_idx"),
		adv("db-advise-fk-without-index", "orders", ""),
	}, time.Now())
	if len(kept) != 2 || kept[0].Index != "orders_status_idx" || kept[0].Severity != dbanalyze.SeverityWarning ||
		kept[1].Rule != "db-advise-fk-without-index" || kept[1].Severity != dbanalyze.SeverityError {
		t.Errorf("kept = %+v", kept)
	}
	if len(accepted) != 1 || accepted[0].Finding.Index != "orders_created_idx" || accepted[0].By.Reason != "monthly report" {
		t.Errorf("accepted = %+v", accepted)
	}
}

// Two envs that declare one database's advisor differently disagree on its
// schema, as for its migration safety: the advisor is a fact of the project.
func TestUnionDeclaredDatabases_AdvisorIsPartOfTheSchema(t *testing.T) {
	withAdvisor := func(slow int64) DatabaseEntity {
		s := schemaMigrations("db/migrations", "forge")
		s.Advisor = &DatabaseAdvisorEntity{Enabled: true, LargeTableRows: 10, SmallTableRows: 1, SlowQueryMeanMS: slow, UnusedWindowDays: 14, BloatRatio: 0.3}
		return DatabaseEntity{Name: "default", DatabaseSchemaEntity: s}
	}
	got, err := unionDeclaredDatabases(map[string]*KCLEntities{"dev": schemaEnv(withAdvisor(100)), "prod": schemaEnv(withAdvisor(100))})
	if err != nil || len(got) != 1 || got[0].Advisor == nil || got[0].Advisor.SlowQueryMeanMS != 100 {
		t.Fatalf("agreeing envs: %+v, %v", got, err)
	}
	if _, err := unionDeclaredDatabases(map[string]*KCLEntities{"dev": schemaEnv(withAdvisor(100)), "prod": schemaEnv(withAdvisor(250))}); err == nil {
		t.Error("envs declaring different advisors merged")
	}
}
