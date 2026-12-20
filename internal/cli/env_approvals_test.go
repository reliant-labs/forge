package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/reliant-labs/forge/internal/cloud"
	"github.com/reliant-labs/forge/internal/deploytarget"
	"github.com/reliant-labs/forge/pkg/release"
)

// fakeApprovalsControlPlane is a FAKE of control-plane's promotion-approval
// handlers (control-plane#5632) over Connect JSON, in front of
// fakeFreezeControlPlane (capabilities, freezes) and fakeDeployService
// (everything else). Fields are the proto's, spelled literally
// (environmentId, pageToken, callerMayDecide, approval …), so a typo in
// forge's wire structs fails the test. It judges with the server's rules:
// a promote whose quorum is unmet is refused promotion_approval_pending with
// the request (filed, or the one open for exactly that move; another move
// supersedes it); an approved request is executed by the same promote; a
// decision is a person's act (PermissionDenied for a machine) on a pending
// request (FailedPrecondition otherwise).
type fakeApprovalsControlPlane struct {
	next *fakeFreezeControlPlane

	mu sync.Mutex
	// required is the env's quorum; 0 admits every promote.
	required int
	machine  bool
	byID     map[string]*fakeApproval
	order    []string // oldest first
	seq      int
	gets     int
	// onGet changes a request on the n-th GetPromotionApproval (people
	// deciding while forge waits).
	onGet  func(n int, a *fakeApproval)
	bodies map[string][]map[string]any
	// readiness is GetPromotionReadiness's response; nil serves
	// Unimplemented (a control plane that predates it), and readinessDown
	// an internal error.
	readiness     map[string]any
	readinessDown bool
}

type fakeApproval struct {
	ID, EnvID, Version, Subject, State, StateReason, SupersededBy, FreezeOverride string
	Approvals                                                                     int
	Decisions                                                                     []map[string]any
	ExpiresAt                                                                     time.Time
}

func newFakeApprovalsControlPlane(required int, features ...string) *fakeApprovalsControlPlane {
	return &fakeApprovalsControlPlane{
		next:     newFakeFreezeControlPlane(map[string]string{"prod": "env-prod-id"}, features...),
		required: required, byID: map[string]*fakeApproval{}, bodies: map[string][]map[string]any{},
	}
}

func (f *fakeApprovalsControlPlane) count(proc string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.bodies[proc])
}

func (f *fakeApprovalsControlPlane) last(proc string) map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	bs := f.bodies[proc]
	if len(bs) == 0 {
		return nil
	}
	return bs[len(bs)-1]
}

func (a *fakeApproval) wire(required int) map[string]any {
	m := map[string]any{
		"id": a.ID, "environmentId": a.EnvID, "version": a.Version, "state": a.State,
		"required": required, "approvals": a.Approvals, "requesterCounts": false,
		"approverRoles": []string{"admin"}, "approverEmails": []string{"bo@acme.test"},
		"requestedByUserId": "usr_ana", "requestedBy": "ana@acme.test", "note": "ship the fix",
		"createdAt": a.ExpiresAt.Add(-time.Hour), "expiresAt": a.ExpiresAt, "subjectDigest": a.Subject,
	}
	if a.StateReason != "" {
		m["stateReason"] = a.StateReason
	}
	if a.SupersededBy != "" {
		m["supersededBy"] = a.SupersededBy
	}
	if a.FreezeOverride != "" {
		m["freezeOverrideReason"] = a.FreezeOverride
	}
	if len(a.Decisions) > 0 {
		m["decisions"] = a.Decisions
	}
	return m
}

func (f *fakeApprovalsControlPlane) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	proc := strings.TrimPrefix(r.URL.Path, "/")
	raw, _ := io.ReadAll(r.Body)
	var body map[string]any
	_ = json.Unmarshal(raw, &body)
	r.Body = io.NopCloser(bytes.NewReader(raw))
	if f.serve(w, proc, body) {
		return
	}
	f.next.ServeHTTP(w, r)
}

