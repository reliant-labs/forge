package cli

import (
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/reliant-labs/forge/internal/obsbackend"
)

// publishedWindowCP holds published window sm_7, upcoming, showing and
// silencing, at revision 2.
func publishedWindowCP() (*fakePublishCP, map[string]any) {
	f := newFakePublishCP()
	w := f.addWindow("sm_7", "SCHEDULED", 2, true,
		publishUpdate("su_1", "STATUS_MAINTENANCE_STATUS_SCHEDULED", publishedStep, "Soon."))
	return f, w
}

var publishedWindowChange = []string{"maintenance", "update", "prod", "sm_7",
	"--title", "Bigger upgrade", "--duration", "3h", "--component", "api", "--component", "hosted-deploys",
	"--silence-alerts=false", "--body", "It takes an hour longer."}

// Without --confirm-env nothing is written, the --body draft included, and the
// window is shown before and after.
func TestObsStatusPageMaintenanceUpdatePublishedPreviewChangesNothing(t *testing.T) {
	f, w := publishedWindowCP()
	out, _, err := runStatusPage(t, f, publishedWindowChange...)
	if exitCodeForError(err) != exitPlanUnconfirmed || len(f.writes()) != 0 || w["title"] != "Database upgrade" {
		t.Fatalf("err = %v (exit %d), writes %v\n%s", err, exitCodeForError(err), f.writes(), out)
	}
	confirm := "forge obs statuspage maintenance update prod sm_7 --title 'Bigger upgrade' --duration 3h0m0s " +
		"--component api --component hosted-deploys --silence-alerts=false --body 'It takes an hour longer.' --confirm-env prod --revision 2"
	for _, want := range []string{
		"PREVIEW, nothing has been changed: update maintenance window sm_7",
		"confirmed, the change below shows on the public page at once.",
		"--body waits for the confirmation too",
		"title:       Database upgrade -> Bigger upgrade",
		"window:      2026-12-20 02:00Z to 2026-12-20 04:00Z -> 2026-12-20 02:00Z to 2026-12-20 05:00Z",
		"components:  API (api) -> API (api); Hosted deploys (hosted-deploys)",
		"silencing:   on -> off",
		"alerts:      the silence of these components' uptime alerts ends",
		"revision:    2",
		"text to be drafted (step scheduled), not published by this command:\n  | It takes an hour longer.",
		"to update exactly this:\n  " + confirm,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("preview lacks %q:\n%s", want, out)
		}
	}
	if !strings.Contains(fmt.Sprint(err), "a preview: nothing was changed. To update, run: "+confirm) {
		t.Errorf("err = %v", err)
	}
}

