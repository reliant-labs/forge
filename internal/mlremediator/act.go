package mlremediator

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"time"

	"github.com/google/uuid"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"

	"github.com/reliant-labs/forge/pkg/mlremediate"
)

// Act mode (docs/proposals/ml-remediation.md §2.5, §3, §4): check, act,
// mark. Each action of the plan is carried out at most once:
//
//   - check: an action already reported applied (its Event, replayed after a
//     restart) or whose subject carries forge.dev/remediation=<its id> is
//     done, and is reported, never repeated;
//   - act: cordon_node patches spec.unschedulable and the annotation;
//     replace deletes the run's pods on the node (short grace, UID
//     precondition), cordoning first when nothing else did; resume waits
//     for the next attempt (restart-attempt moved, pods Ready) and then
//     marks the JobSet's completion annotation, with a UID and
//     resourceVersion precondition;
//   - mark: every transition is reported with an occurrence id and recorded
//     as an Event.
//
// Guards, before acting: the planner's invariants (max_cordoned, the last
// schedulable node) and budget, counted from the local record; a halt (R7)
// turns every action into a suppressed proposal; a rule with approve = True
// waits for a pulled approval of this action id, this policy digest, not
// expired.

// The reasons a report gives.
const (
	ReasonStale         = "stale"
	ReasonConfigSkew    = "config_skew"
	ReasonBudget        = "budget"
	ReasonAwaitApproval = "awaiting_approval"
	ReasonHalted        = "halted"
	ReasonResumeTimeout = "resume_timeout"
)

// The JobSet the executor marks on completion.
var gvrJobSet = schema.GroupVersionResource{Group: "jobset.x-k8s.io", Version: "v1alpha2", Resource: "jobsets"}

// replaceGrace is the grace period of a run's pods replace deletes: short,
// so the gang restarts quickly; the run checkpoints, it does not drain.
const replaceGrace int64 = 5

// pendingResume is a resume waiting for the run's next attempt.
type pendingResume struct {
	action  mlremediate.Action
	replace string // the replace action id, written on the JobSet
	since   time.Time
}

func (e *Executor) resumeTimeout() time.Duration {
	if e.ResumeTimeout > 0 {
		return e.ResumeTimeout
	}
	return 10 * time.Minute
}

// halted reports whether the executor is halted, and why.
func (e *Executor) haltState() (bool, string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.work.Halted {
		return true, "control plane: " + e.work.HaltReason
	}
	return e.halted, e.haltReason
}

// act carries out a plan in mode act and returns nothing: every transition
// is emitted as it happens.
func (e *Executor) act(ctx context.Context, res mlremediate.Result, now time.Time) {
	e.syncHalt(ctx)
	planned := map[string]mlremediate.Action{}
	for _, a := range res.Actions {
		planned[a.Subject.Name+"\x00"+a.Do] = a
	}
	for _, a := range res.Actions {
		e.actOne(ctx, a, planned, now)
	}
	e.checkResumes(ctx, now)
}

func (e *Executor) wasApplied(id string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, r := range e.history {
		if r.Action.ID == id && r.Transition == TransitionApplied {
			return true
		}
	}
	return false
}

func (e *Executor) emitOnce(ctx context.Context, a mlremediate.Action, transition, reason string, now time.Time) {
	e.Emit(ctx, Report{Action: a, Transition: transition, OccurrenceID: OccurrenceOnce, Reason: reason, At: now})
}

// emitFailed reports a failed attempt once per (action, reason): a fresh
// occurrence id the first time, so a later failure for another reason is
// its own event, and replanning the same refusal adds none.
func (e *Executor) emitFailed(ctx context.Context, a mlremediate.Action, reason string, now time.Time) {
	key := a.ID + "\x00" + reason
	e.mu.Lock()
	if e.failedSeen == nil {
		e.failedSeen = map[string]bool{}
	}
	for _, r := range e.history {
		if r.Action.ID == a.ID && r.Transition == TransitionFailed && r.Reason == reason {
			e.failedSeen[key] = true
		}
	}
	seen := e.failedSeen[key]
	e.failedSeen[key] = true
	e.mu.Unlock()
	if seen {
		return
	}
	e.Emit(ctx, Report{Action: a, Transition: TransitionFailed, OccurrenceID: uuid.NewString(), Reason: reason, At: now})
}

