package cli

// `forge obs alerts history [env]` — every alert that fired in a range: when
// it started and ended, how long it fired, and a summary per rule. Read from
// the control plane's alert history (its state transitions, folded into one
// row per firing here) and its list of the alerts firing now.

import (
	"context"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/reliant-labs/forge/internal/obsbackend"
	"github.com/reliant-labs/forge/internal/obsout"
	"github.com/reliant-labs/forge/pkg/alerting"
)

const (
	schemaObsAlertsHistory = "forge.obs.alerts_history/v1"
	// maxAlertHistoryRange is how far back the control plane answers: it
	// moves an older start to this without saying so.
	maxAlertHistoryRange = 90 * 24 * time.Hour
	// alertEvaluationFailing is the alert the control plane raises for an
	// org whose alert rules cannot be evaluated.
	alertEvaluationFailing = "AlertEvaluationFailing"
)

// States of one firing.
const (
	alertStateFiring   = "firing"
	alertStateResolved = "resolved"
	alertStateRemoved  = "removed"
	alertStateUnknown  = "unknown"
)

// obsAlertsHistorySchema is the document `forge obs alerts history --json`
// writes, a public surface: fields are added, never renamed or removed,
// within v1.
var obsAlertsHistorySchema = obsout.Schema{
	Name: schemaObsAlertsHistory,
	Fields: []string{
		"scope", "scope.env", "scope.backend", "scope.env_id", "scope.from", "scope.to",
		"query_mode", "rule", "complete", "complete_after",
		"rules", "rules.rule", "rules.severity", "rules.count", "rules.firing", "rules.total_seconds", "rules.longest_seconds", "rules.last_started_at",
		"alerts", "alerts.rule", "alerts.severity", "alerts.state", "alerts.started_at", "alerts.ended_at",
		"alerts.duration_seconds", "alerts.at_least", "alerts.fingerprint", "alerts.labels.*",
		"evaluation_outages", "evaluation_outages.state", "evaluation_outages.started_at", "evaluation_outages.ended_at",
		"evaluation_outages.duration_seconds", "evaluation_outages.at_least",
		"warnings", "suggested",
	},
}

// obsAlertsHistoryDoc is forge.obs.alerts_history/v1. rules and
// evaluation_outages cover every firing read, whatever --limit lists.
type obsAlertsHistoryDoc struct {
	obsout.Head
	Scope     obsout.Scope `json:"scope"`
	QueryMode string       `json:"query_mode"`
	// Rule is the --rule the document is narrowed to; "" is every rule.
	Rule string `json:"rule"`
	// Complete is false when the control plane's answer was cut: firings
	// that ended at or before CompleteAfter may be missing, and the start of
	// one that was firing then may be unknown.
	Complete      bool       `json:"complete"`
	CompleteAfter *time.Time `json:"complete_after,omitempty"`
	// Rules is one row per rule, the longest total first.
	Rules []alertRuleSummary `json:"rules"`
	// Alerts is one row per firing, newest first.
	Alerts []alertFiring `json:"alerts"`
	// EvaluationOutages are the times the org's alert rules could not be
	// evaluated, so no other alert could fire: this env's
	// AlertEvaluationFailing alerts. Not narrowed by --rule.
	EvaluationOutages []alertOutage `json:"evaluation_outages"`
	obsout.Page
	Warnings  []string `json:"warnings,omitempty"`
	Suggested []string `json:"suggested,omitempty"`
}

type alertRuleSummary struct {
	Rule     string `json:"rule"`
	Severity string `json:"severity,omitempty"`
	Count    int    `json:"count"`
	// Firing is how many of Count are still firing.
	Firing         int        `json:"firing"`
	TotalSeconds   int64      `json:"total_seconds"`
	LongestSeconds int64      `json:"longest_seconds"`
	LastStartedAt  *time.Time `json:"last_started_at,omitempty"`
}

// alertSpan is one stretch of time an alert fired.
type alertSpan struct {
	// State is firing, resolved, removed (its rule was deleted while it
	// fired) or unknown (it is not firing now and no end is recorded).
	State string `json:"state"`
	// StartedAt is absent when it was already firing where the history read
	// begins (the range's start, or complete_after).
	StartedAt *time.Time `json:"started_at,omitempty"`
	EndedAt   *time.Time `json:"ended_at,omitempty"`
	// DurationSeconds is the part inside the range.
	DurationSeconds int64 `json:"duration_seconds"`
	// AtLeast says it fired longer than DurationSeconds, or may have: it
	// reaches past an end of the range, or its start or end is not known.
	AtLeast bool `json:"at_least,omitempty"`
}

