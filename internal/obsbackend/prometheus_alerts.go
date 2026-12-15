package obsbackend

// Alert state over a Prometheus-compatible source (selfhosted-metrics.md §4,
// "Alert history"). An alert's state is the ALERTS series its ruler writes
// on every evaluation it fires; an episode is a run of those samples. Every
// raw sample of the baseline window, the after window, and one evaluation
// interval before them is read (a range selector, not a stepped query, so no
// short episode is stepped over), and each alert's episodes are rebuilt:
//
//   - an episode that starts in [P, after.To) was opened by the release, even
//     if it resolved before the window ended;
//   - one that started before P and fires at the end of the window was
//     already firing (a critical one is a standing critical alert);
//   - the episodes of the baseline window before P are its history, which
//     the alert-baseline rule reads to tell a flapping alert from a new one.
//
// The absence of ALERTS samples means "not firing" only where the ruler is
// known to have evaluated: the rule groups' last-evaluation timestamps must
// cover the whole range without a gap. Without that, alert_firing is not
// evaluated, naming why; never an empty, healthy history.

import (
	"context"
	"fmt"
	"math"
	"sort"
	"time"

	"github.com/reliant-labs/forge/internal/obsbackend/promread"
	"github.com/reliant-labs/forge/pkg/releasehealth"
)

// The rule-evaluation metrics, by the rulers that write them: Prometheus and
// Thanos Ruler, then Mimir/Cortex.
var (
	ruleLastEvalMetrics = []string{"prometheus_rule_group_last_evaluation_timestamp_seconds", "cortex_prometheus_rule_group_last_evaluation_timestamp_seconds"}
	ruleIntervalMetrics = []string{"prometheus_rule_group_interval_seconds", "cortex_prometheus_rule_group_interval_seconds"}
)

// defaultRuleInterval is a ruler's evaluation interval when it reports none.
const defaultRuleInterval = time.Minute

// alertHistory reads the alerts of the windows. alerts are the episodes the
// report judges (opened in the after window, or firing from before P to its
// end), history the baseline window's transitions. why, when set, says why
// alert state could not be judged.
func (p Prometheus) alertHistory(ctx context.Context, out *HealthResult, scope promread.Selector, win releasehealth.Windows, th releasehealth.Thresholds) (alerts []releasehealth.Alert, history []releasehealth.AlertEvent, why string, err error) {
	pAt, end := win.After.From, win.After.To
	from := win.Before.To.Add(-th.BaselineWindow)
	if win.Before.From.Before(from) {
		from = win.Before.From
	}
	if !end.After(from) {
		return nil, nil, "", nil
	}
	interval, err := p.ruleInterval(ctx, out, end.Sub(from), end)
	if err != nil {
		return nil, nil, "", err
	}
	histFrom := from.Add(-interval)
	if why, err := p.ruleCoverage(ctx, out, histFrom, end, interval); err != nil || why != "" {
		return nil, nil, why, err
	}
	q := metric("ALERTS", scope.With(promread.Eq("alertstate", "firing"))) + promread.Range(end.Sub(histFrom))
	out.Statements = append(out.Statements, Statement{Purpose: "firing alert samples", SQL: q, Params: map[string]string{"time": end.UTC().Format(time.RFC3339)}})
	mx, err := p.Client.Matrix(ctx, q, end)
	if err != nil {
		return nil, nil, "", p.readErr(err)
	}
	// Each alert's samples, by its identity: every label but alertstate and
	// the release version (one alert across a rollout is one alert).
	type instance struct {
		labels map[string]string
		at     []time.Time
	}
	instances := map[string]*instance{}
	var keys []string
	for _, s := range mx {
		labels := labelsOf(s.Metric)
		delete(labels, "__name__")
		delete(labels, "alertstate")
		delete(labels, p.versionLabel())
		k := identity(labels)
		in := instances[k]
		if in == nil {
			in = &instance{labels: labels}
			instances[k] = in
			keys = append(keys, k)
		}
		for _, v := range s.Values {
			in.at = append(in.at, v.Timestamp.Time().UTC())
		}
	}
	sort.Strings(keys)
	// Two samples further apart than this are two episodes.
	gap := interval*5/2 + time.Second
	for _, k := range keys {
		in := instances[k]
		sort.Slice(in.at, func(i, j int) bool { return in.at[i].Before(in.at[j]) })
		rule := in.labels["alertname"]
		opened := false
		for _, e := range episodes(in.at, gap) {
			alert := releasehealth.Alert{Rule: rule, Fingerprint: k, FiringAt: e.start, Labels: in.labels}
			switch {
			case !e.start.Before(pAt) && e.start.Before(end) && !opened:
				// Opened by the release; one per alert, the first.
				alerts, opened = append(alerts, alert), true
			case e.start.Before(pAt) && !e.end.Before(end.Add(-gap)):
				// Firing from before the promotion to the end of the window.
				alerts = append(alerts, alert)
			}
			if !e.start.Before(from) && e.start.Before(pAt) {
				history = append(history, releasehealth.AlertEvent{Rule: rule, Fingerprint: k, Labels: in.labels, Transition: releasehealth.TransitionFiring, At: e.start})
			}
			if resolved := e.end.Add(interval); e.end.Before(pAt.Add(-gap)) && !resolved.Before(from) && resolved.Before(pAt) {
				history = append(history, releasehealth.AlertEvent{Rule: rule, Fingerprint: k, Labels: in.labels, Transition: releasehealth.TransitionResolved, At: resolved})
			}
		}
	}
	if history == nil {
		history = []releasehealth.AlertEvent{} // read, and empty: no alert fired in the baseline window
	}
	return alerts, history, "", nil
}