func (f *fakeApprovalsControlPlane) serve(w http.ResponseWriter, proc string, body map[string]any) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	str := func(k string) string { s, _ := body[k].(string); return s }
	reply := func(v any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(v)
	}
	switch proc {
	case procListPromotionApprovals, procGetPromotionApproval, procDecidePromotionApproval, procCancelPromotionApproval:
		f.bodies[proc] = append(f.bodies[proc], body)
		if !slices.Contains(f.next.features, release.CapabilityEnforcesApprovals) {
			connectErr(w, http.StatusNotFound, "unimplemented", "no such procedure")
			return true
		}
	case procPromote:
		f.bodies[proc] = append(f.bodies[proc], body)
		return f.judgePromote(w, body, str)
	case procGetPromotionReadiness:
		f.bodies[proc] = append(f.bodies[proc], body)
		switch {
		case f.readinessDown:
			connectErr(w, http.StatusInternalServerError, "internal", "readiness read failed")
		case f.readiness == nil:
			connectErr(w, http.StatusNotFound, "unimplemented", "no such procedure")
		default:
			reply(f.readiness)
		}
		return true
	default:
		return false
	}
	a := f.byID[str("id")]
	switch proc {
	case procListPromotionApprovals:
		var states []string
		for _, s := range asSlice(body["states"]) {
			states = append(states, s.(string))
		}
		var matching []map[string]any
		for i := len(f.order) - 1; i >= 0; i-- {
			if x := f.byID[f.order[i]]; len(states) == 0 || slices.Contains(states, x.State) {
				matching = append(matching, x.wire(f.required))
			}
		}
		start, _ := strconv.Atoi(str("pageToken"))
		size := int(body["pageSize"].(float64))
		end := min(start+size, len(matching))
		resp := map[string]any{"approvals": matching[min(start, end):end]}
		if end < len(matching) {
			resp["nextPageToken"] = strconv.Itoa(end)
		}
		reply(resp)
	case procGetPromotionApproval:
		if a == nil {
			connectErr(w, http.StatusNotFound, "not_found", "no promotion approval "+str("id"))
			return true
		}
		f.gets++
		if f.onGet != nil {
			f.onGet(f.gets, a)
		}
		reply(map[string]any{"approval": a.wire(f.required),
			"eligibleApprovers": []map[string]any{{"userId": "usr_bo", "email": "bo@acme.test", "decided": a.Approvals > 0}},
			"callerRefusal":     "requester"})
	case procDecidePromotionApproval:
		switch {
		case a == nil:
			connectErr(w, http.StatusNotFound, "not_found", "no promotion approval "+str("id"))
		case f.machine:
			connectErr(w, http.StatusForbidden, "permission_denied", "deciding a promotion approval is a person's act: a machine credential never decides one")
		case a.State != approvalPending:
			connectErr(w, http.StatusBadRequest, "failed_precondition", "promotion approval "+a.ID+" is "+a.State+", not pending")
		default:
			a.Decisions = append(a.Decisions, map[string]any{"userId": "usr_bo", "userEmail": "bo@acme.test", "decision": str("decision"), "note": str("note"), "decidedAt": time.Now().UTC()})
			if str("decision") == "deny" {
				a.State = approvalDenied
			} else if a.Approvals++; a.Approvals >= f.required {
				a.State = approvalApproved
			}
			reply(map[string]any{"approval": a.wire(f.required)})
		}
	case procCancelPromotionApproval:
		a.State, a.StateReason = approvalCancelled, str("reason")
		reply(map[string]any{"approval": a.wire(f.required)})
	}
	return true
}

// judgePromote is the approvals gate: admitted (falls through to the next
// fake) with no quorum or an approved request for exactly this move,
// refused promotion_approval_pending otherwise.
func (f *fakeApprovalsControlPlane) judgePromote(w http.ResponseWriter, body map[string]any, str func(string) string) bool {
	if f.required == 0 {
		return false
	}
	subject := str("version") + "|" + str("freezeOverrideReason") + "|" + fmt.Sprint(body["targets"])
	var open *fakeApproval
	for _, id := range f.order {
		if x := f.byID[id]; x.State == approvalPending || x.State == approvalApproved {
			open = x
		}
	}
	if open != nil && open.Subject == subject && open.State == approvalApproved {
		open.State, open.StateReason = approvalExecuted, "promotion executed"
		return false
	}
	if open == nil || open.Subject != subject {
		f.seq++
		filed := &fakeApproval{ID: fmt.Sprintf("pa_%d", f.seq), EnvID: str("environmentId"), Version: str("version"), Subject: subject,
			State: approvalPending, FreezeOverride: str("freezeOverrideReason"), ExpiresAt: time.Now().Add(time.Hour).UTC().Truncate(time.Second)}
		if open != nil {
			open.State, open.SupersededBy = approvalSuperseded, filed.ID
		}
		f.byID[filed.ID] = filed
		f.order = append(f.order, filed.ID)
		open = filed
	}
	refusal, _ := json.Marshal(map[string]any{"reason": reasonPromotionApprovalPending,
		"detail": fmt.Sprintf("prod needs %d approval(s) for %s: promotion approval %s", f.required, open.Version, open.ID), "approval": open.wire(f.required)})
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set(cloud.ReasonHeader, reasonPromotionApprovalPending)
	w.WriteHeader(http.StatusBadRequest)
	_ = json.NewEncoder(w).Encode(map[string]any{"code": "failed_precondition", "message": "approval pending",
		"details": []map[string]any{{"type": promoteRefusalType, "value": "cHJvdG8", "debug": json.RawMessage(refusal)}}})
	return true
}

