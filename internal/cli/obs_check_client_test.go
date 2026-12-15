package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/reliant-labs/forge/internal/obsbackend"
	"github.com/reliant-labs/forge/pkg/releasehealth"
)

// buildsReply is a ClientBuildsSQL answer: build 412 (1000 sessions, crashed
// as given) and build 411 (5000 sessions, 10 crashed: 99.8%).
func buildsReply(crashed412 int) string {
	return `{"sqlColumns":[{"name":"build","type":"String"},{"name":"version","type":"String"},
{"name":"sessions","numeric":true},{"name":"crashed_sessions","numeric":true},{"name":"users","numeric":true},
{"name":"crashed_users","numeric":true},{"name":"crashes","numeric":true},{"name":"errors","numeric":true},
{"name":"first_seen","type":"DateTime64(9)"},{"name":"last_seen","type":"DateTime64(9)"}],
"rows":[{"group":{"build":"412","version":"1.4.0","first_seen":"2026-10-22 09:00:00.000000000","last_seen":"2026-10-22 11:00:00.000000000"},"values":[1000,` + strconv.Itoa(crashed412) + `,0,0,` + strconv.Itoa(crashed412) + `,0]},
{"group":{"build":"411","version":"1.3.9","first_seen":"2026-10-20 09:00:00.000000000","last_seen":"2026-10-22 10:00:00.000000000"},"values":[5000,10,0,0,10,0]}]}`
}

func runClientCheck(t *testing.T, reply string, apps []obsbackend.ClientApp, args ...string) (string, *trafficCaller, error) {
	t.Helper()
	tc := &trafficCaller{answers: map[string]string{"crashed_sessions": reply, "AS crash_exits": `{"sqlColumns":[],"rows":[]}`}}
	old := obsDepsOverride
	t.Cleanup(func() { obsDepsOverride = old })
	facts := issuesCloudFacts()
	facts.ClientApps = apps
	obsDepsOverride = &obsDeps{
		Facts: func(context.Context, io.Writer, string) (obsbackend.Facts, error) { return facts, nil },
		Cloud: func(_ context.Context, env string) (obsbackend.Cloud, error) {
			return obsbackend.Cloud{Env: env, EnvID: "env-prod", OrgID: "org-1", Caller: tc}, nil
		},
		Now: func() time.Time { return obsNow },
	}
	var out, errb bytes.Buffer
	cmd := newTestRootCmd(t)
	cmd.SetOut(&out)
	cmd.SetErr(&errb)
	cmd.SetArgs(append([]string{"obs", "check"}, args...))
	err := cmd.ExecuteContext(context.Background())
	return out.String(), tc, err
}

// The exit contract per verdict: PASS 0, FAIL 1, INCONCLUSIVE 2 (0 with
// --allow-inconclusive).
func TestObsCheckClientVerdicts(t *testing.T) {
	for name, tc := range map[string]struct {
		crashed int
		args    []string
		exit    int
		verdict string
		reason  string
		finding string
	}{
		"healthy build passes":           {4, nil, 0, "PASS", "", ""},
		"crashy build fails":             {30, []string{"--threshold", "max_drop=0"}, 1, "FAIL", "", releasehealth.ClientCrashFreeSessions},
		"a drop from the previous fails": {20, []string{"--threshold", "crash_free_sessions_min=0.9"}, 1, "FAIL", "", releasehealth.ClientCrashFreeDrop},
		"thin adoption is inconclusive":  {4, []string{"--threshold", "min_sessions=2000"}, 2, "INCONCLUSIVE", releasehealth.ReasonLowAdoption, ""},
		"--allow-inconclusive":           {4, []string{"--threshold", "min_sessions=2000", "--allow-inconclusive"}, 0, "INCONCLUSIVE", releasehealth.ReasonLowAdoption, ""},
		"a build never seen":             {4, []string{"--build", "999"}, 2, "INCONCLUSIVE", releasehealth.ReasonBuildNotSeen, ""},
		"--build judges the older build": {30, []string{"--build", "411"}, 0, "PASS", "", ""},
	} {
		t.Run(name, func(t *testing.T) {
			out, _, err := runClientCheck(t, buildsReply(tc.crashed), declaredApps, append([]string{"prod", "--client", "corewake-ios", "--json"}, tc.args...)...)
			if got := exitCodeForError(err); got != tc.exit {
				t.Fatalf("exit = %d (%v), want %d\n%s", got, err, tc.exit, out)
			}
			doc := decode(t, out)
			if doc["verdict"] != tc.verdict || (tc.reason != "" && doc["reason_code"] != tc.reason) || doc["exit_code"] != float64(tc.exit) {
				t.Errorf("doc verdict=%v reason=%v exit=%v", doc["verdict"], doc["reason_code"], doc["exit_code"])
			}
			fs := doc["findings"].([]any)
			if tc.finding == "" && len(fs) != 0 || tc.finding != "" && (len(fs) != 1 || fs[0].(map[string]any)["code"] != tc.finding) {
				t.Errorf("findings = %v, want %q", fs, tc.finding)
			}
			c := doc["client"].(map[string]any)
			if c["app"].(map[string]any)["platform"] != "ios" {
				t.Errorf("client = %v", c)
			}
		})
	}
}

