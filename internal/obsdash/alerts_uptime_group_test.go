package obsdash

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/reliant-labs/forge/pkg/alerting"
	"github.com/reliant-labs/forge/pkg/release"
)

// groupedUptimeInput is an env with route checks on three backends, a url
// check with none, and the certificate hosts their URLs name.
func groupedUptimeInput() AlertInput {
	in := AlertInputOf(fixture())
	in.UptimeBackends = map[string]AlertUptimeBackend{}
	for _, c := range []string{"route-a", "route-b", "route-c", "route-d", "route-e"} {
		in.UptimeBackends[c] = AlertUptimeBackend{Backend: "app/api:8080", Host: "api.example.com"}
	}
	for _, c := range []string{"route-billing-x", "route-billing-y"} {
		in.UptimeBackends[c] = AlertUptimeBackend{Backend: "app/billing:8443", Host: "billing.example.com"}
	}
	for _, c := range []string{"route-web-a", "route-web-b"} {
		in.UptimeBackends[c] = AlertUptimeBackend{Backend: "app/web:80", Host: "web.example.com"}
	}
	for c := range in.UptimeBackends {
		in.UptimeChecks = append(in.UptimeChecks, c)
	}
	in.UptimeChecks = append(in.UptimeChecks, "status")
	sort.Strings(in.UptimeChecks)
	return in
}

var uptimeAlertNames = []string{"UptimeCheckFailing", "UptimeCheckDown", "CertificateExpiring", "CertificateExpiringSoon"}

func TestGroupedUptimeAlertSQLIsValid(t *testing.T) {
	r := rulesByAlert(t, groupedUptimeInput(), "prod", nil)
	for _, a := range uptimeAlertNames {
		if err := alerting.ValidateExpr(r[a].Expr); err != nil {
			t.Errorf("%s: the alert guard refuses its own expr: %v", a, err)
		}
		if err := alerting.ValidateAnnotations(r[a].Annotations); err != nil {
			t.Errorf("%s: %v", a, err)
		}
	}
}

// The rule names every check, and an expr over alerting.MaxExprBytes is
// refused at render: an env with hundreds of routes must still fit.
func TestUptimeAlertSQLFitsAnEnvWithHundredsOfRoutes(t *testing.T) {
	in := AlertInputOf(fixture())
	in.UptimeBackends = map[string]AlertUptimeBackend{}
	for i := range 250 {
		c := fmt.Sprintf("route-reliant-api-long-name-%03d", i)
		in.UptimeChecks = append(in.UptimeChecks, c)
		in.UptimeBackends[c] = AlertUptimeBackend{Backend: fmt.Sprintf("control-plane-prod/service-%d:8080", i%12), Host: fmt.Sprintf("host-%d.example.com", i%6)}
	}
	r := rulesByAlert(t, in, "prod", nil)
	for _, a := range uptimeAlertNames {
		if err := alerting.ValidateExpr(r[a].Expr); err != nil {
			t.Errorf("%s with 250 route checks (%d bytes): %v", a, len(r[a].Expr), err)
		}
	}
}

// probe is one check's outcome at a minute of a replay.
type probe int

const (
	up probe = iota
	down
	downInMaintenance
	none // the prober wrote nothing
)

// replay runs the uptime defaults on a real ClickHouse once per minute of a
// scripted outage, as the evaluator would, and returns each alert's distinct
// identities (its labels) in the order they first fired, with each one's last
// row and every summary it carried. An identity that stops firing and fires
// again is a second notification, and fails the test. Minute 0 is the replay's
// first evaluation; the script also gives the history before it. A sample
// lands 5 seconds before its evaluation.
type replayed struct {
	ids       map[string][]string
	last      map[string]map[string]any
	summaries map[string][]string
}

