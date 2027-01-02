package cli

// Running `forge obs statuspage maintenance update`. A draft window, and the
// text --body drafts, are public to nobody and are written at once. A change
// to a PUBLISHED window shows to the page's visitors, so it is previewed and
// confirmed as publishing is (obs_statuspage_publish.go).

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/reliant-labs/forge/internal/obsbackend"
	"github.com/reliant-labs/forge/internal/obsout"
)

// statusSilenceField is the one window field the page does not show.
const statusSilenceField = "silence_alerts"

// obsStatusWindowShapeDoc is a published window as update finds it or would
// leave it.
type obsStatusWindowShapeDoc struct {
	Title         string                            `json:"title"`
	StartsAt      time.Time                         `json:"starts_at,omitzero"`
	EndsAt        time.Time                         `json:"ends_at,omitzero"`
	Components    []obsStatusPageChangeComponentDoc `json:"components"`
	SilenceAlerts bool                              `json:"silence_alerts"`
}

// obsStatusWindowDraftDoc is the update --body would draft.
type obsStatusWindowDraftDoc struct {
	Step string `json:"step"`
	Text string `json:"text"`
}

// obsStatusWindowShapeFields are the selectable paths of "change" that only
// update's preview carries.
var obsStatusWindowShapeFields = []string{
	"change.before", "change.before.title", "change.before.starts_at", "change.before.ends_at",
	"change.before.components", "change.before.components.id", "change.before.components.name",
	"change.before.components.override", "change.before.silence_alerts",
	"change.after", "change.after.title", "change.after.starts_at", "change.after.ends_at",
	"change.after.components", "change.after.components.id", "change.after.components.name",
	"change.after.components.override", "change.after.silence_alerts",
	"change.changes", "change.draft", "change.draft.step", "change.draft.text",
}

// windowUpdate is one run of maintenance update, its flags checked.
type windowUpdate struct {
	d       obsDeps
	cb      obsbackend.Cloud
	env, id string
	// now is the one instant this run's flags are read at.
	now    time.Time
	o      obsStatusMaintUpdateOpts
	p      maintenanceUpdatePlan
	fields []string
}

func runObsStatusMaintenanceUpdate(ctx context.Context, d obsDeps, env, id string, o obsStatusMaintUpdateOpts) error {
	if ctx == nil {
		ctx = context.Background()
	}
	u := windowUpdate{d: d, env: env, id: strings.TrimSpace(id), o: o}
	var err error
	if u.fields, err = o.out.Parsed(obsStatusMaintenanceSchema); err != nil {
		return u.fail(err)
	}
	if u.id == "" {
		return u.fail(obsbackend.Wrong("the maintenance id is empty; %s obs statuspage maintenance list %s lists them", Name(), env))
	}
	u.now = d.Now()
	if u.p, err = o.plan(u.now); err != nil {
		return u.fail(err)
	}
	if err := o.check(env); err != nil {
		return u.fail(err)
	}
	if !u.p.changes() && (o.confirmEnv != "" || o.revisionSet) {
		return u.fail(obsbackend.Wrong("--confirm-env and --revision confirm a change to the window; --body alone only drafts text, so run it without them"))
	}
	if u.cb, err = d.Cloud(ctx, env); err != nil {
		return u.fail(err)
	}
	if !u.p.changes() {
		return u.finish(ctx, statusMaintenanceReport{action: statusVerbUpdate}, nil)
	}
	return u.change(ctx)
}

func (u windowUpdate) fail(err error) error {
	return obsFail(u.d, u.o.out.JSON, schemaObsStatusMaintenance, err)
}

// change changes the window: at once while it is a draft, and through
// published once it is not.
func (u windowUpdate) change(ctx context.Context) error {
	cur, err := findStatusMaintenance(ctx, u.cb, u.id)
	if err != nil {
		return u.fail(err)
	}
	if cur.Published() {
		return u.published(ctx, cur)
	}
	report := statusMaintenanceReport{action: statusVerbUpdate}
	write := func(w obsbackend.StatusMaintenance) error {
		if w.Published() {
			cur = w
			return errStatusWindowPublished
		}
		req, changed, err := u.p.request(w)
		if err != nil {
			return err
		}
		r, err := u.cb.UpdateMaintenance(ctx, req)
		if err == nil {
			report.res, report.changed = r, changed
		}
		return err
	}
	switch {
	case !u.o.revisionSet:
		err = withMaintenanceRevision(ctx, u.cb, u.id, &cur, write)
	case u.o.revision != cur.Revision:
		// A revision the caller named is the only one written.
		return u.fail(statusChangedSince(statusSubject{window: &cur}, u.env, u.o.revision))
	default:
		err = write(cur)
	}
	switch {
	case errors.Is(err, errStatusWindowPublished):
		return u.published(ctx, cur)
	case err != nil:
		return u.fail(maintenanceRefusal(err, u.cb, u.env, u.id, "change"))
	}
	return u.finish(ctx, report, &report.res.Maintenance)
}