func asSlice(v any) []any {
	s, _ := v.([]any)
	return s
}

func newApprovalsTestStore(t *testing.T, fake *fakeApprovalsControlPlane) *hostedStore {
	t.Helper()
	srv := httptest.NewServer(fake)
	t.Cleanup(srv.Close)
	ep := cloud.Endpoint{Env: "prod", URL: srv.URL, TokenEnv: "T"}
	s := hostedLedger(cloud.NewClient(ep, cloud.Credential{Token: "rlat_test"}), srv.URL, "acme", deploytarget.HostedEnvPersistent).Bindings.(*hostedStore)
	if _, err := s.Cut(context.Background(), ociRelease("v1", map[string]string{"api": sha("1")})); err != nil {
		t.Fatal(err)
	}
	return s
}

var enforcesApprovals = []string{release.CapabilityEnforcesApprovals}

func promoteV1(ctx context.Context, s *hostedStore, guard appendGuard) error {
	_, err := s.Append(ctx, release.Promotion{Env: "prod", Release: "v1", Kind: release.KindPromote}, guard)
	return err
}

// A promote whose quorum is unmet is refused promotion_approval_pending,
// exit 4, naming the request and the exact command that approves it — in
// the message and in --json. A retry names the same request; it files none.
func TestHostedApprovals_PromoteRefusalNamesTheRequest(t *testing.T) {
	ctx := context.Background()
	fake := newFakeApprovalsControlPlane(2, enforcesApprovals...)
	s := newApprovalsTestStore(t, fake)

	err := promoteV1(ctx, s, appendGuard{})
	refused := approvalPendingOf(err)
	if refused == nil || exitCodeForError(err) != exitRefused {
		t.Fatalf("promote = %v (exit %d); want promotion_approval_pending naming a request, exit 4", err, exitCodeForError(err))
	}
	a := refused.Approval
	if a.ID != "pa_1" || a.Env != "prod" || a.Release != "v1" || a.State != approvalPending || a.Required != 2 || a.RequesterCounts || a.RequestedBy != "ana@acme.test" || a.ExpiresAt == nil {
		t.Errorf("approval = %+v", a)
	}
	msg := err.Error()
	for _, want := range []string{"promote refused (promotion_approval_pending)", "approval  pa_1 (pending): 0 of 2 approval(s) from role admin, bo@acme.test; the requester does not count (four eyes)",
		"approve   " + Name() + " env approve prod pa_1", "re-run this same command", "--wait"} {
		if !strings.Contains(msg, want) {
			t.Errorf("message lacks %q:\n%s", want, msg)
		}
	}
	doc, _ := json.Marshal(refused.toJSON())
	for _, want := range []string{`"reason":"promotion_approval_pending"`, `"approval":{"id":"pa_1"`, `"state":"pending"`, `"required":2`} {
		if !strings.Contains(string(doc), want) {
			t.Errorf("--json %s lacks %s", doc, want)
		}
	}
	if err := promoteV1(ctx, s, appendGuard{}); approvalPendingOf(err) == nil || approvalPendingOf(err).Approval.ID != "pa_1" {
		t.Errorf("a retry = %v; want the same request", err)
	}
	if len(fake.order) != 1 {
		t.Errorf("a retry filed another request: %v", fake.order)
	}
	if exitCodeForRefusal(reasonPromotionApprovalPending) != exitRefused {
		t.Error("promotion_approval_pending maps to exit 4, as the approval hook's approval_pending")
	}
}

