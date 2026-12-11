package mlremediator

import (
	"context"
	"testing"
	"time"

	coordinationv1 "k8s.io/api/coordination/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynfake "k8s.io/client-go/dynamic/fake"
	kubefake "k8s.io/client-go/kubernetes/fake"

	"github.com/reliant-labs/forge/pkg/mlremediate"
)

func jobSet(uid string) *unstructured.Unstructured {
	u := &unstructured.Unstructured{}
	u.SetAPIVersion("jobset.x-k8s.io/v1alpha2")
	u.SetKind("JobSet")
	u.SetNamespace("research")
	u.SetName("train")
	u.SetUID(typesUID(uid))
	u.SetResourceVersion("7")
	return u
}

// newActExecutor is an executor in mode act whose reader and writer see the
// same cluster: nodes a (GPUProblem) and b, the JobSet train (uid js-uid)
// and its pod w-0 on a, and the executor's Lease.
func newActExecutor(t *testing.T, cp *stubCP, mut func(*mlremediate.Policy), objs ...runtime.Object) (*Executor, *kubefake.Clientset, *dynfake.FakeDynamicClient) {
	t.Helper()
	if len(objs) == 0 {
		objs = []runtime.Object{gpuNode("a", true), gpuNode("b", false), runPod("w-0", "a")}
	}
	e, _ := newTestExecutor(t, cp, objs...)
	lease := &coordinationv1.Lease{ObjectMeta: metav1.ObjectMeta{Name: LeaseName, Namespace: "forge-ml-remediation"}}
	kube := kubefake.NewSimpleClientset(append(append([]runtime.Object{}, objs...), lease)...)
	scheme := runtime.NewScheme()
	dyn := dynfake.NewSimpleDynamicClientWithCustomListKinds(scheme,
		map[schema.GroupVersionResource]string{gvrJobSet: "JobSetList"}, jobSet("js-uid"))
	p := mlremediate.DefaultPolicy("k3d-x")
	p.Mode, p.Namespaces = mlremediate.ModeAct, []string{"research"}
	if mut != nil {
		mut(&p)
	}
	e.Policy, e.Kube, e.Dynamic = p, kube, dyn
	e.recorder = Recorder{Kube: kube}
	return e, kube, dyn
}

func reportsOf(e *Executor, transition string) map[string]Report {
	out := map[string]Report{}
	for _, r := range e.History() {
		if r.Transition == transition {
			out[r.Action.Do] = r
		}
	}
	return out
}