// The declared release_health is the policy; a request's threshold overrides it.
func TestObsCheckClientUsesTheDeclaredPolicy(t *testing.T) {
	strict := []obsbackend.ClientApp{{Name: "corewake-ios", Platform: "ios", AppID: "com.corewake.app",
		ReleaseHealth: &releasehealth.ClientPolicy{CrashFreeSessionsMin: 0.999, MinSessions: 100}}}
	out, _, err := runClientCheck(t, buildsReply(4), strict, "prod", "--client", "corewake-ios", "--json")
	if exitCodeForError(err) != 1 {
		t.Fatalf("99.6%% against a declared 99.9%%: exit %d (%v)\n%s", exitCodeForError(err), err, out)
	}
	if p := decode(t, out)["client"].(map[string]any)["policy"].(map[string]any); p["crash_free_sessions_min"] != 0.999 {
		t.Errorf("policy = %v", p)
	}
	if _, _, err := runClientCheck(t, buildsReply(4), strict, "prod", "--client", "corewake-ios", "--threshold", "crash_free_sessions_min=0.99"); err != nil {
		t.Errorf("--threshold overrides the declaration: %v", err)
	}
}

// Text output names the verdict, the build and the rows.
func TestObsCheckClientText(t *testing.T) {
	out, _, err := runClientCheck(t, buildsReply(30), declaredApps, "prod", "--client", "corewake-ios")
	if exitCodeForError(err) != 1 {
		t.Fatalf("exit %d", exitCodeForError(err))
	}
	for _, want := range []string{"FAIL  corewake-ios build 412 (1.4.0) on prod", "97.00%", "99.80%", "crash-free", "policy: crash_free_sessions_min 0.99"} {
		if !strings.Contains(out, want) {
			t.Errorf("text lacks %q:\n%s", want, out)
		}
	}
}

// --wait polls through low adoption and exits 8 when --timeout ends first.
// Each poll reads the window's builds and exits, and, for new crash issues,
// the history's builds and exits and its crash issues.
func TestObsCheckClientWaitTimesOut(t *testing.T) {
	var slept time.Duration
	prev := obsCheckSleep
	obsCheckSleep = func(_ context.Context, d time.Duration) error { slept += d; return nil }
	t.Cleanup(func() { obsCheckSleep = prev })
	_, tc, err := runClientCheck(t, buildsReply(4), declaredApps, "prod", "--client", "corewake-ios", "--threshold", "min_sessions=2000", "--wait", "--timeout", "1s")
	if exitCodeForError(err) != 8 || len(tc.sqls) != 5 {
		t.Fatalf("exit %d (%v), statements %d", exitCodeForError(err), err, len(tc.sqls))
	}
}

// The flags that judge a promotion do not combine with --client.
func TestObsCheckClientRefusesPromotionFlags(t *testing.T) {
	for _, args := range [][]string{
		{"--release", "v1"}, {"--fail-on", "error_rate"}, {"--gate-json", filepath.Join(t.TempDir(), "gate.json")}, {"--window", "900h"}, {"--threshold", "error_rate=1"}, {"--threshold", "min_sessions=0"},
	} {
		_, tc, err := runClientCheck(t, buildsReply(4), declaredApps, append([]string{"prod", "--client", "corewake-ios"}, args...)...)
		if exitCodeForError(err) != 1 || len(tc.sqls) != 0 {
			t.Errorf("%v: exit %d (%v), statements %d", args, exitCodeForError(err), err, len(tc.sqls))
		}
	}
	if _, _, err := runClientCheck(t, buildsReply(4), declaredApps, "prod", "--build", "412"); exitCodeForError(err) != 1 {
		t.Errorf("--build without --client: exit %d", exitCodeForError(err))
	}
}

