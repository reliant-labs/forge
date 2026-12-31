package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/reliant-labs/forge/internal/obsbackend"
)

// historyEvent is one transition as ListAlertHistory answers it.
func historyEvent(rule, fingerprint, transition, at string) string {
	return fmt.Sprintf(`{"envId":"env-prod","rule":%q,"fingerprint":%q,"labels":{"severity":"critical","service":%q},"transition":%q,"at":%q}`,
		rule, fingerprint, fingerprint, transition, at)
}

func historyReply(next string, events ...string) string {
	return fmt.Sprintf(`{"events":[%s],"nextPageToken":%q}`, strings.Join(events, ","), next)
}

func liveAlert(rule, fingerprint, firingAt string) string {
	return fmt.Sprintf(`{"alerts":[{"envId":"env-prod","rule":%q,"fingerprint":%q,"labels":{"severity":"warning"},"state":"firing","activeAt":%q,"firingAt":%q}]}`,
		rule, fingerprint, firingAt, firingAt)
}

func runAlertsHistory(t *testing.T, history []string, live string, args ...string) (string, *seqCaller, error) {
	t.Helper()
	caller := &seqCaller{replies: map[string][]string{procListAlertHistoryCheck: history}}
	if live != "" {
		caller.replies[procListAlertsCheck] = []string{live}
	}
	out, _, err := newObsCheckHarness().run(t, cloudFacts(), caller, nil, append([]string{"alerts", "history", "prod"}, args...)...)
	return out, caller, err
}

func historyDoc(t *testing.T, out string) obsAlertsHistoryDoc {
	t.Helper()
	var doc obsAlertsHistoryDoc
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	return doc
}

// obsNow is 2026-10-22 12:00 UTC, so --since 24h starts at 10-21 12:00.
func TestObsAlertsHistoryPairsTransitions(t *testing.T) {
	out, caller, err := runAlertsHistory(t, []string{historyReply("",
		historyEvent("HighErrors", "api", "firing", "2026-10-22T11:30:00Z"), // still firing
		historyEvent("Slow", "web", "inactive", "2026-10-22T10:05:00Z"),     // never fired
		historyEvent("Slow", "web", "pending", "2026-10-22T10:00:00Z"),
		historyEvent("HighErrors", "api", "resolved", "2026-10-22T09:25:00Z"),
		historyEvent("HighErrors", "api", "firing", "2026-10-22T09:00:00Z"),
		historyEvent("HighErrors", "api", "pending", "2026-10-22T08:55:00Z"),
		historyEvent("Backlog", "jobs", "resolved", "2026-10-21T13:00:00Z"), // began before the range
	)}, liveAlert("HighErrors", "api", "2026-10-22T11:30:00Z"), "--since", "24h", "--json")
	if err != nil {
		t.Fatal(err)
	}
	doc := historyDoc(t, out)
	if !doc.Complete || doc.CompleteAfter != nil || doc.Truncated || len(doc.Alerts) != 3 {
		t.Fatalf("doc = %+v", doc)
	}
	type row struct {
		state   string
		seconds int64
		atLeast bool
		start   bool
	}
	want := []row{{"firing", 1800, true, true}, {"resolved", 1500, false, true}, {"resolved", 3600, true, false}}
	for i, a := range doc.Alerts {
		if got := (row{a.State, a.DurationSeconds, a.AtLeast, a.StartedAt != nil}); got != want[i] {
			t.Errorf("alert %d (%s) = %+v, want %+v", i, a.Rule, got, want[i])
		}
	}
	if r := doc.Rules; len(r) != 2 || r[0].Rule != "Backlog" || r[1].Count != 2 || r[1].Firing != 1 || r[1].TotalSeconds != 3300 || r[1].LongestSeconds != 1800 || r[1].Severity != "critical" {
		t.Errorf("rules = %+v", r)
	}
	if c := callTo(caller.calls, procListAlertHistoryCheck); c == nil || !strings.Contains(c.body, `"since":"2026-10-21T12:00:00Z"`) || !strings.Contains(c.body, `"envId":"env-prod"`) || strings.Contains(c.body, "pageToken") {
		t.Errorf("request = %+v", c)
	}
}

