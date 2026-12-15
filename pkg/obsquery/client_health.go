package obsquery

// Release health of a mobile app (forge.ClientApp), per build.
//
// An app is not judged by requests (it serves none) but by how many of its
// sessions, and of its users, ended in a crash: the crash-free rates a store
// console reports, here per build of the app. Two sources answer it, and both
// statements are sql panels over the exporter's tables with only the scope
// parameters ({from}, {to}, {env_ids}, {envs}, {services}), so the local
// ClickStack and the control plane's QueryPanel run them unchanged:
//
//   - ClientBuildsSQL counts SESSIONS from the app's own telemetry: every log
//     record and span carrying session.id (the OpenTelemetry Android agent
//     stamps it on everything; opentelemetry-swift's Sessions instrumentation
//     does too, and its KSCrash crash event carries the session it crashed
//     in), and a session is crashed when one of its log records is a crash
//     (ClientCrashSQL). Users are app.installation.id, else user.id.
//   - ClientExitsSQL counts EXITS: MetricKit's daily payloads (iOS, the
//     MXMetricPayload span opentelemetry-swift's MetricKitInstrumentation
//     writes), pre-aggregated per device and day, and Android's
//     ApplicationExitInfo records (app.exit), one per process exit. Neither
//     needs a session or user identity, and together they report a build's
//     crash-free exits.
//
// A build is app.build (the resource attribute: CFBundleVersion, versionCode),
// else service.version. Symbolication is not part of this: a crash counts
// whatever its stack.

import (
	"fmt"
	"sort"
	"strings"
	"time"
)

// Resource and record attributes the client statements read.
const (
	// ResourceKeyAppBuild is the build an app's telemetry comes from: iOS's
	// CFBundleVersion, Android's versionCode. Unset, the build is the
	// service.version.
	ResourceKeyAppBuild = "app.build"
	// AttrKeySessionID is the OpenTelemetry session id (semantic conventions
	// session.id), on a record or span, or on the resource.
	AttrKeySessionID = "session.id"
	// AttrKeyInstallationID is the semantic conventions' per-install id
	// (app.installation.id): a user, for an app that signs nobody in.
	AttrKeyInstallationID = "app.installation.id"
)

// ClientBuildSQL is the build a record of otel_logs or otel_traces belongs to.
const ClientBuildSQL = `if(ResourceAttributes['` + ResourceKeyAppBuild + `'] != '', ResourceAttributes['` + ResourceKeyAppBuild + `'], ResourceAttributes['service.version'])`

// ClientCrashSQL selects a crash among an app's log records: a FATAL record, a
// record of unspecified severity carrying exception.type (sqlCrash: how the
// OpenTelemetry Android agent and Swift's MetricKit and KSCrash
// instrumentations emit one), or the crash events by name (Android's app.crash,
// Swift's device.crash), whatever severity they were given.
const ClientCrashSQL = `(SeverityNumber >= 21 OR ` + sqlCrash + ` OR EventName IN ('app.crash', 'device.crash') OR LogAttributes['event.name'] IN ('app.crash', 'device.crash'))`

// clientEnvScope keeps the env's records: by reliant.env.id on Reliant Cloud
// (the gateway stamps it), by deployment.environment.name on a local stack,
// whose rows carry no id ({env_ids} holds the empty one, {envs} the name).
const clientEnvScope = `(empty({env_ids:Array(String)}) OR has({env_ids:Array(String)}, ResourceAttributes['reliant.env.id']))
    AND (ResourceAttributes['reliant.env.id'] != '' OR empty({envs:Array(String)}) OR has({envs:Array(String)}, ResourceAttributes['deployment.environment.name']))`

// clientWhere is the range, env and service scope of a client statement over
// a table whose time column is ts.
func clientWhere(ts string) string {
	return ts + ` >= {from:DateTime64(9)} AND ` + ts + ` < {to:DateTime64(9)}
    AND ` + clientEnvScope + `
    AND (empty({services:Array(String)}) OR has({services:Array(String)}, ServiceName))`
}