// published previews or makes the change of published window cur. Without
// --confirm-env nothing is written, the --body draft included.
func (u windowUpdate) published(ctx context.Context, cur obsbackend.StatusMaintenance) error {
	s := statusSubject{window: &cur}
	confirmed := u.o.confirmEnv != ""
	var stale error
	if confirmed && u.o.revisionSet && u.o.revision != cur.Revision {
		stale = statusChangedSince(s, u.env, u.o.revision)
	}
	req, changed, err := u.publishedRequest(cur)
	if err != nil {
		if stale != nil {
			err = stale
		}
		return u.fail(err)
	}
	page, err := u.cb.GetStatusPage(ctx)
	if err != nil {
		return u.fail(err)
	}
	change := u.describe(s, page, req, changed)
	cannot := len(change.HiddenCharacters) > 0
	if !cannot {
		change.Confirm = u.confirmCommand(cur.Revision)
	}
	report := statusChangeReport{env: u.env, subject: s, verb: statusVerbUpdate, state: statusStatePreview, change: change}
	preview := func(refusal error) error {
		return emitStatusChange(u.d, u.cb, report, u.o.out, u.fields, refusal)
	}
	switch {
	case cannot:
		return preview(obsbackend.Wrong("this update of maintenance window %s has characters that hide or reorder text (%s), so forge neither publishes them nor puts them in a command to confirm; nothing was changed. Give the text without them",
			u.id, strings.Join(change.HiddenCharacters, ", ")))
	case !confirmed:
		return preview(exitCodeError{code: exitPlanUnconfirmed, verdict: true,
			msg: "a preview: nothing was changed. To update, run: " + change.Confirm})
	case !u.o.revisionSet:
		return preview(obsbackend.Wrong("--confirm-env needs --revision, the revision you previewed; nothing was changed"))
	case stale != nil:
		return preview(stale)
	}

	req.ExpectedRevision = u.o.revision
	res, err := u.cb.UpdateMaintenance(ctx, req)
	if err != nil {
		return u.fail(statusChangeRefusal(err, u.cb, u.env, s, statusVerbUpdate, "", u.o.revision))
	}
	change.Confirm = ""
	return u.finish(ctx, statusMaintenanceReport{action: statusVerbUpdate, res: res, changed: changed, change: change}, &res.Maintenance)
}

// publishedRequest is the change of published window cur and the fields it
// changes, or why the window's state rules it out: a preview offers no command
// for that.
func (u windowUpdate) publishedRequest(cur obsbackend.StatusMaintenance) (obsbackend.UpdateMaintenanceRequest, []string, error) {
	var none obsbackend.UpdateMaintenanceRequest
	switch {
	case !cur.CancelledAt.IsZero():
		return none, nil, obsbackend.Wrong("maintenance window %s is cancelled: it takes no change and no new update", cur.ID)
	case cur.Status == "completed":
		return none, nil, maintenanceCompletedRefusal(cur.ID)
	}
	req, given, err := u.p.request(cur)
	if err != nil {
		return none, nil, err
	}
	var changed []string
	for _, f := range given {
		if windowFieldDiffers(cur, req, f) {
			changed = append(changed, f)
		}
	}
	switch {
	case len(changed) == 0:
		alone := ""
		if u.p.draft {
			alone = "; give --body alone to draft the update"
		}
		return none, nil, obsbackend.Wrong("maintenance window %s already is as these flags say, so nothing was changed%s", cur.ID, alone)
	case slices.Contains(changed, "starts_at") && cur.Status != "scheduled":
		return none, nil, maintenanceStartMovedRefusal(cur.ID)
	case slices.Contains(changed, "ends_at") && req.EndsAt.Before(u.now):
		return none, nil, obsbackend.Wrong("the window would end at %s, which has passed; --end now ends it now", req.EndsAt.Format(time.RFC3339))
	}
	return req, changed, nil
}

// windowFieldDiffers reports whether req changes field of cur.
func windowFieldDiffers(cur obsbackend.StatusMaintenance, req obsbackend.UpdateMaintenanceRequest, field string) bool {
	switch field {
	case "title":
		return *req.Title != cur.Title
	case "starts_at":
		return !req.StartsAt.Equal(cur.StartsAt)
	case "ends_at":
		return !req.EndsAt.Equal(cur.EndsAt)
	case "components":
		return !slices.Equal(req.Components, cur.Components)
	default:
		return *req.SilenceAlerts != cur.SilenceAlerts
	}
}