// List, show, approve, deny and cancel are each their rpc with the proto's
// field names; the control plane's refusals of a decision are exit 9 (not a
// person, or not one the rule names) and exit 1 (no longer pending).
func TestHostedApprovals_ListShowDecideCancel(t *testing.T) {
	ctx := context.Background()
	fake := newFakeApprovalsControlPlane(2, enforcesApprovals...)
	s := newApprovalsTestStore(t, fake)
	ledger := envLedger{Bindings: s, Hosted: true}
	if err := promoteV1(ctx, s, appendGuard{}); approvalPendingOf(err) == nil {
		t.Fatalf("promote = %v", err)
	}
	store, err := promotionApprovalStoreOf(ctx, "prod", ledger, "forge env approvals")
	if err != nil {
		t.Fatal(err)
	}

	open, err := store.PromotionApprovals(ctx, "prod", []string{approvalPending, approvalApproved}, 50)
	if err != nil || len(open) != 1 || open[0].ID != "pa_1" {
		t.Fatalf("open = %+v, %v", open, err)
	}
	if req := fake.last(procListPromotionApprovals); req["environmentId"] != "env-prod-id" || fmt.Sprint(req["states"]) != "[pending approved]" || req["pageSize"] != float64(50) {
		t.Errorf("ListPromotionApprovals request = %v", req)
	}
	var out bytes.Buffer
	renderApprovalsList(&out, approvalsListDocument{Env: "prod", States: []string{approvalPending, approvalApproved}, Approvals: open})
	for _, want := range []string{"pa_1  PENDING  v1 → prod", "requested  ana@acme.test", `"ship the fix"`, "decide     " + Name() + " env approve prod pa_1"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("list lacks %q:\n%s", want, out.String())
		}
	}

	d, err := store.PromotionApproval(ctx, "prod", "pa_1")
	if err != nil || d.Approval.ID != "pa_1" || d.CallerMayDecide || d.CallerRefusal != "requester" || len(d.EligibleApprovers) != 1 || d.EligibleApprovers[0].Email != "bo@acme.test" {
		t.Errorf("show = %+v, %v", d, err)
	}
	if req := fake.last(procGetPromotionApproval); req["environmentId"] != "env-prod-id" || req["id"] != "pa_1" {
		t.Errorf("GetPromotionApproval request = %v", req)
	}

	a, err := store.DecidePromotionApproval(ctx, "prod", "pa_1", "approve", "lgtm")
	if err != nil || a.State != approvalPending || a.Approvals != 1 || len(a.Decisions) != 1 || a.Decisions[0].Email != "bo@acme.test" || a.Decisions[0].Note != "lgtm" {
		t.Fatalf("approve = %+v, %v", a, err)
	}
	if req := fake.last(procDecidePromotionApproval); req["decision"] != "approve" || req["note"] != "lgtm" || req["id"] != "pa_1" {
		t.Errorf("DecidePromotionApproval request = %v", req)
	}
	out.Reset()
	renderApprovalDecision(&out, "approve", a)
	if !strings.Contains(out.String(), "1 of 2 — it needs 1 more") {
		t.Errorf("decision output:\n%s", out.String())
	}
	if a, err = store.DecidePromotionApproval(ctx, "prod", "pa_1", "approve", ""); err != nil || a.State != approvalApproved {
		t.Fatalf("second approval = %+v, %v", a, err)
	}
	if _, sent := fake.last(procDecidePromotionApproval)["note"]; sent {
		t.Error("an empty note is not sent")
	}
	out.Reset()
	renderApprovalDecision(&out, "approve", a)
	if !strings.Contains(out.String(), "the quorum is met") || !strings.Contains(out.String(), "does not promote") {
		t.Errorf("decision output:\n%s", out.String())
	}
	if _, err := store.DecidePromotionApproval(ctx, "prod", "pa_1", "deny", "late"); exitCodeForError(err) != exitWrong || !strings.Contains(err.Error(), "not pending") {
		t.Errorf("deciding an approved request = %v (exit %d); want exit 1 with the control plane's sentence", err, exitCodeForError(err))
	}

	// Another move supersedes it; that one is denied, then a third cancelled.
	if err := promoteV1(ctx, s, appendGuard{Target: nil, FreezeOverrideReason: "sev1"}); approvalPendingOf(err) == nil || approvalPendingOf(err).Approval.ID != "pa_2" {
		t.Fatalf("another move = %v; want a new request", err)
	}
	fake.machine = true
	if _, err := store.DecidePromotionApproval(ctx, "prod", "pa_2", "deny", ""); exitCodeForError(err) != exitNeedsHuman || !strings.Contains(err.Error(), "person's act") {
		t.Errorf("a machine credential's decision = %v (exit %d); want exit 9", err, exitCodeForError(err))
	}
	fake.machine = false
	if a, err = store.DecidePromotionApproval(ctx, "prod", "pa_2", "deny", "not during the incident"); err != nil || a.State != approvalDenied {
		t.Fatalf("deny = %+v, %v", a, err)
	}
	if err := promoteV1(ctx, s, appendGuard{}); approvalPendingOf(err) == nil {
		t.Fatalf("a new promote after a deny = %v; want a new request", err)
	}
	if a, err = store.CancelPromotionApproval(ctx, "prod", "pa_3", "wrong release"); err != nil || a.State != approvalCancelled {
		t.Fatalf("cancel = %+v, %v", a, err)
	}
	if req := fake.last(procCancelPromotionApproval); req["reason"] != "wrong release" || req["id"] != "pa_3" {
		t.Errorf("CancelPromotionApproval request = %v", req)
	}

	// Every state, paged: newest first, across pages.
	all, err := store.PromotionApprovals(ctx, "prod", nil, 2)
	if err != nil || len(all) != 2 || all[0].ID != "pa_3" || all[1].ID != "pa_2" {
		t.Errorf("--all --limit 2 = %+v, %v", all, err)
	}
	if _, sent := fake.last(procListPromotionApprovals)["states"]; sent {
		t.Error("--all sends no state filter")
	}
	every, err := store.PromotionApprovals(ctx, "prod", nil, 0)
	if err != nil || len(every) != 3 || every[1].State != approvalDenied || every[2].State != approvalSuperseded || every[2].SupersededBy != "pa_2" {
		t.Errorf("every request = %+v, %v", every, err)
	}
	if n := fake.next.count(procDeployCapabilities); n != 1 {
		t.Errorf("GetCapabilities asked %d times; want once per process", n)
	}
}

