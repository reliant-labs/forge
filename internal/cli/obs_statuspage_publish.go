package cli

// `forge obs statuspage incident|maintenance publish|hide`, and the cancelling
// or updating (obs_statuspage_update.go) of a published maintenance window:
// the writes that change what a status page's visitors read (forge docs/proposals/status-page.md §4). Without
// --confirm-env each changes nothing and prints what will become public or
// disappear; with it, it acts at the --revision that preview showed and at no
// other. The control plane decides who may: a person's browser session, or an
// access token that person created to publish with.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/spf13/cobra"

	"github.com/reliant-labs/forge/internal/cloud"
	"github.com/reliant-labs/forge/internal/obsbackend"
	"github.com/reliant-labs/forge/internal/obsout"
	"github.com/reliant-labs/forge/pkg/accesstoken"
)

const (
	statusVerbPublish = "publish"
	statusVerbHide    = "hide"
	statusVerbCancel  = "cancel"
	statusVerbUpdate  = "update"

	// The states of a publish, hide or cancel document.
	statusStatePreview   = "preview"
	statusStatePublished = "published"
	statusStateHidden    = "hidden"
	statusStateCancelled = "cancelled"
	statusStateUpdated   = "updated"

	statusSubjectIncident    = "incident"
	statusSubjectMaintenance = "maintenance"

	maxStatusReason = 500
)

// obsStatusPageDoc is the page a change is about.
type obsStatusPageDoc struct {
	Title string `json:"title"`
	// URL and CustomHostnames are where it is served; absent until it has an
	// address.
	URL             string   `json:"url,omitempty"`
	CustomHostnames []string `json:"custom_hostnames,omitempty"`
	// Visibility is public or private.
	Visibility string `json:"visibility,omitempty"`
	// PublishingAvailable is false when this control plane is not writing
	// the env's public page.
	PublishingAvailable bool `json:"publishing_available"`
}

type obsStatusPageChangeComponentDoc struct {
	ID   string `json:"id"`
	Name string `json:"name,omitempty"`
	// Override is a person's override of the state the page shows.
	Override string `json:"override,omitempty"`
}

// obsStatusPageChangeTextDoc is one update's whole text.
type obsStatusPageChangeTextDoc struct {
	UpdateID string `json:"update_id"`
	Step     string `json:"step,omitempty"`
	Text     string `json:"text"`
}

// obsStatusPageChangeDoc says what a publish, hide or cancel, or an update of a
// published window, puts on the page or takes off it. Every string of it is as shown: a character that hides or
// reorders text is written <U+XXXX>.
type obsStatusPageChangeDoc struct {
	// Effect says, in sentences, what happens.
	Effect []string         `json:"effect"`
	Page   obsStatusPageDoc `json:"page"`
	// Title is the incident's or window's; StatusNow its step before the
	// change ("draft" while nothing of an incident is published).
	Title     string `json:"title"`
	StatusNow string `json:"status_now,omitempty"`
	// Revision is the revision the change is of: what --revision names.
	Revision   int64                             `json:"revision"`
	Impact     string                            `json:"impact,omitempty"`
	Components []obsStatusPageChangeComponentDoc `json:"components"`
	StartedAt  time.Time                         `json:"started_at,omitzero"`
	StartsAt   time.Time                         `json:"starts_at,omitzero"`
	EndsAt     time.Time                         `json:"ends_at,omitzero"`
	// Alerts says what happens to the components' uptime alerts.
	Alerts string `json:"alerts"`
	// Texts are the update published or hidden, or every update a
	// cancellation takes down.
	Texts []obsStatusPageChangeTextDoc `json:"texts"`
	// Reason is why an update is hidden; the ledger keeps it, the page never
	// shows it.
	Reason string `json:"reason,omitempty"`
	// HiddenCharacters are the characters found that hide or reorder text;
	// forge publishes nothing that has one.
	HiddenCharacters []string `json:"hidden_characters,omitempty"`
	// CanPublish is the control plane's answer to whether this credential
	// may make the change.
	CanPublish bool `json:"can_publish"`
	// Confirm is the command that makes exactly this change; absent once
	// made, and when the text cannot be published.
	Confirm string `json:"confirm,omitempty"`
	// Before and After are the window as it is and as maintenance update
	// would leave it, Changes the fields that differ, and Draft the text
	// --body would draft; only update carries them.
	Before  *obsStatusWindowShapeDoc `json:"before,omitempty"`
	After   *obsStatusWindowShapeDoc `json:"after,omitempty"`
	Changes []string                 `json:"changes,omitempty"`
	Draft   *obsStatusWindowDraftDoc `json:"draft,omitempty"`
}

