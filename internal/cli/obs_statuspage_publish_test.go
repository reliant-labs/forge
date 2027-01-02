package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/reliant-labs/forge/internal/cloud"
	"github.com/reliant-labs/forge/internal/obsbackend"
	"github.com/reliant-labs/forge/pkg/accesstoken"
)

// fakePublishCP serves the procedures publish, hide and cancel use, over one
// set of incidents and windows.
type fakePublishCP struct {
	mu        sync.Mutex
	incidents []map[string]any
	windows   []map[string]any
	// visibility is the page's, as protojson spells it.
	visibility string
	canPublish bool
	calls      []string
	requests   map[string][]map[string]any
	// refuse answers refuseProc with this status, Connect code, reason and,
	// for scope_missing, scope.
	refuseProc string
	refuse     struct {
		status              int
		code, reason, scope string
	}
}

const (
	publishedStep = "STATUS_UPDATE_STATE_PUBLISHED"
	draftStep     = "STATUS_UPDATE_STATE_DRAFT"
)

func newFakePublishCP() *fakePublishCP {
	return &fakePublishCP{visibility: "STATUS_PAGE_VISIBILITY_PUBLIC", canPublish: true, requests: map[string][]map[string]any{}}
}

func publishUpdate(id, step, state, body string) map[string]any {
	u := map[string]any{"id": id, "state": state, "body": body, "authorKind": "agent", "createdAt": "2026-12-17T09:01:00Z"}
	if strings.HasPrefix(step, "STATUS_MAINTENANCE_STATUS_") {
		u["maintenanceStatus"] = step
	} else {
		u["status"] = step
	}
	return u
}

func (f *fakePublishCP) addIncident(id string, rev int, published bool, updates ...map[string]any) map[string]any {
	inc := map[string]any{
		"id": id, "environmentId": "env-prod", "title": "Deploys are queued", "impact": "STATUS_INCIDENT_IMPACT_MAJOR",
		"components": []any{map[string]any{"componentId": "hosted-deploys"}},
		"startedAt":  "2026-12-17T09:00:00Z", "updates": updates, "revision": strconv.Itoa(rev),
	}
	if published {
		inc["publishedAt"], inc["status"], inc["public"] = "2026-12-17T09:05:00Z", "STATUS_INCIDENT_STATUS_INVESTIGATING", true
	}
	f.incidents = append(f.incidents, inc)
	return inc
}

func (f *fakePublishCP) addWindow(id, status string, rev int, published bool, updates ...map[string]any) map[string]any {
	w := map[string]any{
		"id": id, "environmentId": "env-prod", "title": "Database upgrade", "componentIds": []any{"api"},
		"startsAt": "2026-12-20T02:00:00Z", "endsAt": "2026-12-20T04:00:00Z", "status": "STATUS_MAINTENANCE_STATUS_" + status,
		"updates": updates, "revision": strconv.Itoa(rev), "silenceAlerts": true,
	}
	if published {
		w["publishedAt"], w["public"] = "2026-12-17T08:05:00Z", true
	}
	f.windows = append(f.windows, w)
	return w
}

// writes are the calls that changed something.
func (f *fakePublishCP) writes() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, c := range f.calls {
		if !strings.HasPrefix(c, "List") && !strings.HasPrefix(c, "Get") {
			out = append(out, c)
		}
	}
	return out
}