// describe is the preview of req: the window before and after, and the text
// --body would draft.
func (u windowUpdate) describe(s statusSubject, page obsbackend.StatusPageView, req obsbackend.UpdateMaintenanceRequest, changed []string) *obsStatusPageChangeDoc {
	cur := *s.window
	doc := statusChange(s, statusVerbUpdate, page, nil, "")
	var hidden []string
	// see escapes v, and counts what it finds in text this run writes.
	see := func(v string, multiline bool) string {
		out, found := visibleStatusText(v, multiline)
		for _, f := range found {
			if !slices.Contains(hidden, f) {
				hidden = append(hidden, f)
			}
		}
		return out
	}
	components := func(ids []string) []obsStatusPageChangeComponentDoc {
		out := make([]obsStatusPageChangeComponentDoc, 0, len(ids))
		for _, id := range ids {
			out = append(out, statusChangeComponent(page, id, ""))
		}
		return out
	}
	before := obsStatusWindowShapeDoc{Title: shownStatusLine(cur.Title), StartsAt: cur.StartsAt, EndsAt: cur.EndsAt,
		Components: components(cur.Components), SilenceAlerts: cur.SilenceAlerts}
	after := before
	// Every text given is checked, changed or not: the confirming command
	// repeats it.
	if u.p.title != nil {
		after.Title = see(*u.p.title, false)
	}
	for _, id := range u.p.components {
		see(id, false)
	}
	if slices.Contains(changed, "starts_at") {
		after.StartsAt = req.StartsAt
	}
	if slices.Contains(changed, "ends_at") {
		after.EndsAt = req.EndsAt
	}
	if slices.Contains(changed, "components") {
		after.Components = components(req.Components)
	}
	if slices.Contains(changed, statusSilenceField) {
		after.SilenceAlerts = *req.SilenceAlerts
	}
	doc.Before, doc.After, doc.Changes = &before, &after, changed
	if u.p.draft {
		step := u.p.status
		if step == "" {
			step = u.statusAfter(cur, after, changed)
		}
		doc.Draft = &obsStatusWindowDraftDoc{Step: step, Text: see(u.p.body, true)}
	}
	doc.HiddenCharacters = hidden
	doc.Alerts = windowAlertsAfter(before, after, changed)
	doc.Effect = u.effect(cur, page, changed)
	return doc
}

// statusAfter is the window's status once changed, the step --body drafts when
// --status names none.
func (u windowUpdate) statusAfter(cur obsbackend.StatusMaintenance, after obsStatusWindowShapeDoc, changed []string) string {
	switch {
	case !slices.Contains(changed, "starts_at") && !slices.Contains(changed, "ends_at"):
		return cur.Status
	case u.now.Before(after.StartsAt):
		return "scheduled"
	case u.now.Before(after.EndsAt):
		return "in_progress"
	}
	return "completed"
}

// effect says, in sentences, what confirming does.
func (u windowUpdate) effect(cur obsbackend.StatusMaintenance, page obsbackend.StatusPageView, changed []string) []string {
	where := statusPageName(page)
	var out []string
	switch {
	case !slices.ContainsFunc(changed, func(f string) bool { return f != statusSilenceField }):
		out = append(out, "The window is published. Only its alert silencing changes: confirmed, that takes effect at once, and the page shows no difference.")
	case !cur.Public:
		out = append(out, "The window is published and nothing of it is showing now, so "+where+" shows no difference until an update of it is published.")
	default:
		out = append(out, "The window is published: confirmed, the change below shows on "+where+" at once.")
	}
	if u.p.draft {
		out = append(out, "--body waits for the confirmation too: confirmed, its text is drafted, not published. Publishing it is a separate step (maintenance publish).")
	}
	if strings.EqualFold(strings.TrimSpace(u.o.start), "now") || strings.EqualFold(strings.TrimSpace(u.o.end), "now") {
		out = append(out, `"now" is the time the confirming command runs, so the time set is later than the one shown.`)
	}
	return append(out, statusPageNotShowing(page)...)
}

// windowAlertsAfter says what the change does to the components' uptime
// alerts.
func windowAlertsAfter(before, after obsStatusWindowShapeDoc, changed []string) string {
	span := statusTime(after.StartsAt) + " to " + statusTime(after.EndsAt)
	moved := slices.ContainsFunc(changed, func(f string) bool { return f == "starts_at" || f == "ends_at" || f == "components" })
	switch {
	case before.SilenceAlerts && !after.SilenceAlerts:
		return "the silence of these components' uptime alerts ends: they can fire during the window"
	case !before.SilenceAlerts && after.SilenceAlerts:
		return "these components' uptime alerts are silenced from " + span
	case after.SilenceAlerts && moved:
		return "the silence follows the window: the uptime alerts of its components are silenced from " + span
	case after.SilenceAlerts:
		return "unchanged: these components' uptime alerts stay silenced for the window"
	}
	return "not silenced: these components' uptime alerts keep firing during the window"
}

