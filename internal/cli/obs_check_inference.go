package cli

// `forge obs check`'s inference findings (pkg/releasehealth inference.go):
// an inference server's own Prometheus metrics (vLLM's, scraped by a
// forge.Telemetry), per service, before and after the promotion, read by
// this CLI from either backend through the metrics panel reader
// (obsquery.InferencePanel) and judged by releasehealth.WithInference. All
// six findings warn, and nothing about inference changes the verdict, unless
// the env's fail_on names one.
//
// The stored metric names are listed first (obsquery.InferenceNamePrefix),
// so the panel names only the aliases this env's vLLM version stores. With a
// release in the subject, the after window is read at that release's
// service.version; the before window is read whole. The KV-cache gauge is
// read as a line (obsquery.InferenceKVCachePanel) and averaged over its
// points: a reduced gauge is each pod's last scrape, not the window's
// average, and a hosted env's control plane validates every panel with the
// forge it pins, so the read uses no aggregation an older one refuses.

import (
	"context"
	"fmt"
	"io"
	"math"
	"slices"
	"time"

	"github.com/reliant-labs/forge/internal/obsbackend"
	"github.com/reliant-labs/forge/internal/obsout"
	"github.com/reliant-labs/forge/pkg/obsquery"
	"github.com/reliant-labs/forge/pkg/release"
	"github.com/reliant-labs/forge/pkg/releasehealth"
)

// readInferenceHealth reads the report's two windows' inference figures.
// note, when set, says why there are none.
func readInferenceHealth(ctx context.Context, b obsbackend.Backend, r releasehealth.Report) (out []releasehealth.InferenceHealth, note string) {
	span := releasehealth.Range{From: r.Before.From, To: r.After.To}
	if span.To.Sub(span.From) < time.Second {
		return []releasehealth.InferenceHealth{}, ""
	}
	list, err := b.MetricsList(ctx, obsbackend.MetricsListRequest{Narrow: obsbackend.Narrow{Range: obsbackend.Range{From: span.From, To: span.To}},
		NameContains: obsquery.InferenceNamePrefix, Limit: 200})
	if err != nil {
		return nil, fmt.Sprintf("%s the inference metrics could not be listed: %v", releasehealth.NotEvaluatedInference, err)
	}
	var stored []string
	for _, m := range list.Metrics {
		stored = append(stored, m.Name)
	}
	names := obsquery.ResolveInferenceMetrics(stored)
	if obsquery.InferencePanel(names, "") == nil {
		return []releasehealth.InferenceHealth{}, "" // no inference server reports here
	}
	var metrics []string
	for _, m := range obsquery.InferenceMetrics {
		if n, ok := names[m.SLI]; ok {
			metrics = append(metrics, n)
		}
	}
	read := func(w releasehealth.Range, version string) (map[string]releasehealth.InferenceWindow, error) {
		if w.To.Sub(w.From) < time.Second {
			return nil, nil
		}
		narrow := obsbackend.Narrow{Range: obsbackend.Range{From: w.From, To: w.To}}
		res, err := b.MetricsQuery(ctx, obsbackend.MetricsQueryRequest{Narrow: narrow, Panel: *obsquery.InferencePanel(names, version)})
		if err != nil {
			return nil, err
		}
		var kv []obsbackend.MetricSeries
		if p := obsquery.InferenceKVCachePanel(names, version); p != nil {
			line, err := b.MetricsQuery(ctx, obsbackend.MetricsQueryRequest{Narrow: narrow, Panel: *p, StepSeconds: obsquery.InferenceKVCacheStepSeconds})
			if err != nil {
				return nil, err
			}
			kv = line.Series
		}
		return inferenceWindows(res.Series, kv), nil
	}
	before, err := read(r.Before, "")
	if err == nil {
		var after map[string]releasehealth.InferenceWindow
		if after, err = read(r.After, r.Subject.Release); err == nil {
			return joinInferenceHealth(before, after, r.Subject.Release, metrics), ""
		}
	}
	return nil, fmt.Sprintf("%s the inference metrics could not be read: %v", releasehealth.NotEvaluatedInference, err)
}