// The command the preview prints makes exactly that change at that revision,
// then drafts the text without publishing it.
func TestObsStatusPageMaintenanceUpdatePublishedConfirmed(t *testing.T) {
	f, w := publishedWindowCP()
	out, _, err := runStatusPage(t, f, append(slices.Clone(publishedWindowChange), "--confirm-env", "prod", "--revision", "2")...)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if got := f.writes(); !slices.Equal(got, []string{"UpdateMaintenance", "DraftStatusUpdate"}) {
		t.Fatalf("writes = %v", got)
	}
	req := f.requests["UpdateMaintenance"][0]
	if req["expectedRevision"] != "2" || req["title"] != "Bigger upgrade" || req["endsAt"] != "2026-12-20T05:00:00Z" ||
		req["silenceAlerts"] != false || f.requests["DraftStatusUpdate"][0]["expectedRevision"] != "3" {
		t.Errorf("request = %v, draft %v", req, f.requests["DraftStatusUpdate"][0])
	}
	if w["title"] != "Bigger upgrade" {
		t.Errorf("window = %v", w)
	}
	for _, want := range []string{
		"Changed title, ends_at, components, silence_alerts of maintenance window sm_7",
		"Drafted update su_new (scheduled)", "It is a DRAFT", "its status page shows this change to it now",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
}

func TestObsStatusPageMaintenanceUpdatePublishedJSON(t *testing.T) {
	f, _ := publishedWindowCP()
	out, _, err := runStatusPage(t, f, "maintenance", "update", "prod", "sm_7", "--end", "2026-12-20T06:00:00Z", "--json")
	if exitCodeForError(err) != exitPlanUnconfirmed {
		t.Fatalf("err = %v\n%s", err, out)
	}
	doc := decode(t, out)
	change, _ := doc["change"].(map[string]any)
	before, _ := change["before"].(map[string]any)
	after, _ := change["after"].(map[string]any)
	if doc["ok"] != false || doc["state"] != "preview" || doc["action"] != "update" ||
		before["ends_at"] != "2026-12-20T04:00:00Z" || after["ends_at"] != "2026-12-20T06:00:00Z" ||
		fmt.Sprint(change["changes"]) != "[ends_at]" || change["draft"] != nil ||
		change["confirm"] != "forge obs statuspage maintenance update prod sm_7 --end 2026-12-20T06:00:00Z --confirm-env prod --revision 2" {
		t.Errorf("doc = %v", doc)
	}

	out, _, err = runStatusPage(t, f, "maintenance", "update", "prod", "sm_7", "--end", "2026-12-20T06:00:00Z",
		"--confirm-env", "prod", "--revision", "2", "--json")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	doc = decode(t, out)
	change, _ = doc["change"].(map[string]any)
	if doc["ok"] != true || doc["state"] != "updated" || change["confirm"] != nil || fmt.Sprint(doc["changed"]) != "[ends_at]" {
		t.Errorf("doc = %v", doc)
	}
}

// A confirmed write is made at the previewed revision or not at all.
func TestObsStatusPageMaintenanceUpdatePublishedNeedsThePreviewedRevision(t *testing.T) {
	change := []string{"maintenance", "update", "prod", "sm_7", "--title", "Bigger upgrade", "--body", "Longer."}
	for name, tc := range map[string]struct {
		args []string
		want string
	}{
		"no revision": {[]string{"--confirm-env", "prod"}, "--confirm-env needs --revision"},
		"stale":       {[]string{"--confirm-env", "prod", "--revision", "1"}, "changed since revision 1 was previewed (it is at 2 now)"},
		"wrong env":   {[]string{"--confirm-env", "staging", "--revision", "2"}, `--confirm-env "staging" does not name env "prod"`},
	} {
		f, _ := publishedWindowCP()
		_, _, err := runStatusPage(t, f, slices.Concat(change, tc.args)...)
		if exitCodeForError(err) != 1 || !strings.Contains(fmt.Sprint(err), tc.want) || len(f.writes()) != 0 {
			t.Errorf("%s: err = %v (exit %d), writes %v", name, err, exitCodeForError(err), f.writes())
		}
	}

	// Changed between the read and the write: refused, never retried.
	f, _ := publishedWindowCP()
	f.refuseProc = "UpdateMaintenance"
	f.refuse.status, f.refuse.code, f.refuse.reason = http.StatusBadRequest, "failed_precondition", obsbackend.ReasonStatusRevisionConflict
	_, _, err := runStatusPage(t, f, slices.Concat(change, []string{"--confirm-env", "prod", "--revision", "2"})...)
	if exitCodeForError(err) != 1 || !strings.Contains(fmt.Sprint(err), "changed since revision 2 was previewed") ||
		len(f.writes()) != 1 {
		t.Errorf("conflict: err = %v, writes %v", err, f.writes())
	}
}

// --body alone only drafts: written at once, published window or not, and it
// takes no confirmation.
func TestObsStatusPageMaintenanceUpdateBodyAloneDraftsAtOnce(t *testing.T) {
	f, _ := publishedWindowCP()
	out, _, err := runStatusPage(t, f, "maintenance", "update", "prod", "sm_7", "--body", "Halfway there.")
	if err != nil || !slices.Equal(f.writes(), []string{"DraftStatusUpdate"}) || strings.Contains(out, "PREVIEW") {
		t.Errorf("err = %v, writes %v\n%s", err, f.writes(), out)
	}
	f, _ = publishedWindowCP()
	_, _, err = runStatusPage(t, f, "maintenance", "update", "prod", "sm_7", "--body", "x", "--confirm-env", "prod", "--revision", "2")
	if exitCodeForError(err) != 1 || !strings.Contains(fmt.Sprint(err), "--body alone only drafts text") || len(f.calls) != 0 {
		t.Errorf("err = %v, calls %v", err, f.calls)
	}
}

// A draft window is public to nobody: it changes at once, at a named revision
// only when it is still there.
func TestObsStatusPageMaintenanceUpdateDraftWindowIsImmediate(t *testing.T) {
	draft := func() *fakePublishCP {
		f := newFakePublishCP()
		f.addWindow("sm_7", "SCHEDULED", 2, false)
		return f
	}
	f := draft()
	out, _, err := runStatusPage(t, f, "maintenance", "update", "prod", "sm_7", "--title", "Renamed", "--body", "Moved.")
	if err != nil || !slices.Equal(f.writes(), []string{"UpdateMaintenance", "DraftStatusUpdate"}) ||
		strings.Contains(out, "shows this change") {
		t.Errorf("err = %v, writes %v\n%s", err, f.writes(), out)
	}
	f = draft()
	_, _, err = runStatusPage(t, f, "maintenance", "update", "prod", "sm_7", "--title", "Renamed", "--revision", "1")
	if exitCodeForError(err) != 1 || len(f.writes()) != 0 {
		t.Errorf("stale revision: err = %v, writes %v", err, f.writes())
	}
}

// A draft window published while its change was being written is not changed
// without a preview.
func TestObsStatusPageMaintenanceUpdatePublishedMeanwhile(t *testing.T) {
	f := newFakePublishCP()
	w := f.addWindow("sm_7", "SCHEDULED", 2, false, publishUpdate("su_1", "STATUS_MAINTENANCE_STATUS_SCHEDULED", publishedStep, "Soon."))
	srv := publishOnWrite{f: f, window: w, proc: "UpdateMaintenance"}
	out, _, err := runStatusPage(t, &srv, "maintenance", "update", "prod", "sm_7", "--title", "Renamed")
	if exitCodeForError(err) != exitPlanUnconfirmed || !strings.Contains(out, "PREVIEW") || w["title"] != "Database upgrade" {
		t.Errorf("err = %v (exit %d), window %v\n%s", err, exitCodeForError(err), w, out)
	}
}

// publishOnWrite publishes window just before the first proc reaches f, as
// another writer would.
type publishOnWrite struct {
	f      *fakePublishCP
	window map[string]any
	proc   string
	done   bool
}

func (p *publishOnWrite) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !p.done && strings.HasSuffix(r.URL.Path, "/"+p.proc) {
		p.done = true
		p.f.mu.Lock()
		rev, _ := strconv.Atoi(p.window["revision"].(string))
		p.window["publishedAt"], p.window["revision"] = "2026-12-17T08:05:00Z", strconv.Itoa(rev+1)
		p.f.mu.Unlock()
	}
	p.f.ServeHTTP(w, r)
}