func (e *Executor) actOne(ctx context.Context, a mlremediate.Action, planned map[string]mlremediate.Action, now time.Time) {
	if e.wasApplied(a.ID) {
		return
	}
	approval, hasApproval := e.approvalFor(a.ID)

	if a.State == mlremediate.StateSuppressed {
		if hasApproval && a.Suppression == mlremediate.SuppressedBudget {
			e.emitFailed(ctx, a, ReasonBudget, now)
		}
		e.emitOnce(ctx, a, TransitionSuppressed, a.Suppression, now)
		if a.Suppression == mlremediate.SuppressedBudget {
			e.halt(ctx, fmt.Sprintf("max_actions_per_hour %d reached at %s", e.Policy.MaxActionsPerHour, now.UTC().Format(time.RFC3339)))
		}
		return
	}
	if halted, why := e.haltState(); halted {
		// R7: a halted executor only proposes.
		e.emitOnce(ctx, a, TransitionSuppressed, ReasonHalted+": "+why, now)
		return
	}
	if a.Approve {
		switch {
		case !hasApproval:
			e.emitOnce(ctx, a, TransitionProposed, ReasonAwaitApproval, now)
			return
		case approval.PolicyDigest != e.Policy.Digest():
			e.emitFailed(ctx, a, ReasonConfigSkew, now)
			return
		case !approval.ExpiresAt.IsZero() && now.After(approval.ExpiresAt):
			e.emitFailed(ctx, a, ReasonStale, now)
			return
		}
	}
	// resume changes nothing on the cluster, so it spends no budget (the
	// planner does not count it either).
	if a.Do != mlremediate.DoResume && !e.spendBudget(now) {
		// The planner counted the same record, so this is a race with an
		// action applied since: treat it as the cap.
		e.emitOnce(ctx, a, TransitionSuppressed, ReasonBudget, now)
		e.halt(ctx, "max_actions_per_hour reached")
		return
	}
	var err error
	switch a.Do {
	case mlremediate.DoCordonNode:
		err = e.cordon(ctx, a.Subject.Name, a.ID)
	case mlremediate.DoReplace:
		_, cordonPlanned := planned[a.Subject.Name+"\x00"+mlremediate.DoCordonNode]
		err = e.replace(ctx, a, !cordonPlanned)
	case mlremediate.DoResume:
		e.queueResume(a, planned[a.Subject.Name+"\x00"+mlremediate.DoReplace], now)
		return
	case mlremediate.DoRewind:
		err = e.rewind(ctx, a)
	default:
		return
	}
	if err != nil {
		e.emitFailed(ctx, a, err.Error(), now)
		return
	}
	e.emitOnce(ctx, a, TransitionApplied, "", now)
}

// spendBudget is the executor's own count over the sliding hour, from its
// local record (§4.1): authoritative for acting.
func (e *Executor) spendBudget(now time.Time) bool {
	limit := e.Policy.MaxActionsPerHour
	if limit == 0 {
		return true
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.recentLocked(now)) < limit
}

func (e *Executor) approvalFor(id string) (Approval, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, ap := range e.work.Approved {
		if ap.ActionID == id {
			return ap, true
		}
	}
	return Approval{}, false
}

// cordon marks the node unschedulable and annotates it with the action id.
// A node already annotated with that id is done.
func (e *Executor) cordon(ctx context.Context, node, id string) error {
	n, err := e.Kube.CoreV1().Nodes().Get(ctx, node, metav1.GetOptions{})
	if err != nil {
		return fmt.Errorf("get node: %w", err)
	}
	if n.Annotations[mlremediate.AnnotationRemediation] == id && n.Spec.Unschedulable {
		return nil
	}
	patch, _ := json.Marshal(map[string]any{
		"metadata": map[string]any{"annotations": map[string]string{mlremediate.AnnotationRemediation: id},
			"resourceVersion": n.ResourceVersion},
		"spec": map[string]any{"unschedulable": true},
	})
	if _, err := e.Kube.CoreV1().Nodes().Patch(ctx, node, types.MergePatchType, patch, metav1.PatchOptions{}); err != nil {
		return fmt.Errorf("cordon: %w", err)
	}
	return nil
}

