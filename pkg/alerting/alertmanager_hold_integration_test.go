//go:build integration

// Copyright (c) 2025 Reliant Labs

package alerting_test

// EvaluatorDeps.FiringHold against two real Alertmanager replicas: which alert
// each of them holds as firing, and what a receiver is told. A rule runs every
// second here, so an alert lapses after 3s without the hold.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/reliant-labs/forge/internal/testdocker"
	"github.com/reliant-labs/forge/internal/testhost"
	"github.com/reliant-labs/forge/pkg/alerting"
)

// alertmanagerImage is v0.28.1. How it merges an end with the firing post before
// it is its own code's to decide, so the test runs that code.
const alertmanagerImage = "docker.io/prom/alertmanager:v0.28.1@sha256:27c475db5fb156cab31d5c18a4251ac7ed567746a2483ff264516437a39b15ba"

const holdForTest = 2 * time.Minute // longer than the test waits for anything

// notifications is a webhook receiver: "<alertname>=<status>" in order.
type notifications struct {
	mu  sync.Mutex
	got []string
}

func (n *notifications) ServeHTTP(_ http.ResponseWriter, r *http.Request) {
	var p struct {
		Alerts []struct {
			Status string            `json:"status"`
			Labels map[string]string `json:"labels"`
		} `json:"alerts"`
	}
	_ = json.NewDecoder(r.Body).Decode(&p)
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, a := range p.Alerts {
		n.got = append(n.got, a.Labels["alertname"]+"="+a.Status)
	}
}

func (n *notifications) has(s string) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	return slices.Contains(n.got, s)
}

// startAlertmanagers runs two gossiping replicas on docker's default network
// (the second finds the first by address) that notify sink.
func startAlertmanagers(t *testing.T, sink http.Handler) []string {
	t.Helper()
	if testing.Short() {
		t.Skip("-short: starts two Alertmanager containers")
	}
	if exec.Command("docker", "version").Run() != nil {
		testdocker.Unavailable(t, "docker is not available")
	}
	if err := testhost.PullDockerImage(context.Background(), alertmanagerImage); err != nil {
		testdocker.Unavailable(t, "cannot pull %s: %v", alertmanagerImage, err)
	}
	l, err := net.Listen("tcp", "0.0.0.0:0") // the containers reach the host's gateway address
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: sink, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = srv.Serve(l) }()
	t.Cleanup(func() { _ = srv.Close() })

	dir := t.TempDir()
	if err := os.Chmod(dir, 0o755); err != nil { //nolint:gosec // the container's user reads it
		t.Fatal(err)
	}
	cfg := fmt.Sprintf(`route: {receiver: hook, group_by: [alertname], group_wait: 0s, group_interval: 1s, repeat_interval: 1h}
receivers:
- name: hook
  webhook_configs: [{url: "http://host.docker.internal:%d/", send_resolved: true}]
`, l.Addr().(*net.TCPAddr).Port)
	if err := os.WriteFile(filepath.Join(dir, "am.yml"), []byte(cfg), 0o644); err != nil { //nolint:gosec // as above
		t.Fatal(err)
	}

	var urls []string
	var peer []string
	for i := range 2 {
		name := fmt.Sprintf("alerting-it-am-%d-%d", time.Now().UnixNano(), i)
		t.Cleanup(func() {
			if t.Failed() {
				out, _ := exec.Command("docker", "logs", "--tail", "20", name).CombinedOutput()
				t.Logf("%s:\n%s", name, out)
			}
			_ = exec.Command("docker", "rm", "-fv", name).Run()
		})
		args := append([]string{"run", "-d", "--name", name, "--add-host", "host.docker.internal:host-gateway", "-v", dir + ":/cfg:ro"}, testdocker.Labels("alerting")...)
		args = append(append(args, testdocker.Publish(9093)...), alertmanagerImage,
			"--config.file=/cfg/am.yml", "--storage.path=/alertmanager", "--cluster.listen-address=0.0.0.0:9094", "--cluster.peer-timeout=1s")
		if out, err := exec.Command("docker", append(args, peer...)...).CombinedOutput(); err != nil {
			t.Fatalf("docker run: %v\n%s", err, out)
		}
		ip, err := exec.Command("docker", "inspect", "-f", "{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}", name).Output()
		if err != nil || strings.TrimSpace(string(ip)) == "" {
			t.Fatalf("address of %s: %q, %v", name, ip, err)
		}
		peer = []string{"--cluster.peer=" + strings.TrimSpace(string(ip)) + ":9094"}
		urls = append(urls, fmt.Sprintf("http://127.0.0.1:%d", testdocker.PublishedPort(t, name, 9093)))
	}
	for _, u := range urls {
		waitFor(t, "two peered replicas", func() bool {
			var st struct {
				Cluster struct {
					Peers []json.RawMessage `json:"peers"`
				} `json:"cluster"`
			}
			return getJSON(u+"/api/v2/status", &st) == nil && len(st.Cluster.Peers) == 2
		})
	}
	return urls
}