type alertOutage struct {
	alertSpan
}

type alertFiring struct {
	Rule     string `json:"rule"`
	Severity string `json:"severity,omitempty"`
	alertSpan
	Fingerprint string            `json:"fingerprint,omitempty"`
	Labels      map[string]string `json:"labels,omitempty"`
}

// alertHistorySource is what the command reads. Only the control plane has it:
// a local stack stores no alert history.
type alertHistorySource interface {
	obsbackend.AlertReader
	AlertHistoryAll(ctx context.Context, since time.Time) (obsbackend.AlertHistoryResult, error)
}

type obsAlertsHistoryOpts struct {
	out      obsout.Flags
	backend  string
	since    time.Duration
	from, to string
	rule     string
}

func newObsAlertsHistoryCmd() *cobra.Command { return newObsAlertsHistoryCmdWith(defaultObsDeps) }

// newObsAlertsHistoryCmdWith is newObsAlertsHistoryCmd reading the world
// through deps: the CLI passes defaultObsDeps, the hosted MCP tools their own
// (mcp_hosted.go).
func newObsAlertsHistoryCmdWith(deps obsDepsFunc) *cobra.Command {
	var o obsAlertsHistoryOpts
	cmd := &cobra.Command{
		Use:   "history [env]",
		Short: "Which alerts fired? Start, end and duration of each, and a summary per rule",
		Long: `List every alert that fired in [env] (default dev) over --since (default 7d, at
most 90d): when it started and ended and how long it fired, newest first, after
a summary per rule (how often, total and longest time; its severity is that of
the newest alert, where the rule's alerts differ). It reads the control plane's
alert history, so it needs a hosted env or one with a control plane; a local env
stores none.

  ` + Name() + ` obs alerts history prod --since 14d
  ` + Name() + ` obs alerts history prod --rule ServiceErrorRateHigh --limit 0
  ` + Name() + ` obs alerts history prod --from 2026-01-12T00:00:00Z --to 2026-01-13T00:00:00Z --json

A duration is the part inside the range. A + means it fired longer, or may
have: it began before the range, is still firing, or its start or end is not
recorded.

When the control plane returns only its newest entries, the output says so and
from when on it is complete. Older alerts of the range may be missing then, and
a shorter --since does not reach further back.

While alert rules cannot be evaluated no alert can fire. Those times are listed
apart, from the AlertEvaluationFailing alert. It opens only after several
minutes and in one env of the organization, so none listed here does not prove
that there was none.

` + obsAlertsHistorySchema.Help(),
		Args: cobra.RangeArgs(0, 1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runObsAlertsHistory(cmd.Context(), deps(cmd), obsEnvArg(args, 0), o)
		},
	}
	f := cmd.Flags()
	o.out.Register(f, 50)
	f.Lookup("limit").Usage = "most alerts to list, newest first (0: all); the summary counts every one"
	f.StringVar(&o.backend, "backend", "", "local | cloud (default: from the env's declaration)")
	obsDurationVar(f, &o.since, "since", 7*24*time.Hour, "how far back to read (ignored with --from)")
	f.StringVar(&o.from, "from", "", "range start, RFC 3339")
	f.StringVar(&o.to, "to", "", "range end, RFC 3339 (default now)")
	f.StringVar(&o.rule, "rule", "", "only the alerts of this rule (its alert name)")
	return cmd
}