// replace deletes the run's pods on the node, so its failure policy
// restarts the gang elsewhere. When the plan cordons nothing (a rule
// without cordon_node) and the node is still schedulable and Ready, it
// cordons first, or the pods would come straight back.
func (e *Executor) replace(ctx context.Context, a mlremediate.Action, cordonFirst bool) error {
	if a.Run == nil {
		return fmt.Errorf("replace without a run")
	}
	if done, err := e.jobSetMarked(ctx, a); err == nil && done {
		return nil
	}
	if cordonFirst {
		n, err := e.Kube.CoreV1().Nodes().Get(ctx, a.Subject.Name, metav1.GetOptions{})
		if err != nil {
			return fmt.Errorf("get node: %w", err)
		}
		if !n.Spec.Unschedulable && nodeReady(n) {
			if err := e.cordon(ctx, a.Subject.Name, a.ID); err != nil {
				return err
			}
		}
	}
	grace := replaceGrace
	for _, name := range a.Pods {
		pod, err := e.Kube.CoreV1().Pods(a.Run.Namespace).Get(ctx, name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			continue
		}
		if err != nil {
			return fmt.Errorf("get pod %s: %w", name, err)
		}
		if pod.Spec.NodeName != a.Subject.Name {
			continue // already rescheduled: not the pod the plan named
		}
		uid := pod.UID
		err = e.Kube.CoreV1().Pods(a.Run.Namespace).Delete(ctx, name, metav1.DeleteOptions{
			GracePeriodSeconds: &grace, Preconditions: &metav1.Preconditions{UID: &uid}})
		if err != nil && !apierrors.IsNotFound(err) && !apierrors.IsConflict(err) {
			return fmt.Errorf("delete pod %s: %w", name, err)
		}
	}
	return nil
}

func nodeReady(n *corev1.Node) bool {
	for _, c := range n.Status.Conditions {
		if c.Type == corev1.NodeReady {
			return c.Status == corev1.ConditionTrue
		}
	}
	return false
}

func (e *Executor) queueResume(a mlremediate.Action, replace mlremediate.Action, now time.Time) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.resumes == nil {
		e.resumes = map[string]*pendingResume{}
	}
	if _, ok := e.resumes[a.ID]; ok {
		return
	}
	e.resumes[a.ID] = &pendingResume{action: a, replace: replace.ID, since: now}
}

// checkResumes applies each pending resume whose run restarted (the
// restart-attempt label moved and every pod of the new attempt is Ready)
// and fails one past ResumeTimeout. A JobSet's completion annotation is
// written once the resume is applied.
func (e *Executor) checkResumes(ctx context.Context, now time.Time) {
	e.mu.Lock()
	var pend []*pendingResume
	for _, p := range e.resumes {
		pend = append(pend, p)
	}
	e.mu.Unlock()
	for _, p := range pend {
		a := p.action
		ok, err := e.restarted(ctx, a)
		switch {
		case err == nil && ok:
			a.Reason += "; restarted"
			e.Emit(ctx, Report{Action: p.action, Transition: TransitionApplied, OccurrenceID: OccurrenceOnce,
				TimeToResumeSeconds: int64(now.Sub(p.since).Seconds()), At: now})
			if p.action.Run != nil && p.action.Run.Kind == "JobSet" {
				mark := p.replace
				if mark == "" {
					mark = p.action.ID
				}
				if err := e.markJobSet(ctx, p.action, mark); err != nil {
					e.Log.Error(err, "mark the JobSet's completion", "jobset", p.action.Run.Name)
				}
			}
		case now.Sub(p.since) > e.resumeTimeout():
			e.emitFailed(ctx, p.action, ReasonResumeTimeout, now)
		default:
			continue
		}
		e.mu.Lock()
		delete(e.resumes, a.ID)
		e.mu.Unlock()
	}
	if len(pend) > 0 {
		time.AfterFunc(2*time.Second, e.Poke)
	}
}