// obsStatusPageChangeFields are the selectable paths of "change".
var obsStatusPageChangeFields = slices.Concat([]string{
	"state", "change", "change.effect", "change.page", "change.page.title", "change.page.url",
	"change.page.custom_hostnames", "change.page.visibility", "change.page.publishing_available",
	"change.title", "change.status_now", "change.revision", "change.impact",
	"change.components", "change.components.id", "change.components.name", "change.components.override",
	"change.started_at", "change.starts_at", "change.ends_at", "change.alerts",
	"change.texts", "change.texts.update_id", "change.texts.step", "change.texts.text",
	"change.reason", "change.hidden_characters", "change.can_publish", "change.confirm",
}, obsStatusWindowShapeFields)

// ── hidden characters ───────────────────────────────────────────────────

// visibleStatusText is s with every character that could hide, disguise or
// reorder text written <U+XXXX>, and those characters. multiline keeps line
// breaks and tabs, which a body has and a title does not.
func visibleStatusText(s string, multiline bool) (string, []string) {
	var (
		b     strings.Builder
		found []string
		prev  rune
	)
	for i, r := range s {
		switch {
		case multiline && (r == '\n' || r == '\t'):
			b.WriteRune(r)
		case multiline && r == '\r' && strings.HasPrefix(s[i+1:], "\n"):
			// A CRLF line ending is a line break.
		case statusRuneHides(r, prev):
			code := fmt.Sprintf("U+%04X", r)
			b.WriteString("<" + code + ">")
			if !slices.Contains(found, code) {
				found = append(found, code)
			}
		default:
			b.WriteRune(r)
		}
		prev = r
	}
	return b.String(), found
}

// statusRuneHides reports whether r, following prev (0 at the start), is a
// control, format, direction or otherwise invisible character.
func statusRuneHides(r, prev rune) bool {
	switch {
	case r == '\uFE0E' || r == '\uFE0F':
		// One presentation selector on a symbol or a keycap base (⚠️, 1️⃣)
		// is ordinary text; anywhere else it shows as nothing.
		return !unicode.IsSymbol(prev) && !strings.ContainsRune("#*0123456789‼⁉〰〽", prev)
	case unicode.Is(unicode.Variation_Selector, r), unicode.Is(unicode.Other_Default_Ignorable_Code_Point, r),
		r == '\u2800': // the blank braille pattern
		return true
	}
	return !unicode.IsGraphic(r)
}

// shownStatusLine is s made safe to print on one line.
func shownStatusLine(s string) string {
	out, _ := visibleStatusText(s, false)
	return out
}

// escapeStatusUpdates makes every update's text safe to print, in place.
func escapeStatusUpdates(us []obsStatusUpdateDoc) {
	for i := range us {
		us[i].Body, _ = visibleStatusText(us[i].Body, true)
	}
}

// ── commands ────────────────────────────────────────────────────────────

type obsStatusPageChangeOpts struct {
	obsStatusOutOpts
	updateID, reason, confirmEnv string
	revision                     int64
	revisionSet                  bool
	// global are the persistent flags given, which the confirming command
	// repeats.
	global []string
}

func (o *obsStatusPageChangeOpts) registerConfirm(cmd *cobra.Command) {
	f := cmd.Flags()
	f.StringVar(&o.confirmEnv, "confirm-env", "", "the env's name again: make the change. Without it nothing changes and the preview is printed")
	f.Int64Var(&o.revision, "revision", 0, "with --confirm-env: the revision the preview showed")
}

// read records which flags were given, once the command line is parsed.
func (o *obsStatusPageChangeOpts) read(cmd *cobra.Command) {
	o.revisionSet = cmd.Flags().Changed("revision")
	o.global = nil
	for _, name := range []string{"project", "control-plane", "project-dir"} {
		if f := cmd.Flags().Lookup(name); f != nil && f.Changed {
			o.global = append(o.global, "--"+name, f.Value.String())
		}
	}
}

// check validates the confirming flags, before any call.
func (o obsStatusPageChangeOpts) check(env string) error {
	if o.confirmEnv != "" && o.confirmEnv != env {
		return obsbackend.Wrong("--confirm-env %q does not name env %q; nothing was changed", o.confirmEnv, env)
	}
	if o.revisionSet && o.revision < 1 {
		return obsbackend.Wrong("--revision is the revision the preview showed, 1 or more")
	}
	return nil
}

// statusPublishCredential says what may publish, in help text.
const statusPublishCredential = `The control plane takes this from an access token with status:publish that a
person creates in the web app, given the way every forge token is: the env's
token_env (default FORGE_CONTROL_PLANE_TOKEN). Give the token deploy:read too,
which forge uses to find the env. A forge login and an org automation token are
refused. The same can be done in ` + statusPublishWhere + `.`

const statusChangeExitCodes = `Exit codes: 0 done; 1 the request is wrong or refused; 2 forge could not look;
5 a preview: nothing was changed.`

