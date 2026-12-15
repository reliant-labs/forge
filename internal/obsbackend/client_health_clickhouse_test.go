package obsbackend_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/reliant-labs/forge/internal/obsbackend"
	"github.com/reliant-labs/forge/internal/obsbackend/obstest"
	"github.com/reliant-labs/forge/pkg/obsquery"
	"github.com/reliant-labs/forge/pkg/testkit"
)

// TestClientBuildsAgainstClickHouse runs the client statements on the
// exporter's tables: sessions and users per build from records and spans,
// crashes by every spelling an SDK emits them in, MetricKit's exits by the
// payload's own build, and nothing from another service or env.
func TestClientBuildsAgainstClickHouse(t *testing.T) {
	testkit.Slow(t, "boots a ClickHouse container and runs the client build statements against it")
	runner, write := obstest.Start(t)
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	write(t, strings.Join(clientSeed(now), ";\n")+";")

	l := obsbackend.Local{Env: "dev", Runner: runner}
	n := obsbackend.Narrow{Range: obsbackend.Range{From: now.Add(-2 * time.Hour), To: now}}
	got, err := obsbackend.ClientBuilds(context.Background(), l, obsbackend.ClientBuildsRequest{Narrow: n, App: "ios"})
	if err != nil {
		t.Fatalf("%v\n%+v", err, got.Statements)
	}
	by := map[string]obsquery.ClientBuild{}
	for _, x := range got.Builds {
		by[x.Build] = x
	}
	// A record without app.build is of the build its service.version names.
	if len(got.Builds) != 4 || got.Builds[3].Build != "410" {
		t.Fatalf("builds = %+v, want 412, 411, 1.3.9 and, last, MetricKit's 410", got.Builds)
	}
	b := by["412"]
	if b.Version != "1.4.0" || b.Sessions != 4 || b.CrashedSessions != 2 || b.Users != 3 || b.CrashedUsers != 2 || b.Crashes != 3 || b.Errors != 1 {
		t.Errorf("build 412 = %+v", b)
	}
	if r, ok := b.CrashFreeSessions(); !ok || r != 0.5 {
		t.Errorf("crash-free sessions of 412 = %v %v, want 0.5", r, ok)
	}
	// 90+2+6+1+1 + 100 exits, 2+1 of them crashes (a memory-pressure or
	// resource-limit kill is the system's, not a crash).
	if b.Exits != 200 || b.CrashExits != 3 || b.Payloads != 2 {
		t.Errorf("MetricKit of 412 = exits %v crash %v payloads %d", b.Exits, b.CrashExits, b.Payloads)
	}
	if b := by["411"]; b.Sessions != 1 || b.CrashedSessions != 0 {
		t.Errorf("build 411 = %+v", b)
	}
	if b := by["1.3.9"]; b.Sessions != 1 || b.Version != "1.3.9" {
		t.Errorf("build 1.3.9 = %+v", b)
	}
	if b := by["410"]; b.Version != "1.3.8" || b.Sessions != 0 || b.Exits != 20 || b.CrashExits != 10 {
		t.Errorf("MetricKit-only build 410 = %+v", b)
	}
	// Newest first: the builds first seen later come first.
	if got.Builds[0].Build != "1.3.9" || got.Builds[2].Build != "412" {
		t.Errorf("order = %v %v %v", got.Builds[0].Build, got.Builds[1].Build, got.Builds[2].Build)
	}
}