func replayUptime(t *testing.T, run func(string) string, by map[string]AlertRule, checks []string, history, ticks int, script func(check string, m int) probe, certDays func(check string) float64) replayed {
	t.Helper()
	out := replayed{ids: map[string][]string{}, last: map[string]map[string]any{}, summaries: map[string][]string{}}
	firedAt := map[string]int{}
	for tick := range ticks {
		run(`TRUNCATE TABLE otel_metrics_gauge`)
		var rows []string
		for _, c := range checks {
			for m := -history; m <= tick; m++ {
				p := script(c, m)
				if p == none {
					continue
				}
				status, errType, mark, v := "200", "", "", 1
				if p != up {
					status, errType, v = "503", "status", 0
				}
				if p == downInMaintenance {
					mark = "true"
				}
				at := fmt.Sprintf("now() - INTERVAL %d SECOND", (tick-m)*60+5)
				const row = "(map('deployment.environment.name','prod'), 'uptime-prober', '%s', %s, %s, %g)"
				attrs := fmt.Sprintf("map('check','%s','http.response.status_code','%s','error.type','%s','%s','%s')", c, status, errType, release.UptimeAttrMaintenance, mark)
				plain := fmt.Sprintf("map('check','%s')", c)
				rows = append(rows, fmt.Sprintf(row, release.UptimeMetricUp, attrs, at, float64(v)),
					fmt.Sprintf(row, release.UptimeMetricDuration, plain, at, 0.2),
					fmt.Sprintf(row, release.UptimeMetricCertExpiry, plain, at, certDays(c)*86400))
			}
		}
		run("INSERT INTO otel_metrics_gauge (ResourceAttributes, ServiceName, MetricName, Attributes, TimeUnix, Value) VALUES\n" + strings.Join(rows, ",\n"))
		for _, a := range uptimeAlertNames {
			seen := map[string]bool{}
			for _, line := range strings.Split(run(by[a].Expr), "\n") {
				if line == "" {
					continue
				}
				var row map[string]any
				if err := json.Unmarshal([]byte(line), &row); err != nil {
					t.Fatalf("%s: %v\n%s", a, err, line)
				}
				id := labelIdentity(row)
				if seen[id] {
					t.Errorf("minute %d: %s returned two rows labelled %s: the evaluator refuses that", tick, a, id)
				}
				seen[id] = true
				key := a + " " + id
				if !slices.Contains(out.ids[a], id) {
					out.ids[a] = append(out.ids[a], id)
				} else if firedAt[key] != tick-1 {
					t.Errorf("%s stopped firing at minute %d and fired again at %d", key, firedAt[key]+1, tick)
				}
				firedAt[key], out.last[key] = tick, row
				out.summaries[key] = append(out.summaries[key], whyOf(t, row).Summary)
			}
		}
	}
	return out
}