func newObsStatusPublishCmd(subject string) *cobra.Command {
	var o obsStatusPageChangeOpts
	noun, schema, idArg, sample := "a status incident", obsStatusIncidentSchema, "<incident-id>", "si_123"
	if subject == statusSubjectMaintenance {
		noun, schema, idArg, sample = "a maintenance window", obsStatusMaintenanceSchema, "<maintenance-id>", "sm_123"
	}
	path := Name() + " obs statuspage " + subject + " publish prod " + sample
	cmd := &cobra.Command{
		Use:   "publish <env> " + idArg,
		Short: "Publish a drafted update of " + noun + " (previews unless confirmed)",
		Long: `Publish a drafted update of ` + noun + `: what the status page's
visitors read.

Without --confirm-env nothing changes: forge prints what becomes public (env,
page and address, whether the page is public, components, times, alert
silencing, step and the whole text) and the command that publishes it. That
command names the env again and the --revision the preview showed, and forge
refuses when the ` + subject + ` changed since. --update picks the draft when
there are several.

  ` + path + `
  ` + path + ` --update su_9 --confirm-env prod --revision 3

Text holding control, invisible or direction-changing characters is shown
escaped (<U+202E>) and never published.

` + statusPublishCredential + `

` + statusChangeExitCodes + `

` + schema.Help(),
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			o.read(cmd)
			return runObsStatusChange(cmd.Context(), defaultObsDeps(cmd), subject, statusVerbPublish, args[0], args[1], o)
		},
	}
	cmd.Flags().StringVar(&o.updateID, "update", "", "the draft update to publish (default: the only one)")
	o.registerConfirm(cmd)
	o.register(cmd)
	return cmd
}

func newObsStatusHideCmd(subject string) *cobra.Command {
	var o obsStatusPageChangeOpts
	noun, schema, idArg, sample := "a status incident", obsStatusIncidentSchema, "<incident-id>", "si_123"
	if subject == statusSubjectMaintenance {
		noun, schema, idArg, sample = "a maintenance window", obsStatusMaintenanceSchema, "<maintenance-id>", "sm_123"
	}
	path := Name() + " obs statuspage " + subject + " hide prod " + sample + ` --reason "The text named a customer."`
	cmd := &cobra.Command{
		Use:   "hide <env> " + idArg,
		Short: "Take a published update of " + noun + " off the page (previews unless confirmed)",
		Long: `Take a published update of ` + noun + ` off the status page: a mistake,
or something that should not have been said. The ledger keeps the update with
--reason, which the page never shows. Hiding the only update showing takes the
whole ` + subject + ` off the page.

Without --confirm-env nothing changes: forge prints what disappears and the
command that hides it. That command names the env again and the --revision the
preview showed, and forge refuses when the ` + subject + ` changed since.
--update picks the update when several are published.

  ` + path + `
  ` + path + ` --update su_9 --confirm-env prod --revision 4

` + statusPublishCredential + `

` + statusChangeExitCodes + `

` + schema.Help(),
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			o.read(cmd)
			return runObsStatusChange(cmd.Context(), defaultObsDeps(cmd), subject, statusVerbHide, args[0], args[1], o)
		},
	}
	f := cmd.Flags()
	f.StringVar(&o.updateID, "update", "", "the published update to hide (default: the only one showing)")
	f.StringVar(&o.reason, "reason", "", "why it is hidden, one line, kept in the ledger (required)")
	o.registerConfirm(cmd)
	o.register(cmd)
	return cmd
}

// ── running ─────────────────────────────────────────────────────────────

// statusSubject is the incident or window a change is of; exactly one of
// incident and window is set.
type statusSubject struct {
	incident *obsbackend.StatusIncident
	window   *obsbackend.StatusMaintenance
}

func readStatusSubject(ctx context.Context, cb obsbackend.Cloud, subject, id string) (statusSubject, error) {
	if subject == statusSubjectMaintenance {
		w, err := findStatusMaintenance(ctx, cb, id)
		return statusSubject{window: &w}, err
	}
	i, err := findStatusIncident(ctx, cb, id)
	return statusSubject{incident: &i}, err
}

func (s statusSubject) noun() string {
	if s.window != nil {
		return "maintenance window"
	}
	return "status incident"
}

func (s statusSubject) name() string {
	if s.window != nil {
		return statusSubjectMaintenance
	}
	return statusSubjectIncident
}

func (s statusSubject) schema() obsout.Schema {
	if s.window != nil {
		return obsStatusMaintenanceSchema
	}
	return obsStatusIncidentSchema
}

func (s statusSubject) id() string {
	if s.window != nil {
		return s.window.ID
	}
	return s.incident.ID
}

func (s statusSubject) revision() int64 {
	if s.window != nil {
		return s.window.Revision
	}
	return s.incident.Revision
}