func (f *fakePublishCP) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	proc := strings.TrimPrefix(r.URL.Path, "/controlplane.v1.StatusService/")
	f.calls = append(f.calls, proc)
	var req map[string]any
	_ = json.NewDecoder(r.Body).Decode(&req)
	f.requests[proc] = append(f.requests[proc], req)
	w.Header().Set("Content-Type", "application/json")
	fail := func(status int, code, reason string) {
		if reason != "" {
			w.Header().Set(cloud.ReasonHeader, reason)
		}
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]string{"code": code, "message": "refused by the control plane"})
	}
	if f.refuse.status != 0 && f.refuseProc == proc {
		if f.refuse.scope != "" {
			w.Header().Set(accesstoken.ScopesHeader, f.refuse.scope)
		}
		fail(f.refuse.status, f.refuse.code, f.refuse.reason)
		return
	}
	find := func(rows []map[string]any, id any) map[string]any {
		for _, row := range rows {
			if row["id"] == id {
				return row
			}
		}
		return nil
	}
	// write checks the subject and its revision, and bumps it.
	write := func() (key string, row map[string]any) {
		key, row = "incident", find(f.incidents, req["incidentId"])
		if row == nil {
			key, row = "maintenance", find(f.windows, req["maintenanceId"])
		}
		if row == nil {
			fail(http.StatusNotFound, "not_found", "")
			return "", nil
		}
		if fmt.Sprint(req["expectedRevision"]) != row["revision"] {
			fail(http.StatusBadRequest, "failed_precondition", obsbackend.ReasonStatusRevisionConflict)
			return "", nil
		}
		n, _ := strconv.Atoi(row["revision"].(string))
		row["revision"] = strconv.Itoa(n + 1)
		return key, row
	}
	reply := func(v any) { _ = json.NewEncoder(w).Encode(v) }
	switch proc {
	case "GetStatusPage":
		reply(map[string]any{
			"environmentId": "env-prod", "title": "Acme status", "canPublish": f.canPublish,
			"components": []any{map[string]any{"id": "hosted-deploys", "name": "Hosted deploys"}, map[string]any{"id": "api", "name": "API"}},
			"publication": map[string]any{
				"visibility": f.visibility, "url": "https://acme.status.example.com", "customHostnames": []any{"status.acme.com"},
				"publishingAvailable": true,
			},
		})
	case "ListStatusIncidents":
		reply(map[string]any{"incidents": f.incidents})
	case "ListStatusMaintenance":
		reply(map[string]any{"maintenance": f.windows})
	case "PublishStatusUpdate", "HideStatusUpdate":
		key, row := write()
		if row == nil {
			return
		}
		for _, u := range row["updates"].([]map[string]any) {
			if u["id"] != req["updateId"] {
				continue
			}
			if proc == "HideStatusUpdate" {
				u["hiddenAt"] = "2026-12-17T10:00:00Z"
				continue
			}
			u["state"], u["publishedAt"] = publishedStep, "2026-12-17T10:00:00Z"
			row["publishedAt"], row["public"] = "2026-12-17T10:00:00Z", true
			if key == "incident" {
				row["status"] = u["status"]
			}
		}
		reply(map[string]any{key: row})
	case "UpdateMaintenance":
		_, row := write()
		if row == nil {
			return
		}
		for _, k := range []string{"title", "startsAt", "endsAt", "componentIds", "silenceAlerts"} {
			if v, ok := req[k]; ok {
				row[k] = v
			}
		}
		reply(map[string]any{"maintenance": row})
	case "DraftStatusUpdate":
		_, row := write()
		if row == nil {
			return
		}
		up := publishUpdate("su_new", req["maintenanceStatus"].(string), draftStep, req["body"].(string))
		row["updates"] = append(row["updates"].([]map[string]any), up)
		reply(map[string]any{"maintenance": row, "updateId": "su_new"})
	case "CancelMaintenance":
		_, row := write()
		if row == nil {
			return
		}
		row["status"], row["cancelledAt"] = "STATUS_MAINTENANCE_STATUS_CANCELLED", "2026-12-17T10:00:00Z"
		reply(map[string]any{"maintenance": row})
	default:
		fail(http.StatusNotFound, "unimplemented", "")
	}
}

// longText is a body longer than any column or summary would keep.
var longText = strings.Repeat("Deploys are waiting longer than usual. ", 40) + "\n\nThe last words of the notice."

func draftIncidentCP() *fakePublishCP {
	f := newFakePublishCP()
	f.addIncident("si_7", 3, false, publishUpdate("su_1", "STATUS_INCIDENT_STATUS_INVESTIGATING", draftStep, longText))
	return f
}

func publishedIncidentCP() *fakePublishCP {
	f := newFakePublishCP()
	f.addIncident("si_7", 4, true, publishUpdate("su_1", "STATUS_INCIDENT_STATUS_INVESTIGATING", publishedStep, "Names a customer."))
	return f
}

// incidentChange is an incident's publish or hide with its arguments.
func incidentChange(verb string, more ...string) []string {
	args := []string{"incident", verb, "prod", "si_7"}
	if verb == "hide" {
		args = append(args, "--reason", "It named a customer.")
	}
	return append(args, more...)
}

