package obsbackend

import (
	"encoding/json"
	"testing"
	"time"
)

func TestSloStatusResponseShapes(t *testing.T) {
	const status = `{"key":"api/availability","computedAt":"2026-12-20T09:00:00Z","sli":0,"budgetRemaining":0,"counts":[{"windowSeconds":"3600","total":10,"bad":10}]}`
	var list SloStatusList
	if err := json.Unmarshal([]byte(`{"slos":[`+status+`],"errorBudgetMode":"enforce","now":"2026-12-20T09:01:00Z"}`), &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Slos) != 1 || list.ErrorBudgetMode != "enforce" || list.Now == nil {
		t.Fatalf("incomplete list: %+v", list)
	}
	var detail SloStatusDetail
	if err := json.Unmarshal([]byte(`{"slo":`+status+`,"releases":[{"version":"v1","requests":10,"bad":10,"badShare":1}]}`), &detail); err != nil {
		t.Fatal(err)
	}
	if detail.Now != nil || len(detail.Releases) != 1 || detail.Releases[0].BadShare != 1 {
		t.Fatalf("incomplete detail: %+v", detail)
	}
	for _, s := range []SloStatus{list.Slos[0], detail.Slo} {
		if s.Key != "api/availability" || s.SLI == nil || *s.SLI != 0 || s.BudgetRemaining == nil || *s.BudgetRemaining != 0 || s.BurnRate1h != nil || s.BurnRate6h != nil {
			t.Fatalf("lost status or optional figures: %+v", s)
		}
		if s.ComputedAt == nil || !s.ComputedAt.Equal(time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)) {
			t.Fatalf("unexpected computation time: %v", s.ComputedAt)
		}
		if len(s.Counts) != 1 {
			t.Fatalf("missing counts: %+v", s.Counts)
		}
		seconds, err := s.Counts[0].WindowSeconds.Int64()
		if err != nil || seconds != 3600 || s.Counts[0].Total != 10 || s.Counts[0].Bad != 10 {
			t.Fatalf("invalid counts: %+v, %v", s.Counts[0], err)
		}
	}
}