// A ledger that holds no approvals is never sent an approvals rpc: the verbs
// say what it lacks (exit 1); a control plane that cannot say is exit 2.
func TestHostedApprovals_RefusedWhereTheLedgerHoldsNone(t *testing.T) {
	ctx := context.Background()
	for name, features := range map[string][]string{"no capability": {release.CapabilityEnforcesDeployFreeze}, "no GetCapabilities": nil} {
		fake := newFakeApprovalsControlPlane(0, features...)
		s := newApprovalsTestStore(t, fake)
		_, err := promotionApprovalStoreOf(ctx, "prod", envLedger{Bindings: s, Hosted: true}, "forge env approvals")
		if exitCodeForError(err) != exitWrong || !strings.Contains(err.Error(), release.CapabilityEnforcesApprovals) {
			t.Errorf("%s: approvals = %v (exit %d)", name, err, exitCodeForError(err))
		}
		if _, err := s.DecidePromotionApproval(ctx, "prod", "pa_1", "approve", ""); exitCodeForError(err) != exitWrong {
			t.Errorf("%s: the store refuses too: %v", name, err)
		}
		for _, proc := range []string{procListPromotionApprovals, procGetPromotionApproval, procDecidePromotionApproval, procCancelPromotionApproval} {
			if fake.count(proc) != 0 {
				t.Errorf("%s: %s was called", name, proc)
			}
		}
		if c := statusDeployControls(ctx, s, "prod", nil, time.Now()); c != nil && c.Approvals != nil {
			t.Errorf("%s: status lists approvals the control plane does not hold: %+v", name, c)
		}
	}
	machine, _ := controlsLedger(t)
	_, err := promotionApprovalStoreOf(ctx, "prod", envLedger{Bindings: machine}, "forge env approve")
	if exitCodeForError(err) != exitWrong || !strings.Contains(err.Error(), "not a control plane") || !strings.Contains(err.Error(), "approval_hook") {
		t.Errorf("a machine ledger = %v (exit %d)", err, exitCodeForError(err))
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		connectErr(w, http.StatusServiceUnavailable, "unavailable", "down")
	}))
	t.Cleanup(srv.Close)
	down := hostedLedger(cloud.NewClient(cloud.Endpoint{Env: "prod", URL: srv.URL, TokenEnv: "T"}, cloud.Credential{Token: "rlat_test"}), srv.URL, "acme", deploytarget.HostedEnvPersistent)
	if _, err := promotionApprovalStoreOf(ctx, "prod", down, "forge env approvals"); exitCodeForError(err) != exitUndetermined {
		t.Errorf("an unreachable control plane = %v (exit %d); want exit 2", err, exitCodeForError(err))
	}
}

