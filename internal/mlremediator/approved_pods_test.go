package mlremediator

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	kubefake "k8s.io/client-go/kubernetes/fake"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	k8stesting "k8s.io/client-go/testing"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/reliant-labs/forge/pkg/mlremediate"
	"github.com/reliant-labs/forge/pkg/testkit"
)

// podsRig is an executor in act whose one rule needs an approval and deletes
// the run's pods: restart_workers, on the hang of the run's pods.
type podsRig struct {
	t    *testing.T
	e    *Executor
	kube *kubefake.Clientset
	id   string
}

func newPodsRig(t *testing.T, pods ...string) *podsRig {
	t.Helper()
	r := &podsRig{t: t}
	r.e, r.kube, _ = newActExecutor(t, &stubCP{}, func(p *mlremediate.Policy) {
		p.Rules = []mlremediate.Rule{{On: mlremediate.TriggerHang, Do: []string{mlremediate.DoRestartWorkers}, Approve: true}}
	}, r.cluster(pods...)...)
	r.e.recorder.Namespace = r.e.Namespace
	withSignals(r.e, Signal{FindingID: "f1", RuleID: mlremediate.RuleRunStalled, RunUID: "js-uid", ObservedAt: r.e.now()})
	r.plan()
	r.id = reportsOf(r.e, TransitionProposed)[mlremediate.DoRestartWorkers].Action.ID
	if r.id == "" {
		t.Fatalf("no restart awaits approval: %v", r.e.History())
	}
	return r
}

func (r *podsRig) cluster(pods ...string) []runtime.Object {
	objs := []runtime.Object{gpuNode("a", false)}
	for _, p := range pods {
		objs = append(objs, runPod(p, "a"))
	}
	return objs
}

// sees changes the pods the executor plans on.
func (r *podsRig) sees(pods ...string) {
	r.e.Reader = fake.NewClientBuilder().WithScheme(clientgoscheme.Scheme).WithRuntimeObjects(r.cluster(pods...)...).Build()
}

func (r *podsRig) plan() {
	r.t.Helper()
	if err := r.e.PlanOnce(context.Background()); err != nil {
		r.t.Fatal(err)
	}
}

// approve is the approval the next pull answers, given at minute at.
func (r *podsRig) approve(at int, pods ...string) Approval {
	ap := Approval{ActionID: r.id, PolicyDigest: r.e.Policy.Digest(), Pods: pods,
		ApprovedAt: r.e.now().Add(time.Duration(at) * time.Minute), ExpiresAt: r.e.now().Add(time.Hour)}
	r.e.work = Work{Approved: []Approval{ap}}
	return ap
}

func (r *podsRig) reports(transition, reason string) []Report {
	var out []Report
	for _, rep := range r.e.History() {
		if rep.Transition == transition && rep.Reason == reason {
			out = append(out, rep)
		}
	}
	return out
}

func TestAct_DeletesOnlyTheApprovedPods(t *testing.T) {
	for name, c := range map[string]struct {
		approved []string
		reason   string // "" acts
	}{
		"the same":            {[]string{"w-0", "w-1"}, ""},
		"in another order":    {[]string{"w-1", "w-0"}, ""},
		"one fewer approved":  {[]string{"w-0"}, ReasonActionChanged},
		"one more approved":   {[]string{"w-0", "w-1", "w-2"}, ReasonActionChanged},
		"another pod":         {[]string{"w-0", "w-9"}, ReasonActionChanged},
		"none":                {nil, ReasonApprovalWithoutPods},
		"one of them doubled": {[]string{"w-0", "w-0"}, ReasonActionChanged},
	} {
		t.Run(name, func(t *testing.T) {
			r := newPodsRig(t, "w-0", "w-1")
			ap := r.approve(0, c.approved...)
			r.plan()
			r.plan() // a refusal is reported once
			if c.reason == "" {
				if len(reportsOf(r.e, TransitionApplied)) != 1 || len(writes(r.kube)) != 2 {
					t.Fatalf("not carried out: %v, %v", writes(r.kube), r.e.History())
				}
				return
			}
			if w := writes(r.kube); len(w) != 0 {
				t.Errorf("wrote %v", w)
			}
			got := r.reports(TransitionFailed, c.reason)
			if len(got) != 1 || !slices.Equal(got[0].Action.Pods, []string{"w-0", "w-1"}) {
				t.Fatalf("reported %+v; want one %s with the pods of now", got, c.reason)
			}
			if c.reason == ReasonActionChanged && !got[0].ApprovedAt.Equal(ap.ApprovedAt) {
				t.Errorf("it turns down the approval of %v, want %v", got[0].ApprovedAt, ap.ApprovedAt)
			}
		})
	}
}

