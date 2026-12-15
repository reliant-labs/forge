package obsquery

import (
	"slices"
	"strings"
	"testing"
	"time"
)

// The client statements are sql panels: only scope parameters, so the local
// ClickStack and the control plane's QueryPanel bind them the same way.
func TestClientStatementsUseOnlyScopeParameters(t *testing.T) {
	for name, sql := range map[string]string{"builds": ClientBuildsSQL(), "exits": ClientExitsSQL()} {
		for _, want := range []string{"{from:DateTime64(9)}", "{to:DateTime64(9)}", "{env_ids:Array(String)}", "{envs:Array(String)}", "{services:Array(String)}"} {
			if !strings.Contains(sql, want) {
				t.Errorf("%s lacks %s", name, want)
			}
		}
		rest := sql
		for _, p := range []string{"{from:DateTime64(9)}", "{to:DateTime64(9)}", "{env_ids:Array(String)}", "{envs:Array(String)}", "{services:Array(String)}"} {
			rest = strings.ReplaceAll(rest, p, "")
		}
		if strings.Contains(rest, "{") {
			t.Errorf("%s binds a parameter the control plane does not: %s", name, sql)
		}
	}
	if !strings.Contains(ClientBuildsSQL(), ClientCrashSQL) || !strings.Contains(ClientCrashSQL, sqlCrash) {
		t.Errorf("a client crash is #3542's crash predicate or more")
	}
}

func TestCrashFreeRates(t *testing.T) {
	b := ClientBuild{Sessions: 1000, CrashedSessions: 4, Exits: 10, CrashExits: 12}
	if r, ok := b.CrashFreeSessions(); !ok || r != 0.996 {
		t.Errorf("sessions = %v %v", r, ok)
	}
	if _, ok := b.CrashFreeUsers(); ok {
		t.Error("no users is unknown, not 100%")
	}
	if r, ok := b.CrashFreeExits(); !ok || r != 0 {
		t.Errorf("more crash exits than exits clamps to 0, got %v %v", r, ok)
	}
}

func TestMergeClientExits(t *testing.T) {
	day := time.Date(2026, 10, 22, 9, 0, 0, 0, time.UTC)
	got := MergeClientExits(
		[]ClientBuild{{Build: "412", Version: "1.4.0", Sessions: 5, FirstSeen: day}, {Build: "411", Version: "1.3.9", Sessions: 3, FirstSeen: day.AddDate(0, 0, -5)}},
		[]ClientExits{{Build: "411", Exits: 7, CrashExits: 1, Payloads: 2, FirstSeen: day.AddDate(0, 0, -6)}, {Build: "409", Version: "1.3.0", Exits: 4, FirstSeen: day.AddDate(0, 0, -20)}},
	)
	if len(got) != 3 || got[1].Exits != 7 || got[1].Sessions != 3 || got[2].Build != "409" || got[2].Version != "1.3.0" || got[0].Exits != 0 {
		t.Errorf("merged = %+v", got)
	}
	if !got[1].FirstSeen.Equal(day.AddDate(0, 0, -6)) || !got[2].FirstSeen.Equal(day.AddDate(0, 0, -20)) {
		t.Errorf("a build is first seen at the earlier sighting of either source: %v %v", got[1].FirstSeen, got[2].FirstSeen)
	}
}

// Builds are newest first by chronology: the day each was first seen, then
// its version and build numerically. Never by the order the rows came in, and
// never by the text alone.
func TestMergeClientExitsOrdersByChronology(t *testing.T) {
	day := time.Date(2026, 10, 22, 9, 0, 0, 0, time.UTC)
	order := func(bs []ClientBuild) []string {
		var out []string
		for _, b := range bs {
			out = append(out, b.Build)
		}
		return out
	}
	for name, tc := range map[string]struct {
		builds []ClientBuild
		exits  []ClientExits
		want   []string
	}{
		// An old build still in use, its rows first: the build first seen
		// later is the newer, however the rows were ordered.
		"old and new builds both active": {
			builds: []ClientBuild{{Build: "411", Version: "1.3.9", FirstSeen: day.AddDate(0, 0, -10)}, {Build: "412", Version: "1.4.0", FirstSeen: day.AddDate(0, 0, -3)}},
			want:   []string{"412", "411"},
		},
		// MetricKit-only builds of one day: 10 is after 9.
		"MetricKit-only builds 9 and 10": {
			exits: []ClientExits{{Build: "9", Version: "2.0", Exits: 5, FirstSeen: day}, {Build: "10", Version: "2.0", Exits: 5, FirstSeen: day.Add(-time.Hour)}},
			want:  []string{"10", "9"},
		},
		// Builds shipped (or first retained) the same day: by version, then build.
		"same day": {
			builds: []ClientBuild{{Build: "7", Version: "1.4.9", FirstSeen: day}, {Build: "3", Version: "1.4.10", FirstSeen: day.Add(-time.Hour)}, {Build: "8", Version: "1.4.9", FirstSeen: day.Add(time.Hour)}},
			want:   []string{"3", "8", "7"},
		},
		// A session build and a MetricKit-only one: the day first seen decides.
		"sessions and MetricKit": {
			builds: []ClientBuild{{Build: "9", Version: "2.0", FirstSeen: day.AddDate(0, 0, -4)}},
			exits:  []ClientExits{{Build: "10", Version: "2.0", Exits: 5, FirstSeen: day}},
			want:   []string{"10", "9"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			if got := order(MergeClientExits(tc.builds, tc.exits)); !slices.Equal(got, tc.want) {
				t.Errorf("order = %v, want %v", got, tc.want)
			}
		})
	}
}