// ClientBuildsColumns names ClientBuildsSQL's select list, in order.
var ClientBuildsColumns = []string{"build", "version", "sessions", "crashed_sessions", "users", "crashed_users", "crashes", "errors", "first_seen", "last_seen"}

// ClientBuildsSQL is one row per build of the services in scope (the app),
// newest first by first sighting: its sessions and the crashed ones, its users
// and the crashed ones, its crash and error records, and when it was first and
// last seen. A crash with no session id is a crash, not a session.
func ClientBuildsSQL() string {
	// The session and the user, from the record's attributes (attrs) or its
	// resource.
	session := func(attrs string) string {
		return fmt.Sprintf("if(%[1]s['%[2]s'] != '', %[1]s['%[2]s'], ResourceAttributes['%[2]s'])", attrs, AttrKeySessionID)
	}
	user := func(attrs string) string {
		return fmt.Sprintf("multiIf(%[1]s['%[2]s'] != '', %[1]s['%[2]s'], ResourceAttributes['%[2]s'] != '', ResourceAttributes['%[2]s'], %[1]s['user.id'] != '', %[1]s['user.id'], ResourceAttributes['user.id'])", attrs, AttrKeyInstallationID)
	}
	return `WITH recs AS (
  SELECT ` + ClientBuildSQL + ` AS build, ResourceAttributes['service.version'] AS version,
         ` + session("LogAttributes") + ` AS session, ` + user("LogAttributes") + ` AS user,
         ` + ClientCrashSQL + ` AS crash, SeverityNumber >= 17 AND NOT ` + ClientCrashSQL + ` AND NOT ` + sqlAppExit + ` AS error, Timestamp AS ts
  FROM otel_logs
  WHERE ` + clientWhere("Timestamp") + `
  UNION ALL
  SELECT ` + ClientBuildSQL + ` AS build, ResourceAttributes['service.version'] AS version,
         ` + session("SpanAttributes") + ` AS session, ` + user("SpanAttributes") + ` AS user,
         false AS crash, false AS error, Timestamp AS ts
  FROM otel_traces
  WHERE ` + clientWhere("Timestamp") + ` AND SpanName != 'MXMetricPayload'
)
SELECT build, argMax(version, ts) AS version,
       uniqExactIf(session, session != '') AS sessions,
       uniqExactIf(session, session != '' AND crash) AS crashed_sessions,
       uniqExactIf(user, user != '') AS users,
       uniqExactIf(user, user != '' AND crash) AS crashed_users,
       countIf(crash) AS crashes,
       countIf(error) AS errors,
       min(ts) AS first_seen, max(ts) AS last_seen
FROM recs
WHERE build != ''
GROUP BY build
ORDER BY first_seen DESC, build DESC`
}

// MetricKit's exit counts (MXAppExitMetric) as MetricKitInstrumentation names
// them, foreground and background. Two keys carry a '-' where the rest carry a
// '_' (opentelemetry-swift 2.x and 3.0): they are read as written.
var (
	// metricKitCrashExits are the exits that are the app's own failure: a
	// crash (bad access, illegal instruction, any other abnormal exit) or a
	// watchdog kill (a hang at launch or in a transition).
	metricKitCrashExits = []string{
		"foreground.abnormal_exit_count", "foreground.app_watchdog_exit_count", "foreground.bad_access_exit_count", "foreground.illegal_instruction_exit_count",
		"background.abnormal_exit_count", "background.app_watchdog_exit_count", "background.bad_access-exit_count", "background.illegal_instruction_exit_count",
	}
	// metricKitOtherExits are every other exit: normal ones, and the
	// system's own terminations (memory pressure, resource limits, a locked
	// file, a background task timeout), which are not crashes.
	metricKitOtherExits = []string{
		"foreground.normal_app_exit_count", "foreground.memory_resource_limit_exit-count",
		"background.normal_app_exit_count", "background.memory_pressure_exit_count", "background.cpu_resource_limit_exit_count",
		"background.memory_resource_limit_exit_count", "background.suspended_with_locked_file_exit_count", "background.background_task_assertion_timeout_exit_count",
	}
)