// An approved replace is compared as a restart is: on an approval of other pods,
// or of none, the node is cordoned and no pod deleted. One of the pods of now
// deletes them.
func TestAct_ReplacesOnlyTheApprovedPods(t *testing.T) {
	for name, c := range map[string]struct {
		approved []string
		reason   string
	}{
		"other pods":     {[]string{"w-9"}, ReasonActionChanged},
		"one more":       {[]string{"w-0", "w-9"}, ReasonActionChanged},
		"no pods at all": {nil, ReasonApprovalWithoutPods},
	} {
		t.Run(name, func(t *testing.T) {
			e, kube, _ := newActExecutor(t, &stubCP{}, func(p *mlremediate.Policy) {
				for i := range p.Rules {
					p.Rules[i].Approve = true
				}
			})
			r := &podsRig{t: t, e: e, kube: kube}
			r.plan()
			waiting := reportsOf(e, TransitionProposed)
			approval := func(do string, at int, pods ...string) Approval {
				return Approval{ActionID: waiting[do].Action.ID, PolicyDigest: e.Policy.Digest(), Pods: pods,
					ApprovedAt: e.now().Add(time.Duration(at) * time.Minute), ExpiresAt: e.now().Add(time.Hour)}
			}
			cordon := approval(mlremediate.DoCordonNode, 0)
			e.work = Work{Approved: []Approval{cordon, approval(mlremediate.DoReplace, 0, c.approved...)}}
			r.plan()
			if w := writes(kube); !slices.Equal(w, []string{"patch nodes"}) {
				t.Errorf("wrote %v, want the cordon alone", w)
			}
			if f := reportsOf(e, TransitionFailed)[mlremediate.DoReplace]; f.Reason != c.reason || !slices.Equal(f.Action.Pods, []string{"w-0"}) {
				t.Errorf("replace = %+v, want failed %s with the pods of now", f, c.reason)
			}
			// The reader is its own fake: it learns of the cordon here.
			cordoned := gpuNode("a", true)
			cordoned.Spec.Unschedulable = true
			e.Reader = fake.NewClientBuilder().WithScheme(clientgoscheme.Scheme).
				WithRuntimeObjects(cordoned, gpuNode("b", false), runPod("w-0", "a")).Build()
			e.work = Work{Approved: []Approval{cordon, approval(mlremediate.DoReplace, 1, "w-0")}}
			r.plan()
			if _, ok := reportsOf(e, TransitionApplied)[mlremediate.DoReplace]; !ok || !slices.Contains(writes(kube), "delete pods") {
				t.Errorf("an approval of the pods of now: %v, %v", writes(kube), e.History())
			}
		})
	}
}

// An approval turned down stays so when the pods change back, in this life and
// after a restart. A later approval of the same pods is another one.
func TestAct_AnApprovalTurnedDownIsNeverUsed(t *testing.T) {
	r := newPodsRig(t, "w-0", "w-1")
	r.approve(0, "w-0", "w-1")
	r.sees("w-0")
	r.plan()
	if len(r.reports(TransitionFailed, ReasonActionChanged)) != 1 {
		t.Fatalf("not turned down: %v", r.e.History())
	}
	r.sees("w-0", "w-1")
	r.plan()

	next := newPodsRig(t, "w-0", "w-1")
	next.e.Kube, next.e.recorder, next.kube = r.kube, r.e.recorder, r.kube
	next.e.history, next.e.reported, next.e.shown = nil, map[string]bool{}, map[string]Report{}
	if err := next.e.replay(context.Background()); err != nil {
		t.Fatal(err)
	}
	next.approve(0, "w-0", "w-1")
	next.plan()
	if w := writes(r.kube); len(w) != 0 {
		t.Fatalf("an approval turned down was used: %v", w)
	}
	next.approve(5, "w-0", "w-1")
	next.plan()
	if w := writes(r.kube); len(w) != 2 {
		t.Errorf("the next approval wrote %v; want both pods deleted", w)
	}
}