func (s statusSubject) published() bool {
	if s.window != nil {
		return s.window.Published()
	}
	return !s.incident.PublishedAt.IsZero()
}

func (s statusSubject) updates() []obsbackend.StatusUpdate {
	if s.window != nil {
		return s.window.Updates
	}
	return s.incident.Updates
}

// showing are the updates on the page: published and not hidden.
func (s statusSubject) showing() []obsbackend.StatusUpdate {
	var out []obsbackend.StatusUpdate
	for _, u := range s.updates() {
		if u.State == "published" && u.HiddenAt.IsZero() {
			out = append(out, u)
		}
	}
	return out
}

// pick is the update verb acts on: --update's, else the only one it could.
func (s statusSubject) pick(verb, id string) (obsbackend.StatusUpdate, error) {
	want, could := "draft", "publish"
	var candidates []obsbackend.StatusUpdate
	if verb == statusVerbHide {
		want, could = "published and showing", "hide"
		candidates = s.showing()
	} else {
		for _, u := range s.updates() {
			if u.State == "draft" {
				candidates = append(candidates, u)
			}
		}
	}
	names := make([]string, 0, len(candidates))
	for _, u := range candidates {
		if u.ID == id {
			return u, nil
		}
		names = append(names, fmt.Sprintf("%s (%s)", u.ID, statusOr(u.Status, "-")))
	}
	switch {
	case len(candidates) == 0:
		return obsbackend.StatusUpdate{}, obsbackend.Wrong("%s %s has no update to %s: none is %s; nothing was changed", s.noun(), s.id(), could, want)
	case id != "":
		return obsbackend.StatusUpdate{}, obsbackend.Wrong("update %s of %s %s is not %s; nothing was changed. --update takes one of %s",
			id, s.noun(), s.id(), want, strings.Join(names, ", "))
	case len(candidates) > 1:
		return obsbackend.StatusUpdate{}, obsbackend.Wrong("%s %s has %d updates to %s; name one with --update: %s",
			s.noun(), s.id(), len(candidates), could, strings.Join(names, ", "))
	}
	return candidates[0], nil
}

func runObsStatusChange(ctx context.Context, d obsDeps, subject, verb, env, id string, o obsStatusPageChangeOpts) error {
	if ctx == nil {
		ctx = context.Background()
	}
	schema := obsStatusIncidentSchema
	if subject == statusSubjectMaintenance {
		schema = obsStatusMaintenanceSchema
	}
	fail := func(err error) error { return obsFail(d, o.out.JSON, schema.Name, err) }
	fields, err := o.out.Parsed(schema)
	if err != nil {
		return fail(err)
	}
	if id = strings.TrimSpace(id); id == "" {
		return fail(obsbackend.Wrong("the %s id is empty; %s obs statuspage %s list %s lists them", subject, Name(), subject, env))
	}
	if err := o.check(env); err != nil {
		return fail(err)
	}
	o.updateID, o.reason = strings.TrimSpace(o.updateID), strings.TrimSpace(o.reason)
	if verb == statusVerbHide {
		if err := statusText("--reason", o.reason, maxStatusReason); err != nil {
			return fail(err)
		}
		// The reason goes into the command the preview prints, which must
		// be readable and runnable as it stands.
		if _, hidden := visibleStatusText(o.reason, false); len(hidden) > 0 {
			return fail(obsbackend.Wrong("--reason is one line of printable text; it has %s", strings.Join(hidden, ", ")))
		}
	}
	cb, err := d.Cloud(ctx, env)
	if err != nil {
		return fail(err)
	}
	s, err := readStatusSubject(ctx, cb, subject, id)
	if err != nil {
		return fail(err)
	}
	return changeStatus(ctx, d, cb, env, s, verb, o, fields)
}

