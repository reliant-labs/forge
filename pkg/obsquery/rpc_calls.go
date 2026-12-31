package obsquery

// Whether anything still calls an rpc (`forge obs removed-rpcs`).
//
// The answer gates the rpc's removal, so it must not miss a rare caller. The
// calls are counted from the rpc.server.calls metric, which every call a forge
// server receives adds to: spans are tail-sampled, so one weekly call has most
// likely left none. Spans only add who called (the CLIENT span of the calling
// service, and the release handshake on the SERVER span) and calls the metric
// missed.
//
// No calls is evidence only while the server's telemetry was arriving, so
// RPCCoverageSQL reads how many hours of the window each service exported a
// metric in. go.goroutine.count is exported every minute a forge process runs,
// called or not: a quiet server is told from a silent one by it.
//
// The statements are sql panels with only the scope parameters, as slo.go's.

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// RPCCallsSQL counts the calls to every rpc of the proto services (fully
// qualified, "todo.v1.TodoService") in the range, per service.name that served
// them. Rows: service, procedure ("/todo.v1.TodoService/Get"), calls, last_call
// (Unix seconds, 0 when calls is 0).
//
// Read ten export intervals before the window for a cumulative baseline.
// Without one, an old process's first positive snapshot near the boundary is
// ambiguous, not zero. Later appearances are conservatively counted (including
// counters resuming after a gap). A negative result marks an ambiguous baseline;
// ParseRPCCalls rejects it so consumers cannot mistake it for no calls.
func RPCCallsSQL(rpcServices []string) (string, error) {
	if len(rpcServices) == 0 {
		return "", invalid("an rpc call count needs at least one proto service")
	}
	return `WITH series AS (
    SELECT ServiceName AS service, Attributes['procedure'] AS procedure,
           arraySort(x -> x.1, groupArray((TimeUnix, Value, StartTimeUnix))) AS pts,
           any(AggregationTemporality) AS temporality
    FROM otel_metrics_sum
    WHERE MetricName = 'rpc.server.calls'
      AND splitByChar('/', Attributes['procedure'])[2] IN ` + sqlStrings(rpcServices) + `
      AND TimeUnix >= subtractMinutes({from:DateTime64(9)}, 10) AND TimeUnix <= {to:DateTime64(9)}
      AND ` + sloEnvScope + `
    GROUP BY ServiceName, ResourceAttributes, Attributes
), steps AS (
    SELECT service, procedure,
           arrayMap(p -> toFloat64(toUnixTimestamp(p.1)), pts) AS ts,
           arrayMap(p -> p.2, pts) AS vs,
           arrayMap((v, d, i) -> multiIf(
               pts[i].1 < {from:DateTime64(9)}, 0.,
               temporality = 1, v,
               i > 1, if(d < 0, v, d),
               pts[1].1 > addMinutes({from:DateTime64(9)}, 10) OR (pts[1].3 >= {from:DateTime64(9)} AND pts[1].3 <= pts[1].1), v,
               v > 0, -1.,
               0.), vs, arrayDifference(vs), arrayEnumerate(vs)) AS inc
    FROM series
)
SELECT service, procedure, if(min(arrayMin(inc)) < 0, -1., sum(arraySum(inc))) AS calls,
       max(arrayMax(arrayMap((t, n) -> if(n > 0, t, 0.), ts, inc))) AS last_call
FROM steps
GROUP BY service, procedure
ORDER BY calls DESC, service, procedure`, nil
}

// RPCCalls is one row of RPCCallsSQL.
type RPCCalls struct {
	Service, Procedure string
	Calls              float64
	// LastCall is when the count last grew; zero when Calls is 0.
	LastCall time.Time
}

// ParseRPCCalls reads RPCCallsSQL's rows.
func ParseRPCCalls(rows Rows) ([]RPCCalls, error) {
	defer rows.Close()
	var out []RPCCalls
	for rows.Next() {
		var c RPCCalls
		var last float64
		if err := rows.Scan(&c.Service, &c.Procedure, &c.Calls, &last); err != nil {
			return nil, err
		}
		if c.Calls < 0 {
			return nil, fmt.Errorf("%s %s: first cumulative snapshot has no pre-window baseline; cannot establish calls in the window", c.Service, c.Procedure)
		}
		c.LastCall = unixSeconds(last)
		out = append(out, c)
	}
	return out, rows.Err()
}