// The API server refuses the second of three deletions. The executor doesn't go
// on with the third, on that approval never again: the person is asked about
// the pods that are left.
func TestAct_ADeletionThatStopsHalfwayUsesTheApprovalUp(t *testing.T) {
	all, left := []string{"w-0", "w-1", "w-2"}, []string{"w-1", "w-2"}
	r := newPodsRig(t, all...)
	start := r.e.now()
	later := func(minutes int) {
		r.e.Now = func() time.Time { return start.Add(time.Duration(minutes) * time.Minute) }
	}
	refuse := true
	r.kube.PrependReactor("delete", "pods", func(a k8stesting.Action) (bool, runtime.Object, error) {
		if refuse && a.(k8stesting.DeleteAction).GetName() == "w-1" {
			return true, nil, errors.New("the API server is unavailable")
		}
		return false, nil, nil
	})
	const reason = "delete pod w-1: the API server is unavailable"
	exist := func(what string, want ...string) {
		t.Helper()
		pods, err := r.kube.CoreV1().Pods("research").List(context.Background(), metav1.ListOptions{})
		if err != nil {
			t.Fatal(err)
		}
		got := []string{}
		for _, p := range pods.Items {
			got = append(got, p.Name)
		}
		if !samePods(got, want) {
			t.Fatalf("%s: the pods are %q, want %q", what, got, want)
		}
	}

	later(1)
	first := r.approve(0, all...)
	r.plan()
	exist("the deletion stopped", left...)
	got := r.reports(TransitionFailed, reason)
	if len(got) != 1 || !got[0].ApprovedAt.Equal(first.ApprovedAt) || !slices.Equal(got[0].Action.Pods, all) {
		t.Fatalf("reported %+v; want one failure that names the approval of %v", r.e.History(), first.ApprovedAt)
	}

	// The next pull has not taken the approval away yet, and the API server is
	// back: neither the pods seen so far nor those left are deleted on it.
	refuse = false
	r.plan()
	r.sees(left...)
	r.plan()
	exist("on the same approval", left...)

	// Nor after a restart.
	next := newPodsRig(t, left...)
	next.e.Kube, next.e.recorder, next.kube = r.kube, r.e.recorder, r.kube
	next.e.history, next.e.reported, next.e.shown = nil, map[string]bool{}, map[string]Report{}
	if err := next.e.replay(context.Background()); err != nil {
		t.Fatal(err)
	}
	next.e.work = r.e.work
	next.plan()
	exist("on the same approval after a restart", left...)

	// The pull takes it away: the pods left are proposed.
	later(2)
	r.e.work = Work{}
	r.plan()
	proposed := r.reports(TransitionProposed, ReasonAwaitApproval)
	if len(proposed) != 2 || !slices.Equal(proposed[1].Action.Pods, left) {
		t.Fatalf("proposed %+v; want the pods left", proposed)
	}

	// The same error under a second approval is reported again, by its name.
	refuse = true
	later(3)
	second := r.approve(0, left...)
	r.plan()
	exist("the second approval", left...)
	if got = r.reports(TransitionFailed, reason); len(got) != 2 || !got[1].ApprovedAt.Equal(second.ApprovedAt) {
		t.Fatalf("reported %+v; want a second failure that names the approval of %v", got, second.ApprovedAt)
	}

	refuse = false
	later(4)
	r.approve(0, left...)
	r.plan()
	exist("the third approval")
	if len(reportsOf(r.e, TransitionApplied)) != 1 {
		t.Errorf("not reported applied: %v", r.e.History())
	}
}

// Until the executor proposes again, the card shows the pods of the failed
// report, the deleted one too. An approval of those is turned down, with the
// pods that are left.
func TestAct_AnApprovalOfPodsAlreadyDeletedAsksAgain(t *testing.T) {
	all, left := []string{"w-0", "w-1", "w-2"}, []string{"w-1", "w-2"}
	r := newPodsRig(t, all...)
	refuse := true
	r.kube.PrependReactor("delete", "pods", func(a k8stesting.Action) (bool, runtime.Object, error) {
		if refuse && a.(k8stesting.DeleteAction).GetName() == "w-1" {
			return true, nil, errors.New("the API server is unavailable")
		}
		return false, nil, nil
	})
	r.approve(0, all...)
	r.plan()
	refuse = false
	r.sees(left...)
	r.kube.ClearActions()

	second := r.approve(1, all...)
	r.plan()
	if w := writes(r.kube); len(w) != 0 {
		t.Errorf("wrote %v on an approval that names a deleted pod", w)
	}
	got := r.reports(TransitionFailed, ReasonActionChanged)
	if len(got) != 1 || !got[0].ApprovedAt.Equal(second.ApprovedAt) || !slices.Equal(got[0].Action.Pods, left) {
		t.Fatalf("reported %+v; want the second approval turned down, with the pods left", r.e.History())
	}
	r.approve(2, left...)
	r.plan()
	if w := writes(r.kube); len(w) != 2 {
		t.Errorf("the approval of the pods left wrote %v; want both deleted", w)
	}
}