// clientSeed is an iOS app's telemetry in env dev, an hour before now, with
// records of another service and env that must stay out.
func clientSeed(now time.Time) []string {
	at := func(i int) string {
		return fmt.Sprintf("toDateTime64('%s', 9)", now.Add(-time.Duration(60-i)*time.Minute).Format("2006-01-02 15:04:05.000000000"))
	}
	res := func(svc, env, version, build string) string {
		r := fmt.Sprintf("'service.name','%s','deployment.environment.name','%s','service.version','%s'", svc, env, version)
		if build != "" {
			r += ",'app.build','" + build + "'"
		}
		return "map(" + r + ")"
	}
	// log: a record of the app (sev, event name, attributes).
	log := func(i int, svc, env, version, build string, sev int, event, attrs string) string {
		return fmt.Sprintf(`INSERT INTO otel_logs (Timestamp, SeverityNumber, ServiceName, Body, ResourceAttributes, LogAttributes, EventName)
SELECT %s, %d, '%s', '', %s, map(%s), '%s'`, at(i), sev, svc, res(svc, env, version, build), attrs, event)
	}
	span := func(i int, svc, env, version, build, name, attrs string) string {
		return fmt.Sprintf(`INSERT INTO otel_traces (Timestamp, TraceId, SpanId, SpanName, SpanKind, ServiceName, ResourceAttributes, SpanAttributes, Duration, StatusCode)
SELECT %s, 't%d', 's%d', '%s', 'Client', '%s', %s, map(%s), 1000, 'Unset'`, at(i), i, i, name, svc, res(svc, env, version, build), attrs)
	}
	sess := func(id, install string) string {
		return fmt.Sprintf("'session.id','%s','app.installation.id','%s'", id, install)
	}
	stmts := []string{
		// Build 412 (1.4.0): sessions a, b, c, d over installs i1, i2, i3.
		span(1, "ios", "dev", "1.4.0", "412", "GET /v1/workouts", sess("a", "i1")),
		span(2, "ios", "dev", "1.4.0", "412", "GET /v1/workouts", sess("b", "i2")),
		log(3, "ios", "dev", "1.4.0", "412", 9, "", sess("c", "i3")),
		log(4, "ios", "dev", "1.4.0", "412", 9, "session.start", sess("d", "i1")),
		// A KSCrash crash in session a (severity unspecified, exception.type).
		log(5, "ios", "dev", "1.4.0", "412", 0, "device.crash", sess("a", "i1")+",'exception.type','EXC_BAD_ACCESS (SIGSEGV)'"),
		// An Android-style crash event with a severity of its own, in session b.
		log(6, "ios", "dev", "1.4.0", "412", 17, "app.crash", sess("b", "i2")+",'exception.type','java.lang.IllegalStateException'"),
		// An ERROR that is no crash, in session c.
		log(7, "ios", "dev", "1.4.0", "412", 17, "", sess("c", "i3")+",'exception.type','SyncError'"),
		// A FATAL with no session: a crash, not a session.
		log(8, "ios", "dev", "1.4.0", "412", 21, "", "'exception.type','Abort'"),
		// Build 411 (1.3.9), no app.build on one record: service.version is the build.
		span(9, "ios", "dev", "1.3.9", "411", "GET /v1/workouts", sess("e", "i4")),
		span(10, "ios", "dev", "1.3.9", "", "GET /v1/workouts", sess("f", "i5")),
		// MetricKit: two device-days of build 412, one of build 410 (no session telemetry).
		span(11, "ios", "dev", "1.4.0", "412", "MXMetricPayload",
			"'metrickit.metadata.app_build_version','412','metrickit.latest_application_version','1.4.0','metrickit.app_exit.foreground.normal_app_exit_count','90','metrickit.app_exit.foreground.bad_access_exit_count','2','metrickit.app_exit.background.memory_pressure_exit_count','6','metrickit.app_exit.background.bad_access-exit_count','1','metrickit.app_exit.foreground.memory_resource_limit_exit-count','1'"),
		span(12, "ios", "dev", "1.4.0", "412", "MXMetricPayload",
			"'metrickit.metadata.app_build_version','412','metrickit.latest_application_version','1.4.0','metrickit.app_exit.foreground.normal_app_exit_count','100'"),
		span(13, "ios", "dev", "1.4.1", "413", "MXMetricPayload",
			"'metrickit.metadata.app_build_version','410','metrickit.latest_application_version','1.3.8','metrickit.app_exit.foreground.normal_app_exit_count','10','metrickit.app_exit.foreground.abnormal_exit_count','10'"),
		// Out of scope: another service, another env.
		log(14, "api", "dev", "1.4.0", "412", 0, "device.crash", sess("z", "iz")+",'exception.type','X'"),
		log(15, "ios", "prod", "1.4.0", "412", 0, "device.crash", sess("y", "iy")+",'exception.type','X'"),
	}
	return stmts
}

// TestAndroidExitsAgainstClickHouse counts Android's ApplicationExitInfo
// records as the build's exits, beside MetricKit's: crash, native crash and
// ANR exits are crashes, the system's and the user's are not; an exit is the
// build of the process that exited (app.exit.build), and it is no error of
// the build that reported it.
func TestAndroidExitsAgainstClickHouse(t *testing.T) {
	testkit.Slow(t, "boots a ClickHouse container and runs the client build statements against it")
	runner, write := obstest.Start(t)
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	exit := func(i int, build, reason, exitBuild string, sev int) string {
		attrs := fmt.Sprintf("'app.exit.reason','%s','session.id','s%d'", reason, i)
		if exitBuild != "" {
			attrs += ",'app.exit.build','" + exitBuild + "'"
		}
		return fmt.Sprintf(`INSERT INTO otel_logs (Timestamp, SeverityNumber, ServiceName, Body, ResourceAttributes, LogAttributes, EventName)
SELECT toDateTime64('%s', 9), %d, 'droid', 'process exited', map('service.name','droid','deployment.environment.name','dev','service.version','1.4.0+%s','app.build','%s'), map(%s), 'app.exit'`,
			now.Add(-time.Duration(60-i)*time.Minute).Format("2006-01-02 15:04:05.000000000"), sev, build, build, attrs)
	}
	write(t, strings.Join([]string{
		exit(1, "412", "crash", "", 17),
		exit(2, "412", "crash_native", "", 17),
		exit(3, "412", "anr", "", 17),
		exit(4, "412", "user_requested", "", 9),
		exit(5, "412", "low_memory", "", 9),
		exit(6, "412", "10", "", 9), // REASON_USER_REQUESTED by number
		exit(7, "412", "5", "", 17), // REASON_CRASH_NATIVE by number
		// Reported by 412, exited while it ran 411.
		exit(8, "412", "anr", "411", 17),
		exit(9, "412", "exit_self", "411", 9),
	}, ";\n")+";")
	l := obsbackend.Local{Env: "dev", Runner: runner}
	n := obsbackend.Narrow{Range: obsbackend.Range{From: now.Add(-2 * time.Hour), To: now}}
	got, err := obsbackend.ClientBuilds(context.Background(), l, obsbackend.ClientBuildsRequest{Narrow: n, App: "droid"})
	if err != nil {
		t.Fatalf("%v\n%+v", err, got.Statements)
	}
	by := map[string]obsquery.ClientBuild{}
	for _, b := range got.Builds {
		by[b.Build] = b
	}
	if b := by["412"]; b.Exits != 7 || b.CrashExits != 4 || b.Payloads != 0 || b.Errors != 0 || b.Sessions != 9 {
		t.Errorf("build 412 = %+v, want 7 exits, 4 crash exits, no errors, 9 sessions", b)
	}
	if b := by["411"]; b.Exits != 2 || b.CrashExits != 1 {
		t.Errorf("build 411 = %+v, want 2 exits, 1 crash exit", b)
	}
	if r, ok := by["412"].CrashFreeExits(); !ok || r < 0.428 || r > 0.429 {
		t.Errorf("crash-free exits of 412 = %v %v", r, ok)
	}
}