// RPCCoverageSQL is how much of the range each service's metrics cover. Rows:
// service, hours (the clock hours it exported in), rpc_samples (its
// rpc.server.calls points; 0 for a service that serves no rpc), first_seen and
// last_seen (Unix seconds).
func RPCCoverageSQL() string {
	return `SELECT ServiceName AS service,
       toFloat64(uniqExact(toStartOfHour(TimeUnix))) AS hours,
       toFloat64(countIf(MetricName = 'rpc.server.calls')) AS rpc_samples,
       toFloat64(toUnixTimestamp(min(TimeUnix))) AS first_seen,
       toFloat64(toUnixTimestamp(max(TimeUnix))) AS last_seen
FROM otel_metrics_sum
WHERE MetricName IN ('rpc.server.calls', 'go.goroutine.count')
  AND TimeUnix >= {from:DateTime64(9)} AND TimeUnix <= {to:DateTime64(9)}
  AND ` + sloEnvScope + `
GROUP BY service
ORDER BY service`
}

// RPCCoverage is one row of RPCCoverageSQL.
type RPCCoverage struct {
	Service             string
	Hours, RPCSamples   float64
	FirstSeen, LastSeen time.Time
}

// ParseRPCCoverage reads RPCCoverageSQL's rows.
func ParseRPCCoverage(rows Rows) ([]RPCCoverage, error) {
	defer rows.Close()
	var out []RPCCoverage
	for rows.Next() {
		var c RPCCoverage
		var first, last float64
		if err := rows.Scan(&c.Service, &c.Hours, &c.RPCSamples, &first, &last); err != nil {
			return nil, err
		}
		c.FirstSeen, c.LastSeen = unixSeconds(first), unixSeconds(last)
		out = append(out, c)
	}
	return out, rows.Err()
}

// The two ends of a call a span records: RPCCaller.Side.
const (
	// RPCSideServer: the serving service's span; Release is the release its
	// caller loaded (forge.client_release).
	RPCSideServer = "server"
	// RPCSideClient: the calling service's span; Release is its own.
	RPCSideClient = "client"
)

// RPCCallersLimit is the most rows RPCCallersSQL returns, busiest first.
const RPCCallersLimit = 500

// RPCCallersSQL reads the spans of the named rpcs ("todo.v1.TodoService/Get"),
// both ends of each call. Rows: service, name, side (RPCSide*), release (""
// when the span names none), calls (weighted for tail sampling).
func RPCCallersSQL(names []string) (string, error) {
	if len(names) == 0 {
		return "", invalid("an rpc's callers need at least one rpc")
	}
	return `SELECT service, name, side, release, sum(weight) AS calls
FROM (
    SELECT ServiceName AS service, SpanName AS name,
           if(` + spanServerExpr + `, '` + RPCSideServer + `', '` + RPCSideClient + `') AS side,
           multiIf(side = '` + RPCSideServer + `', SpanAttributes['forge.client_release'],
                   SpanAttributes['forge.release'] != '', SpanAttributes['forge.release'],
                   ResourceAttributes['service.version']) AS release,
           ` + spanWeightExpr + ` AS weight
    FROM otel_traces
    WHERE SpanName IN ` + sqlStrings(names) + `
      AND (` + spanServerExpr + ` OR SpanKind IN ('Client', 'SPAN_KIND_CLIENT'))
      AND Timestamp >= {from:DateTime64(9)} AND Timestamp <= {to:DateTime64(9)}
      AND ` + sloEnvScope + `
)
GROUP BY service, name, side, release
ORDER BY calls DESC, service, name, side, release
LIMIT ` + strconv.Itoa(RPCCallersLimit), nil
}

// RPCCaller is one row of RPCCallersSQL.
type RPCCaller struct {
	Service, Name, Side, Release string
	Calls                        float64
}

// ParseRPCCallers reads RPCCallersSQL's rows.
func ParseRPCCallers(rows Rows) ([]RPCCaller, error) {
	defer rows.Close()
	var out []RPCCaller
	for rows.Next() {
		var c RPCCaller
		if err := rows.Scan(&c.Service, &c.Name, &c.Side, &c.Release, &c.Calls); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// RPCOfProcedure is the op name of a procedure: without its leading slash.
func RPCOfProcedure(procedure string) string { return strings.TrimPrefix(procedure, "/") }

func unixSeconds(s float64) time.Time {
	if s <= 0 {
		return time.Time{}
	}
	return time.Unix(int64(s), 0).UTC()
}