func getJSON(u string, v any) error {
	resp, err := http.Get(u) //nolint:gosec,noctx // a container of this test's own
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return errors.New(resp.Status)
	}
	return json.NewDecoder(resp.Body).Decode(v)
}

// replica is one Alertmanager behind a door the test can shut.
type replica struct {
	url  string // what the notifier posts to
	am   string
	shut atomic.Bool
}

func newReplica(t *testing.T, am string) *replica {
	t.Helper()
	target, err := url.Parse(am)
	if err != nil {
		t.Fatal(err)
	}
	r := &replica{am: am}
	proxy := httputil.NewSingleHostReverseProxy(target)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if r.shut.Load() {
			http.Error(w, "shut", http.StatusServiceUnavailable)
			return
		}
		proxy.ServeHTTP(w, req)
	}))
	t.Cleanup(srv.Close)
	r.url = srv.URL
	return r
}

// fires says whether the replica holds the alert as firing.
func (r *replica) fires(t *testing.T, alertname string) bool {
	t.Helper()
	var got []json.RawMessage
	if err := getJSON(r.am+"/api/v2/alerts?filter="+url.QueryEscape(`alertname="`+alertname+`"`), &got); err != nil {
		t.Fatal(err)
	}
	return len(got) > 0
}

// deployment is a running scheduler whose database and rows the test controls.
type deployment struct {
	mu    sync.Mutex
	away  bool // the database: no owner and no rule can be read
	rules []alerting.Rule
	clear map[string]bool // alertnames whose condition has cleared
}

func (d *deployment) Owners(context.Context) ([]string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.away {
		return nil, errors.New("database is away")
	}
	var out []string
	for _, r := range d.rules {
		if !slices.Contains(out, r.Owner) {
			out = append(out, r.Owner)
		}
	}
	return out, nil
}

func (d *deployment) Rules(_ context.Context, owner string) ([]alerting.Rule, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.away {
		return nil, errors.New("database is away")
	}
	return slices.DeleteFunc(slices.Clone(d.rules), func(r alerting.Rule) bool { return r.Owner != owner }), nil
}

// Query answers for the rule its expression names.
func (d *deployment) Query(_ context.Context, _, expr string, _ alerting.QueryOptions) ([]alerting.Row, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.clear[strings.TrimPrefix(expr, "SELECT ")] {
		return nil, nil
	}
	return []alerting.Row{{"value": 1.0}}, nil
}

func (d *deployment) change(f func()) {
	d.mu.Lock()
	defer d.mu.Unlock()
	f()
}

func holdRule(owner, name string) alerting.Rule {
	return alerting.Rule{RuleKey: alerting.RuleKey{Owner: owner, Env: "prod", Name: name}, Expr: "SELECT " + name, Interval: time.Second,
		Identity: map[string]string{"reliant_org_id": owner}}
}

