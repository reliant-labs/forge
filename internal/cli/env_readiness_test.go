package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/reliant-labs/forge/pkg/release"
)

// A control plane that serves GetPromotionReadiness: env status's Records
// block shows the next promotion — the candidate, each upstream's verdict and
// soak with the time left, the freeze and approvals judged for it, what
// blocks it, and what the read cannot judge — and --json carries it. The
// response is the proto's protojson, spelled literally (control-plane#5656).
func TestStatusReadiness_ShowsTheNextPromotion(t *testing.T) {
	ctx := context.Background()
	fake := newFakeApprovalsControlPlane(0, release.CapabilityEnforcesDeployFreeze)
	s := newApprovalsTestStore(t, fake)
	now := time.Now().UTC().Truncate(time.Second)
	eligible, clears := now.Add(18*time.Minute), now.Add(2*time.Hour)
	freeze := map[string]any{"window": "weekend", "reason": "no weekend deploys", "startsAt": now.Add(-time.Hour), "endsAt": clears}
	fake.readiness = map[string]any{
		"version": "v1", "releaseId": "rel-1", "candidateFrom": "health_gate_after",
		"blocking": map[string]any{"reason": reasonDeployFrozen, "detail": "prod is frozen", "eligibleAt": clears, "freezes": []any{freeze}},
		"refusals": []any{
			map[string]any{"reason": reasonDeployFrozen, "detail": "prod is frozen", "eligibleAt": clears, "freezes": []any{freeze}},
			map[string]any{"reason": reasonPromotionSoakPending, "detail": "v1 has run on staging for 42m0s of 1h0m0s", "eligibleAt": eligible},
		},
		"healthGate": map[string]any{"mode": "enforce", "require": "ran", "minSoak": "1h0m0s", "after": []string{"canary", "staging"}, "outcome": "refused",
			"upstream": []any{
				map[string]any{"environment": "canary", "verdict": "pass", "soak": "met", "ranFor": "7200s", "required": "3600s", "satisfied": true},
				map[string]any{"environment": "staging", "verdict": "pending", "promotionId": "p-9", "soak": "pending", "ranFor": "2520.5s", "required": "3600s", "eligibleAt": eligible},
			}},
		"freeze":    map[string]any{"mode": "enforce", "override": "reason", "allowRollback": true, "active": []any{freeze}, "clearsAt": clears, "outcome": "refused"},
		"approvals": map[string]any{"mode": "enforce", "required": 2},
		"notJudged": []string{"promotion_conflict", "plan", "required_gates"},
		"now":       now,
	}
	c := statusDeployControls(ctx, s, "prod", nil, now)
	if c == nil || c.Readiness == nil {
		t.Fatalf("controls = %+v; want the readiness", c)
	}
	if req := fake.last(procGetPromotionReadiness); req["environmentId"] != "env-prod-id" || req["version"] != nil {
		t.Errorf("GetPromotionReadiness request = %v; want the env's default candidate", req)
	}
	r := c.Readiness
	if r.Version != "v1" || r.Ready || r.Blocking == nil || r.Blocking.Reason != reasonDeployFrozen || len(r.Refusals) != 2 || r.Refusals[1].EligibleAt == nil || !r.Refusals[1].EligibleAt.Equal(eligible) {
		t.Errorf("readiness = %+v", r)
	}
	if g := r.HealthGate; g == nil || len(g.Upstream) != 2 || g.Upstream[1].ranFor != 2520*time.Second+500*time.Millisecond || g.Upstream[1].required != time.Hour || g.Upstream[0].Satisfied != true {
		t.Errorf("health gate = %+v", r.HealthGate)
	}
	var out bytes.Buffer
	writeStatusDeployControls(&out, c)
	for _, want := range []string{
		"next promote  v1 (newest in health_gate.after): BLOCKED (deploy_frozen, eligible at " + formatFreezeTime(clears.Local()) + " (in 2h)), 2 refusals",
		"upstream    ✓ canary: pass, soak met (ran 2h of 1h)",
		"upstream    ✗ staging: pending, soak pending (ran 42m1s of 1h, until " + formatFreezeTime(eligible.Local()) + " (in 18m))",
		`freeze      refused — window weekend ("no weekend deploys"), clears ` + formatFreezeTime(clears.Local()),
		"approvals   enforce, 2 required (declared only: this control plane does not enforce approvals)",
		"not judged  promotion_conflict, plan, required_gates (the promote itself judges them)",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("status lacks %q:\n%s", want, out.String())
		}
	}
	doc, _ := json.Marshal(envStatusRecords{DeployControls: c})
	for _, want := range []string{`"readiness":{"version":"v1"`, `"blocking":{"reason":"deploy_frozen"`, `"ran_for":"42m0.5s"`, `"required":"1h0m0s"`, `"not_judged":["promotion_conflict"`} {
		if !strings.Contains(string(doc), want) {
			t.Errorf("--json lacks %s:\n%s", want, doc)
		}
	}
}