// TestUptimeAlertsPerBackendOnClickHouse replays outages minute by minute. An
// identity is a notification, so what each case pins is how often a person is
// paged, and for what.
//
// Set FORGE_ALERT_CLICKHOUSE as for TestUptimeAlertsOnClickHouse.
func TestUptimeAlertsPerBackendOnClickHouse(t *testing.T) {
	container := os.Getenv("FORGE_ALERT_CLICKHOUSE")
	if testing.Short() || container == "" {
		t.Skip("needs a ClickHouse container; set FORGE_ALERT_CLICKHOUSE=<container>")
	}
	run := func(sql string) string {
		t.Helper()
		cmd := exec.Command("docker", "exec", "-i", container, "clickhouse-client", "--password", "pw", "--multiquery", "--format", "JSONEachRow", "--output_format_json_quote_64bit_integers=0")
		cmd.Stdin = strings.NewReader(sql)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("clickhouse: %v\n%s\n--- sql ---\n%s", err, out, sql)
		}
		return strings.TrimSpace(string(out))
	}
	in := groupedUptimeInput()
	by := rulesByAlert(t, in, "prod", nil)
	far := func(string) float64 { return 80 }
	downFrom := func(start int) func(int) probe {
		return func(m int) probe {
			if m >= start {
				return down
			}
			return up
		}
	}
	const (
		api      = "backend=app/api:8080"
		apiWhole = "backend=app/api:8080 scope=backend"
		apiRoute = "backend=app/api:8080 scope=route"
	)
	expect := func(t *testing.T, r replayed, alert string, want ...string) {
		t.Helper()
		if got := r.ids[alert]; !slices.Equal(got, want) {
			t.Errorf("%s fired as\n  %s\nwant\n  %s", alert, strings.Join(got, "\n  "), strings.Join(want, "\n  "))
		}
	}
	summary := func(t *testing.T, r replayed, alert, id string) string {
		t.Helper()
		row := r.last[alert+" "+id]
		if row == nil {
			t.Fatalf("%s never fired as %s", alert, id)
		}
		return whyOf(t, row).Summary
	}

	t.Run("a staggered outage is one alert per level, from its start through its recovery", func(t *testing.T) {
		// The five routes of api start failing one probe apart and recover
		// one probe apart, in the same order.
		start := map[string]int{"route-a": 0, "route-b": 1, "route-c": 2, "route-d": 3, "route-e": 4}
		r := replayUptime(t, run, by, in.UptimeChecks, 5, 24, func(c string, m int) probe {
			if s, ok := start[c]; ok && m >= s && m < s+14 {
				return down
			}
			if c == "status" {
				return downFrom(0)(m)
			}
			return up
		}, far)
		expect(t, r, "UptimeCheckFailing", "check=status", api)
		expect(t, r, "UptimeCheckDown", "check=status", apiWhole)
		if w := whyOf(t, r.last["UptimeCheckDown "+apiWhole]); w.DedupeKey != "uptime_check/backend:app/api:8080/-" {
			t.Errorf("dedupe_key = %q", w.DedupeKey)
		}
		if w := whyOf(t, r.last["UptimeCheckDown check=status"]); w.DedupeKey != "uptime_check/status/-" || w.Summary != "" || firstFinding(w, "latency_seconds").Ref != "status" {
			t.Errorf("a url check's why changed: %+v", w)
		}
	})

	t.Run("a whole backend down names its checks and how many", func(t *testing.T) {
		r := replayUptime(t, run, by, in.UptimeChecks, 5, 12, func(c string, m int) probe {
			if in.UptimeBackends[c].Backend == "app/api:8080" {
				return downFrom(0)(m)
			}
			return up
		}, far)
		if got, want := summary(t, r, "UptimeCheckDown", apiWhole), "5 of 5 route checks of app/api:8080 are failing, the longest for 12 probes in a row: route-a, route-b, route-c and 2 more"; got != want {
			t.Errorf("summary = %q\nwant      %q", got, want)
		}
		refs := map[string]bool{}
		for _, f := range whyOf(t, r.last["UptimeCheckDown "+apiWhole]).Context.Findings {
			refs[f.Ref] = f.Code == "last_status" && strings.Contains(f.Message, "12 failed probes in a row")
		}
		if len(refs) != 5 || !refs["route-e"] {
			t.Errorf("findings = %v, want each failing check's last status", refs)
		}
	})

	t.Run("one broken route is named, and does not hide its backend going down", func(t *testing.T) {
		// route-c breaks at 0; route-d joins it at 14; everything fails
		// from 18.
		r := replayUptime(t, run, by, in.UptimeChecks, 5, 24, func(c string, m int) probe {
			if in.UptimeBackends[c].Backend != "app/api:8080" {
				return up
			}
			return downFrom(map[string]int{"route-c": 0, "route-d": 14}[c] + map[bool]int{true: 18}[c != "route-c" && c != "route-d"])(m)
		}, far)
		expect(t, r, "UptimeCheckFailing", api)
		// The second route is the same alert; the whole backend is another.
		expect(t, r, "UptimeCheckDown", apiRoute, apiWhole)
		if got := summary(t, r, "UptimeCheckFailing", api); got != "route-c has failed 9 probes in a row (1 of 5 route checks of app/api:8080)" {
			t.Errorf("the lone route's summary = %q", got)
		}
		if got, want := r.summaries["UptimeCheckDown "+apiRoute], "2 of 5 route checks of app/api:8080 are failing, the longest for 16 probes in a row: route-c, route-d"; !slices.Contains(got, want) {
			t.Errorf("the second broken route never reached the summary: %q, want %q among them", got, want)
		}
	})

	t.Run("a check probed rarely does not split a whole outage", func(t *testing.T) {
		// Every route of api fails from 0; route-e is probed every 10 minutes.
		r := replayUptime(t, run, by, in.UptimeChecks, 15, 14, func(c string, m int) probe {
			switch {
			case c == "route-e" && (m+100)%10 != 5:
				return none
			case in.UptimeBackends[c].Backend == "app/api:8080":
				return downFrom(0)(m)
			}
			return up
		}, far)
		expect(t, r, "UptimeCheckDown", apiWhole)
	})

	t.Run("a maintenance window silences exactly the checks it covers", func(t *testing.T) {
		// billing's window covers x alone and y is healthy; web's covers a
		// alone and b really fails; api's covers all five, and ends at 12
		// with route-e still failing.
		r := replayUptime(t, run, by, in.UptimeChecks, 5, 16, func(c string, m int) probe {
			switch {
			case m < 0, c == "route-billing-y", c == "status":
				return up
			case c == "route-billing-x", c == "route-web-a":
				return downInMaintenance
			case c == "route-web-b":
				return down
			case m < 12:
				return downInMaintenance
			case c == "route-e":
				return down
			}
			return up
		}, far)
		expect(t, r, "UptimeCheckFailing", "backend=app/web:80", api)
		expect(t, r, "UptimeCheckDown", "backend=app/web:80 scope=backend")
		if got := summary(t, r, "UptimeCheckDown", "backend=app/web:80 scope=backend"); got != "route-web-b has failed 16 probes in a row (1 of 1 route checks of app/web:80)" {
			t.Errorf("the uncovered route's summary = %q", got)
		}
		if got := summary(t, r, "UptimeCheckFailing", api); got != "route-e has failed 4 probes in a row (1 of 5 route checks of app/api:8080)" {
			t.Errorf("after the window, the run must start afresh: %q", got)
		}
	})

	t.Run("a check the prober stopped writing is not judged", func(t *testing.T) {
		// route-b failed 13 probes and then went unwritten 16 minutes ago;
		// route-a, still probed, has failed 3.
		r := replayUptime(t, run, by, []string{"route-a", "route-b"}, 28, 1, func(c string, m int) probe {
			switch {
			case c == "route-b" && m > -16:
				return none
			case c == "route-b" || m > -3:
				return down
			}
			return up
		}, far)
		expect(t, r, "UptimeCheckFailing", api)
		expect(t, r, "UptimeCheckDown")
		if got := summary(t, r, "UptimeCheckFailing", api); got != "route-a has failed 3 probes in a row (1 of 1 route checks of app/api:8080)" {
			t.Errorf("summary = %q, want the fresh check alone", got)
		}
	})

	t.Run("one certificate is one alert", func(t *testing.T) {
		r := replayUptime(t, run, by, in.UptimeChecks, 1, 1, func(string, int) probe { return up }, func(c string) float64 {
			switch {
			case in.UptimeBackends[c].Host == "api.example.com", c == "status":
				return 10
			case in.UptimeBackends[c].Host == "web.example.com":
				return 2
			}
			return 80
		})
		expect(t, r, "CertificateExpiring", "check=status", "host=api.example.com")
		expect(t, r, "CertificateExpiringSoon", "host=web.example.com")
		w := whyOf(t, r.last["CertificateExpiring host=api.example.com"])
		if w.DedupeKey != "certificate_expiring/host:api.example.com/-" || firstFinding(w, "tls_expiry_days").Value != 10 {
			t.Errorf("certificate why = %+v", w)
		}
	})

	t.Run("nothing fires while everything passes", func(t *testing.T) {
		r := replayUptime(t, run, by, in.UptimeChecks, 5, 1, func(string, int) probe { return up }, far)
		for _, a := range uptimeAlertNames {
			expect(t, r, a)
		}
	})
}

// labelIdentity is a row's label set as the evaluator builds it: every
// column but value and why, empty ones dropped.
func labelIdentity(row map[string]any) string {
	var parts []string
	for k, v := range row {
		if k == alerting.ValueColumn || k == alerting.WhyColumn {
			continue
		}
		if s := fmt.Sprint(v); s != "" {
			parts = append(parts, k+"="+s)
		}
	}
	sort.Strings(parts)
	return strings.Join(parts, " ")
}

func TestGoldenGroupedUptimeAlertSQL(t *testing.T) {
	rules, err := ResolveAlertDefaults(groupedUptimeInput(), "prod", nil)
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	for _, r := range rules {
		if r.ID != "uptime-check-failing" && r.ID != "certificate-expiring" {
			continue
		}
		b.WriteString("-- " + r.Alert + " (" + r.ID + ") severity=" + r.Labels["severity"] + " for=" + r.For + " interval=" + r.Interval + "\n")
		b.WriteString("-- summary: " + r.Annotations["summary"] + "\n")
		b.WriteString(r.Expr + "\n\n")
	}
	golden(t, "alert-defaults-uptime-grouped.sql", []byte(b.String()))
}