// episode is one run of firing samples.
type episode struct{ start, end time.Time }

// episodes splits sorted sample times into runs no gap wider than gap
// separates.
func episodes(at []time.Time, gap time.Duration) []episode {
	var out []episode
	for _, t := range at {
		if n := len(out); n > 0 && t.Sub(out[n-1].end) <= gap {
			out[n-1].end = t
			continue
		}
		out = append(out, episode{start: t, end: t})
	}
	return out
}

// ruleInterval is the ruler's longest evaluation interval over the range,
// defaultRuleInterval when it reports none.
func (p Prometheus) ruleInterval(ctx context.Context, out *HealthResult, d time.Duration, at time.Time) (time.Duration, error) {
	for _, name := range ruleIntervalMetrics {
		rows, err := p.vector(ctx, out, "rule evaluation interval", fmt.Sprintf("max(max_over_time(%s%s))", metric(name, nil), promread.Range(d)), at)
		if err != nil {
			return 0, err
		}
		if len(rows) > 0 && rows[0].value > 0 {
			return time.Duration(rows[0].value * float64(time.Second)), nil
		}
	}
	return defaultRuleInterval, nil
}

// ruleCoverage says why the ruler's evaluations do not cover [from, to)
// ("" when they do): the last-evaluation timestamps every rule group reports,
// merged, must start by from and run to to with no gap wider than three
// intervals.
func (p Prometheus) ruleCoverage(ctx context.Context, out *HealthResult, from, to time.Time, interval time.Duration) (string, error) {
	tol := max(3*interval, 90*time.Second)
	for _, name := range ruleLastEvalMetrics {
		q := metric(name, nil) + promread.Range(to.Sub(from))
		out.Statements = append(out.Statements, Statement{Purpose: "rule evaluation history", SQL: q, Params: map[string]string{"time": to.UTC().Format(time.RFC3339)}})
		mx, err := p.Client.Matrix(ctx, q, to)
		if err != nil {
			return "", p.readErr(err)
		}
		var evals []float64
		for _, s := range mx {
			for _, v := range s.Values {
				if f := float64(v.Value); f > 0 && !math.IsNaN(f) {
					evals = append(evals, f)
				}
			}
		}
		if len(evals) == 0 {
			continue
		}
		sort.Float64s(evals)
		ts := func(f float64) time.Time { return time.Unix(0, int64(f*float64(time.Second))).UTC() }
		if first := ts(evals[0]); first.After(from.Add(tol)) {
			return fmt.Sprintf("the ruler's evaluation history starts %s, after the baseline window opens (%s): insufficient retention", first.Format(time.RFC3339), from.Format(time.RFC3339)), nil
		}
		if last := ts(evals[len(evals)-1]); last.Before(to.Add(-tol)) {
			return fmt.Sprintf("the ruler last evaluated %s, before the after window ends (%s)", last.Format(time.RFC3339), to.Format(time.RFC3339)), nil
		}
		for i := 1; i < len(evals); i++ {
			if a, b := ts(evals[i-1]), ts(evals[i]); b.Sub(a) > tol {
				return fmt.Sprintf("the ruler did not evaluate from %s to %s: a gap in the alert history", a.Format(time.RFC3339), b.Format(time.RFC3339)), nil
			}
		}
		return "", nil
	}
	return "no rule-evaluation history (prometheus_rule_group_last_evaluation_timestamp_seconds) in the prometheus source, so an absent alert cannot be told from an unevaluated one", nil
}