// Ready, no-op and no-candidate answers each read as one line; a control
// plane that predates the rpc leaves readiness out without a word, and one
// that fails to answer is a note, never the verdict.
func TestStatusReadiness_OtherAnswers(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC()
	for _, tc := range []struct {
		name      string
		readiness map[string]any
		want      string
	}{
		{"ready", map[string]any{"version": "v1", "candidateFrom": "requested", "ready": true, "notJudged": []string{"plan"}}, "next promote  v1: READY — no check judged here refuses it"},
		{"no-op", map[string]any{"version": "v1", "noOp": true}, "next promote  v1: the env already runs it"},
		{"no candidate", map[string]any{"noCandidate": "prod's health gate follows no environment"}, "next promote  no candidate: prod's health gate follows no environment"},
	} {
		fake := newFakeApprovalsControlPlane(0)
		fake.readiness = tc.readiness
		s := newApprovalsTestStore(t, fake)
		c := statusDeployControls(ctx, s, "prod", nil, now)
		var out bytes.Buffer
		writeStatusDeployControls(&out, c)
		if !strings.Contains(out.String(), tc.want) {
			t.Errorf("%s: status lacks %q:\n%s", tc.name, tc.want, out.String())
		}
	}

	fake := newFakeApprovalsControlPlane(0, release.CapabilityEnforcesDeployFreeze)
	s := newApprovalsTestStore(t, fake)
	if c := statusDeployControls(ctx, s, "prod", nil, now); c == nil || c.Readiness != nil || len(c.Notes) != 0 || c.Freeze == nil {
		t.Errorf("a control plane without the rpc = %+v; want the freeze line alone, no note", c)
	}
	if fake.count(procGetPromotionReadiness) != 1 {
		t.Error("GetPromotionReadiness was not asked")
	}
	fake.readinessDown = true
	if c := statusDeployControls(ctx, s, "prod", nil, now); c == nil || c.Readiness != nil || len(c.Notes) != 1 || !strings.Contains(c.Notes[0], "readiness") {
		t.Errorf("a failed read = %+v; want a note", c)
	}
}

func TestWireDurationAndDurationText(t *testing.T) {
	for in, want := range map[string]time.Duration{`"2520s"`: 42 * time.Minute, `"0.5s"`: 500 * time.Millisecond, `""`: 0, `"3600.000000001s"`: time.Hour + time.Nanosecond} {
		var d wireDuration
		if err := json.Unmarshal([]byte(in), &d); err != nil || time.Duration(d) != want {
			t.Errorf("%s = %v, %v; want %v", in, time.Duration(d), err, want)
		}
	}
	var d wireDuration
	if err := json.Unmarshal([]byte(`"42m"`), &d); err == nil {
		t.Error(`"42m" is not protojson`)
	}
	for in, want := range map[time.Duration]string{42 * time.Minute: "42m", time.Hour: "1h", 90 * time.Minute: "1h30m", 10*time.Minute + 5*time.Second: "10m5s", 5 * time.Second: "5s", 0: "0s"} {
		if got := durationText(in); got != want {
			t.Errorf("durationText(%v) = %q, want %q", in, got, want)
		}
	}
}