// Without --confirm-env publish changes nothing and shows everything that
// would become public, the whole text, and the command that publishes it.
func TestObsStatusPagePublishPreviewChangesNothing(t *testing.T) {
	f := draftIncidentCP()
	out, _, err := runStatusPage(t, f, incidentChange("publish")...)
	if exitCodeForError(err) != exitPlanUnconfirmed || len(f.writes()) != 0 {
		t.Fatalf("err = %v (exit %d), writes %v", err, exitCodeForError(err), f.writes())
	}
	for _, want := range []string{
		"PREVIEW, nothing has been changed: publish update su_1 of status incident si_7",
		"First publish of this incident",
		"env:         prod (env-prod)",
		"page:        Acme status",
		"address:     https://acme.status.example.com, https://status.acme.com",
		"visibility:  public",
		"incident:    Deploys are queued",
		"status:      draft",
		"impact:      major",
		"components:  Hosted deploys (hosted-deploys)",
		"started:     2026-12-17 09:00Z",
		"alerts:      unchanged",
		"revision:    3",
		"text of su_1 (step investigating):",
		"  | " + strings.Split(longText, "\n")[0] + "\n",
		"  | The last words of the notice.",
		"forge obs statuspage incident publish prod si_7 --update su_1 --confirm-env prod --revision 3",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("preview lacks %q:\n%s", want, out)
		}
	}

	// A page that is not public says so.
	f = draftIncidentCP()
	f.visibility, f.canPublish = "STATUS_PAGE_VISIBILITY_PRIVATE", false
	out, _, _ = runStatusPage(t, f, incidentChange("publish")...)
	for _, want := range []string{"visibility:  private", "The page is not public", "This credential may not make this change"} {
		if !strings.Contains(out, want) {
			t.Errorf("preview lacks %q:\n%s", want, out)
		}
	}
}

func TestObsStatusPagePublishConfirmedPublishesThePreviewedRevision(t *testing.T) {
	f := draftIncidentCP()
	out, _, err := runStatusPage(t, f, incidentChange("publish", "--update", "su_1", "--confirm-env", "prod", "--revision", "3")...)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	want := map[string]any{"incidentId": "si_7", "updateId": "su_1", "expectedRevision": "3"}
	if got := f.requests["PublishStatusUpdate"]; len(got) != 1 || !reflect.DeepEqual(got[0], want) {
		t.Errorf("requests = %v, want one %v (and no body of forge's own)", got, want)
	}
	if !strings.Contains(out, "Published update su_1 of status incident si_7 on prod.") || strings.Contains(out, "PREVIEW") ||
		!strings.Contains(out, "The last words of the notice.") {
		t.Errorf("output:\n%s", out)
	}
}

// A confirmation names the env, and the revision that was previewed: forge
// never publishes a newer one.
func TestObsStatusPagePublishNeedsThePreviewedRevision(t *testing.T) {
	for name, tc := range map[string]struct {
		args    []string
		want    string
		preview bool
	}{
		"no revision":    {[]string{"--confirm-env", "prod"}, "--confirm-env needs --revision", true},
		"changed since":  {[]string{"--confirm-env", "prod", "--revision", "2"}, "changed since revision 2 was previewed (it is at 3 now)", true},
		"another env":    {[]string{"--confirm-env", "staging", "--revision", "3"}, `--confirm-env "staging" does not name env "prod"`, false},
		"not a revision": {[]string{"--confirm-env", "prod", "--revision", "0"}, "--revision is the revision the preview showed", false},
	} {
		f := draftIncidentCP()
		out, _, err := runStatusPage(t, f, incidentChange("publish", tc.args...)...)
		if exitCodeForError(err) != 1 || !strings.Contains(fmt.Sprint(err), tc.want) || len(f.writes()) != 0 {
			t.Errorf("%s: err = %v (exit %d), writes %v", name, err, exitCodeForError(err), f.writes())
		}
		if strings.Contains(out, "PREVIEW, nothing has been changed") != tc.preview {
			t.Errorf("%s: preview shown = %v, want %v:\n%s", name, !tc.preview, tc.preview, out)
		}
	}

	// A write that raced the read is refused by the control plane and not
	// retried.
	f := draftIncidentCP()
	f.refuseProc = "PublishStatusUpdate"
	f.refuse.status, f.refuse.code, f.refuse.reason = http.StatusBadRequest, "failed_precondition", obsbackend.ReasonStatusRevisionConflict
	_, _, err := runStatusPage(t, f, incidentChange("publish", "--confirm-env", "prod", "--revision", "3")...)
	if exitCodeForError(err) != 1 || !strings.Contains(fmt.Sprint(err), "changed since revision 3 was previewed") || len(f.writes()) != 1 {
		t.Errorf("err = %v (exit %d), writes %v", err, exitCodeForError(err), f.writes())
	}
}