// An alert that fired through the whole range has no transition in it.
func TestObsAlertsHistoryListsAnAlertOlderThanTheRange(t *testing.T) {
	out, _, err := runAlertsHistory(t, []string{historyReply("")}, liveAlert("Backlog", "jobs", "2026-10-01T00:00:00Z"), "--since", "24h", "--json")
	if err != nil {
		t.Fatal(err)
	}
	doc := historyDoc(t, out)
	if len(doc.Alerts) != 1 || doc.Alerts[0].State != "firing" || doc.Alerts[0].DurationSeconds != 86400 || !doc.Alerts[0].AtLeast {
		t.Fatalf("alerts = %+v", doc.Alerts)
	}
	// A range that ended before it fired does not have it.
	out, _, err = runAlertsHistory(t, []string{historyReply("")}, liveAlert("Backlog", "jobs", "2026-10-22T11:00:00Z"), "--from", "2026-10-20T00:00:00Z", "--to", "2026-10-21T00:00:00Z", "--json")
	if err != nil {
		t.Fatal(err)
	}
	if doc := historyDoc(t, out); len(doc.Alerts) != 0 || doc.Alerts == nil || doc.Rules == nil {
		t.Errorf("alerts = %+v", doc.Alerts)
	}
}

func TestObsAlertsHistoryEndNotRecorded(t *testing.T) {
	history := []string{historyReply("", historyEvent("HighErrors", "api", "firing", "2026-10-22T09:00:00Z"))}
	out, _, err := runAlertsHistory(t, history, "", "--json")
	if err != nil {
		t.Fatal(err)
	}
	if a := historyDoc(t, out).Alerts; len(a) != 1 || a[0].State != "unknown" || a[0].DurationSeconds != 0 || !a[0].AtLeast {
		t.Fatalf("alerts = %+v", a)
	}
	out, _, err = runAlertsHistory(t, history, "")
	if err != nil || !strings.Contains(out, "not recorded") || strings.Contains(out, "still firing") {
		t.Errorf("err = %v\n%s", err, out)
	}
}

// A control plane that does not page answers with its newest entries only.
func TestObsAlertsHistorySaysWhenItIsCut(t *testing.T) {
	events := make([]string, 0, 1000)
	at := obsNow.Add(-time.Minute)
	for i := 0; i < 500; i++ {
		fp := fmt.Sprintf("s%d", i)
		events = append(events,
			historyEvent("Flappy", fp, "resolved", at.Format(time.RFC3339)),
			historyEvent("Flappy", fp, "firing", at.Add(-30*time.Second).Format(time.RFC3339)))
		at = at.Add(-time.Minute)
	}
	oldest := at.Add(30 * time.Second)
	out, _, err := runAlertsHistory(t, []string{historyReply("", events...)}, "", "--json")
	if err != nil {
		t.Fatal(err)
	}
	doc := historyDoc(t, out)
	if doc.Complete || !doc.Truncated || doc.CompleteAfter == nil || !doc.CompleteAfter.Equal(oldest) {
		t.Fatalf("complete=%v truncated=%v after=%v, want %v", doc.Complete, doc.Truncated, doc.CompleteAfter, oldest)
	}
	if len(doc.Alerts) != 50 || doc.Omitted != 450 || doc.Rules[0].Count != 500 {
		t.Errorf("listed %d, omitted %d, counted %d", len(doc.Alerts), doc.Omitted, doc.Rules[0].Count)
	}
	out, _, err = runAlertsHistory(t, []string{historyReply("", events...)}, "", "--limit", "3")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"INCOMPLETE", "complete only after " + oldest.Format("2006-01-02 15:04:05"), "does not reach further back", "(497 older; --limit 0 lists all)"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in:\n%s", want, out)
		}
	}
}