// restarted says whether the run's next attempt is up: for a JobSet, pods
// of an attempt above the action's, all Ready; for a plain Job, a Ready pod
// that is not one replace deleted.
func (e *Executor) restarted(ctx context.Context, a mlremediate.Action) (bool, error) {
	if a.Run == nil {
		return false, fmt.Errorf("resume without a run")
	}
	sel := mlremediate.LabelJobSetUID + "=" + a.Run.UID
	if a.Run.Kind == "Job" {
		sel = "batch.kubernetes.io/controller-uid=" + a.Run.UID
	}
	pods, err := e.Kube.CoreV1().Pods(a.Run.Namespace).List(ctx, metav1.ListOptions{LabelSelector: sel})
	if err != nil {
		return false, err
	}
	old := map[string]bool{}
	for _, p := range a.Pods {
		old[p] = true
	}
	n := 0
	for i := range pods.Items {
		p := &pods.Items[i]
		if p.DeletionTimestamp != nil || p.Status.Phase == corev1.PodSucceeded || p.Status.Phase == corev1.PodFailed {
			continue
		}
		if a.Run.Kind == "JobSet" {
			attempt, _ := strconv.Atoi(p.Labels[mlremediate.LabelRestartAttempt])
			if attempt <= a.Run.Attempt {
				continue
			}
		} else if old[p.Name] {
			continue
		}
		if !podReady(p) {
			return false, nil
		}
		n++
	}
	return n > 0, nil
}

func podReady(p *corev1.Pod) bool {
	for _, c := range p.Status.Conditions {
		if c.Type == corev1.PodReady {
			return c.Status == corev1.ConditionTrue
		}
	}
	return false
}

// jobSetMarked says whether the run's JobSet already carries this action's
// completion annotation (a restart after marking repeats nothing).
func (e *Executor) jobSetMarked(ctx context.Context, a mlremediate.Action) (bool, error) {
	if e.Dynamic == nil || a.Run == nil || a.Run.Kind != "JobSet" {
		return false, nil
	}
	js, err := e.Dynamic.Resource(gvrJobSet).Namespace(a.Run.Namespace).Get(ctx, a.Run.Name, metav1.GetOptions{})
	if err != nil {
		return false, err
	}
	return string(js.GetUID()) == a.Run.UID && js.GetAnnotations()[mlremediate.AnnotationRemediation] == a.ID, nil
}

// markJobSet writes the completion annotation with a JSON patch whose test
// ops pin the JobSet's UID and resourceVersion, so a replaced JobSet (same
// name, new UID) cannot inherit the record.
func (e *Executor) markJobSet(ctx context.Context, a mlremediate.Action, id string) error {
	if e.Dynamic == nil {
		return nil
	}
	js, err := e.Dynamic.Resource(gvrJobSet).Namespace(a.Run.Namespace).Get(ctx, a.Run.Name, metav1.GetOptions{})
	if err != nil {
		return err
	}
	if string(js.GetUID()) != a.Run.UID {
		return fmt.Errorf("JobSet %s/%s is another run now (uid %s, want %s)", a.Run.Namespace, a.Run.Name, js.GetUID(), a.Run.UID)
	}
	ops := []map[string]any{
		{"op": "test", "path": "/metadata/uid", "value": a.Run.UID},
		{"op": "test", "path": "/metadata/resourceVersion", "value": js.GetResourceVersion()},
	}
	if js.GetAnnotations() == nil {
		ops = append(ops, map[string]any{"op": "add", "path": "/metadata/annotations", "value": map[string]string{mlremediate.AnnotationRemediation: id}})
	} else {
		ops = append(ops, map[string]any{"op": "add", "path": "/metadata/annotations/forge.dev~1remediation", "value": id})
	}
	patch, _ := json.Marshal(ops)
	_, err = e.Dynamic.Resource(gvrJobSet).Namespace(a.Run.Namespace).Patch(ctx, a.Run.Name, types.JSONPatchType, patch, metav1.PatchOptions{})
	return err
}

// ── rewind (slice 7) ──────────────────────────────────────────────────