func metricKitSum(keys []string) string {
	s := ""
	for i, k := range keys {
		if i > 0 {
			s += " + "
		}
		s += "toFloat64OrZero(SpanAttributes['metrickit.app_exit." + k + "'])"
	}
	return "(" + s + ")"
}

// ClientExitsColumns names ClientExitsSQL's select list, in order.
var ClientExitsColumns = []string{"build", "version", "exits", "crash_exits", "payloads"}

// Android's ApplicationExitInfo, as the app logs it (the instrument/android
// skill): one record per exit of the app's process, read at the next launch,
// with event name app.exit and the reason in app.exit.reason, by name (the
// REASON_ constant's suffix, lower case) or by number. The process that
// exited may have run an older build than the one that reports it, so the
// record names it in app.exit.build (from setProcessStateSummary), and the
// reporting build stands in when it does not.
const (
	// EventAppExit is the event name of an ApplicationExitInfo record.
	EventAppExit = "app.exit"
	// AttrKeyAppExitReason is its reason.
	AttrKeyAppExitReason = "app.exit.reason"
	// AttrKeyAppExitBuild is the build of the process that exited.
	AttrKeyAppExitBuild = "app.exit.build"
)

// androidCrashExitReasons are the ApplicationExitInfo reasons that are the
// app's own failure: a Java crash (REASON_CRASH, 4), a native crash
// (REASON_CRASH_NATIVE, 5), an ANR (REASON_ANR, 6) and a failed start
// (REASON_INITIALIZATION_FAILURE, 7). Every other reason (the user, the
// system reclaiming memory, an update, a permission change) is an exit, not
// a crash.
var androidCrashExitReasons = []string{"crash", "crash_native", "anr", "initialization_failure", "4", "5", "6", "7"}

// sqlAppExit selects an ApplicationExitInfo record: an exit of an earlier
// process, counted among the exits and never as an error of the build that
// reports it.
const sqlAppExit = `(EventName = '` + EventAppExit + `' OR LogAttributes['event.name'] = '` + EventAppExit + `')`

func sqlStringList(vals []string) string {
	q := make([]string, len(vals))
	for i, v := range vals {
		q[i] = "'" + v + "'"
	}
	return strings.Join(q, ", ")
}

// ClientExitsSQL is one row per build of the app's process exits, from both
// platforms' own exit accounting:
//
//   - iOS: MetricKit's daily payloads, pre-aggregated per device and day (the
//     MXMetricPayload span); payloads counts them. The build is the payload's
//     own metadata (app_build_version, else latest_application_version), not
//     the resource's: a payload describes the previous day and may arrive
//     after an update.
//   - Android: one ApplicationExitInfo record per exit (EventAppExit), by
//     app.exit.build, else the reporting build.
//
// exits and crash_exits sum both; an app is one platform, and a React Native
// app reporting from both counts the exits of both.
func ClientExitsSQL() string {
	reason := "lower(LogAttributes['" + AttrKeyAppExitReason + "'])"
	return `SELECT build, any(version) AS version, sum(exits) AS exits, sum(crash_exits) AS crash_exits, sum(payloads) AS payloads
FROM (
  SELECT if(SpanAttributes['metrickit.metadata.app_build_version'] != '', SpanAttributes['metrickit.metadata.app_build_version'], SpanAttributes['metrickit.latest_application_version']) AS build,
         SpanAttributes['metrickit.latest_application_version'] AS version,
         ` + metricKitSum(metricKitCrashExits) + ` + ` + metricKitSum(metricKitOtherExits) + ` AS exits,
         ` + metricKitSum(metricKitCrashExits) + ` AS crash_exits,
         toUInt64(1) AS payloads
  FROM otel_traces
  WHERE ` + clientWhere("Timestamp") + ` AND SpanName = 'MXMetricPayload'
  UNION ALL
  SELECT if(LogAttributes['` + AttrKeyAppExitBuild + `'] != '', LogAttributes['` + AttrKeyAppExitBuild + `'], ` + ClientBuildSQL + `) AS build,
         ResourceAttributes['service.version'] AS version,
         toFloat64(1) AS exits,
         toFloat64(` + reason + ` IN (` + sqlStringList(androidCrashExitReasons) + `)) AS crash_exits,
         toUInt64(0) AS payloads
  FROM otel_logs
  WHERE ` + clientWhere("Timestamp") + ` AND ` + sqlAppExit + `
)
GROUP BY build
HAVING build != ''
ORDER BY build DESC`
}

