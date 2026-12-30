package ciguard

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/reliant-labs/forge/pkg/testkit"
)

// fakeActionsGH logs every write to $FIX/log and answers the reads the
// scheduled reporters make from the files of $FIX. A read with no file fails,
// as a 404 does.
const fakeActionsGH = `#!/usr/bin/env bash
case "$1 $2" in
  "api "*/workflows/*) f="${2#*/workflows/}"; ev=""
    case "$2" in *event=*) ev="${2#*event=}"; ev="${ev%%&*}" ;; esac
    jq --arg ev "$ev" '.workflow_runs |= map(select($ev == "" or .event == $ev))' "$FIX/runs-${f%%/*}.json" ;;
  "api "*/jobs*) f="${2#*/actions/runs/}"; cat "$FIX/jobs-${f%%/*}.json" ;;
  "issue list") l=""; p=""; for a in "$@"; do [ "$p" = --label ] && l="$a"; p="$a"; done
    if [ -f "$FIX/issues-$l.json" ]; then cat "$FIX/issues-$l.json"; else echo "[]"; fi ;;
  "issue view") cat "$FIX/view.json" ;;
  "label create") ;;
  *) echo "$1 $2 $3" >>"$FIX/log"; p=""
    for a in "$@"; do [ "$p" = --body-file ] && cat "$a" >>"$FIX/body"; p="$a"; done ;;
esac
`

// runReporter runs a script of scripts/ with fakeActionsGH first on PATH. It
// returns its writes ("issue comment 7"), the last report it wrote and the
// script's error.
func runReporter(t *testing.T, script string, files map[string]string, env []string, args ...string) (writes, body string, err error) {
	t.Helper()
	for _, tool := range []string{"bash", "jq", "curl"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip(tool + " not on PATH")
		}
	}
	dir := t.TempDir()
	files["gh"] = fakeActionsGH
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	abs, err := filepath.Abs(filepath.Join("..", "..", "scripts", script))
	if err != nil {
		t.Fatal(err)
	}
	// The scripts run as children, which Go's test cache cannot see: read them here.
	for _, p := range []string{abs, filepath.Join(filepath.Dir(abs), "rolling-issue.sh")} {
		if _, err := os.ReadFile(p); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command("bash", append([]string{abs}, args...)...)
	cmd.Env = append(os.Environ(), "PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"),
		"FIX="+dir, "GH_REPO=o/r", "DRY_RUN=", "OWN_ISSUE=")
	cmd.Env = append(cmd.Env, env...)
	out, err := cmd.CombinedOutput()
	t.Logf("%s", out)
	log, _ := os.ReadFile(filepath.Join(dir, "log"))
	report, _ := os.ReadFile(filepath.Join(dir, "body"))
	return strings.Join(strings.Split(strings.TrimSpace(string(log)), "\n"), ","), string(report), err
}

func actionsRun(id int, conclusion string) string {
	return fmt.Sprintf(`{"id":%d,"name":"Nightly","event":"schedule","conclusion":%q,"html_url":"https://x/runs/%d","created_at":"2026-12-%02dT07:00:00Z","head_sha":"0123456789abcdef"}`, id, conclusion, id, id)
}

func actionsRuns(runs ...string) string {
	return `{"workflow_runs":[` + strings.Join(runs, ",") + `]}`
}

const e2eFailed = `{"jobs":[{"name":"e2e","conclusion":"failure","html_url":"https://x/job/1","steps":[{}]},{"name":"vet","conclusion":"success","html_url":"https://x/job/2","steps":[{}]}]}`