// approve and deny are a person's acts: refused under CI before anything is
// asked (exit 9); a note over the control plane's bound is exit 1.
func TestEnvDecide_RefusedToAutomation(t *testing.T) {
	t.Setenv("CI", "true")
	for _, verb := range []string{"approve", "deny"} {
		cmd := newEnvDecideCmd(verb)
		cmd.SetArgs([]string{"prod", "pa_1"})
		cmd.SetOut(io.Discard)
		cmd.SetErr(io.Discard)
		if err := cmd.Execute(); exitCodeForError(err) != exitNeedsHuman || !strings.Contains(err.Error(), "never decides a promotion approval") {
			t.Errorf("%s under CI = %v (exit %d); want exit 9", verb, err, exitCodeForError(err))
		}
	}
	cmd := newEnvDecideCmd("approve")
	cmd.SetArgs([]string{"prod", "pa_1", "--note", strings.Repeat("x", approvalNoteMaxRunes+1)})
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	if err := cmd.Execute(); exitCodeForError(err) != exitWrong || !strings.Contains(err.Error(), "shorten it") {
		t.Errorf("an overlong note = %v (exit %d); want exit 1", err, exitCodeForError(err))
	}
	if _, err := approvalStateFilter(false, []string{"bogus"}); exitCodeForError(err) != exitWrong {
		t.Errorf("--state bogus = %v", err)
	}
	if got, _ := approvalStateFilter(false, nil); !slices.Equal(got, []string{approvalPending, approvalApproved}) {
		t.Errorf("default states = %v; want the open ones", got)
	}
}