func TestObsAlertsHistoryFollowsPages(t *testing.T) {
	out, caller, err := runAlertsHistory(t, []string{
		historyReply("p2", historyEvent("HighErrors", "api", "resolved", "2026-10-22T09:25:00Z")),
		historyReply("", historyEvent("HighErrors", "api", "firing", "2026-10-22T09:00:00Z")),
	}, "", "--json")
	if err != nil {
		t.Fatal(err)
	}
	doc := historyDoc(t, out)
	if !doc.Complete || len(doc.Alerts) != 1 || doc.Alerts[0].DurationSeconds != 1500 || doc.Alerts[0].AtLeast {
		t.Fatalf("doc = %+v", doc)
	}
	var pages []string
	for _, c := range caller.calls {
		if c.procedure == procListAlertHistoryCheck {
			pages = append(pages, c.body)
		}
	}
	if len(pages) != 2 || !strings.Contains(pages[1], `"pageToken":"p2"`) {
		t.Errorf("requests = %v", pages)
	}
}

func TestObsAlertsHistoryListsEvaluationOutages(t *testing.T) {
	history := []string{historyReply("",
		historyEvent("HighErrors", "api", "resolved", "2026-10-22T09:25:00Z"),
		historyEvent("HighErrors", "api", "firing", "2026-10-22T09:00:00Z"),
		historyEvent("AlertEvaluationFailing", "org", "resolved", "2026-10-22T08:20:00Z"),
		historyEvent("AlertEvaluationFailing", "org", "firing", "2026-10-22T08:00:00Z"),
	)}
	// --rule narrows the alerts, never the times nothing could fire.
	out, _, err := runAlertsHistory(t, history, "", "--rule", "HighErrors", "--json")
	if err != nil {
		t.Fatal(err)
	}
	doc := historyDoc(t, out)
	if len(doc.Alerts) != 1 || len(doc.Rules) != 1 || len(doc.EvaluationOutages) != 1 || doc.EvaluationOutages[0].DurationSeconds != 1200 {
		t.Fatalf("doc = %+v", doc)
	}
	out, _, err = runAlertsHistory(t, history, "")
	if err != nil || !strings.Contains(out, "ALERT RULES NOT EVALUATED: no other alert could fire, at least 20m in all") {
		t.Errorf("err = %v\n%s", err, out)
	}
}

func TestObsAlertsHistoryText(t *testing.T) {
	out, _, err := runAlertsHistory(t, []string{historyReply("",
		historyEvent("HighErrors", "api", "resolved", "2026-10-22T09:25:00Z"),
		historyEvent("HighErrors", "api", "firing", "2026-10-22T09:00:00Z"),
	)}, "")
	if err != nil {
		t.Fatal(err)
	}
	want := `RULE        SEVERITY  TIMES  FIRING NOW  TOTAL  LONGEST  LAST START (UTC)
HighErrors  critical  1      0           25m    25m      2026-10-22 09:00

STARTED (UTC)     ENDED             DURATION  RULE        LABELS
2026-10-22 09:00  2026-10-22 09:25  25m       HighErrors  service=api
`
	if out != want {
		t.Errorf("got:\n%s\nwant:\n%s", out, want)
	}
	out, _, err = runAlertsHistory(t, []string{historyReply("")}, "", "--rule", "Nope")
	if err != nil || out != "no alert of rule \"Nope\" fired in prod from 2026-10-15 12:00 to 2026-10-22 12:00 (UTC)\n" {
		t.Errorf("err = %v, out = %q", err, out)
	}
}

func TestObsAlertsHistoryRefusals(t *testing.T) {
	for name, tc := range map[string]struct {
		args []string
		exit int
		want string
	}{
		"longer than history is kept": {[]string{"--since", "91d"}, 1, "90 days"},
		"a negative limit":            {[]string{"--limit", "-1"}, 1, "--limit"},
		"an unknown field":            {[]string{"--json", "--fields", "nope"}, 1, "nope"},
	} {
		t.Run(name, func(t *testing.T) {
			_, caller, err := runAlertsHistory(t, []string{historyReply("")}, "", tc.args...)
			if got := exitCodeForError(err); got != tc.exit || !strings.Contains(fmt.Sprint(err), tc.want) {
				t.Errorf("exit = %d, err = %v", got, err)
			}
			if len(caller.calls) != 0 {
				t.Errorf("a refused request read anyway: %v", caller.calls)
			}
		})
	}
	t.Run("a local env stores no history", func(t *testing.T) {
		out, _, err := newObsCheckHarness().run(t, devFacts(), nil, nil, "alerts", "history", "--json")
		if exitCodeForError(err) != 2 || !strings.Contains(fmt.Sprint(err), "stores no alert history") || !strings.Contains(out, "alerts check --env dev") {
			t.Errorf("err = %v\n%s", err, out)
		}
	})
}