// rewind carries out a loss spike's rewind, in this order so the fence holds
// before anything restarts:
//
//  1. the JobSet is still the run the plan named (its UID);
//  2. the ledger records the rewind and fences the rewound attempt
//     (RewindMlRun): from that commit on, a publish of the old attempt is
//     refused, so a worker still running cannot publish past the spike;
//  3. the ConfigMap forge-rewind-<JobSet> (owned by the JobSet, labelled
//     forge.dev/component=ml-rewind) carries FORGE_RESUME_FROM, the attempt
//     it applies to and FORGE_SKIP_DATA, which the run's pod template loads
//     with envFrom (optional), so the next attempt's workers read them;
//  4. the pods of the rewound attempt are deleted, so JobSet's failure
//     policy restarts the gang as the next attempt.
//
// Every step is idempotent: the ledger answers a retried action id the
// same, the ConfigMap is applied server-side, and a pod of a later attempt
// is never deleted.
func (e *Executor) rewind(ctx context.Context, a mlremediate.Action) error {
	if a.Run == nil || a.Rewind == nil {
		return fmt.Errorf("rewind without a run or a checkpoint")
	}
	if e.Ledger == nil {
		return fmt.Errorf("no control plane: a rewind is recorded and fenced on the training-run ledger before the run restarts")
	}
	if e.Dynamic == nil {
		return fmt.Errorf("no dynamic client to read the JobSet")
	}
	js, err := e.Dynamic.Resource(gvrJobSet).Namespace(a.Run.Namespace).Get(ctx, a.Run.Name, metav1.GetOptions{})
	if err != nil {
		return fmt.Errorf("get the JobSet: %w", err)
	}
	if string(js.GetUID()) != a.Run.UID {
		return fmt.Errorf("JobSet %s/%s is another run now (uid %s, want %s)", a.Run.Namespace, a.Run.Name, js.GetUID(), a.Run.UID)
	}
	rw := *a.Rewind
	got, err := e.Ledger.Rewind(ctx, RewindRequest{ActionID: a.ID, RunID: a.Run.UID, PhaseKey: rw.Checkpoint.PhaseKey,
		FromAttempt: rw.FromAttempt, CheckpointID: rw.Checkpoint.ID, SpikeStep: Int64(rw.SpikeStep), SkipData: rw.SkipData,
		Namespace: a.Run.Namespace})
	if err != nil {
		return fmt.Errorf("record the rewind on the ledger: %w", err)
	}
	// The ledger's answer is authoritative: its checkpoint and attempt.
	if got.Checkpoint.CheckpointID != "" {
		rw.Checkpoint = got.Checkpoint.Checkpoint()
	}
	if got.Attempt > 0 {
		rw.FromAttempt = got.Attempt - 1
	}
	a.Rewind = &rw
	if err := e.applyRewindConfigMap(ctx, a, js.GetName(), js.GetUID()); err != nil {
		return err
	}
	return e.restartAttempt(ctx, a)
}

// applyRewindConfigMap writes the env the rewound attempt's workers read,
// server-side applied, owned by the JobSet so it goes with the run.
func (e *Executor) applyRewindConfigMap(ctx context.Context, a mlremediate.Action, jobset string, uid types.UID) error {
	ctrl := false
	cm := map[string]any{
		"apiVersion": "v1",
		"kind":       "ConfigMap",
		"metadata": map[string]any{
			"name":        mlremediate.RewindConfigMapName(jobset),
			"namespace":   a.Run.Namespace,
			"labels":      map[string]string{mlremediate.LabelComponent: mlremediate.ComponentRewind},
			"annotations": map[string]string{mlremediate.AnnotationRemediation: a.ID},
			"ownerReferences": []map[string]any{{"apiVersion": gvrJobSet.GroupVersion().String(), "kind": "JobSet",
				"name": jobset, "uid": string(uid), "controller": ctrl}},
		},
		"data": mlremediate.RewindEnv(a),
	}
	body, _ := json.Marshal(cm)
	force := true
	if _, err := e.Kube.CoreV1().ConfigMaps(a.Run.Namespace).Patch(ctx, mlremediate.RewindConfigMapName(jobset), types.ApplyPatchType, body,
		metav1.PatchOptions{FieldManager: LeaseName, Force: &force}); err != nil {
		return fmt.Errorf("write the rewind's ConfigMap: %w", err)
	}
	return nil
}