func runObsAlertsHistory(ctx context.Context, d obsDeps, env string, o obsAlertsHistoryOpts) error {
	if ctx == nil {
		ctx = context.Background()
	}
	fields, err := o.out.Parsed(obsAlertsHistorySchema)
	if err != nil {
		return obsFail(d, o.out.JSON, schemaObsAlertsHistory, err)
	}
	fail := func(err error) error { return obsFail(d, o.out.JSON, schemaObsAlertsHistory, err) }
	if o.out.Limit < 0 {
		return fail(obsbackend.Wrong("--limit must be 0 (all) or more"))
	}
	now := d.Now().UTC()
	rng, err := resolveRange(now, o.since, o.from, o.to)
	if err != nil {
		return fail(err)
	}
	if now.Sub(rng.From) > maxAlertHistoryRange {
		return fail(obsbackend.Wrong("the range starts %s, more than the 90 days alert history can be read back", rng.From.Format(time.RFC3339)))
	}
	b, _, err := (&obsCommon{backend: o.backend}).open(ctx, d, env, "alerts history")
	if err != nil {
		return fail(err)
	}
	info := b.Info()
	src, ok := b.(alertHistorySource)
	if !ok {
		return fail(obsbackend.Undetermined("the %s backend stores no alert history: env %s has none to list", info.Backend, env).
			With(obsout.Command("forge", "obs", "alerts", "check", "--env", env)))
	}
	hist, err := src.AlertHistoryAll(ctx, rng.From)
	if err != nil {
		return fail(err)
	}
	doc := obsAlertsHistoryDoc{
		Scope:     obsout.Scope{Env: env, Backend: info.Backend, EnvID: info.EnvID, From: rng.From, To: rng.To},
		QueryMode: QueryModeStructured, Rule: o.rule, Complete: !hist.Cut,
	}
	// An alert that began before the range and fired through all of it has no
	// transition in it; only the list of alerts firing now has it.
	live, err := src.Alerts(ctx)
	if err != nil {
		live = nil
		doc.Warnings = append(doc.Warnings, "could not read the alerts firing now, so one that began before the range and still fires is missing: "+err.Error())
	} else if live == nil {
		live = []obsbackend.Alert{}
	}
	// Where the history read begins: a firing whose start is not in it was
	// firing by then, and is only counted from there.
	begins := rng.From
	if n := len(hist.Transitions); hist.Cut && n > 0 {
		begins = hist.Transitions[n-1].At
		doc.CompleteAfter = &begins
	}
	all := alertFirings(hist.Transitions, live, rng, begins, now)
	doc.EvaluationOutages = []alertOutage{}
	kept := []alertFiring{}
	for _, a := range all {
		if a.Rule == alertEvaluationFailing {
			doc.EvaluationOutages = append(doc.EvaluationOutages, alertOutage{a.alertSpan})
		}
		if o.rule == "" || a.Rule == o.rule {
			kept = append(kept, a)
		}
	}
	doc.Rules = alertRuleSummaries(kept)
	doc.Alerts, doc.Omitted = obsout.Cap(kept, o.out.Limit)
	doc.Truncated = doc.Omitted > 0 || hist.Cut
	doc.Suggested = alertsHistorySuggestions(env, doc)
	doc.Stamp(schemaObsAlertsHistory, nil)
	if done, err := o.out.Emit(d.Stdout, obsAlertsHistorySchema, doc, fields); done || err != nil {
		return err
	}
	renderObsAlertsHistory(d.Stdout, doc)
	for _, w := range doc.Warnings {
		fmt.Fprintf(d.Stderr, "warning: %s\n", w)
	}
	return nil
}