// A credential that may not publish is told what may, and that nothing
// changed: every form the control plane's refusal takes.
func TestObsStatusPagePublishRefusals(t *testing.T) {
	for _, refusal := range []struct{ reason, scope string }{
		{obsbackend.ReasonConsoleSessionRequired, ""},
		{"scope_missing", "status:publish"},
		{obsbackend.ReasonCLILoginNotAllowed, ""},
	} {
		for verb, tc := range map[string]struct {
			cp         func() *fakePublishCP
			proc, want string
		}{
			"publish": {draftIncidentCP, "PublishStatusUpdate", "update su_1 is unchanged, still a draft"},
			"hide":    {publishedIncidentCP, "HideStatusUpdate", "update su_1 is unchanged, still published"},
		} {
			f := tc.cp()
			f.refuseProc = tc.proc
			f.refuse.status, f.refuse.code = http.StatusForbidden, "permission_denied"
			f.refuse.reason, f.refuse.scope = refusal.reason, refusal.scope
			rev := f.incidents[0]["revision"].(string)
			out, _, err := runStatusPage(t, f, incidentChange(verb, "--confirm-env", "prod", "--revision", rev, "--json")...)
			for _, want := range []string{"needs an access token with status:publish that a person creates in the web app", tc.want,
				"FORGE_CONTROL_PLANE_TOKEN", "The control plane said: refused by the control plane"} {
				if !strings.Contains(fmt.Sprint(err), want) {
					t.Errorf("%s %s: err = %v, lacks %q", verb, refusal.reason, err, want)
				}
			}
			if strings.Contains(fmt.Sprint(err), "forge login") {
				t.Errorf("%s %s: advises a login that cannot publish: %v", verb, refusal.reason, err)
			}
			if doc := decode(t, out); exitCodeForError(err) != 1 || doc["ok"] != false || doc["exit_code"] != 1.0 {
				t.Errorf("%s %s: exit %d, doc %v", verb, refusal.reason, exitCodeForError(err), doc)
			}
		}
	}
}

// Characters that hide or reorder text are shown escaped, and such a text is
// never published.
func TestObsStatusPagePublishRefusesHiddenCharacters(t *testing.T) {
	for name, r := range map[string]rune{
		"escape": 0x1b, "bell": 0x07, "lone carriage return": '\r', "c1": 0x9b, "right-to-left override": 0x202e,
		"isolate": 0x2066, "right-to-left mark": 0x200f, "zero width space": 0x200b, "zero width joiner": 0x200d,
		"byte order mark": 0xfeff, "soft hyphen": 0x00ad, "line separator": 0x2028, "tag": 0xe0041,
		"hangul filler": 0x3164, "combining grapheme joiner": 0x034f, "variation selector": 0xfe00,
		"emoji selector after a letter": 0xfe0f, "blank braille": 0x2800, "private use": 0xe000,
	} {
		f := newFakePublishCP()
		body := "All is well" + string(r) + " now."
		f.addIncident("si_7", 3, false, publishUpdate("su_1", "STATUS_INCIDENT_STATUS_INVESTIGATING", draftStep, body))
		code := fmt.Sprintf("U+%04X", r)
		for _, confirm := range [][]string{nil, {"--confirm-env", "prod", "--revision", "3"}} {
			out, _, err := runStatusPage(t, f, incidentChange("publish", confirm...)...)
			if exitCodeForError(err) != 1 || !strings.Contains(fmt.Sprint(err), code) || len(f.writes()) != 0 {
				t.Errorf("%s: err = %v (exit %d), writes %v", name, err, exitCodeForError(err), f.writes())
			}
			if !strings.Contains(out, "All is well<"+code+"> now.") || strings.ContainsRune(out, r) && r != '\r' || strings.Contains(out, "to publish exactly this") {
				t.Errorf("%s: output does not show it escaped, or offers to publish:\n%q", name, out)
			}
		}
		out, _, _ := runStatusPage(t, f, incidentChange("publish", "--json")...)
		change := decode(t, out)["change"].(map[string]any)
		if change["confirm"] != nil || fmt.Sprint(change["hidden_characters"]) != "["+code+"]" {
			t.Errorf("%s: change = %v", name, change)
		}
	}

	// Ordinary text in any script, emoji included, passes.
	for _, text := range []string{"Déploiements lents ⚠️", "تأخير في النشر", "1️⃣ first\r\n\tindented", "❤️ 👍🏽 🇺🇸"} {
		if _, found := visibleStatusText(text, true); len(found) != 0 {
			t.Errorf("%q: found %v", text, found)
		}
	}
	if _, found := visibleStatusText("two\nlines", false); len(found) != 1 {
		t.Errorf("a title with a line break: found %v", found)
	}

	// The title counts on the first publish, when it goes public with it.
	f := draftIncidentCP()
	f.incidents[0]["title"] = "Deploys \u202eare queued"
	out, _, err := runStatusPage(t, f, incidentChange("publish")...)
	if exitCodeForError(err) != 1 || !strings.Contains(out, "incident:    Deploys <U+202E>are queued") {
		t.Errorf("hidden title: err = %v\n%s", err, out)
	}

	// A published text with one can still be hidden.
	f = newFakePublishCP()
	f.addIncident("si_7", 4, true, publishUpdate("su_1", "STATUS_INCIDENT_STATUS_INVESTIGATING", publishedStep, "bad\u202etext"))
	out, _, err = runStatusPage(t, f, incidentChange("hide", "--confirm-env", "prod", "--revision", "4")...)
	if err != nil || !strings.Contains(out, "bad<U+202E>text") {
		t.Errorf("hiding it: %v\n%s", err, out)
	}
}