// A long error is cut before it is recorded and reported, and still names the
// approval it turns down.
func TestAct_ALongErrorIsCutToWhatCanBeReported(t *testing.T) {
	long := strings.Repeat("é", 3*maxReason)
	r := newPodsRig(t, "w-0")
	r.kube.PrependReactor("delete", "pods", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New(long)
	})
	ap := r.approve(0, "w-0")
	r.plan()
	got := reportsOf(r.e, TransitionFailed)[mlremediate.DoRestartWorkers]
	if n := utf8.RuneCountInString(got.Reason); n != maxReason || !strings.HasPrefix(got.Reason, "delete pod w-0: é") || !got.ApprovedAt.Equal(ap.ApprovedAt) {
		t.Errorf("reported %d characters for the approval of %v; want %d for %v", n, got.ApprovedAt, maxReason, ap.ApprovedAt)
	}

	// A failure that names no approval is cut too, and still reported once,
	// also after a restart.
	a := mlremediate.Action{ID: "other", Do: mlremediate.DoCordonNode}
	r.e.emitFailed(context.Background(), a, long, r.e.now())
	r.e.failedSeen = nil
	r.e.emitFailed(context.Background(), a, long, r.e.now())
	n := 0
	for _, rep := range r.e.History() {
		if rep.Action.ID == a.ID {
			n++
			if utf8.RuneCountInString(rep.Reason) != maxReason {
				t.Errorf("a cordon's failure has %d characters, want %d", utf8.RuneCountInString(rep.Reason), maxReason)
			}
		}
	}
	if n != 1 {
		t.Errorf("the same long failure was reported %d times, want once", n)
	}
}

// The person is shown the pods of now: a waiting proposal is reported again
// when they change, and after an approval was turned down when they change back.
func TestAct_AProposalIsReportedAgainWhenItsPodsChange(t *testing.T) {
	r := newPodsRig(t, "w-0", "w-1")
	proposed := func() [][]string {
		var out [][]string
		for _, rep := range r.reports(TransitionProposed, ReasonAwaitApproval) {
			out = append(out, rep.Action.Pods)
		}
		return out
	}
	check := func(what string, want ...[]string) {
		t.Helper()
		r.plan() // nothing new: no report
		if got := proposed(); !slices.EqualFunc(got, want, slices.Equal[[]string]) {
			t.Errorf("%s: proposed %q, want %q", what, got, want)
		}
	}
	both, one := []string{"w-0", "w-1"}, []string{"w-0"}
	check("at first", both)
	r.sees(one...)
	r.plan()
	check("a pod went", both, one)
	r.sees(both...)
	r.plan()
	check("and came back", both, one, both)
	r.approve(0, both...)
	r.sees(one...)
	r.plan() // turned down: that report shows the one pod
	r.e.work = Work{}
	check("turned down", both, one, both)
	r.sees(both...)
	r.plan()
	check("and back again", both, one, both, both)
	keys := map[string]bool{}
	for _, rep := range r.e.History() {
		if keys[rep.Key()] {
			t.Errorf("two reports have the key %s", rep.Key())
		}
		keys[rep.Key()] = true
	}
}

// After a restart the newest of the proposals and the approvals turned down is
// what the control plane shows, so no older one is sent after it.
func TestReplay_SendsNoProposalOlderThanATurnedDownApproval(t *testing.T) {
	r := newPodsRig(t, "w-0", "w-1")
	start := r.e.now()
	r.e.Now = func() time.Time { return start.Add(time.Minute) }
	r.approve(0, "w-0", "w-1")
	r.sees("w-0")
	r.plan()
	rs, err := r.e.recorder.Replay(context.Background())
	if err != nil || len(rs) != 2 {
		t.Fatalf("the record holds %v, %v; want the proposal and the refusal", rs, err)
	}
	next := newPodsRig(t, "w-0")
	next.e.Kube, next.e.recorder = r.kube, r.e.recorder
	next.e.history, next.e.reported, next.e.shown, next.e.buffer = nil, map[string]bool{}, map[string]Report{}, Buffer{}
	if err := next.e.replay(context.Background()); err != nil {
		t.Fatal(err)
	}
	if q := next.e.buffer.Peek(10); len(q) != 1 || q[0].Reason != ReasonActionChanged {
		t.Errorf("replayed %+v; want the refusal alone", q)
	}
	next.plan()
	if q := next.e.buffer.Peek(10); len(q) != 2 || q[1].Transition != TransitionProposed || !slices.Equal(q[1].Action.Pods, []string{"w-0"}) {
		t.Errorf("then reported %+v; want the proposal as it is now", q)
	}
}