// inferenceWindows folds InferencePanel's reduced series and
// InferenceKVCachePanel's line (kv) into each service's window: the p95s in
// milliseconds, the counts rounded, tokens per second of request time, the
// KV-cache usage averaged over the line's non-null points.
func inferenceWindows(series, kv []obsbackend.MetricSeries) map[string]releasehealth.InferenceWindow {
	vals := map[string]map[string]float64{}
	for _, s := range series {
		svc := s.Labels["service.name"]
		if svc == "" || s.Reduced == nil || math.IsNaN(*s.Reduced) || math.IsInf(*s.Reduced, 0) {
			continue
		}
		if vals[svc] == nil {
			vals[svc] = map[string]float64{}
		}
		vals[svc][s.Label] = *s.Reduced
	}
	for _, s := range kv {
		svc := s.Labels["service.name"]
		var pts []float64
		for _, p := range s.Points {
			if !p.Null && !math.IsNaN(p.Value) && !math.IsInf(p.Value, 0) {
				pts = append(pts, p.Value)
			}
		}
		if avg, ok := obsquery.InferenceWindowAverage(pts); svc != "" && ok {
			if vals[svc] == nil {
				vals[svc] = map[string]float64{}
			}
			vals[svc][obsquery.InferenceSeriesKVCache] = avg
		}
	}
	out := map[string]releasehealth.InferenceWindow{}
	for svc, v := range vals {
		w := releasehealth.InferenceWindow{
			Requests:  int64(math.Round(v[obsquery.InferenceSeriesRequests])),
			Finished:  int64(math.Round(v[obsquery.InferenceSeriesFinished])),
			Errors:    int64(math.Round(v[obsquery.InferenceSeriesErrors])),
			TTFTP95Ms: v[obsquery.InferenceSeriesTTFTP95] * 1000,
			ITLP95Ms:  v[obsquery.InferenceSeriesITLP95] * 1000,
			E2EP95Ms:  v[obsquery.InferenceSeriesE2EP95] * 1000,
		}
		if busy := v[obsquery.InferenceSeriesE2EAvg] * v[obsquery.InferenceSeriesRequests]; busy > 0 {
			w.TokensPerSecond = v[obsquery.InferenceSeriesGenTokens] / busy
		}
		if u, ok := v[obsquery.InferenceSeriesKVCache]; ok {
			w.KVCacheUsage = &u
		}
		has := func(labels ...string) bool {
			for _, label := range labels {
				if _, ok := v[label]; !ok {
					return false
				}
			}
			return true
		}
		w.Present = map[string]bool{
			release.HealthInferenceTTFT:       has(obsquery.InferenceSeriesTTFTP95),
			release.HealthInferenceITL:        has(obsquery.InferenceSeriesITLP95),
			release.HealthInferenceLatency:    has(obsquery.InferenceSeriesE2EP95),
			release.HealthInferenceErrorRate:  has(obsquery.InferenceSeriesFinished, obsquery.InferenceSeriesErrors),
			release.HealthInferenceThroughput: has(obsquery.InferenceSeriesGenTokens, obsquery.InferenceSeriesE2EAvg, obsquery.InferenceSeriesRequests) && v[obsquery.InferenceSeriesE2EAvg] > 0,
			release.HealthInferenceKVCache:    has(obsquery.InferenceSeriesKVCache),
		}
		out[svc] = w
	}
	return out
}

// joinInferenceHealth pairs each service's windows, ordered by service.
func joinInferenceHealth(before, after map[string]releasehealth.InferenceWindow, afterVersion string, metrics []string) []releasehealth.InferenceHealth {
	var svcs []string
	for s := range before {
		svcs = append(svcs, s)
	}
	for s := range after {
		if _, ok := before[s]; !ok {
			svcs = append(svcs, s)
		}
	}
	slices.Sort(svcs)
	out := make([]releasehealth.InferenceHealth, 0, len(svcs))
	for _, s := range svcs {
		h := releasehealth.InferenceHealth{Service: s, Before: before[s], Metrics: metrics}
		if a, ok := after[s]; ok {
			h.After, h.AfterVersion = a, afterVersion
		}
		out = append(out, h)
	}
	return out
}

// checkInference applies the inference rule to a check's report.
type checkInference struct {
	b obsbackend.Backend
}

// apply judges the report's inference figures. overrides are the request's
// --threshold pairs. When they cannot be read, a report that carries them
// (a control plane that judges them) is held to the request's thresholds.
func (c *checkInference) apply(ctx context.Context, r releasehealth.Report, overrides map[string]string) releasehealth.Report {
	hs, note := readInferenceHealth(ctx, c.b, r)
	if hs == nil && len(r.Inference) > 0 {
		return releasehealth.WithInference(r, nil, "", overrides)
	}
	if hs == nil {
		hs = []releasehealth.InferenceHealth{}
	}
	return releasehealth.WithInference(r, hs, note, overrides)
}

// writeInferenceText is the inference table of `forge obs check`'s text
// output: each service's requests, error rate, TTFT, ITL and e2e p95s,
// tokens per second and KV-cache usage, before -> after.
func writeInferenceText(w io.Writer, hs []releasehealth.InferenceHealth) {
	kv := func(u *float64) string {
		if u == nil {
			return "-"
		}
		return fmt.Sprintf("%.0f%%", *u*100)
	}
	rows := make([][]string, len(hs))
	for i, h := range hs {
		b, a := h.Before, h.After
		rows[i] = []string{h.Service,
			fmt.Sprintf("%d -> %d", b.Requests, a.Requests),
			fmt.Sprintf("%.1f%% -> %.1f%%", b.ErrorRate()*100, a.ErrorRate()*100),
			fmt.Sprintf("%.0fms -> %.0fms", b.TTFTP95Ms, a.TTFTP95Ms),
			fmt.Sprintf("%.0fms -> %.0fms", b.ITLP95Ms, a.ITLP95Ms),
			fmt.Sprintf("%.0fms -> %.0fms", b.E2EP95Ms, a.E2EP95Ms),
			fmt.Sprintf("%.1f -> %.1f", b.TokensPerSecond, a.TokensPerSecond),
			kv(b.KVCacheUsage) + " -> " + kv(a.KVCacheUsage)}
	}
	fmt.Fprintln(w)
	obsout.Table(w, []string{"INFERENCE SERVICE", "REQUESTS", "ERRORS", "TTFT P95", "ITL P95", "E2E P95", "TOKENS/S", "KV CACHE"}, rows, 40)
}