// restartAttempt deletes the run's pods of the rewound attempt (UID
// preconditions), so JobSet restarts the gang as the next attempt.
func (e *Executor) restartAttempt(ctx context.Context, a mlremediate.Action) error {
	sel := mlremediate.LabelJobSetUID + "=" + a.Run.UID + "," + mlremediate.LabelRestartAttempt + "=" + strconv.Itoa(a.Run.Attempt)
	pods, err := e.Kube.CoreV1().Pods(a.Run.Namespace).List(ctx, metav1.ListOptions{LabelSelector: sel})
	if err != nil {
		return fmt.Errorf("list the run's pods: %w", err)
	}
	grace := mlremediate.RewindGraceSeconds
	for i := range pods.Items {
		p := &pods.Items[i]
		if p.DeletionTimestamp != nil {
			continue
		}
		uid := p.UID
		err := e.Kube.CoreV1().Pods(a.Run.Namespace).Delete(ctx, p.Name, metav1.DeleteOptions{
			GracePeriodSeconds: &grace, Preconditions: &metav1.Preconditions{UID: &uid}})
		if err != nil && !apierrors.IsNotFound(err) && !apierrors.IsConflict(err) {
			return fmt.Errorf("delete pod %s: %w", p.Name, err)
		}
	}
	return nil
}

// ── the halt (R7) ─────────────────────────────────────────────────────

// halt stops acting until a person resumes the executor: the Lease gets
// forge.dev/remediation-halted, which removing (kubectl annotate lease
// forge-ml-remediator forge.dev/remediation-halted-) resumes it when the
// control plane is unreachable; ResumeMlRemediation resumes it otherwise.
func (e *Executor) halt(ctx context.Context, why string) {
	e.mu.Lock()
	already := e.halted
	e.halted, e.haltReason = true, why
	e.mu.Unlock()
	if already {
		return
	}
	e.Log.Info("halted", "reason", why)
	if err := e.setLeaseHalt(ctx, why); err != nil {
		e.Log.Error(err, "annotate the Lease with the halt")
	}
}

// syncHalt reads the halt from the Lease (a person removing the annotation
// resumes) and from the control plane (a pull that reported the halt and
// then no longer does means ResumeMlRemediation ran).
func (e *Executor) syncHalt(ctx context.Context) {
	if e.Kube == nil {
		return
	}
	lease, err := e.Kube.CoordinationV1().Leases(e.Namespace).Get(ctx, LeaseName, metav1.GetOptions{})
	if err != nil {
		return
	}
	reason, onLease := lease.Annotations[AnnotationHalted]
	e.mu.Lock()
	cpHalted := e.work.Halted
	if cpHalted && e.halted {
		e.cpSawHalt = true
	}
	resumedByCP := e.halted && e.cpSawHalt && !cpHalted && e.workFresh
	wasHalted := e.halted
	switch {
	case onLease && !e.halted:
		e.halted, e.haltReason = true, reason
	case wasHalted && (!onLease || resumedByCP):
		e.halted, e.haltReason, e.cpSawHalt = false, "", false
		e.resumedAt = e.now()
	}
	nowHalted := e.halted
	e.mu.Unlock()
	if wasHalted && !nowHalted {
		e.Log.Info("resumed", "by", map[bool]string{true: "control plane", false: "lease annotation removed"}[resumedByCP])
		if onLease {
			_ = e.setLeaseHalt(ctx, "")
		}
	}
}

// LeaseName is the executor's leader-election Lease.
const LeaseName = "forge-ml-remediator"

func (e *Executor) setLeaseHalt(ctx context.Context, why string) error {
	var patch []byte
	if why == "" {
		patch = []byte(`{"metadata":{"annotations":{"` + AnnotationHalted + `":null}}}`)
	} else {
		patch, _ = json.Marshal(map[string]any{"metadata": map[string]any{"annotations": map[string]string{AnnotationHalted: why}}})
	}
	_, err := e.Kube.CoordinationV1().Leases(e.Namespace).Patch(ctx, LeaseName, types.MergePatchType, patch, metav1.PatchOptions{})
	return err
}

// Halted says whether the executor is halted (for tests and logs).
func (e *Executor) Halted() bool {
	h, _ := e.haltState()
	return h
}