// crashIssuesReply is the app's crash issues per build: one 411 and 412 share
// (old), one only 412 has (new).
const crashIssuesReply = `{"sqlColumns":[{"name":"fingerprint","type":"String"},{"name":"build","type":"String"},{"name":"events","numeric":true},
{"name":"first_seen","type":"DateTime64(9)"},{"name":"title","type":"String"}],
"rows":[{"group":{"fingerprint":"aaaaaaaaaaaaaaaa","build":"411","first_seen":"2026-10-20 10:00:00.000000000","title":"EXC_BAD_ACCESS: "},"values":[10]},
{"group":{"fingerprint":"aaaaaaaaaaaaaaaa","build":"412","first_seen":"2026-10-22 10:00:00.000000000","title":"EXC_BAD_ACCESS: "},"values":[3]},
{"group":{"fingerprint":"bbbbbbbbbbbbbbbb","build":"412","first_seen":"2026-10-22 10:30:00.000000000","title":"EXC_BREAKPOINT: "},"values":[7]}]}`

// A crash issue no earlier build had is a new_crash_issue finding: a warning
// by default, a failure once it reaches new_crash_issue_min_events.
func TestObsCheckClientNewCrashIssue(t *testing.T) {
	run := func(args ...string) (obsCheckDoc, error) {
		t.Helper()
		tc := &trafficCaller{answers: map[string]string{"crashed_sessions": buildsReply(4), "AS crash_exits": `{"sqlColumns":[],"rows":[]}`, "GROUP BY fingerprint, build": crashIssuesReply}}
		old := obsDepsOverride
		t.Cleanup(func() { obsDepsOverride = old })
		facts := issuesCloudFacts()
		facts.ClientApps = declaredApps
		obsDepsOverride = &obsDeps{
			Facts: func(context.Context, io.Writer, string) (obsbackend.Facts, error) { return facts, nil },
			Cloud: func(_ context.Context, env string) (obsbackend.Cloud, error) {
				return obsbackend.Cloud{Env: env, EnvID: "env-prod", OrgID: "org-1", Caller: tc}, nil
			},
			Now: func() time.Time { return obsNow },
		}
		var out, errb bytes.Buffer
		cmd := newTestRootCmd(t)
		cmd.SetOut(&out)
		cmd.SetErr(&errb)
		cmd.SetArgs(append([]string{"obs", "check", "prod", "--client", "corewake-ios", "--json"}, args...))
		err := cmd.Execute()
		var doc obsCheckDoc
		if jerr := json.Unmarshal(out.Bytes(), &doc); jerr != nil {
			t.Fatalf("%v\n%s\n%s", jerr, out.String(), errb.String())
		}
		return doc, err
	}
	doc, err := run("--threshold", "min_sessions=100")
	if err != nil || doc.Verdict != string(releasehealth.Pass) {
		t.Fatalf("verdict %s, %v: a new crash issue warns by default", doc.Verdict, err)
	}
	if len(doc.Client.NewCrashIssues) != 1 || doc.Client.NewCrashIssues[0].Fingerprint != "bbbbbbbbbbbbbbbb" || doc.Client.NewCrashIssues[0].Events != 7 {
		t.Fatalf("new crash issues = %+v", doc.Client.NewCrashIssues)
	}
	var f *releasehealth.Finding
	for i := range doc.Findings {
		if doc.Findings[i].Code == releasehealth.ClientNewCrashIssue {
			f = &doc.Findings[i]
		}
	}
	if f == nil || f.Policy != releasehealth.PolicyWarn || f.Ref != "bbbbbbbbbbbbbbbb" {
		t.Fatalf("findings = %+v", doc.Findings)
	}
	doc, err = run("--threshold", "min_sessions=100", "--threshold", "new_crash_issue_min_events=5")
	if exitCodeForError(err) != 1 || doc.Verdict != string(releasehealth.Fail) {
		t.Fatalf("verdict %s, exit %d: 7 events reach new_crash_issue_min_events 5", doc.Verdict, exitCodeForError(err))
	}
	// Even with too few sessions to judge the rates, a new crash fails it.
	doc, err = run("--threshold", "min_sessions=5000", "--threshold", "new_crash_issue_min_events=5")
	if exitCodeForError(err) != 1 || doc.Verdict != string(releasehealth.Fail) {
		t.Fatalf("low adoption: verdict %s, exit %d", doc.Verdict, exitCodeForError(err))
	}
}