// alertFirings folds transitions (newest first) into one row per firing that
// overlaps rng, newest first. live is the alerts active now, nil when they
// could not be read; begins is where the history read begins.
func alertFirings(transitions []obsbackend.AlertTransition, live []obsbackend.Alert, rng obsbackend.Range, begins, now time.Time) []alertFiring {
	type key struct{ rule, fingerprint string }
	type instance struct {
		open    *alertFiring
		pending bool
	}
	seen := map[key]*instance{}
	at := func(k key) *instance {
		if seen[k] == nil {
			seen[k] = &instance{}
		}
		return seen[k]
	}
	var out []alertFiring
	// Newest first, and at one time the last recorded first, so backwards is the
	// order they happened in. Sorting by time again would lose that.
	for i := len(transitions) - 1; i >= 0; i-- {
		t := transitions[i]
		in := at(key{t.Rule, t.Fingerprint})
		when := t.At
		switch alerting.Transition(t.Transition) {
		case alerting.TransitionPending:
			in.pending = true
		case alerting.TransitionInactive:
			in.pending = false
		case alerting.TransitionFiring:
			in.pending = false
			// A second firing with no end between them is the same firing.
			if in.open == nil {
				in.open = &alertFiring{Rule: t.Rule, Severity: t.Labels["severity"], Fingerprint: t.Fingerprint, Labels: t.Labels}
				in.open.StartedAt = &when
			}
		case alerting.TransitionResolved, alerting.TransitionRemoved:
			if in.pending {
				// The rule of a pending alert was deleted: it never fired.
				in.pending = false
				continue
			}
			a := in.open
			if a == nil {
				a = &alertFiring{Rule: t.Rule, Severity: t.Labels["severity"], Fingerprint: t.Fingerprint, Labels: t.Labels}
			}
			a.State, a.EndedAt = t.Transition, &when
			out = append(out, *a)
			in.open = nil
		}
	}
	firing := map[key]bool{}
	for _, l := range live {
		if l.State != obsbackend.AlertFiring {
			continue
		}
		k := key{l.Rule, l.Fingerprint}
		firing[k] = true
		if at(k).open == nil {
			a := &alertFiring{Rule: l.Rule, Severity: l.Labels["severity"], Fingerprint: l.Fingerprint, Labels: l.Labels}
			if start := l.FiringAt; !start.IsZero() {
				a.StartedAt = &start
			}
			seen[k].open = a
		}
	}
	for k, in := range seen {
		if in.open == nil {
			continue
		}
		in.open.State = alertStateFiring
		if live != nil && !firing[k] {
			in.open.State = alertStateUnknown
		}
		out = append(out, *in.open)
	}
	kept := out[:0]
	for _, a := range out {
		if a.clip(rng, begins, now) {
			kept = append(kept, a)
		}
	}
	sort.SliceStable(kept, func(i, j int) bool {
		a, b := kept[i], kept[j]
		if x, y := a.sortTime(), b.sortTime(); !x.Equal(y) {
			return x.After(y)
		}
		if a.Rule != b.Rule {
			return a.Rule < b.Rule
		}
		return a.Fingerprint < b.Fingerprint
	})
	return kept
}

// clip sets the duration inside rng, and reports whether the span overlaps it.
// A span whose start is not known is counted from begins.
func (s *alertSpan) clip(rng obsbackend.Range, begins, now time.Time) bool {
	from, to := rng.From, rng.To
	if s.StartedAt == nil && begins.After(from) {
		from = begins
	}
	if to.After(now) {
		to = now
	}
	s.AtLeast = s.StartedAt == nil || s.StartedAt.Before(from) || s.EndedAt == nil || s.EndedAt.After(to)
	if s.StartedAt != nil && s.StartedAt.After(from) {
		from = *s.StartedAt
	}
	if s.EndedAt != nil && s.EndedAt.Before(to) {
		to = *s.EndedAt
	}
	if to.Before(from) {
		return false
	}
	// No end is known: how long it fired is not, either.
	if s.State != alertStateUnknown {
		s.DurationSeconds = int64(to.Sub(from).Round(time.Second) / time.Second)
	}
	return true
}

// sortTime is the start, or the end of a firing whose start is not known.
func (s alertSpan) sortTime() time.Time {
	switch {
	case s.StartedAt != nil:
		return *s.StartedAt
	case s.EndedAt != nil:
		return *s.EndedAt
	}
	return time.Time{}
}

// alertRuleSummaries is one row per rule of alerts (newest first), the longest
// total first.
func alertRuleSummaries(alerts []alertFiring) []alertRuleSummary {
	at := map[string]int{}
	out := []alertRuleSummary{}
	for _, a := range alerts {
		i, ok := at[a.Rule]
		if !ok {
			i = len(out)
			at[a.Rule] = i
			out = append(out, alertRuleSummary{Rule: a.Rule, Severity: a.Severity})
		}
		r := &out[i]
		r.Count++
		if a.State == alertStateFiring {
			r.Firing++
		}
		r.TotalSeconds += a.DurationSeconds
		r.LongestSeconds = max(r.LongestSeconds, a.DurationSeconds)
		if r.LastStartedAt == nil {
			r.LastStartedAt = a.StartedAt
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].TotalSeconds != out[j].TotalSeconds {
			return out[i].TotalSeconds > out[j].TotalSeconds
		}
		return out[i].Rule < out[j].Rule
	})
	return out
}

func alertsHistorySuggestions(env string, doc obsAlertsHistoryDoc) []string {
	var cmds []string
	if len(doc.Rules) > 0 {
		rule := doc.Rules[0].Rule
		if doc.Rule == "" && len(doc.Rules) > 1 {
			cmds = append(cmds, obsout.Command("forge", "obs", "alerts", "history", env, "--rule", rule, "--from", doc.Scope.From.Format(time.RFC3339)))
		}
		cmds = append(cmds, obsout.Command("forge", "runbook", "resolve", "--alert", rule))
	}
	return obsout.Suggest(cmds...)
}