// ClientBuild is one build's row of ClientBuildsSQL, with ClientExitsSQL's
// figures for it when MetricKit reported any.
type ClientBuild struct {
	Build           string    `json:"build"`
	Version         string    `json:"version"`
	Sessions        uint64    `json:"sessions"`
	CrashedSessions uint64    `json:"crashed_sessions"`
	Users           uint64    `json:"users"`
	CrashedUsers    uint64    `json:"crashed_users"`
	Crashes         uint64    `json:"crashes"`
	Errors          uint64    `json:"errors"`
	FirstSeen       time.Time `json:"first_seen"`
	LastSeen        time.Time `json:"last_seen"`
	// Exits and CrashExits are the build's process exits and the crashes
	// among them: MetricKit's (iOS), summed over Payloads device-days, and
	// ApplicationExitInfo's (Android); zero when neither reported any.
	Exits      float64 `json:"exits,omitempty"`
	CrashExits float64 `json:"crash_exits,omitempty"`
	Payloads   uint64  `json:"payloads,omitempty"`
}

// CrashFreeSessions is the share of the build's sessions with no crash; ok is
// false when it has no sessions to judge.
func (b ClientBuild) CrashFreeSessions() (rate float64, ok bool) {
	return crashFree(float64(b.Sessions), float64(b.CrashedSessions))
}

// CrashFreeUsers is the share of the build's users with no crash; ok is false
// when no record named a user or an installation.
func (b ClientBuild) CrashFreeUsers() (rate float64, ok bool) {
	return crashFree(float64(b.Users), float64(b.CrashedUsers))
}

// CrashFreeExits is the share of the build's process exits (MetricKit,
// ApplicationExitInfo) that were no crash; ok is false when none was
// reported for the build.
func (b ClientBuild) CrashFreeExits() (rate float64, ok bool) {
	return crashFree(b.Exits, b.CrashExits)
}

func crashFree(total, crashed float64) (float64, bool) {
	if total <= 0 {
		return 0, false
	}
	if crashed > total {
		crashed = total
	}
	return 1 - crashed/total, true
}