// `forge env deploy --wait` meeting promotion_approval_pending waits for the
// request to leave pending: approved → the same write again, which executes
// it; denied, expired or cancelled → exit 4; superseded → exit 6; still
// pending at the deadline → the refusal again (exit 4), saying it waited.
func TestAwaitPromotionApproval(t *testing.T) {
	ctx := context.Background()
	decide := func(state string) func(int, *fakeApproval) {
		return func(n int, a *fakeApproval) {
			if n < 2 {
				return
			}
			a.State = state
			switch state {
			case approvalApproved:
				a.Approvals = 2
			case approvalDenied:
				a.Decisions = append(a.Decisions, map[string]any{"userEmail": "bo@acme.test", "decision": "deny", "note": "not today"})
			case approvalSuperseded:
				a.SupersededBy = "pa_9"
			case approvalCancelled:
				a.StateReason = "wrong release"
			}
		}
	}
	for _, tc := range []struct {
		state    string
		exit     int
		contains string
	}{
		{approvalApproved, exitOK, ""},
		{approvalDenied, exitRefused, `denied by bo@acme.test: "not today"`},
		{approvalSuperseded, exitSuperseded, "superseded it (by pa_9)"},
		{approvalCancelled, exitRefused, "why: wrong release"},
	} {
		t.Run(tc.state, func(t *testing.T) {
			fake := newFakeApprovalsControlPlane(2, enforcesApprovals...)
			s := newApprovalsTestStore(t, fake)
			guard := appendGuard{FreezeOverrideReason: "sev1: hotfix"}
			first := promoteV1(ctx, s, guard)
			fake.onGet = decide(tc.state)
			var progress bytes.Buffer
			retries := 0
			err := awaitPromotionApproval(ctx, &progress, "prod", envLedger{Bindings: s, Hosted: true}, first, time.Minute, time.Millisecond, func() error {
				retries++
				return promoteV1(ctx, s, guard)
			})
			if exitCodeForError(err) != tc.exit || (tc.contains != "" && !strings.Contains(fmt.Sprint(err), tc.contains)) {
				t.Fatalf("wait = %v (exit %d); want exit %d with %q", err, exitCodeForError(err), tc.exit, tc.contains)
			}
			if !strings.Contains(progress.String(), "waiting for prod's promotion approval pa_1") {
				t.Errorf("progress:\n%s", progress.String())
			}
			if tc.state != approvalApproved {
				if retries != 0 {
					t.Errorf("a %s request was retried", tc.state)
				}
				var refused *promoteRefusedError
				if !errors.As(err, &refused) || refused.Approval == nil || refused.Approval.State != tc.state {
					t.Errorf("the refusal carries the state the wait ended on: %+v", refused)
				}
				return
			}
			if retries != 1 || fake.byID["pa_1"].State != approvalExecuted {
				t.Errorf("retries = %d, state %s; want the same promote once more, executing it", retries, fake.byID["pa_1"].State)
			}
			if got := fake.last(procPromote)["freezeOverrideReason"]; got != "sev1: hotfix" {
				t.Errorf("the retry dropped the freeze override reason: %v", got)
			}
		})
	}

	t.Run("still pending at the deadline", func(t *testing.T) {
		fake := newFakeApprovalsControlPlane(2, enforcesApprovals...)
		s := newApprovalsTestStore(t, fake)
		first := promoteV1(ctx, s, appendGuard{})
		err := awaitPromotionApproval(ctx, io.Discard, "prod", envLedger{Bindings: s, Hosted: true}, first, 20*time.Millisecond, time.Millisecond, func() error {
			t.Error("a pending request was retried")
			return nil
		})
		if approvalPendingOf(err) == nil || exitCodeForError(err) != exitRefused || !strings.Contains(err.Error(), "still pending") {
			t.Errorf("wait = %v (exit %d); want the pending refusal, exit 4, saying it waited", err, exitCodeForError(err))
		}
	})

	t.Run("lapsed while pending", func(t *testing.T) {
		fake := newFakeApprovalsControlPlane(2, enforcesApprovals...)
		s := newApprovalsTestStore(t, fake)
		first := promoteV1(ctx, s, appendGuard{})
		past := time.Now().Add(-time.Minute)
		approvalPendingOf(first).Approval.ExpiresAt = &past
		fake.onGet = func(_ int, a *fakeApproval) { a.ExpiresAt = past }
		err := awaitPromotionApproval(ctx, io.Discard, "prod", envLedger{Bindings: s, Hosted: true}, first, 0, time.Millisecond, func() error { return nil })
		var ended *approvalEndedError
		if !errors.As(err, &ended) || ended.Approval.State != approvalExpired || exitCodeForError(err) != exitRefused {
			t.Errorf("wait = %v (exit %d); want expired, exit 4", err, exitCodeForError(err))
		}
	})

	t.Run("any other error passes through", func(t *testing.T) {
		other := &promoteRefusedError{Reason: reasonDeployFrozen}
		if got := awaitPromotionApproval(ctx, io.Discard, "prod", envLedger{}, other, 0, 0, nil); got != error(other) {
			t.Errorf("wait = %v; want the refusal unchanged", got)
		}
	})
}