// A preview's document has its own state, and cannot be read as a finished
// change.
func TestObsStatusPagePublishJSON(t *testing.T) {
	out, _, err := runStatusPage(t, draftIncidentCP(), incidentChange("publish", "--json")...)
	doc := decode(t, out)
	if exitCodeForError(err) != 5 || doc["state"] != "preview" || doc["ok"] != false || doc["exit_code"] != 5.0 ||
		doc["action"] != "publish" || doc["update_id"] != "su_1" || doc["schema"] != schemaObsStatusIncident {
		t.Fatalf("exit %d, doc = %v", exitCodeForError(err), doc)
	}
	change := doc["change"].(map[string]any)
	text := change["texts"].([]any)[0].(map[string]any)
	page := change["page"].(map[string]any)
	if text["text"] != longText || change["revision"] != 3.0 || change["impact"] != "major" || change["alerts"] != "unchanged" ||
		change["can_publish"] != true || page["title"] != "Acme status" || page["visibility"] != "public" ||
		change["confirm"] != "forge obs statuspage incident publish prod si_7 --update su_1 --confirm-env prod --revision 3" {
		t.Errorf("change = %v", change)
	}

	out, _, err = runStatusPage(t, draftIncidentCP(), incidentChange("publish", "--confirm-env", "prod", "--revision", "3", "--json")...)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	doc = decode(t, out)
	if doc["state"] != "published" || doc["ok"] != true || doc["change"].(map[string]any)["confirm"] != nil ||
		doc["incident"].(map[string]any)["status"] != "investigating" || doc["incident"].(map[string]any)["revision"] != 4.0 {
		t.Errorf("doc = %v", doc)
	}

	// The confirming command repeats the persistent flags given.
	out, _, _ = runStatusPage(t, draftIncidentCP(), incidentChange("publish", "--project", "demo")...)
	if !strings.Contains(out, "--confirm-env prod --revision 3 --project demo") {
		t.Errorf("confirm drops --project:\n%s", out)
	}
}

