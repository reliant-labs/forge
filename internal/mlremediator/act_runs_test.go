package mlremediator

import (
	"context"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/reliant-labs/forge/pkg/mlremediate"
)

func withSignals(e *Executor, ss ...Signal) {
	e.mu.Lock()
	e.signals = ss
	e.mu.Unlock()
}

// A run-stalled signal for the JobSet: dump is recorded on each pod (no
// budget, nothing changed in the pods), restart_workers deletes every pod
// of the current attempt (one budget unit), and once the next attempt is
// Ready the resume is applied and the JobSet marked with the restart's id.
// A replan repeats nothing.
func TestAct_HangDumpRestartResume(t *testing.T) {
	objs := []runtime.Object{gpuNode("a", false), gpuNode("b", false), runPod("w-0", "a"), runPod("w-1", "b")}
	e, kube, dyn := newActExecutor(t, &stubCP{}, func(p *mlremediate.Policy) {
		p.MaxActionsPerHour = 1
		p.Rules = []mlremediate.Rule{{On: mlremediate.TriggerHang, Do: []string{mlremediate.DoDump, mlremediate.DoRestartWorkers, mlremediate.DoResume}}}
	}, objs...)
	ctx := context.Background()
	withSignals(e, Signal{FindingID: "f1", RuleID: mlremediate.RuleRunStalled, RunUID: "js-uid", ObservedAt: e.now()})
	if err := e.PlanOnce(ctx); err != nil {
		t.Fatal(err)
	}
	applied := reportsOf(e, TransitionApplied)
	dump, restart := applied[mlremediate.DoDump], applied[mlremediate.DoRestartWorkers]
	if dump.Action.ID == "" || restart.Action.ID == "" {
		t.Fatalf("applied = %v", applied)
	}
	if dump.Reason != ReasonDumpRequested {
		t.Errorf("dump reason = %q", dump.Reason)
	}
	if restart.Action.Subject.Kind != "JobSet" || restart.Action.Subject.Name != "train" {
		t.Errorf("subject = %+v", restart.Action.Subject)
	}
	for _, p := range []string{"w-0", "w-1"} {
		if _, err := kube.CoreV1().Pods("research").Get(ctx, p, metav1.GetOptions{}); err == nil {
			t.Errorf("pod %s of the hung attempt was not deleted", p)
		}
	}
	evs, _ := kube.CoreV1().Events("research").List(ctx, metav1.ListOptions{})
	dumps := 0
	for _, ev := range evs.Items {
		if ev.Annotations[AnnotationDumpRequest] == dump.Action.ID && ev.InvolvedObject.Kind == "Pod" {
			dumps++
		}
	}
	if dumps != 2 {
		t.Errorf("dump request events on pods = %d, want 2", dumps)
	}
	nodeEvents, _ := kube.CoreV1().Events("default").List(ctx, metav1.ListOptions{})
	for _, ev := range nodeEvents.Items {
		if ev.InvolvedObject.Kind == "Node" && ev.InvolvedObject.Name == "train" {
			t.Errorf("a run action was recorded on a Node named after the run: %s", ev.Name)
		}
	}
	for _, a := range kube.Actions() {
		if a.GetSubresource() == "exec" {
			t.Fatal("the executor exec'd into a pod")
		}
	}
	if e.Halted() {
		t.Fatal("halted: dump must not spend the budget of 1")
	}

	next := runPod("w-0-r1", "b")
	next.Labels[mlremediate.LabelRestartAttempt] = "1"
	next.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}
	if _, err := kube.CoreV1().Pods("research").Create(ctx, next, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := e.PlanOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if _, ok := reportsOf(e, TransitionApplied)[mlremediate.DoResume]; !ok {
		t.Fatalf("resume not applied: %v", e.History())
	}
	js, _ := dyn.Resource(gvrJobSet).Namespace("research").Get(ctx, "train", metav1.GetOptions{})
	if got := js.GetAnnotations()[mlremediate.AnnotationRemediation]; got != restart.Action.ID {
		t.Errorf("JobSet mark = %q, want the restart id %s", got, restart.Action.ID)
	}
	before, n0 := len(kube.Actions()), len(e.History())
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

// restart_workers leaves a pod that is already the next attempt.
func TestAct_RestartWorkersSkipsTheNextAttempt(t *testing.T) {
	e, kube, _ := newActExecutor(t, &stubCP{}, nil, gpuNode("a", false), runPod("w-0", "a"))
	moved := runPod("w-1", "a")
	moved.Labels[mlremediate.LabelRestartAttempt] = "1"
	if _, err := kube.CoreV1().Pods("research").Create(context.Background(), moved, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	a := mlremediate.Action{ID: "x", Do: mlremediate.DoRestartWorkers, Pods: []string{"w-0", "w-1"},
		Run: &mlremediate.Run{UID: "js-uid", Name: "train", Namespace: "research", Kind: "JobSet", Attempt: 0}}
	if err := e.restartWorkers(context.Background(), a); err != nil {
		t.Fatal(err)
	}
	if _, err := kube.CoreV1().Pods("research").Get(context.Background(), "w-1", metav1.GetOptions{}); err != nil {
		t.Error("deleted a pod of the next attempt")
	}
	if _, err := kube.CoreV1().Pods("research").Get(context.Background(), "w-0", metav1.GetOptions{}); err == nil {
		t.Error("left the hung attempt's pod")
	}
}

// A straggler-rank signal: the rank's node is cordoned (the planner cordons
// before a replace even when the rule lists no cordon_node), its pod
// deleted, the other rank's pod kept.
func TestAct_StragglerCordonsAndReplaces(t *testing.T) {
	objs := []runtime.Object{gpuNode("a", false), gpuNode("b", false), gpuNode("c", false), runPod("w-0", "a"), runPod("w-1", "b")}
	e, kube, _ := newActExecutor(t, &stubCP{}, func(p *mlremediate.Policy) {
		p.Rules = []mlremediate.Rule{{On: mlremediate.TriggerStraggler, Do: []string{mlremediate.DoReplace, mlremediate.DoResume}}}
	}, objs...)
	ctx := context.Background()
	withSignals(e, Signal{FindingID: "s1", RuleID: mlremediate.RuleStragglerRank, RunUID: "js-uid", Rank: 1, Pod: "w-1", Node: "b",
		ObservedAt: e.now(), Since: e.now().Add(-time.Minute)})
	if err := e.PlanOnce(ctx); err != nil {
		t.Fatal(err)
	}
	replace := reportsOf(e, TransitionApplied)[mlremediate.DoReplace]
	if replace.Action.Subject.Name != "b" || !strings.Contains(replace.Action.Reason, "straggler") {
		t.Fatalf("replace = %+v", replace.Action)
	}
	n, _ := kube.CoreV1().Nodes().Get(ctx, "b", metav1.GetOptions{})
	cordon := reportsOf(e, TransitionApplied)[mlremediate.DoCordonNode]
	if !n.Spec.Unschedulable || cordon.Action.ID == "" || n.Annotations[mlremediate.AnnotationRemediation] != cordon.Action.ID {
		t.Errorf("node b not cordoned: %v %v", n.Spec.Unschedulable, n.Annotations)
	}
	if _, err := kube.CoreV1().Pods("research").Get(ctx, "w-1", metav1.GetOptions{}); err == nil {
		t.Error("the straggler's pod was not deleted")
	}
	if _, err := kube.CoreV1().Pods("research").Get(ctx, "w-0", metav1.GetOptions{}); err != nil {
		t.Error("deleted the healthy rank's pod")
	}
}
