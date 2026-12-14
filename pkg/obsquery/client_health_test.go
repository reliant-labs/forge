package obsquery

import (
	"strings"
	"testing"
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
	got := MergeClientExits(
		[]ClientBuild{{Build: "412", Sessions: 5}, {Build: "411", Sessions: 3}},
		[]ClientExits{{Build: "411", Exits: 7, CrashExits: 1, Payloads: 2}, {Build: "409", Version: "1.3.0", Exits: 4}},
	)
	if len(got) != 3 || got[1].Exits != 7 || got[1].Sessions != 3 || got[2].Build != "409" || got[2].Version != "1.3.0" || got[0].Exits != 0 {
		t.Errorf("merged = %+v", got)
	}
}