// With several drafts, --update names one; with none there is nothing to do.
func TestObsStatusPagePublishPicksOneUpdate(t *testing.T) {
	f := newFakePublishCP()
	f.addIncident("si_7", 5, true,
		publishUpdate("su_1", "STATUS_INCIDENT_STATUS_INVESTIGATING", publishedStep, "one"),
		publishUpdate("su_2", "STATUS_INCIDENT_STATUS_IDENTIFIED", draftStep, "two"),
		publishUpdate("su_3", "STATUS_INCIDENT_STATUS_RESOLVED", draftStep, "three"))
	for name, tc := range map[string]struct {
		args []string
		want string
	}{
		"two drafts":      {incidentChange("publish"), "name one with --update: su_2 (identified), su_3 (resolved)"},
		"a published one": {incidentChange("publish", "--update", "su_1"), "update su_1 of status incident si_7 is not draft"},
		"hide a draft":    {incidentChange("hide", "--update", "su_2"), "is not published and showing"},
	} {
		_, _, err := runStatusPage(t, f, tc.args...)
		if exitCodeForError(err) != 1 || !strings.Contains(fmt.Sprint(err), tc.want) {
			t.Errorf("%s: err = %v (exit %d)", name, err, exitCodeForError(err))
		}
	}
	out, _, _ := runStatusPage(t, f, incidentChange("publish", "--update", "su_3")...)
	if !strings.Contains(out, "The incident becomes resolved.") || !strings.Contains(out, "  | three") || strings.Contains(out, "  | two") {
		t.Errorf("preview of su_3:\n%s", out)
	}
	_, _, err := runStatusPage(t, publishedIncidentCP(), incidentChange("publish")...)
	if exitCodeForError(err) != 1 || !strings.Contains(fmt.Sprint(err), "has no update to publish") {
		t.Errorf("no draft: err = %v", err)
	}
	if len(f.writes()) != 0 {
		t.Errorf("writes = %v", f.writes())
	}
}

func TestObsStatusPageHide(t *testing.T) {
	// A reason is required, one printable line, checked before any call.
	for name, args := range map[string][]string{
		"no reason":         {"incident", "hide", "prod", "si_7"},
		"blank reason":      {"incident", "hide", "prod", "si_7", "--reason", "  "},
		"two lines":         {"incident", "hide", "prod", "si_7", "--reason", "a\nb"},
		"hidden characters": {"incident", "hide", "prod", "si_7", "--reason", "a\u202eb"},
		"long reason":       {"incident", "hide", "prod", "si_7", "--reason", strings.Repeat("x", maxStatusReason+1)},
	} {
		f := publishedIncidentCP()
		_, _, err := runStatusPage(t, f, args...)
		if exitCodeForError(err) != 1 || !strings.Contains(fmt.Sprint(err), "--reason") || len(f.calls) != 0 {
			t.Errorf("%s: err = %v (exit %d), calls %v", name, err, exitCodeForError(err), f.calls)
		}
	}

	f := publishedIncidentCP()
	out, _, err := runStatusPage(t, f, incidentChange("hide")...)
	if exitCodeForError(err) != exitPlanUnconfirmed || len(f.writes()) != 0 {
		t.Fatalf("preview: err = %v, writes %v", err, f.writes())
	}
	for _, want := range []string{
		"PREVIEW, nothing has been changed: hide update su_1 of status incident si_7",
		"leaves the public page", "the whole incident leaves the page",
		"reason:      It named a customer. (kept in the ledger, never shown)",
		"  | Names a customer.",
		"forge obs statuspage incident hide prod si_7 --update su_1 --reason 'It named a customer.' --confirm-env prod --revision 4",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("preview lacks %q:\n%s", want, out)
		}
	}

	out, _, err = runStatusPage(t, f, incidentChange("hide", "--confirm-env", "prod", "--revision", "4", "--json")...)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	want := map[string]any{"incidentId": "si_7", "updateId": "su_1", "expectedRevision": "4", "reason": "It named a customer."}
	if got := f.requests["HideStatusUpdate"]; len(got) != 1 || !reflect.DeepEqual(got[0], want) {
		t.Errorf("requests = %v, want one %v", got, want)
	}
	if doc := decode(t, out); doc["state"] != "hidden" || doc["action"] != "hide" {
		t.Errorf("doc = %v", doc)
	}
}