// changeStatus previews or makes verb's change of s, which was just read.
func changeStatus(ctx context.Context, d obsDeps, cb obsbackend.Cloud, env string, s statusSubject, verb string, o obsStatusPageChangeOpts, fields []string) error {
	fail := func(err error) error { return obsFail(d, o.out.JSON, s.schema().Name, err) }
	confirmed := o.confirmEnv != ""
	var stale error
	if confirmed && o.revisionSet && o.revision != s.revision() {
		stale = statusChangedSince(s, env, o.revision)
	}

	picked, err := statusChangeUpdates(s, verb, env, o.updateID)
	if err != nil {
		if stale != nil {
			err = stale
		}
		return fail(err)
	}
	updateID := ""
	if verb != statusVerbCancel {
		updateID = picked[0].ID
	}
	page, err := cb.GetStatusPage(ctx)
	if err != nil {
		return fail(err)
	}
	change := statusChange(s, verb, page, picked, o.reason)
	cannot := verb == statusVerbPublish && len(change.HiddenCharacters) > 0
	if !cannot {
		change.Confirm = statusConfirmCommand(s, verb, env, updateID, o)
	}
	report := statusChangeReport{env: env, subject: s, verb: verb, state: statusStatePreview, updateID: updateID, change: change}
	preview := func(refusal error) error {
		return emitStatusChange(d, cb, report, o.out, fields, refusal)
	}
	switch {
	case cannot:
		return preview(obsbackend.Wrong("update %s of %s %s would publish characters that hide or reorder text (%s), so forge does not publish it; it is still a draft. Draft the text again without them",
			updateID, s.noun(), s.id(), strings.Join(change.HiddenCharacters, ", ")))
	case !confirmed:
		return preview(exitCodeError{code: exitPlanUnconfirmed, verdict: true,
			msg: fmt.Sprintf("a preview: nothing was changed. To %s, run: %s", verb, change.Confirm)})
	case !o.revisionSet:
		return preview(obsbackend.Wrong("--confirm-env needs --revision, the revision you previewed; nothing was changed"))
	case stale != nil:
		return preview(stale)
	}

	ref := obsbackend.StatusUpdateRef{UpdateID: updateID, ExpectedRevision: o.revision}
	if s.window != nil {
		ref.MaintenanceID = s.window.ID
	} else {
		ref.IncidentID = s.incident.ID
	}
	var res obsbackend.StatusChangeResult
	report.state = statusStatePublished
	switch verb {
	case statusVerbPublish:
		res, err = cb.PublishStatusUpdate(ctx, ref)
	case statusVerbHide:
		report.state = statusStateHidden
		res, err = cb.HideStatusUpdate(ctx, ref, o.reason)
	case statusVerbCancel:
		report.state = statusStateCancelled
		var r obsbackend.StatusMaintenanceResult
		r, err = cb.CancelMaintenance(ctx, obsbackend.CancelMaintenanceRequest{MaintenanceID: s.window.ID, ExpectedRevision: o.revision})
		res.Maintenance = r.Maintenance
	}
	if err != nil {
		return fail(statusChangeRefusal(err, cb, env, s, verb, updateID, o.revision))
	}
	if s.window != nil {
		s.window = &res.Maintenance
	} else {
		s.incident = &res.Incident
	}
	change.Confirm = ""
	report.subject = s
	return emitStatusChange(d, cb, report, o.out, fields, nil)
}

// statusChangeUpdates are the updates whose text verb puts up or takes down,
// or why it can do neither.
func statusChangeUpdates(s statusSubject, verb, env, updateID string) ([]obsbackend.StatusUpdate, error) {
	if w := s.window; w != nil && verb != statusVerbHide {
		switch {
		case !w.CancelledAt.IsZero():
			return nil, obsbackend.Wrong("maintenance window %s is cancelled: it takes no change and no new update", w.ID)
		case verb == statusVerbCancel && w.Status != "scheduled":
			return nil, maintenanceStartedRefusal(env, w.ID)
		}
	}
	if verb == statusVerbCancel {
		return s.showing(), nil
	}
	u, err := s.pick(verb, updateID)
	if err != nil {
		return nil, err
	}
	return []obsbackend.StatusUpdate{u}, nil
}

func statusChangedSince(s statusSubject, env string, revision int64) error {
	return obsbackend.Wrong("%s %s changed since revision %d was previewed (it is at %d now), so nothing was changed; read it again and confirm the new revision",
		s.noun(), s.id(), revision, s.revision()).
		With(obsbackend.Cmd("forge", "obs", "statuspage", s.name(), "list", env, "--all"))
}

func statusConfirmCommand(s statusSubject, verb, env, updateID string, o obsStatusPageChangeOpts) string {
	argv := []string{"forge", "obs", "statuspage", s.name(), verb, env, s.id()}
	if updateID != "" {
		argv = append(argv, "--update", updateID)
	}
	if verb == statusVerbHide {
		argv = append(argv, "--reason", o.reason)
	}
	argv = append(argv, "--confirm-env", env, "--revision", strconv.FormatInt(s.revision(), 10))
	return obsout.Command(append(argv, o.global...)...)
}

// ── what changes ────────────────────────────────────────────────────────

// statusChangeComponent is component id as page names it.
func statusChangeComponent(page obsbackend.StatusPageView, id, override string) obsStatusPageChangeComponentDoc {
	c := obsStatusPageChangeComponentDoc{ID: shownStatusLine(id), Override: override}
	for _, p := range page.Components {
		if p.ID == id {
			c.Name = shownStatusLine(p.Name)
		}
	}
	return c
}