// With no argument every workflow with a `schedule:` is judged, and one that
// cannot be read fails the run without hiding the others.
func TestScheduledRedJudgesEveryScheduleAndFailsLoudly(t *testing.T) {
	testkit.Slow(t, "execs bash")
	workflows := t.TempDir()
	for name, body := range map[string]string{
		"a-unreadable.yml": "on:\n  schedule:\n    - cron: \"1 1 * * *\"\n",
		"nightly.yml":      "on:\n  schedule:\n    - cron: \"1 1 * * *\"\n",
		"push-only.yml":    "on:\n  push:\n",
	} {
		if err := os.WriteFile(filepath.Join(workflows, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writes, _, err := runReporter(t, "scheduled-red.sh", map[string]string{
		"runs-nightly.yml.json": actionsRuns(actionsRun(22, "failure")), "jobs-22.json": e2eFailed,
	}, []string{"WORKFLOWS_DIR=" + workflows})
	if err == nil {
		t.Error("a workflow whose runs cannot be read must fail the run")
	}
	if writes != "issue create --title" {
		t.Errorf("gh writes = %q, want the one issue for nightly.yml", writes)
	}
}

// ci.yml's pushes to main are judged beside the schedules: two red ones in a
// row open the issue, one alone does not, a cancelled one says nothing, and a
// green one closes it. A scheduled or dispatched run of ci.yml counts for none.
func TestScheduledRedReportsTwoRedPushesInARow(t *testing.T) {
	testkit.Slow(t, "execs bash")
	push := func(id int, conclusion string) string {
		return strings.NewReplacer(`"schedule"`, `"push"`, `"Nightly"`, `"CI"`).Replace(actionsRun(id, conclusion))
	}
	const windowsFailed = `{"jobs":[{"name":"Windows","conclusion":"failure","html_url":"https://x/job/1","steps":[{"name":"Go tests","conclusion":"failure"}]}]}`
	open := `[{"number":7,"state":"OPEN","title":"Pushes to main are red: CI"}]`
	for _, tc := range []struct {
		name, runs, issues, want string
		body                     []string
	}{
		{"two in a row", actionsRuns(push(24, "failure"), push(23, "failure"), push(22, "success")), "[]", "issue create --title",
			[]string{"[Windows](https://x/job/1): failure, in the step Go tests", "2 judged push(es) in a row", "since 2026-12-23T07:00:00Z"}},
		{"a cancelled one between them", actionsRuns(push(24, "failure"), push(23, "cancelled"), push(22, "failure"), push(21, "success")), "[]", "issue create --title",
			[]string{"2 judged push(es) in a row"}},
		{"never green in what was read", actionsRuns(push(24, "failure"), push(23, "failure"), push(22, "failure")), "[]", "issue create --title",
			[]string{"3 judged push(es) in a row", "since 2026-12-22T07:00:00Z"}},
		{"one alone", actionsRuns(push(24, "failure"), push(23, "success")), "[]", "", nil},
		{"one alone after the green that closes it", actionsRuns(push(24, "failure"), push(23, "success"), push(22, "failure")), open, "issue close 7", nil},
		{"green again", actionsRuns(push(24, "success"), push(23, "failure"), push(22, "failure")), open, "issue close 7", nil},
		{"a green dispatch is no push", actionsRuns(strings.Replace(push(25, "success"), `"push"`, `"workflow_dispatch"`, 1), push(24, "failure"), push(23, "failure")), "[]", "issue create --title",
			[]string{"2 judged push(es) in a row"}},
		{"one judged push", actionsRuns(push(24, "failure")), "[]", "", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			workflows := t.TempDir()
			for name, body := range map[string]string{
				"nightly.yml": "on:\n  schedule:\n    - cron: \"1 1 * * *\"\n",
				"ci.yml":      "on:\n  push:\n",
			} {
				if err := os.WriteFile(filepath.Join(workflows, name), []byte(body), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			writes, body, err := runReporter(t, "scheduled-red.sh", map[string]string{
				"runs-nightly.yml.json": actionsRuns(actionsRun(22, "success")),
				"runs-ci.yml.json":      tc.runs, "jobs-24.json": windowsFailed, "issues-ci:scheduled-red.json": tc.issues,
			}, []string{"WORKFLOWS_DIR=" + workflows})
			if err != nil {
				t.Fatal(err)
			}
			if writes != tc.want {
				t.Errorf("gh writes = %q, want %q", writes, tc.want)
			}
			for _, want := range tc.body {
				if !strings.Contains(body, want) {
					t.Errorf("the report lacks %q:\n%s", want, body)
				}
			}
		})
	}
}

// Expo recommending newer versions opens the issue; current pins close it; an
// API that does not answer is an error, never "up to date".
func TestExpoVersionsReportsNewerPins(t *testing.T) {
	testkit.Slow(t, "execs bash and curl")
	template := filepath.Join(t.TempDir(), "package.json.tmpl")
	if err := os.WriteFile(template, []byte("{\n{{- if .Workspaces}}\n    \"{{.APIPackage}}\": \"workspace:*\",\n{{- end}}\n"+
		"    \"expo\": \"58.1.4\",\n    \"expo-router\": \"~58.1.1\",\n    \"react\": \"19.3.0\",\n    \"zod\": \"^4.6.6\"\n}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	open := `[{"number":7,"state":"OPEN","title":"Expo recommends newer versions than the mobile scaffold pins"}]`
	for _, tc := range []struct {
		name, expo, router, next string
		want                     string
		rows                     []string
	}{
		{"current: closed", "~58.1.4", "~58.1.1", `{"beta":true,"expoVersion":"~59.0.0"}`, "issue close 7", nil},
		{"a patch release", "~58.1.5", "~58.1.2", `{"beta":true,"expoVersion":"~59.0.0"}`, "issue comment 7",
			[]string{"| `expo` | `58.1.4` | `58.1.5` |", "| `expo-router` | `~58.1.1` | `~58.1.2` |"}},
		{"a new SDK out of beta", "~58.1.4", "~58.1.1", `{"expoVersion":"~59.0.0"}`, "issue comment 7", []string{"| `Expo SDK` | `58.0.0` | `59.0.0` |"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/v2/versions/latest":
					fmt.Fprintf(w, `{"data":{"sdkVersions":{"58.0.0":{"expoVersion":%q,"facebookReactVersion":"19.3.0","facebookReactNativeVersion":"0.88.2"},"59.0.0":%s}}}`, tc.expo, tc.next)
				case "/v2/sdks/58.0.0/native-modules":
					fmt.Fprintf(w, `{"data":[{"npmPackage":"expo-router","versionRange":%q},{"npmPackage":"expo-camera","versionRange":"~58.0.1"}]}`, tc.router)
				default:
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()
			writes, body, err := runReporter(t, "expo-versions.sh", map[string]string{
				"issues-deps:expo-outdated.json": open, "view.json": `{"body":"x","createdAt":"2026-12-01T00:00:00Z","comments":[]}`,
			}, []string{"EXPO_API=" + srv.URL, "EXPO_TEMPLATE=" + template})
			if err != nil {
				t.Fatal(err)
			}
			if writes != tc.want {
				t.Errorf("gh writes = %q, want %q", writes, tc.want)
			}
			if got := strings.Count(body, "\n| `"); got != len(tc.rows) {
				t.Errorf("the report has %d rows, want %d:\n%s", got, len(tc.rows), body)
			}
			for _, row := range tc.rows {
				if !strings.Contains(body, row) {
					t.Errorf("the report lacks %q:\n%s", row, body)
				}
			}
		})
	}
	t.Run("no answer is an error", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprint(w, `{"data":{"sdkVersions":{}}}`)
		}))
		defer srv.Close()
		writes, _, err := runReporter(t, "expo-versions.sh", map[string]string{"issues-deps:expo-outdated.json": open},
			[]string{"EXPO_API=" + srv.URL, "EXPO_TEMPLATE=" + template})
		if err == nil || writes != "" {
			t.Errorf("err = %v, writes = %q; want an error and no write", err, writes)
		}
	})
}