// A change the window's state rules out gets no confirming command.
func TestObsStatusPageMaintenanceUpdatePublishedRulesOut(t *testing.T) {
	for name, tc := range map[string]struct {
		status string
		args   []string
		want   string
	}{
		"ended":        {"COMPLETED", []string{"--title", "Renamed"}, "has ended, so its title, times and components no longer change"},
		"cancelled":    {"CANCELLED", []string{"--title", "Renamed"}, "is cancelled"},
		"moved start":  {"IN_PROGRESS", []string{"--start", "2026-12-20T03:00:00Z"}, "has started, so its start does not move"},
		"nothing new":  {"SCHEDULED", []string{"--title", "Database upgrade"}, "already is as these flags say"},
		"only no news": {"SCHEDULED", []string{"--silence-alerts", "--body", "x"}, "give --body alone to draft the update"},
	} {
		f := newFakePublishCP()
		w := f.addWindow("sm_7", tc.status, 2, true)
		if tc.status == "CANCELLED" {
			w["cancelledAt"] = "2026-12-17T08:30:00Z"
		}
		out, _, err := runStatusPage(t, f, slices.Concat([]string{"maintenance", "update", "prod", "sm_7"}, tc.args)...)
		if exitCodeForError(err) != 1 || !strings.Contains(fmt.Sprint(err), tc.want) || len(f.writes()) != 0 ||
			strings.Contains(out, "--confirm-env") {
			t.Errorf("%s: err = %v (exit %d), writes %v\n%s", name, err, exitCodeForError(err), f.writes(), out)
		}
	}
}