// statusChange describes verb's change of s on page; texts are the updates it
// puts up or takes down.
func statusChange(s statusSubject, verb string, page obsbackend.StatusPageView, texts []obsbackend.StatusUpdate, reason string) *obsStatusPageChangeDoc {
	var hidden []string
	// see escapes v, and counts what it finds when this change publishes v.
	see := func(v string, multiline, publishes bool) string {
		out, found := visibleStatusText(v, multiline)
		if publishes {
			for _, f := range found {
				if !slices.Contains(hidden, f) {
					hidden = append(hidden, f)
				}
			}
		}
		return out
	}
	doc := &obsStatusPageChangeDoc{
		Page: obsStatusPageDoc{
			Title: shownStatusLine(page.Title), URL: shownStatusLine(page.URL),
			Visibility: page.Visibility, PublishingAvailable: page.PublishingAvailable,
		},
		Revision: s.revision(), Reason: reason, CanPublish: page.CanPublish, Alerts: "unchanged",
		Components: []obsStatusPageChangeComponentDoc{}, Texts: []obsStatusPageChangeTextDoc{},
	}
	for _, h := range page.CustomHostnames {
		doc.Page.CustomHostnames = append(doc.Page.CustomHostnames, shownStatusLine(h))
	}
	publish := verb == statusVerbPublish
	// The title goes up with a publish when nothing of the subject is showing.
	newTitle := publish && len(s.showing()) == 0
	component := func(id, override string) {
		doc.Components = append(doc.Components, statusChangeComponent(page, id, override))
	}
	if w := s.window; w != nil {
		doc.Title, doc.StatusNow = see(w.Title, false, newTitle), w.Status
		doc.StartsAt, doc.EndsAt = w.StartsAt, w.EndsAt
		for _, c := range w.Components {
			component(c, "")
		}
		switch {
		case verb == statusVerbPublish && !w.Published() && w.SilenceAlerts:
			doc.Alerts = fmt.Sprintf("publishing silences these components' uptime alerts from %s to %s", statusTime(w.StartsAt), statusTime(w.EndsAt))
		case verb == statusVerbPublish && !w.Published():
			doc.Alerts = "not silenced: these components' uptime alerts keep firing during the window"
		case verb == statusVerbCancel && w.SilenceAlerts:
			doc.Alerts = "cancelling ends the silence of these components' uptime alerts for the window"
		case w.SilenceID != "":
			doc.Alerts = "unchanged: these components' uptime alerts stay silenced for the window"
		}
	} else {
		i := s.incident
		doc.Title, doc.StatusNow = see(i.Title, false, newTitle), statusLabel(i.Status)
		doc.Impact, doc.StartedAt = i.Impact, i.StartedAt
		for _, c := range i.Components {
			component(c.ID, c.Override)
		}
	}
	for _, u := range texts {
		doc.Texts = append(doc.Texts, obsStatusPageChangeTextDoc{UpdateID: u.ID, Step: u.Status, Text: see(u.Body, true, publish)})
	}
	doc.HiddenCharacters = hidden
	doc.Effect = statusChangeEffect(s, verb, page, texts)
	return doc
}

// statusPageName is how an effect names the page.
func statusPageName(page obsbackend.StatusPageView) string {
	if page.Visibility == "public" {
		return "the public page"
	}
	return "the page"
}

// statusPageNotShowing says why a change does not reach everyone now.
func statusPageNotShowing(page obsbackend.StatusPageView) []string {
	switch {
	case page.Visibility != "public":
		return []string{"The page is not public: only members see it now. What is published shows to everyone once the page is made public."}
	case !page.PublishingAvailable:
		return []string{"This control plane is not writing this public page now, so the change does not show until it does."}
	}
	return nil
}

func statusChangeEffect(s statusSubject, verb string, page obsbackend.StatusPageView, texts []obsbackend.StatusUpdate) []string {
	subject, where := statusSubjectIncident, statusPageName(page)
	if s.window != nil {
		subject = "window"
	}
	var out []string
	switch verb {
	case statusVerbPublish:
		out = append(out, "The text below goes on "+where+". A published update is never edited, only hidden.")
		if !s.published() {
			if s.window != nil {
				out = append(out, "First publish of this window: its title, times and components appear with it.")
			} else {
				out = append(out, "First publish of this incident: its title, impact, components and start time appear with it.")
			}
		}
		if s.window == nil && texts[0].Status == "resolved" {
			out = append(out, "The incident becomes resolved.")
		}
	case statusVerbHide:
		out = append(out, "The text below leaves "+where+". The ledger keeps it, with the reason; it cannot be unhidden.")
		if len(s.showing()) == 1 {
			out = append(out, fmt.Sprintf("It is the only update showing, so the whole %s leaves the page.", subject))
		}
	case statusVerbCancel:
		out = append(out, "The window and the texts below leave "+where+". A cancelled window cannot be brought back.")
	}
	return append(out, statusPageNotShowing(page)...)
}

// ── refusals ────────────────────────────────────────────────────────────