// `forge env status` shows the freeze and the open approvals on a control
// plane that holds them, and the freeze on a machine ledger from its
// declared windows and ad-hoc freezes.
func TestStatusDeployControls(t *testing.T) {
	ctx := context.Background()
	fake := newFakeApprovalsControlPlane(2, release.CapabilityEnforcesApprovals, release.CapabilityEnforcesDeployFreeze)
	s := newApprovalsTestStore(t, fake)
	if err := promoteV1(ctx, s, appendGuard{}); approvalPendingOf(err) == nil {
		t.Fatalf("promote = %v", err)
	}
	now := time.Now().UTC()
	if _, err := s.SetDeployFreeze(ctx, release.DeployFreeze{Env: "prod", StartsAt: now, EndsAt: now.Add(2 * time.Hour), Reason: "incident 77"}); err != nil {
		t.Fatal(err)
	}
	c := statusDeployControls(ctx, s, "prod", func() *release.ShapeFreeze {
		t.Error("a control plane's env does not render its declaration for status")
		return nil
	}, now)
	if c == nil || c.Freeze == nil || !c.Freeze.Frozen || c.Freeze.JudgedBy != "control_plane" || len(c.Approvals) != 1 || c.Approvals[0].ID != "pa_1" {
		t.Fatalf("controls = %+v", c)
	}
	var out bytes.Buffer
	writeStatusDeployControls(&out, c)
	for _, want := range []string{"freeze        FROZEN until", "ad-hoc freeze frz_1", "approvals     pa_1 pending: v1, 0 of 2 approval(s)", Name() + " env approve prod pa_1"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("status lacks %q:\n%s", want, out.String())
		}
	}
	doc, _ := json.Marshal(envStatusRecords{DeployControls: c})
	if !strings.Contains(string(doc), `"deploy_controls":{"freeze":{"judged_by":"control_plane"`) || !strings.Contains(string(doc), `"approvals":[{"id":"pa_1"`) {
		t.Errorf("--json %s", doc)
	}

	machine, _ := controlsLedger(t)
	declared := &release.ShapeFreeze{Mode: release.DeliveryEnforce, AllowRollback: true, Override: release.FreezeOverrideReason,
		Windows: []release.ShapeFreezeWindow{{Name: "later", Reason: "release night", Timezone: "UTC", Start: now.Add(48 * time.Hour).Format("2006-01-02"), End: now.Add(96 * time.Hour).Format("2006-01-02")}}}
	c = statusDeployControls(ctx, machine, "prod", func() *release.ShapeFreeze { return declared }, now)
	if c == nil || c.Freeze == nil || c.Freeze.Frozen || c.Freeze.JudgedBy != "forge" || c.Freeze.Next == nil || c.Freeze.Next.Window != "later" || c.Approvals != nil {
		t.Fatalf("machine controls = %+v", c)
	}
	out.Reset()
	writeStatusDeployControls(&out, c)
	if !strings.Contains(out.String(), "freeze        not frozen") || !strings.Contains(out.String(), `next freeze   window later ("release night")`) || strings.Contains(out.String(), "approvals") {
		t.Errorf("machine status:\n%s", out.String())
	}
}

// The deploy end to end: without --wait a promotion_approval_pending deploy
// exits 4 and its --json carries the request; with --wait it blocks until
// the request is approved and the same promote executes it.
func TestDeploy_PromotionApprovalPendingAndWait(t *testing.T) {
	fake := newFakeApprovalsControlPlane(2, enforcesApprovals...)
	s := newApprovalsTestStore(t, fake)

	out, err := runHostedPromote(t, s, "v1", promoteOptions{JSON: true})
	if exitCodeForError(err) != exitRefused {
		t.Fatalf("exit = %d (%v); want 4", exitCodeForError(err), err)
	}
	var doc struct {
		Applied  bool `json:"applied"`
		ExitCode int  `json:"exit_code"`
		Refusal  struct {
			Reason   string            `json:"reason"`
			Approval promotionApproval `json:"approval"`
		} `json:"refusal"`
	}
	if jerr := json.Unmarshal([]byte(out), &doc); jerr != nil {
		t.Fatalf("stdout is not one document (%v):\n%s", jerr, out)
	}
	if doc.Applied || doc.ExitCode != exitRefused || doc.Refusal.Reason != reasonPromotionApprovalPending || doc.Refusal.Approval.ID != "pa_1" || doc.Refusal.Approval.State != approvalPending {
		t.Errorf("document = %+v", doc)
	}

	fake.mu.Lock()
	fake.onGet = func(n int, a *fakeApproval) {
		if n >= 2 {
			a.State, a.Approvals = approvalApproved, 2
		}
	}
	fake.mu.Unlock()
	prev := approvalPollInterval
	approvalPollInterval = time.Millisecond
	t.Cleanup(func() { approvalPollInterval = prev })
	_, err = runHostedPromote(t, s, "v1", promoteOptions{Follow: &promoteFollowOptions{Wait: true, Timeout: time.Minute}})
	// The follow-through after the record needs a project this fixture
	// does not have; what is asserted is the record.
	var refused *promoteRefusedError
	if errors.As(err, &refused) {
		t.Fatalf("deploy --wait = %v; want the approved request executed", err)
	}
	if fake.byID["pa_1"].State != approvalExecuted {
		t.Errorf("pa_1 is %s; want executed by the deploy's second promote (err %v)", fake.byID["pa_1"].State, err)
	}
	if n := fake.count(procPromote); n != 3 {
		t.Errorf("Promote called %d times; want 3 (the refused deploy, then --wait's refused and executing promotes)", n)
	}
}