// A window's update publishes and hides the same way, and its preview shows
// its times and alert silencing.
func TestObsStatusPageMaintenancePublishAndHide(t *testing.T) {
	f := newFakePublishCP()
	f.addWindow("sm_7", "SCHEDULED", 2, false, publishUpdate("su_1", "STATUS_MAINTENANCE_STATUS_SCHEDULED", draftStep, "Read-only for two hours."))
	out, _, err := runStatusPage(t, f, "maintenance", "publish", "prod", "sm_7")
	if exitCodeForError(err) != exitPlanUnconfirmed || len(f.writes()) != 0 {
		t.Fatalf("preview: err = %v, writes %v", err, f.writes())
	}
	for _, want := range []string{
		"First publish of this window", "maintenance: Database upgrade", "status:      scheduled",
		"components:  API (api)", "window:      2026-12-20 02:00Z to 2026-12-20 04:00Z",
		"alerts:      publishing silences these components' uptime alerts from 2026-12-20 02:00Z to 2026-12-20 04:00Z",
		"  | Read-only for two hours.",
		"forge obs statuspage maintenance publish prod sm_7 --update su_1 --confirm-env prod --revision 2",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("preview lacks %q:\n%s", want, out)
		}
	}
	out, _, err = runStatusPage(t, f, "maintenance", "publish", "prod", "sm_7", "--confirm-env", "prod", "--revision", "2")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if req := f.requests["PublishStatusUpdate"][0]; req["maintenanceId"] != "sm_7" || req["incidentId"] != nil || req["expectedRevision"] != "2" {
		t.Errorf("request = %v", req)
	}

	out, _, err = runStatusPage(t, f, "maintenance", "hide", "prod", "sm_7", "--reason", "Wrong day.", "--confirm-env", "prod", "--revision", "3", "--json")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	doc := decode(t, out)
	if req := f.requests["HideStatusUpdate"][0]; req["maintenanceId"] != "sm_7" || req["reason"] != "Wrong day." || doc["state"] != "hidden" ||
		doc["schema"] != schemaObsStatusMaintenance {
		t.Errorf("request = %v, doc = %v", req, doc)
	}
}

// A draft window is cancelled at once; a published one is previewed first; a
// started one is ended instead.
func TestObsStatusPageMaintenanceCancelPublished(t *testing.T) {
	published := func() *fakePublishCP {
		f := newFakePublishCP()
		f.addWindow("sm_7", "SCHEDULED", 2, true, publishUpdate("su_1", "STATUS_MAINTENANCE_STATUS_SCHEDULED", publishedStep, "Read-only for two hours."))
		return f
	}
	f := published()
	out, _, err := runStatusPage(t, f, "maintenance", "cancel", "prod", "sm_7")
	if exitCodeForError(err) != exitPlanUnconfirmed || len(f.writes()) != 0 {
		t.Fatalf("preview: err = %v, writes %v", err, f.writes())
	}
	for _, want := range []string{
		"PREVIEW, nothing has been changed: cancel maintenance window sm_7", "leave the public page",
		"cancelling ends the silence", "  | Read-only for two hours.",
		"forge obs statuspage maintenance cancel prod sm_7 --confirm-env prod --revision 2",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("preview lacks %q:\n%s", want, out)
		}
	}

	for name, args := range map[string][]string{
		"no revision": {"--confirm-env", "prod"},
		"changed":     {"--confirm-env", "prod", "--revision", "1"},
	} {
		f = published()
		_, _, err = runStatusPage(t, f, slices.Concat([]string{"maintenance", "cancel", "prod", "sm_7"}, args)...)
		if exitCodeForError(err) != 1 || len(f.writes()) != 0 {
			t.Errorf("%s: err = %v, writes %v", name, err, f.writes())
		}
	}

	f = published()
	out, _, err = runStatusPage(t, f, "maintenance", "cancel", "prod", "sm_7", "--confirm-env", "prod", "--revision", "2", "--json")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if doc := decode(t, out); doc["state"] != "cancelled" || f.requests["CancelMaintenance"][0]["expectedRevision"] != "2" {
		t.Errorf("doc = %v", doc)
	}

	// Refused to a credential that may not publish.
	f = published()
	f.refuseProc = "CancelMaintenance"
	f.refuse.status, f.refuse.code, f.refuse.reason = http.StatusForbidden, "permission_denied", obsbackend.ReasonConsoleSessionRequired
	_, _, err = runStatusPage(t, f, "maintenance", "cancel", "prod", "sm_7", "--confirm-env", "prod", "--revision", "2")
	if exitCodeForError(err) != 1 || !strings.Contains(fmt.Sprint(err), "window sm_7 is unchanged") ||
		!strings.Contains(fmt.Sprint(err), "access token with status:publish") {
		t.Errorf("refusal: err = %v", err)
	}

	// Started: forge knows it from the status it read, previewed or
	// confirmed, and from the control plane's reason when it starts between.
	for _, args := range [][]string{nil, {"--confirm-env", "prod", "--revision", "2"}} {
		f = newFakePublishCP()
		f.addWindow("sm_7", "IN_PROGRESS", 2, true)
		_, _, err = runStatusPage(t, f, slices.Concat([]string{"maintenance", "cancel", "prod", "sm_7"}, args)...)
		if exitCodeForError(err) != 1 || !strings.Contains(fmt.Sprint(err), "has started, so it cannot be cancelled") || len(f.writes()) != 0 {
			t.Errorf("started %v: err = %v, writes %v", args, err, f.writes())
		}
	}
	f = published()
	f.refuseProc = "CancelMaintenance"
	f.refuse.status, f.refuse.code, f.refuse.reason = http.StatusBadRequest, "failed_precondition", obsbackend.ReasonMaintenanceStarted
	_, _, err = runStatusPage(t, f, "maintenance", "cancel", "prod", "sm_7", "--confirm-env", "prod", "--revision", "2")
	if exitCodeForError(err) != 1 || !strings.Contains(fmt.Sprint(err), "has started, so it cannot be cancelled") {
		t.Errorf("maintenance_started: err = %v", err)
	}

	// A draft: no confirmation, but a revision named is the one written.
	f = newFakePublishCP()
	f.addWindow("sm_7", "SCHEDULED", 2, false)
	_, _, err = runStatusPage(t, f, "maintenance", "cancel", "prod", "sm_7", "--revision", "1")
	if exitCodeForError(err) != 1 || len(f.writes()) != 0 {
		t.Errorf("draft at a stale revision: err = %v, writes %v", err, f.writes())
	}
	out, _, err = runStatusPage(t, f, "maintenance", "cancel", "prod", "sm_7", "--json")
	if err != nil || decode(t, out)["state"] != "cancelled" || len(f.writes()) != 1 {
		t.Errorf("draft: %v, writes %v\n%s", err, f.writes(), out)
	}
}

