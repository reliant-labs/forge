package dbanalyze_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/reliant-labs/forge/pkg/dbanalyze"
)

func TestNewAdviseReport(t *testing.T) {
	at := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	reset := at.Add(-48 * time.Hour)
	snap := &dbanalyze.StatsSnapshot{Database: "app", TakenAt: at, ServerVersionNum: 170002, StatsReset: &reset,
		Tables: make([]dbanalyze.TableStats, 2), Indexes: make([]dbanalyze.IndexStats, 3), StatementsNote: "not installed"}
	weekAgo := &dbanalyze.StatsSnapshot{Database: "app", TakenAt: at.Add(-7 * 24 * time.Hour)}
	dayAgo := &dbanalyze.StatsSnapshot{Database: "app", TakenAt: at.Add(-24 * time.Hour)}

	r := dbanalyze.NewAdviseReport(snap, nil)
	if r.Database != "app" || r.Tables != 2 || r.Indexes != 3 || r.Statements != 0 || r.StatementsNote != "not installed" ||
		r.BaselineTakenAt != nil || r.WindowStart == nil || !r.WindowStart.Equal(reset) || r.Accepted == nil {
		t.Errorf("no baseline: %+v (the window starts at the reset)", r)
	}
	// A reset after the baseline moves the window to the reset.
	if r := dbanalyze.NewAdviseReport(snap, weekAgo); r.BaselineIgnored != "" || !r.WindowStart.Equal(reset) || !r.BaselineTakenAt.Equal(weekAgo.TakenAt) {
		t.Errorf("baseline before the reset: %+v", r)
	}
	if r := dbanalyze.NewAdviseReport(snap, dayAgo); !r.WindowStart.Equal(dayAgo.TakenAt) {
		t.Errorf("baseline after the reset: %+v", r)
	}
	for name, b := range map[string]*dbanalyze.StatsSnapshot{
		"another database": {Database: "ledger", TakenAt: dayAgo.TakenAt},
		"a later one":      {Database: "app", TakenAt: at.Add(time.Hour)},
	} {
		if r := dbanalyze.NewAdviseReport(snap, b); r.BaselineIgnored == "" || !r.WindowStart.Equal(reset) {
			t.Errorf("%s: %+v", name, r)
		}
	}
	noReset := &dbanalyze.StatsSnapshot{Database: "app", TakenAt: at}
	if _, ok := dbanalyze.AdviseWindow(noReset, nil); ok {
		t.Error("a window with no baseline and no reset")
	}

	// The document carries it as "advise", with summary.kind, and an
	// accepted finding flattens like a finding with its acceptance beside.
	doc := dbanalyze.NewDocument()
	doc.Summary.Kind = dbanalyze.SummaryKindAdvise
	doc.Advise = r
	doc.Advise.Accepted = append(doc.Advise.Accepted, dbanalyze.AcceptedFinding{
		Finding:    dbanalyze.Finding{Rule: dbanalyze.RuleAdviseBloat, Severity: dbanalyze.SeverityWarning, FindingAdvice: &dbanalyze.FindingAdvice{Table: "events", Fingerprint: "f"}},
		AcceptedBy: dbanalyze.AdviseAcceptance{Rule: dbanalyze.RuleAdviseBloat, Relation: "events", Reason: "pruned nightly"},
	})
	b, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"kind":"advise"`, `"advise":{"database":"app"`, `"accepted":[{"rule":"db-advise-bloat"`, `"table":"events"`, `"accepted_by":{"rule":"db-advise-bloat","relation":"events","reason":"pruned nightly"}`} {
		if !strings.Contains(string(b), want) {
			t.Errorf("document lacks %s:\n%s", want, b)
		}
	}
	if b, _ := json.Marshal(dbanalyze.NewDocument()); strings.Contains(string(b), `"advise"`) || strings.Contains(string(b), `"skipped":[],"kind"`) {
		t.Errorf("an analysis document grew advisor fields: %s", b)
	}
}