// ParseClientBuilds reads ClientBuildsSQL's rows.
func ParseClientBuilds(rows Rows) ([]ClientBuild, error) {
	defer rows.Close()
	var out []ClientBuild
	for rows.Next() {
		var b ClientBuild
		if err := rows.Scan(&b.Build, &b.Version, &b.Sessions, &b.CrashedSessions, &b.Users, &b.CrashedUsers, &b.Crashes, &b.Errors, &b.FirstSeen, &b.LastSeen); err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// ClientExits is one build's row of ClientExitsSQL.
type ClientExits struct {
	Build, Version    string
	Exits, CrashExits float64
	Payloads          uint64
}

// ParseClientExits reads ClientExitsSQL's rows.
func ParseClientExits(rows Rows) ([]ClientExits, error) {
	defer rows.Close()
	var out []ClientExits
	for rows.Next() {
		var e ClientExits
		if err := rows.Scan(&e.Build, &e.Version, &e.Exits, &e.CrashExits, &e.Payloads); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// MergeClientExits adds MetricKit's figures to the builds they name, and adds
// a build only MetricKit reported (an app with MetricKit and no sessions) as
// its own row. The order is the builds' (newest first), then MetricKit-only
// builds by name, newest first.
func MergeClientExits(builds []ClientBuild, exits []ClientExits) []ClientBuild {
	at := map[string]int{}
	for i, b := range builds {
		at[b.Build] = i
	}
	for _, e := range exits {
		i, ok := at[e.Build]
		if !ok {
			builds = append(builds, ClientBuild{Build: e.Build, Version: e.Version})
			i = len(builds) - 1
			at[e.Build] = i
		}
		builds[i].Exits, builds[i].CrashExits, builds[i].Payloads = e.Exits, e.CrashExits, e.Payloads
	}
	return builds
}

// ClientCrashIssuesColumns names ClientCrashIssuesSQL's select list, in order.
var ClientCrashIssuesColumns = []string{"fingerprint", "build", "events", "first_seen", "title"}

// ClientCrashIssuesSQL is one row per (crash issue, build) of the app's crash
// records (ClientCrashSQL): how many of the issue's crashes each build had,
// and when first. fingerprint is the issue's grouping key: ServerFingerprintSQL,
// or IssueFingerprintSQL with the app's symbolicated stacks re-keyed (its
// parameters are then bound beside the scope's).
func ClientCrashIssuesSQL(fingerprint string) string {
	return `SELECT ` + fingerprint + ` AS fingerprint, ` + ClientBuildSQL + ` AS build, count() AS events,
       min(Timestamp) AS first_seen, argMax(` + ServerTitleSQL + `, Timestamp) AS title
FROM otel_logs
WHERE ` + clientWhere("Timestamp") + ` AND ` + ClientCrashSQL + ` AND NOT ` + sqlAppExit + `
GROUP BY fingerprint, build
HAVING build != ''
ORDER BY events DESC, fingerprint, build`
}

// ClientCrashIssueBuild is one row of ClientCrashIssuesSQL.
type ClientCrashIssueBuild struct {
	Fingerprint, Build string
	Events             uint64
	FirstSeen          time.Time
	Title              string
}

// ParseClientCrashIssues reads ClientCrashIssuesSQL's rows.
func ParseClientCrashIssues(rows Rows) ([]ClientCrashIssueBuild, error) {
	defer rows.Close()
	var out []ClientCrashIssueBuild
	for rows.Next() {
		var c ClientCrashIssueBuild
		if err := rows.Scan(&c.Fingerprint, &c.Build, &c.Events, &c.FirstSeen, &c.Title); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// NewCrashIssues are the crash issues build introduced: issues with crashes
// in build and in no build first seen before it. firstSeen is every build's
// first sighting (ClientBuild.FirstSeen over the same history); a build it
// does not know is taken as older, so an issue is called new only on
// evidence. The result is the build's rows, most events first.
func NewCrashIssues(rows []ClientCrashIssueBuild, firstSeen map[string]time.Time, build string) []ClientCrashIssueBuild {
	at, ok := firstSeen[build]
	if !ok {
		return nil
	}
	older := map[string]bool{}
	mine := map[string]ClientCrashIssueBuild{}
	for _, r := range rows {
		if r.Build == build {
			mine[r.Fingerprint] = r
			continue
		}
		if fs, known := firstSeen[r.Build]; !known || fs.Before(at) {
			older[r.Fingerprint] = true
		}
	}
	var out []ClientCrashIssueBuild
	for fp, r := range mine {
		if !older[fp] {
			out = append(out, r)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Events != out[j].Events {
			return out[i].Events > out[j].Events
		}
		return out[i].Fingerprint < out[j].Fingerprint
	})
	return out
}