// confirmCommand is this run's command again, confirmed at revision.
func (u windowUpdate) confirmCommand(revision int64) string {
	argv := []string{"forge", "obs", "statuspage", statusSubjectMaintenance, statusVerbUpdate, u.env, u.id}
	if u.p.title != nil {
		argv = append(argv, "--title", *u.p.title)
	}
	if v := strings.TrimSpace(u.o.start); v != "" {
		argv = append(argv, "--start", v)
	}
	if v := strings.TrimSpace(u.o.end); v != "" {
		argv = append(argv, "--end", v)
	}
	if u.o.duration != 0 {
		argv = append(argv, "--duration", u.o.duration.String())
	}
	for _, c := range u.p.components {
		argv = append(argv, "--component", c)
	}
	if u.p.silenceAlerts != nil {
		argv = append(argv, "--silence-alerts="+strconv.FormatBool(*u.p.silenceAlerts))
	}
	if u.p.draft {
		argv = append(argv, "--body", u.p.body)
		if u.p.status != "" {
			argv = append(argv, "--status", u.p.status)
		}
	}
	argv = append(argv, "--confirm-env", u.env, "--revision", strconv.FormatInt(revision, 10))
	return obsout.Command(append(argv, u.o.global...)...)
}

// finish drafts the --body update, when there is one, and reports the run.
// read is the window as this run left it, nil when it did not change it.
func (u windowUpdate) finish(ctx context.Context, report statusMaintenanceReport, read *obsbackend.StatusMaintenance) error {
	if u.p.draft {
		if err := u.draft(ctx, read, &report.res); err != nil {
			err = maintenanceRefusal(err, u.cb, u.env, u.id, "change")
			if read != nil {
				err = fmt.Errorf("maintenance window %s was changed, but its update was not drafted (draft it with --body alone): %w", u.id, err)
			}
			return u.fail(err)
		}
	}
	return emitStatusMaintenance(u.d, u.cb, u.env, report, u.o.out, u.fields)
}

// draft drafts the window's next update into res.
func (u windowUpdate) draft(ctx context.Context, read *obsbackend.StatusMaintenance, res *obsbackend.StatusMaintenanceResult) error {
	return withMaintenanceRevision(ctx, u.cb, u.id, read, func(cur obsbackend.StatusMaintenance) error {
		step := u.p.status
		if step == "" {
			step = cur.Status
		}
		if !slices.Contains(obsbackend.MaintenanceSteps, step) {
			return obsbackend.Wrong("maintenance window %s is %s: it takes no more updates", u.id, statusOr(cur.Status, "cancelled"))
		}
		r, err := u.cb.DraftMaintenanceUpdate(ctx, obsbackend.DraftMaintenanceUpdateRequest{
			MaintenanceID: cur.ID, ExpectedRevision: cur.Revision, Status: step, Body: u.p.body,
		})
		if err == nil {
			res.Maintenance, res.UpdateID = r.Maintenance, r.UpdateID
		}
		return err
	})
}

// printStatusWindowUpdate prints update's preview of the window: each field
// as it is and, when it changes, as it would be.
func printStatusWindowUpdate(line func(label, value string), c *obsStatusPageChangeDoc) {
	show := func(label, before, after string) {
		if before == after {
			line(label, before+" (unchanged)")
			return
		}
		line(label, before+" -> "+after)
	}
	span := func(w obsStatusWindowShapeDoc) string { return statusTime(w.StartsAt) + " to " + statusTime(w.EndsAt) }
	silencing := func(w obsStatusWindowShapeDoc) string {
		if w.SilenceAlerts {
			return "on"
		}
		return "off"
	}
	show("title", c.Before.Title, c.After.Title)
	show("window", span(*c.Before), span(*c.After))
	show("components", statusChangeComponentList(c.Before.Components), statusChangeComponentList(c.After.Components))
	show("silencing", silencing(*c.Before), silencing(*c.After))
}

// printStatusWindowDraft prints the text --body would draft.
func printStatusWindowDraft(w io.Writer, d *obsStatusWindowDraftDoc) {
	fmt.Fprintf(w, "text to be drafted (step %s), not published by this command:\n", d.Step)
	for l := range strings.SplitSeq(d.Text, "\n") {
		fmt.Fprintf(w, "  | %s\n", l)
	}
}