// statusMayNotPublish reports the control plane's refusal of a credential
// that may not change what is public. A scope it names other than
// status:publish is a draft's refusal, not this one.
func statusMayNotPublish(err error) bool {
	if obsbackend.IsStatusRefusal(err, obsbackend.ReasonConsoleSessionRequired) ||
		obsbackend.IsStatusRefusal(err, obsbackend.ReasonCLILoginNotAllowed) {
		return true
	}
	var ce *cloud.Error
	if !errors.As(err, &ce) {
		return false
	}
	// The scope is named in the refusal's header (a person "does not hold"
	// it) and, for a token, in its words too.
	publish := string(accesstoken.ScopeStatusPublish)
	if ce.HasReason(accesstoken.ReasonScopeMissing) && slices.Contains(ce.Scopes, publish) {
		return true
	}
	scope, ok := ce.MissingScope()
	return ok && scope == publish
}

// statusNeedsPublishToken words that refusal; unchanged says what stayed as
// it was. It keeps the control plane's own sentence (refused) and not the
// client's error, whose advice to `forge login` cannot help here.
func statusNeedsPublishToken(cb obsbackend.Cloud, what, unchanged string, refused error) *obsbackend.Error {
	var said string
	var ce *cloud.Error
	if errors.As(refused, &ce) && ce.Message != "" {
		// The client may have appended why an elevation did not help.
		said, _, _ = strings.Cut(ce.Message, "\n")
		said = ". The control plane said: " + shownStatusLine(said)
	}
	tokenEnv := cloud.DefaultTokenEnv
	if c, ok := cb.Caller.(*cloud.Client); ok && c.Endpoint.TokenEnv != "" {
		tokenEnv = c.Endpoint.TokenEnv
	}
	return obsbackend.Wrong("%s needs an access token with status:publish that a person creates in the web app; this credential is refused, and %s. "+
		"Export such a token (with deploy:read too) as %s, or do it in %s%s", what, unchanged, tokenEnv, statusPublishWhere, said)
}

// statusChangeRefusal words what the control plane answered a publish, hide
// or cancel at revision with.
func statusChangeRefusal(err error, cb obsbackend.Cloud, env string, s statusSubject, verb, updateID string, revision int64) error {
	switch {
	case statusMayNotPublish(err):
		switch verb {
		case statusVerbPublish:
			return statusNeedsPublishToken(cb, "publishing", "update "+updateID+" is unchanged, still a draft", err)
		case statusVerbHide:
			return statusNeedsPublishToken(cb, "hiding a published update", "update "+updateID+" is unchanged, still published", err)
		case statusVerbUpdate:
			return statusNeedsPublishToken(cb, "changing a published maintenance window", "window "+s.id()+" is unchanged", err)
		}
		return statusNeedsPublishToken(cb, "cancelling a published window", "window "+s.id()+" is unchanged", err)
	case obsbackend.IsStatusRevisionConflict(err):
		return obsbackend.Wrong("%s %s changed since revision %d was previewed, so nothing was changed; read it again and confirm the new revision",
			s.noun(), s.id(), revision).Cause(err).
			With(obsbackend.Cmd("forge", "obs", "statuspage", s.name(), "list", env, "--all"))
	}
	if s.window != nil {
		if worded := maintenanceRefusal(err, cb, env, s.id(), verb); worded != err {
			return worded
		}
	}
	var ce *cloud.Error
	if errors.As(err, &ce) && ce.HasCode(cloud.CodeFailedPrecondition) {
		return obsbackend.Wrong("the control plane refused this %s of %s %s, and nothing was changed", verb, s.noun(), s.id()).Cause(err)
	}
	return err
}

// ── output ──────────────────────────────────────────────────────────────

// statusChangeReport is what a publish, hide or cancel prints.
type statusChangeReport struct {
	env, verb, state, updateID string
	// subject is the incident or window: as read for a preview, as the
	// control plane returned it once changed.
	subject statusSubject
	change  *obsStatusPageChangeDoc
}

// emitStatusChange renders a preview (refusal says why nothing was changed,
// and is returned) or a change that was made.
func emitStatusChange(d obsDeps, cb obsbackend.Cloud, r statusChangeReport, out obsout.Flags, fields []string, refusal error) error {
	env, s, verb, state, updateID, change := r.env, r.subject, r.verb, r.state, r.updateID, r.change
	publish := obsStatusPublishDoc{Where: statusPublishWhere, URL: obsConsole().Home(env)}
	suggested := obsout.Suggest(obsout.Command("forge", "obs", "statuspage", s.name(), "list", env, "--all"))
	var doc any
	var head *obsout.Head
	if s.window != nil {
		m := statusMaintenanceDoc(*s.window)
		m.Title = shownStatusLine(m.Title)
		escapeStatusUpdates(m.Updates)
		w := &obsStatusMaintenanceWriteDoc{
			Scope: statusScope(d, cb), QueryMode: QueryModeStructured, Action: verb, Maintenance: m,
			UpdateID: updateID, Publish: publish, Suggested: suggested, State: state, Change: change,
		}
		doc, head = w, &w.Head
	} else {
		inc := statusIncidentDoc(*s.incident)
		inc.Title = shownStatusLine(inc.Title)
		escapeStatusUpdates(inc.Updates)
		w := &obsStatusIncidentWriteDoc{
			Scope: statusScope(d, cb), QueryMode: QueryModeStructured, Action: verb, Incident: inc,
			UpdateID: updateID, Publish: publish, Suggested: suggested, State: state, Change: change,
		}
		doc, head = w, &w.Head
	}
	head.Stamp(s.schema().Name, refusal)
	if done, err := out.Emit(d.Stdout, s.schema(), doc, fields); done || err != nil {
		if err != nil {
			return err
		}
		return refusal
	}
	printStatusChange(d.Stdout, cb.EnvID, r)
	return refusal
}

