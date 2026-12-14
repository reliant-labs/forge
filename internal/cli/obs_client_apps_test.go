package cli

import (
	"bytes"
	"context"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/reliant-labs/forge/internal/obsbackend"
	"github.com/reliant-labs/forge/internal/suspect"
)

var declaredApps = []obsbackend.ClientApp{
	{Name: "corewake-ios", Platform: "ios", AppID: "com.corewake.app"},
	{Name: "corewake-android", Platform: "android", AppID: "com.corewake.app"},
}

// obsRunCloudApps runs `forge obs <args>` against the fake control plane for
// an env that declares the apps.
func obsRunCloudApps(t *testing.T, fc *fakeCloudCaller, apps []obsbackend.ClientApp, args ...string) (string, error) {
	t.Helper()
	old := obsDepsOverride
	t.Cleanup(func() { obsDepsOverride = old })
	facts := issuesCloudFacts()
	facts.ClientApps = apps
	obsDepsOverride = &obsDeps{
		Facts: func(context.Context, io.Writer, string) (obsbackend.Facts, error) { return facts, nil },
		Cloud: func(_ context.Context, env string) (obsbackend.Cloud, error) {
			return obsbackend.Cloud{Env: env, EnvID: "env-prod", OrgID: "org-1", Caller: fc}, nil
		},
		Now:     func() time.Time { return obsNow },
		Release: cloudLiveRelease,
	}
	var out, errb bytes.Buffer
	cmd := newTestRootCmd(t)
	cmd.SetOut(&out)
	cmd.SetErr(&errb)
	cmd.SetArgs(append([]string{"obs"}, args...))
	err := cmd.ExecuteContext(context.Background())
	return out.String(), err
}

// Two server-side issues from the control plane: the api's and the iOS app's.
var appAndServerIssues = `{"issues":[` + cloudIssueJSON + `,` +
	strings.NewReplacer(`"id":"ISS-7f3a"`, `"id":"ISS-a991"`, `"service":"api"`, `"service":"corewake-ios"`).Replace(cloudIssueJSON) + `]}`

func platformsOf(t *testing.T, out string) map[string]string {
	t.Helper()
	got := map[string]string{}
	for _, i := range decode(t, out)["issues"].([]any) {
		m := i.(map[string]any)
		got[m["service"].(string)] = m["platform"].(string)
	}
	return got
}

// An issue of a declared app's service carries the app's platform; the
// backend's server platform stays on everything else.
func TestObsIssuesLabelsADeclaredAppsIssuesWithItsPlatform(t *testing.T) {
	fc := &fakeCloudCaller{replies: map[string]string{cloudList: appAndServerIssues}}
	out, err := obsRunCloudApps(t, fc, declaredApps, "issues", "prod", "--json")
	if err != nil {
		t.Fatal(err)
	}
	if got := platformsOf(t, out); got["corewake-ios"] != "ios" || got["api"] != "server" {
		t.Errorf("platforms = %v, want the app's ios and the api's server", got)
	}
}

// --platform ios asks the backend for the iOS apps' services, as server
// issues (the platform the backends group them under).
func TestObsIssuesPlatformIOSNarrowsToTheIOSApps(t *testing.T) {
	fc := &fakeCloudCaller{replies: map[string]string{cloudList: `{"issues":[` +
		strings.NewReplacer(`"service":"api"`, `"service":"corewake-ios"`).Replace(cloudIssueJSON) + `]}`}}
	out, err := obsRunCloudApps(t, fc, declaredApps, "issues", "prod", "--json", "--platform", "ios")
	if err != nil {
		t.Fatal(err)
	}
	body := fc.calls[0].body
	if !strings.Contains(body, `"services":["corewake-ios"]`) || !strings.Contains(body, `"platform":"ISSUE_PLATFORM_SERVER"`) {
		t.Errorf("request = %s", body)
	}
	if got := platformsOf(t, out); got["corewake-ios"] != "ios" {
		t.Errorf("platforms = %v", got)
	}
}

// --platform server leaves the apps' issues out.
func TestObsIssuesPlatformServerLeavesTheAppsOut(t *testing.T) {
	fc := &fakeCloudCaller{replies: map[string]string{cloudList: appAndServerIssues}}
	out, err := obsRunCloudApps(t, fc, declaredApps, "issues", "prod", "--json", "--platform", "server")
	if err != nil {
		t.Fatal(err)
	}
	if got := platformsOf(t, out); len(got) != 1 || got["api"] != "server" {
		t.Errorf("platforms = %v, want the api's only", got)
	}
}

// A mobile platform the env declares no app of, or a --service that is none
// of them, is a wrong request: it could only list nothing.
func TestObsIssuesPlatformOfNoDeclaredApp(t *testing.T) {
	for name, tc := range map[string]struct {
		apps []obsbackend.ClientApp
		args []string
		want string
	}{
		"no app of it":       {declaredApps, []string{"--platform", "react-native"}, "declares no react-native app"},
		"no apps at all":     {nil, []string{"--platform", "ios"}, "declares no ios app"},
		"service not an app": {declaredApps, []string{"--platform", "ios", "--service", "api"}, "names no ios app"},
		"unknown platform":   {declaredApps, []string{"--platform", "flutter"}, "use server, browser, ios, android or react-native"},
	} {
		t.Run(name, func(t *testing.T) {
			fc := &fakeCloudCaller{replies: map[string]string{cloudList: `{"issues":[]}`}}
			_, err := obsRunCloudApps(t, fc, tc.apps, append([]string{"issues", "prod"}, tc.args...)...)
			if exitCodeForError(err) != 1 || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v (exit %d), want exit 1 with %q", err, exitCodeForError(err), tc.want)
			}
			if len(fc.calls) != 0 {
				t.Errorf("a wrong request reached the control plane: %v", fc.calls)
			}
		})
	}
}

// One issue of a declared app is labelled too.
func TestObsIssueLabelsADeclaredAppsIssue(t *testing.T) {
	withSuspects(t, func(context.Context, string, []string) ([]suspect.Commit, error) { return nil, nil })
	fc := &fakeCloudCaller{replies: map[string]string{
		cloudIssue:    `{"issue":` + strings.NewReplacer(`"service":"api"`, `"service":"corewake-android"`).Replace(cloudIssueJSON) + `}`,
		cloudEvents:   `{"events":[]}`,
		cloudTimeline: `{}`,
	}}
	out, err := obsRunCloudApps(t, fc, declaredApps, "issue", "ISS-7f3a", "prod", "--json", "--events", "1")
	if err != nil {
		t.Fatal(err)
	}
	if p := decode(t, out)["issue"].(map[string]any)["platform"]; p != "android" {
		t.Errorf("platform = %v, want android", p)
	}
}