func runDeployment(t *testing.T, hold time.Duration, replicas []*replica, rules ...alerting.Rule) *deployment {
	t.Helper()
	d := &deployment{rules: rules, clear: map[string]bool{}}
	n := alerting.NewAlertmanagerNotifier(nil, replicas[0].url, replicas[1].url)
	n.ReportPartial = hold > 0
	store := alerting.NewMemoryStore()
	ev, err := alerting.NewEvaluator(alerting.EvaluatorDeps{Querier: d, Notifier: n, Store: store, FiringHold: hold,
		Limits: alerting.Limits{MinInterval: time.Second, MaxRulesPerEnv: 1}})
	if err != nil {
		t.Fatal(err)
	}
	s, err := alerting.NewScheduler(alerting.SchedulerDeps{Rules: d, Store: store, Eval: ev, Shards: 1, Tick: 100 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); _ = s.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	return d
}

func TestFiringHoldOnTwoAlertmanagers(t *testing.T) {
	sink := &notifications{}
	var replicas []*replica
	for _, u := range startAlertmanagers(t, sink) {
		replicas = append(replicas, newReplica(t, u))
	}
	onBoth := func(name string, want bool) func() bool {
		return func() bool { return replicas[0].fires(t, name) == want && replicas[1].fires(t, name) == want }
	}
	firing := func(name string) {
		t.Helper()
		waitFor(t, name+" to fire", func() bool { return onBoth(name, true)() && sink.has(name+"=firing") })
	}
	ended := func(name string) {
		t.Helper()
		waitFor(t, name+" to end at both replicas", func() bool { return onBoth(name, false)() && sink.has(name+"=resolved") })
	}

	d := runDeployment(t, holdForTest, replicas, holdRule("gap", "StillTrue"), holdRule("gap-cleared", "ClearedInTheGap"))
	today := runDeployment(t, 0, replicas, holdRule("today", "WithoutHold"))
	for _, name := range []string{"StillTrue", "ClearedInTheGap", "WithoutHold"} {
		firing(name)
	}

	// The database is away. Without a hold the receiver is told of an end that
	// did not happen, which is also how long the pause has to be.
	for _, dep := range []*deployment{d, today} {
		dep.change(func() { dep.away = true })
	}
	d.change(func() { d.clear["ClearedInTheGap"] = true })
	ended("WithoutHold")
	// forge:lint-disable-next-line forge-test-fixed-sleep: a negative wait, twice the 3s an alert lapses in without the hold; a correct hold passes however long this takes, up to holdForTest
	time.Sleep(6 * time.Second)
	for _, name := range []string{"StillTrue", "ClearedInTheGap"} {
		if !onBoth(name, true)() || sink.has(name+"=resolved") {
			t.Fatalf("%s ended while nothing was evaluated", name)
		}
	}

	// It is back: what is over ends, what is not stays.
	d.change(func() { d.away = false })
	ended("ClearedInTheGap")
	if !onBoth("StillTrue", true)() || sink.has("StillTrue=resolved") {
		t.Fatal("StillTrue ended though its condition holds")
	}

	// An end that one replica misses is posted until that one has it too.
	replicas[1].shut.Store(true)
	d.change(func() { d.clear["StillTrue"] = true })
	waitFor(t, "the end at the first replica", func() bool { return !replicas[0].fires(t, "StillTrue") })
	if !replicas[1].fires(t, "StillTrue") {
		t.Fatal("setup: the second replica was to miss the end")
	}
	replicas[1].shut.Store(false)
	ended("StillTrue")

	// Nobody evaluates a rule past the cap, or one whose owner is deleted.
	d.change(func() { d.rules = []alerting.Rule{holdRule("gone", "OwnerDeleted"), holdRule("capped", "PastTheCap")} })
	firing("OwnerDeleted")
	firing("PastTheCap")
	d.change(func() { d.rules = []alerting.Rule{holdRule("capped", "AKept"), holdRule("capped", "PastTheCap")} })
	ended("OwnerDeleted")
	ended("PastTheCap")
}