// A draft window published while its cancel was being written is not
// cancelled without a preview.
func TestObsStatusPageMaintenanceCancelPublishedMeanwhile(t *testing.T) {
	f := newFakePublishCP()
	w := f.addWindow("sm_7", "SCHEDULED", 2, false, publishUpdate("su_1", "STATUS_MAINTENANCE_STATUS_SCHEDULED", publishedStep, "Soon."))
	srv := publishOnCancel{f: f, window: w}
	out, _, err := runStatusPage(t, &srv, "maintenance", "cancel", "prod", "sm_7")
	if exitCodeForError(err) != exitPlanUnconfirmed || !strings.Contains(out, "PREVIEW") || w["cancelledAt"] != nil {
		t.Errorf("err = %v (exit %d), window %v\n%s", err, exitCodeForError(err), w, out)
	}
}

// publishOnCancel publishes window just before the first cancel reaches f, as
// another writer would.
type publishOnCancel struct {
	f      *fakePublishCP
	window map[string]any
	done   bool
}

func (p *publishOnCancel) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !p.done && strings.HasSuffix(r.URL.Path, "/CancelMaintenance") {
		p.done = true
		p.f.mu.Lock()
		p.window["publishedAt"], p.window["revision"] = "2026-12-17T08:05:00Z", "3"
		p.f.mu.Unlock()
	}
	p.f.ServeHTTP(w, r)
}

// The publishing token reaches the control plane the way every forge token
// does: the env's token variable.
func TestObsStatusPageRefusalNamesTheEnvsTokenVariable(t *testing.T) {
	c := cloud.NewClient(cloud.Endpoint{Env: "prod", URL: "https://cp.example.com", TokenEnv: "ACME_TOKEN"}, cloud.Credential{Token: "rlat_test"})
	err := statusNeedsPublishToken(obsbackend.Cloud{Env: "prod", Caller: c}, "publishing", "it is unchanged", nil)
	if !strings.Contains(err.Error(), "as ACME_TOKEN") {
		t.Errorf("err = %v", err)
	}
	srv := httptest.NewServer(draftIncidentCP())
	defer srv.Close()
	view, err2 := obsbackend.Cloud{EnvID: "env-prod", Caller: cloud.NewClient(cloud.Endpoint{URL: srv.URL}, cloud.Credential{Token: "rlat_test"})}.GetStatusPage(context.Background())
	if err2 != nil || view.Visibility != "public" || len(view.Components) != 2 || !view.CanPublish {
		t.Errorf("GetStatusPage = %+v, %v", view, err2)
	}
}