// gpu_error on a: cordon (spec and annotation), the run's pod deleted, and
// once the next attempt is Ready the resume is applied and the JobSet is
// marked with the replace's id, under a UID/resourceVersion precondition. A
// replan repeats nothing. The budget is exactly cordon plus replace: resume
// changes nothing on the cluster and spends none.
func TestAct_CordonReplaceResumeMark(t *testing.T) {
	cp := &stubCP{}
	e, kube, dyn := newActExecutor(t, cp, func(p *mlremediate.Policy) { p.MaxActionsPerHour = 2 })
	ctx := context.Background()
	if err := e.PlanOnce(ctx); err != nil {
		t.Fatal(err)
	}
	applied := reportsOf(e, TransitionApplied)
	if applied[mlremediate.DoCordonNode].Action.ID == "" || applied[mlremediate.DoReplace].Action.ID == "" {
		t.Fatalf("applied = %v", applied)
	}
	if _, ok := applied[mlremediate.DoResume]; ok {
		t.Fatal("resume applied before the run restarted")
	}
	n, _ := kube.CoreV1().Nodes().Get(ctx, "a", metav1.GetOptions{})
	if !n.Spec.Unschedulable || n.Annotations[mlremediate.AnnotationRemediation] != applied[mlremediate.DoCordonNode].Action.ID {
		t.Errorf("node a: unschedulable=%v annotations=%v", n.Spec.Unschedulable, n.Annotations)
	}
	if _, err := kube.CoreV1().Pods("research").Get(ctx, "w-0", metav1.GetOptions{}); err == nil {
		t.Error("the run's pod on a was not deleted")
	}

	// The gang restarts on b with restart-attempt 1, Ready.
	next := runPod("w-0-r1", "b")
	next.Labels[mlremediate.LabelRestartAttempt] = "1"
	next.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}
	if _, err := kube.CoreV1().Pods("research").Create(ctx, next, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := e.PlanOnce(ctx); err != nil {
		t.Fatal(err)
	}
	applied = reportsOf(e, TransitionApplied)
	if _, ok := applied[mlremediate.DoResume]; !ok {
		t.Fatalf("resume not applied after the restart: %v", e.History())
	}
	if e.Halted() {
		t.Error("halted though only cordon and replace spent the budget")
	}
	js, err := dyn.Resource(gvrJobSet).Namespace("research").Get(ctx, "train", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got := js.GetAnnotations()[mlremediate.AnnotationRemediation]; got != applied[mlremediate.DoReplace].Action.ID {
		t.Errorf("JobSet completion annotation = %q, want the replace id %s", got, applied[mlremediate.DoReplace].Action.ID)
	}

	// A replan (the reader still sees the old state) repeats nothing.
	before := len(kube.Actions())
	n0 := len(e.History())
	if err := e.PlanOnce(ctx); err != nil {
		t.Fatal(err)
	}
	for _, a := range kube.Actions()[before:] {
		if v := a.GetVerb(); v == "patch" || v == "delete" {
			t.Errorf("replan wrote %s %s", v, a.GetResource().Resource)
		}
	}
	if len(e.History()) != n0 {
		t.Errorf("replan emitted %d more reports", len(e.History())-n0)
	}
}

// A JobSet replaced since the plan (same name, another UID) is not marked.
func TestAct_MarkRefusesAReplacedJobSet(t *testing.T) {
	e, _, dyn := newActExecutor(t, &stubCP{}, nil)
	a := mlremediate.Action{ID: "x", Run: &mlremediate.Run{UID: "old-uid", Name: "train", Namespace: "research", Kind: "JobSet"}}
	if err := e.markJobSet(context.Background(), a, "x"); err == nil {
		t.Fatal("marked a JobSet of another UID")
	}
	js, _ := dyn.Resource(gvrJobSet).Namespace("research").Get(context.Background(), "train", metav1.GetOptions{})
	if js.GetAnnotations()[mlremediate.AnnotationRemediation] != "" {
		t.Error("the replaced JobSet carries the record")
	}
}

// A node someone else cordoned (NVSentinel, a person) is never cordoned
// again; replace still moves the run off it, without touching the node.
func TestAct_UpstreamCordonIsNotRepeated(t *testing.T) {
	a := gpuNode("a", true)
	a.Spec.Unschedulable = true
	e, kube, _ := newActExecutor(t, &stubCP{}, nil, a, gpuNode("b", false), gpuNode("c", false), runPod("w-0", "a"))
	ctx := context.Background()
	if err := e.PlanOnce(ctx); err != nil {
		t.Fatal(err)
	}
	applied := reportsOf(e, TransitionApplied)
	if _, ok := applied[mlremediate.DoCordonNode]; ok {
		t.Error("cordoned a node already cordoned upstream")
	}
	if _, ok := applied[mlremediate.DoReplace]; !ok {
		t.Errorf("replace not applied: %v", e.History())
	}
	for _, act := range kube.Actions() {
		if act.GetVerb() == "patch" && act.GetResource().Resource == "nodes" {
			t.Error("patched the upstream-cordoned node")
		}
	}
}

// At max_actions_per_hour the executor halts (R7): the over-budget action
// is suppressed, the Lease carries the halt, later triggers only propose,
// and removing the annotation resumes with a fresh count.
func TestAct_BudgetHaltsUntilResumed(t *testing.T) {
	e, kube, _ := newActExecutor(t, &stubCP{}, func(p *mlremediate.Policy) { p.MaxActionsPerHour = 1 })
	ctx := context.Background()
	if err := e.PlanOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if _, ok := reportsOf(e, TransitionApplied)[mlremediate.DoCordonNode]; !ok {
		t.Fatalf("the first action was not applied: %v", e.History())
	}
	sup := reportsOf(e, TransitionSuppressed)
	if sup[mlremediate.DoReplace].Reason != mlremediate.SuppressedBudget {
		t.Errorf("replace = %+v, want suppressed budget", sup[mlremediate.DoReplace])
	}
	if !e.Halted() {
		t.Fatal("not halted at the cap")
	}
	lease, _ := kube.CoordinationV1().Leases("forge-ml-remediation").Get(ctx, LeaseName, metav1.GetOptions{})
	if lease.Annotations[AnnotationHalted] == "" {
		t.Error("the Lease does not carry the halt")
	}
	if _, err := kube.CoreV1().Pods("research").Get(ctx, "w-0", metav1.GetOptions{}); err != nil {
		t.Error("a halted executor deleted the run's pod")
	}

	// A person removes the annotation: resumed, the count restarts.
	lease.Annotations = nil
	if _, err := kube.CoordinationV1().Leases("forge-ml-remediation").Update(ctx, lease, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	e.Now = func() time.Time { return time.Date(2026, 12, 10, 12, 1, 0, 0, time.UTC) }
	e.syncHalt(ctx)
	if e.Halted() {
		t.Fatal("still halted after the annotation was removed")
	}
	e.mu.Lock()
	recent := e.recentLocked(e.now())
	e.mu.Unlock()
	if len(recent) != 0 {
		t.Errorf("the budget did not restart on resume: %v", recent)
	}
}

// A halt reported by the control plane stops acting, and its lifting after
// the control plane saw the local halt (ResumeMlRemediation) resumes.
func TestAct_ControlPlaneHaltAndResume(t *testing.T) {
	e, kube, _ := newActExecutor(t, &stubCP{}, nil)
	ctx := context.Background()
	e.work = Work{Halted: true, HaltReason: "storm"}
	if err := e.PlanOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if len(reportsOf(e, TransitionApplied)) != 0 {
		t.Fatal("acted while the control plane reports a halt")
	}
	for _, act := range kube.Actions() {
		if act.GetVerb() == "patch" && act.GetResource().Resource == "nodes" {
			t.Fatal("cordoned while halted")
		}
	}
	e.halt(ctx, "local")
	e.syncHalt(ctx) // the control plane has seen it
	e.work, e.workFresh = Work{}, true
	e.syncHalt(ctx)
	if e.Halted() {
		t.Error("ResumeMlRemediation (halted → not halted on a pull) did not resume")
	}
}

// approve = True: no approval proposes and waits; another digest is
// config_skew; an expired one is stale; a matching one acts.
func TestAct_Approval(t *testing.T) {
	approveAll := func(p *mlremediate.Policy) {
		for i := range p.Rules {
			p.Rules[i].Approve = true
		}
	}
	ctx := context.Background()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

	e, kube, _ := newActExecutor(t, &stubCP{}, approveAll)
	if err := e.PlanOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if len(reportsOf(e, TransitionApplied)) != 0 {
		t.Fatal("acted without an approval")
	}
	prop := reportsOf(e, TransitionProposed)[mlremediate.DoCordonNode]
	if prop.Reason != ReasonAwaitApproval {
		t.Fatalf("cordon = %+v, want proposed awaiting approval", prop)
	}
	id := prop.Action.ID

	for _, tc := range []struct {
		name   string
		ap     Approval
		reason string
	}{
		{"another digest", Approval{ActionID: id, PolicyDigest: "other", ExpiresAt: now.Add(time.Hour)}, ReasonConfigSkew},
		{"expired", Approval{ActionID: id, PolicyDigest: e.Policy.Digest(), ExpiresAt: now.Add(-time.Minute)}, ReasonStale},
	} {
		e.work = Work{Approved: []Approval{tc.ap}}
		if err := e.PlanOnce(ctx); err != nil {
			t.Fatal(err)
		}
		found := false
		for _, r := range e.History() {
			if r.Action.ID == id && r.Transition == TransitionFailed && r.Reason == tc.reason {
				found = true
				if r.OccurrenceID == OccurrenceOnce || r.OccurrenceID == "" {
					t.Errorf("%s: failed carries occurrence %q, want a fresh id", tc.name, r.OccurrenceID)
				}
			}
		}
		if !found {
			t.Errorf("%s: no failed %s report", tc.name, tc.reason)
		}
	}
	// The same refusal replanned adds no event.
	n := len(e.History())
	if err := e.PlanOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if len(e.History()) != n {
		t.Errorf("a repeated refusal added %d reports", len(e.History())-n)
	}

	e.work = Work{Approved: []Approval{{ActionID: id, PolicyDigest: e.Policy.Digest(), ExpiresAt: now.Add(30 * time.Minute)}}}
	if err := e.PlanOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if reportsOf(e, TransitionApplied)[mlremediate.DoCordonNode].Action.ID != id {
		t.Errorf("the approved cordon was not applied: %v", e.History())
	}
	nd, _ := kube.CoreV1().Nodes().Get(ctx, "a", metav1.GetOptions{})
	if !nd.Spec.Unschedulable {
		t.Error("node a not cordoned after the approval")
	}
}

// A resume whose run never restarts fails after ResumeTimeout.
func TestAct_ResumeTimesOut(t *testing.T) {
	e, _, _ := newActExecutor(t, &stubCP{}, nil)
	ctx := context.Background()
	if err := e.PlanOnce(ctx); err != nil {
		t.Fatal(err)
	}
	e.ResumeTimeout = time.Minute
	e.Now = func() time.Time { return time.Date(2026, 12, 10, 12, 5, 0, 0, time.UTC) }
	if err := e.PlanOnce(ctx); err != nil {
		t.Fatal(err)
	}
	f := reportsOf(e, TransitionFailed)[mlremediate.DoResume]
	if f.Reason != ReasonResumeTimeout {
		t.Errorf("resume = %+v, want failed %s", f, ReasonResumeTimeout)
	}
}