// statusChangeComponentList is components on one line.
func statusChangeComponentList(components []obsStatusPageChangeComponentDoc) string {
	out := make([]string, 0, len(components))
	for _, comp := range components {
		v := comp.ID
		if comp.Name != "" {
			v = fmt.Sprintf("%s (%s)", comp.Name, comp.ID)
		}
		if comp.Override != "" {
			v += ", shown as " + comp.Override + " by a person's override"
		}
		out = append(out, v)
	}
	return statusOr(strings.Join(out, "; "), "none")
}

func printStatusChange(w io.Writer, envID string, r statusChangeReport) {
	env, s, verb, state, updateID, c := r.env, r.subject, r.verb, r.state, r.updateID, r.change
	what := fmt.Sprintf("%s %s", s.noun(), s.id())
	if updateID != "" {
		what = fmt.Sprintf("update %s of %s", updateID, what)
	}
	switch state {
	case statusStatePreview:
		fmt.Fprintf(w, "PREVIEW, nothing has been changed: %s %s\n", verb, what)
	case statusStatePublished:
		fmt.Fprintf(w, "Published %s on %s.\n", what, env)
	case statusStateHidden:
		fmt.Fprintf(w, "Hid %s on %s.\n", what, env)
	case statusStateCancelled:
		fmt.Fprintf(w, "Cancelled %s on %s.\n", what, env)
	}
	if state == statusStatePreview {
		for _, e := range c.Effect {
			fmt.Fprintf(w, "  %s\n", e)
		}
	}
	line := func(label, value string) { fmt.Fprintf(w, "%-12s %s\n", label+":", value) }
	line("env", fmt.Sprintf("%s (%s)", env, envID))
	line("page", c.Page.Title)
	addresses := []string{}
	if c.Page.URL != "" {
		addresses = append(addresses, c.Page.URL)
	}
	for _, h := range c.Page.CustomHostnames {
		addresses = append(addresses, "https://"+h)
	}
	line("address", statusOr(strings.Join(addresses, ", "), "none yet"))
	line("visibility", statusOr(c.Page.Visibility, "unknown"))
	if c.Before == nil {
		line(s.name(), c.Title)
	}
	if s.window != nil {
		line("status", s.window.Status)
	} else {
		line("status", statusLabel(s.incident.Status))
	}
	if c.Impact != "" {
		line("impact", c.Impact)
	}
	switch {
	case c.Before != nil:
		printStatusWindowUpdate(line, c)
	case s.window != nil:
		line("components", statusChangeComponentList(c.Components))
		line("window", statusTime(c.StartsAt)+" to "+statusTime(c.EndsAt))
	default:
		line("components", statusChangeComponentList(c.Components))
		line("started", statusTime(c.StartedAt))
	}
	line("alerts", c.Alerts)
	line("revision", strconv.FormatInt(s.revision(), 10))
	if c.Reason != "" {
		line("reason", c.Reason+" (kept in the ledger, never shown)")
	}
	for _, t := range c.Texts {
		fmt.Fprintf(w, "text of %s (step %s):\n", t.UpdateID, statusOr(t.Step, "-"))
		for l := range strings.SplitSeq(t.Text, "\n") {
			fmt.Fprintf(w, "  | %s\n", l)
		}
	}
	if c.Draft != nil {
		printStatusWindowDraft(w, c.Draft)
	}
	if state != statusStatePreview {
		return
	}
	if len(c.HiddenCharacters) > 0 {
		fmt.Fprintf(w, "hidden characters, shown above as <U+XXXX>: %s\n", strings.Join(c.HiddenCharacters, ", "))
	}
	if !c.CanPublish {
		fmt.Fprintln(w, "This credential may not make this change: it takes an access token with status:publish that a person creates in the web app.")
	}
	if c.Confirm != "" {
		fmt.Fprintf(w, "to %s exactly this:\n  %s\n", verb, c.Confirm)
	}
}
