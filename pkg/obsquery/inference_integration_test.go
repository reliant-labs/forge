//go:build integration

package obsquery_test

import (
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/reliant-labs/forge/pkg/obsquery"
)

// TestInferenceKVCacheIsAWindowAverage: the KV-cache usage the inference rule
// judges is the gauge's average over the window, every scrape weighed alike,
// not each pod's last scrape. Two pods of the judged release run their cache
// near full all window (0.95 and 0.85) and idle at their last scrape (0); the
// window average is 0.9 over 119 of 120 scrapes. The reduced table read the
// rule used before reads 0.
//
//	go test -tags integration -run TestInferenceKVCacheIsAWindowAverage ./pkg/obsquery/
func TestInferenceKVCacheIsAWindowAverage(t *testing.T) {
	c := startClickHouse(t)
	chExec(t, c, strings.Split(metricTables, ";\n")...)
	const name, scrapes, every = "vllm:kv_cache_usage_perc", 120, 15
	from := base
	to := from.Add(scrapes * every * time.Second)
	for pod, level := range map[string]float64{"a": 0.95, "b": 0.85} {
		chExec(t, c, fmt.Sprintf(`INSERT INTO otel_metrics_gauge SELECT map('service.name','llm','service.version','v2','k8s.pod.name','%s'), 'llm', '%s', '1', map('engine','0'), %s, %s + number*%d, if(number = %d, 0, %f) FROM numbers(%d)`,
			pod, name, ts(from.Add(-time.Hour)), ts(from), every, scrapes-1, level, scrapes))
	}
	// Another release's pod, saturated: the version predicate keeps it out.
	chExec(t, c, fmt.Sprintf(`INSERT INTO otel_metrics_gauge SELECT map('service.name','llm','service.version','v1','k8s.pod.name','old'), 'llm', '%s', '1', map('engine','0'), %s, %s + number*%d, 1 FROM numbers(%d)`,
		name, ts(from.Add(-time.Hour)), ts(from), every, scrapes))
	names := map[obsquery.InferenceSLI]string{obsquery.InferenceKVCache: name}

	res := eval(t, c, scope(from, to), *obsquery.InferenceKVCachePanel(names, "v2"), obsquery.EvalOptions{StepSeconds: obsquery.InferenceKVCacheStepSeconds})
	if len(res.Series) != 1 || res.Series[0].Labels["service.name"] != "llm" {
		t.Fatalf("series: %+v", res.Series)
	}
	if res.StepSeconds != every {
		t.Errorf("step %ds, want the export interval %ds", res.StepSeconds, every)
	}
	var vals []float64
	for _, p := range res.Series[0].Points {
		if !p.Null {
			vals = append(vals, p.Value)
		}
	}
	avg, ok := obsquery.InferenceWindowAverage(vals)
	if want := 0.9 * (scrapes - 1) / scrapes; !ok || math.Abs(avg-want) > 1e-9 {
		t.Errorf("window average %v (%d points), want %v", avg, len(vals), want)
	}

	// What a reduced gauge reads: each pod's last scrape, averaged.
	table := obsquery.Panel{ID: "t", Kind: "table", Signal: "metrics", GroupBy: []string{"service.name"},
		Where:  []obsquery.PanelPredicate{{Field: "resource.attr.service.version", Op: "eq", Value: "v2"}},
		Series: []obsquery.PanelSeries{{Label: "kv", Agg: "avg", Field: name, MetricType: "gauge"}}}
	if r := eval(t, c, scope(from, to), table, obsquery.EvalOptions{}); len(r.Series) != 1 || r.Series[0].Reduced == nil || *r.Series[0].Reduced != 0 {
		t.Errorf("the reduced read this test guards against: %+v", r.Series)
	}
}