func renderObsAlertsHistory(w io.Writer, doc obsAlertsHistoryDoc) {
	const minute = "2006-01-02 15:04"
	noStart := "before the range"
	if !doc.Complete {
		noStart = "not recorded"
	}
	if len(doc.Alerts) == 0 {
		what := "no alert fired"
		if doc.Rule != "" {
			what = fmt.Sprintf("no alert of rule %q fired", doc.Rule)
		}
		if !doc.Complete {
			what = "nothing found among the entries returned:\n" + what
		}
		fmt.Fprintf(w, "%s in %s from %s to %s (UTC)\n", what, doc.Scope.Env, doc.Scope.From.Format(minute), doc.Scope.To.Format(minute))
	} else {
		rows := make([][]string, len(doc.Rules))
		for i, r := range doc.Rules {
			last := noStart
			if r.LastStartedAt != nil {
				last = r.LastStartedAt.Format(minute)
			}
			rows[i] = []string{r.Rule, firstNonEmptyStr(r.Severity, "-"), fmt.Sprint(r.Count), fmt.Sprint(r.Firing),
				uptimeDuration(r.TotalSeconds), uptimeDuration(r.LongestSeconds), last}
		}
		obsout.Table(w, []string{"RULE", "SEVERITY", "TIMES", "FIRING NOW", "TOTAL", "LONGEST", "LAST START (UTC)"}, rows, 60)
		fmt.Fprintln(w)
		rows = make([][]string, len(doc.Alerts))
		for i, a := range doc.Alerts {
			start, end, dur := a.cells(minute, noStart)
			rows[i] = []string{start, end, dur, a.Rule, alertLabelsCell(a.Labels)}
		}
		obsout.Table(w, []string{"STARTED (UTC)", "ENDED", "DURATION", "RULE", "LABELS"}, rows, 60)
	}
	if doc.Omitted > 0 {
		fmt.Fprintf(w, "\n(%d older; --limit 0 lists all)\n", doc.Omitted)
	}
	if len(doc.EvaluationOutages) > 0 {
		var total int64
		rows := make([][]string, len(doc.EvaluationOutages))
		for i, s := range doc.EvaluationOutages {
			start, end, dur := s.cells(minute, noStart)
			rows[i] = []string{start, end, dur}
			total += s.DurationSeconds
		}
		fmt.Fprintf(w, "\nALERT RULES NOT EVALUATED: no other alert could fire, at least %s in all\n", uptimeDuration(total))
		obsout.Table(w, []string{"STARTED (UTC)", "ENDED", "DURATION"}, rows, 60)
	}
	if !doc.Complete {
		since := ""
		if doc.CompleteAfter != nil {
			since = " This list is complete only after " + doc.CompleteAfter.Format("2006-01-02 15:04:05") + " UTC."
		}
		fmt.Fprintf(w, "\nINCOMPLETE: the control plane returned only its newest entries.%s\nOlder alerts of the range may be missing, and a shorter --since does not reach further back.\n", since)
	}
}

// cells are the start, end and duration as the tables print them.
func (s alertSpan) cells(layout, noStart string) (start, end, duration string) {
	start = noStart
	if s.StartedAt != nil {
		start = s.StartedAt.Format(layout)
	}
	switch {
	case s.State == alertStateFiring:
		end = "still firing"
	case s.State == alertStateUnknown:
		return start, "not recorded", "-"
	case s.EndedAt != nil:
		end = s.EndedAt.Format(layout)
		if s.State == alertStateRemoved {
			end += " (rule removed)"
		}
	}
	duration = uptimeDuration(s.DurationSeconds)
	if s.AtLeast {
		duration += "+"
	}
	return start, end, duration
}

// alertLabelsCell is the labels that tell one alert of a rule from another.
func alertLabelsCell(labels map[string]string) string {
	var parts []string
	for k, v := range labels {
		if k != "severity" && k != "alertname" && v != "" {
			parts = append(parts, k+"="+v)
		}
	}
	sort.Strings(parts)
	return strings.Join(parts, " ")
}