// A restarted executor knows the pods it last showed: when they changed while it
// was down, the proposal is reported again with those of now. It may repeat the
// newest one, which changes nothing for the person.
func TestReplay_AProposalIsReportedAgainWhenItsPodsChangedMeanwhile(t *testing.T) {
	both, one := []string{"w-0", "w-1"}, []string{"w-0"}
	first := newPodsRig(t, both...)
	start := first.e.now()
	for i, life := range []struct{ pods, replayed, reported []string }{
		{both, both, nil},
		{one, both, one},
		{one, one, nil},
		{both, one, both},
	} {
		r := newPodsRig(t, life.pods...)
		r.e.Kube, r.e.recorder = first.kube, first.e.recorder
		r.e.history, r.e.reported, r.e.shown, r.e.buffer = nil, map[string]bool{}, map[string]Report{}, Buffer{}
		r.e.Now = func() time.Time { return start.Add(time.Duration(i+1) * time.Minute) }
		if err := r.e.replay(context.Background()); err != nil {
			t.Fatal(err)
		}
		r.plan()
		r.plan()
		want := [][]string{life.replayed}
		if life.reported != nil {
			want = append(want, life.reported)
		}
		var got [][]string
		for _, rep := range r.reports(TransitionProposed, ReasonAwaitApproval) {
			got = append(got, rep.Action.Pods)
		}
		if got = slices.CompactFunc(got, slices.Equal[[]string]); !slices.EqualFunc(got, want, slices.Equal[[]string]) {
			t.Errorf("life %d with %q: reported %q, want %q", i+2, life.pods, got, want)
		}
	}
}

// cordon_node deletes no pods: its approval needs none.
func TestAct_AnApprovedCordonNeedsNoPods(t *testing.T) {
	e, kube, _ := newActExecutor(t, &stubCP{}, func(p *mlremediate.Policy) {
		p.Rules = []mlremediate.Rule{{On: mlremediate.TriggerGPUError, Do: []string{mlremediate.DoCordonNode}, Approve: true}}
	})
	ctx := context.Background()
	if err := e.PlanOnce(ctx); err != nil {
		t.Fatal(err)
	}
	e.work = Work{Approved: []Approval{{ActionID: reportsOf(e, TransitionProposed)[mlremediate.DoCordonNode].Action.ID,
		PolicyDigest: e.Policy.Digest(), ExpiresAt: e.now().Add(time.Hour)}}}
	if err := e.PlanOnce(ctx); err != nil {
		t.Fatal(err)
	}
	n, err := kube.CoreV1().Nodes().Get(ctx, "a", metav1.GetOptions{})
	if err != nil || !n.Spec.Unschedulable {
		t.Errorf("the approved cordon was not applied: %v, %v", e.History(), err)
	}
}

// A pull says that approved pods are compared, and a report names the approval
// it turns down.
func TestClient_SaysItComparesAndNamesTheApproval(t *testing.T) {
	cp := &stubCP{work: Work{Cursor: "c1"}}
	e, _ := newTestExecutor(t, cp)
	at := time.Date(2026, 12, 10, 12, 0, 0, 123456000, time.UTC)
	if err := e.CP.Report(context.Background(), "d", "act", []Report{{Transition: TransitionFailed, Reason: ReasonActionChanged, ApprovedAt: at}}); err != nil {
		t.Fatal(err)
	}
	cp.mu.Lock()
	if got := cp.reports; len(got) != 1 || !got[0].ApprovedAt.Equal(at) {
		t.Errorf("reported %+v; want the approval of %v", got, at)
	}
	cp.mu.Unlock()

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); e.pullLoop(ctx) }()
	testkit.Eventually(t, "the first pull", func() bool {
		cp.mu.Lock()
		defer cp.mu.Unlock()
		return len(cp.pulls) > 0
	})
	cancel()
	<-done
	cp.mu.Lock()
	defer cp.mu.Unlock()
	if !cp.pulls[0].Executor.ComparesApprovedPods {
		t.Error("the pull does not say that approved pods are compared")
	}
}