// Text that hides or reorders characters is shown escaped and gets no command,
// confirmed or not.
func TestObsStatusPageMaintenanceUpdatePublishedRefusesHiddenCharacters(t *testing.T) {
	for _, args := range [][]string{
		{"--title", "Upgrade\u202Eedarg"},
		{"--title", "Renamed", "--body", "See\u200Bthis."},
	} {
		for _, confirm := range [][]string{nil, {"--confirm-env", "prod", "--revision", "2"}} {
			f, _ := publishedWindowCP()
			out, _, err := runStatusPage(t, f, slices.Concat([]string{"maintenance", "update", "prod", "sm_7"}, args, confirm)...)
			if exitCodeForError(err) != 1 || len(f.writes()) != 0 || !strings.Contains(out, "<U+") ||
				strings.ContainsAny(out, "\u202E\u200B") || strings.Contains(out, "--confirm-env") {
				t.Errorf("%q %v: err = %v (exit %d), writes %v\n%s", args, confirm, err, exitCodeForError(err), f.writes(), out)
			}
		}
	}
}

// A window with nothing showing says so, and silencing alone shows nothing.
func TestObsStatusPageMaintenanceUpdatePublishedEffect(t *testing.T) {
	f, w := publishedWindowCP()
	w["public"] = false
	out, _, _ := runStatusPage(t, f, "maintenance", "update", "prod", "sm_7", "--title", "Renamed")
	if !strings.Contains(out, "nothing of it is showing now") {
		t.Errorf("hidden window:\n%s", out)
	}
	f, _ = publishedWindowCP()
	out, _, _ = runStatusPage(t, f, "maintenance", "update", "prod", "sm_7", "--silence-alerts=false")
	if !strings.Contains(out, "Only its alert silencing changes") {
		t.Errorf("silencing only:\n%s", out)
	}
	f, _ = publishedWindowCP()
	out, _, _ = runStatusPage(t, f, "maintenance", "update", "prod", "sm_7", "--start", "now", "--duration", "1h", "--body", "Starting.")
	for _, want := range []string{`"now" is the time the confirming command runs`, "step in_progress", "--start now"} {
		if !strings.Contains(out, want) {
			t.Errorf("now: lacks %q:\n%s", want, out)
		}
	}
}

// When the change is made and the draft then fails, the error says the window
// did change.
func TestObsStatusPageMaintenanceUpdateSaysTheWindowChangedWhenTheDraftFails(t *testing.T) {
	f, w := publishedWindowCP()
	f.refuseProc = "DraftStatusUpdate"
	f.refuse.status, f.refuse.code = http.StatusServiceUnavailable, "unavailable"
	_, _, err := runStatusPage(t, f, append(slices.Clone(publishedWindowChange), "--confirm-env", "prod", "--revision", "2")...)
	if err == nil || w["title"] != "Bigger upgrade" ||
		!strings.Contains(err.Error(), "window sm_7 was changed, but its update was not drafted (draft it with --body alone)") {
		t.Errorf("err = %v, window %v", err, w)
	}
}