// Without the alerts firing now the history is still worth printing, and says
// what is missing.
func TestObsAlertsHistoryWithoutTheLiveAlerts(t *testing.T) {
	caller := &seqCaller{
		replies: map[string][]string{procListAlertHistoryCheck: {historyReply("", historyEvent("HighErrors", "api", "firing", "2026-10-22T09:00:00Z"))}},
		errs:    map[string]error{procListAlertsCheck: errors.New("permission denied")},
	}
	out, _, err := newObsCheckHarness().run(t, cloudFacts(), caller, nil, "alerts", "history", "prod", "--json")
	if err != nil {
		t.Fatal(err)
	}
	doc := historyDoc(t, out)
	if len(doc.Alerts) != 1 || doc.Alerts[0].State != "firing" || len(doc.Warnings) != 1 || !strings.Contains(doc.Warnings[0], "permission denied") {
		t.Errorf("doc = %+v", doc)
	}
}

var _ alertHistorySource = obsbackend.Cloud{}

func TestAlertFiringsDuplicateAndRemovedTransitions(t *testing.T) {
	tr := func(transition string, minute int) obsbackend.AlertTransition {
		return obsbackend.AlertTransition{Rule: "R", Fingerprint: "f", Transition: transition, At: obsNow.Add(time.Duration(minute-60) * time.Minute)}
	}
	rng := obsbackend.Range{From: obsNow.Add(-2 * time.Hour), To: obsNow}
	got := alertFirings([]obsbackend.AlertTransition{
		tr("removed", 50), tr("pending", 45), // deleted while pending: never fired
		tr("removed", 40), tr("firing", 20), tr("firing", 10),
	}, []obsbackend.Alert{}, rng, rng.From, obsNow)
	if len(got) != 1 || got[0].State != "removed" || got[0].DurationSeconds != 1800 {
		t.Errorf("firings = %+v", got)
	}
}

// Transitions with the same time happened in the order recorded: the control
// plane answers the last recorded first.
func TestAlertFiringsAtTheSameTime(t *testing.T) {
	tr := func(transition string) obsbackend.AlertTransition {
		return obsbackend.AlertTransition{Rule: "R", Fingerprint: "f", Transition: transition, At: obsNow.Add(-time.Hour)}
	}
	rng := obsbackend.Range{From: obsNow.Add(-2 * time.Hour), To: obsNow}
	for _, tc := range []struct {
		name        string
		transitions []obsbackend.AlertTransition
		live        []obsbackend.Alert
		want        []string
	}{
		{"fired, then resolved", []obsbackend.AlertTransition{tr("resolved"), tr("firing")}, []obsbackend.Alert{}, []string{"resolved"}},
		{"resolved, then fired again", []obsbackend.AlertTransition{tr("firing"), tr("resolved")},
			[]obsbackend.Alert{{Rule: "R", Fingerprint: "f", State: obsbackend.AlertFiring}}, []string{"firing", "resolved"}},
	} {
		var got []string
		for _, a := range alertFirings(tc.transitions, tc.live, rng, rng.From, obsNow) {
			got = append(got, a.State)
		}
		slices.Sort(got)
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: states = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestObsAlertsHistoryNilContext(t *testing.T) {
	var ctx context.Context
	d := obsDeps{Now: func() time.Time { return obsNow }, Stdout: &strings.Builder{}, Stderr: &strings.Builder{}}
	if err := runObsAlertsHistory(ctx, d, "prod", obsAlertsHistoryOpts{}); err == nil {
		t.Error("an empty range must be refused")
	}
}
