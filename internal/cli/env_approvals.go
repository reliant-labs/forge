package cli

// PROMOTION APPROVALS: an env's delivery_policy.approvals (forge.Approvals),
// enforced by its control plane (control-plane docs/design/promotion-approvals.md).
//
// A control plane that advertises release.CapabilityEnforcesApprovals judges
// the env's quorum in the promotion's transaction. A promote whose quorum is
// not met is refused promotion_approval_pending (exit 4) and carries the
// request the people the rule names decide (DeployPromoteRefusal.approval):
// filed then, or the one already open for exactly that move, so a retrying
// pipeline files it once. They decide it with `forge env approve|deny`, and
// approving does NOT promote: the SAME promote, retried by the requester or
// blocked on by `forge env deploy --wait`, executes the approved request.
// Every check runs again in that transaction, so an approval granted before a
// freeze started does not ship into it. A denied, expired, cancelled or
// superseded request blocks nothing: the next promote asks again.
//
// Only a control plane holds requests. An env forge promotes itself has no
// server to hold a pending one (forge refuses at render an enforcing rule
// there that needs more than the requester), and a control plane that does
// not advertise the capability is never sent these rpcs: the verbs say what
// it must offer first.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/spf13/cobra"

	"github.com/reliant-labs/forge/internal/cloud"
	"github.com/reliant-labs/forge/pkg/release"
)

// Control-plane rpcs for promotion approvals (controlplane.v1.DeployService).
const (
	procListPromotionApprovals  = "controlplane.v1.DeployService/ListPromotionApprovals"
	procGetPromotionApproval    = "controlplane.v1.DeployService/GetPromotionApproval"
	procDecidePromotionApproval = "controlplane.v1.DeployService/DecidePromotionApproval"
	procCancelPromotionApproval = "controlplane.v1.DeployService/CancelPromotionApproval"
)

// approvalsListSchema names the `forge env approvals --json` document.
const approvalsListSchema = "forge.env.approvals/v1"

// The states of a promotion approval, as the control plane names them.
const (
	approvalPending    = "pending"
	approvalApproved   = "approved"
	approvalDenied     = "denied"
	approvalExpired    = "expired"
	approvalCancelled  = "cancelled"
	approvalSuperseded = "superseded"
	approvalExecuted   = "executed"
	approvalFailed     = "failed"
)

var approvalStates = []string{approvalPending, approvalApproved, approvalDenied, approvalExpired, approvalCancelled, approvalSuperseded, approvalExecuted, approvalFailed}

// approvalPollInterval is how often `forge env deploy --wait` re-reads a
// pending promotion approval (a var: a test's seam).
var approvalPollInterval = 5 * time.Second

const (
	// approvalNoteMaxRunes is the control plane's bound on a decision's
	// note and a cancel's reason.
	approvalNoteMaxRunes = 2000
	// approvalListPage is the control plane's largest page.
	approvalListPage = 500
)

// wirePromotionApprovalDecision is controlplane.v1.DeployPromotionApprovalDecision.
type wirePromotionApprovalDecision struct {
	UserID    string     `json:"userId,omitempty"`
	UserEmail string     `json:"userEmail,omitempty"`
	Decision  string     `json:"decision"`
	Note      string     `json:"note,omitempty"`
	DecidedAt *time.Time `json:"decidedAt,omitempty"`
}

// wirePromotionApproval is controlplane.v1.DeployPromotionApproval.
type wirePromotionApproval struct {
	ID                   string                          `json:"id"`
	EnvironmentID        string                          `json:"environmentId,omitempty"`
	Version              string                          `json:"version,omitempty"`
	ReleaseID            string                          `json:"releaseId,omitempty"`
	Targets              []string                        `json:"targets,omitempty"`
	CurrentPromotionID   string                          `json:"currentPromotionId,omitempty"`
	FromPromotionID      string                          `json:"fromPromotionId,omitempty"`
	SubjectDigest        string                          `json:"subjectDigest,omitempty"`
	State                string                          `json:"state"`
	StateReason          string                          `json:"stateReason,omitempty"`
	SupersededBy         string                          `json:"supersededBy,omitempty"`
	Required             int32                           `json:"required,omitempty"`
	Approvals            int32                           `json:"approvals,omitempty"`
	RequesterCounts      bool                            `json:"requesterCounts,omitempty"`
	ApproverEmails       []string                        `json:"approverEmails,omitempty"`
	ApproverRoles        []string                        `json:"approverRoles,omitempty"`
	Decisions            []wirePromotionApprovalDecision `json:"decisions,omitempty"`
	RequestedByUserID    string                          `json:"requestedByUserId,omitempty"`
	RequestedByTokenID   string                          `json:"requestedByTokenId,omitempty"`
	RequestedBy          string                          `json:"requestedBy,omitempty"`
	Note                 string                          `json:"note,omitempty"`
	CreatedAt            *time.Time                      `json:"createdAt,omitempty"`
	ExpiresAt            *time.Time                      `json:"expiresAt,omitempty"`
	DecidedAt            *time.Time                      `json:"decidedAt,omitempty"`
	ClosedAt             *time.Time                      `json:"closedAt,omitempty"`
	FreezeOverrideReason string                          `json:"freezeOverrideReason,omitempty"`
}

// wirePromotionApprover is controlplane.v1.DeployPromotionApprover.
type wirePromotionApprover struct {
	UserID  string `json:"userId,omitempty"`
	Email   string `json:"email,omitempty"`
	Decided bool   `json:"decided,omitempty"`
}

// promotionApproval is one promotion approval request, as forge's documents
// carry it: the move asked for, the rule it was filed under, and every
// decision. The note and the decisions' notes are org members' words
// (UNTRUSTED), shown as they were written.
type promotionApproval struct {
	ID            string `json:"id"`
	Env           string `json:"env"`
	EnvironmentID string `json:"environment_id,omitempty"`
	// The move: the release, the scope (empty: the whole release), and the
	// promotion the env ran when it was asked.
	Release            string   `json:"release"`
	ReleaseID          string   `json:"release_id,omitempty"`
	Targets            []string `json:"targets,omitempty"`
	CurrentPromotionID string   `json:"current_promotion_id,omitempty"`
	FromPromotionID    string   `json:"from_promotion_id,omitempty"`
	SubjectDigest      string   `json:"subject_digest,omitempty"`
	// State is pending | approved | denied | expired | cancelled |
	// superseded | executed | failed; StateReason is the promotion it
	// executed as (executed) or why (cancelled, failed).
	State        string `json:"state"`
	StateReason  string `json:"state_reason,omitempty"`
	SupersededBy string `json:"superseded_by,omitempty"`
	// The rule as filed: Required distinct approvers named in
	// ApproverEmails or holding a role in ApproverRoles; the requester may
	// approve only while RequesterCounts.
	Required        int                         `json:"required"`
	Approvals       int                         `json:"approvals"`
	RequesterCounts bool                        `json:"requester_counts"`
	ApproverEmails  []string                    `json:"approver_emails,omitempty"`
	ApproverRoles   []string                    `json:"approver_roles,omitempty"`
	Decisions       []promotionApprovalDecision `json:"decisions"`
	// RequestedBy is who asked, as a reader is shown it (an email, a token).
	RequestedBy        string `json:"requested_by,omitempty"`
	RequestedByUserID  string `json:"requested_by_user_id,omitempty"`
	RequestedByTokenID string `json:"requested_by_token_id,omitempty"`
	Note               string `json:"note,omitempty"`
	// FreezeOverrideReason is set when the move also goes through a deploy
	// freeze whose override needs this quorum (freeze.override = "approval").
	FreezeOverrideReason string     `json:"freeze_override_reason,omitempty"`
	CreatedAt            *time.Time `json:"created_at,omitempty"`
	ExpiresAt            *time.Time `json:"expires_at,omitempty"`
	DecidedAt            *time.Time `json:"decided_at,omitempty"`
	ClosedAt             *time.Time `json:"closed_at,omitempty"`
}

// promotionApprovalDecision is one person's decision.
type promotionApprovalDecision struct {
	UserID    string     `json:"user_id,omitempty"`
	Email     string     `json:"email,omitempty"`
	Decision  string     `json:"decision"`
	Note      string     `json:"note,omitempty"`
	DecidedAt *time.Time `json:"decided_at,omitempty"`
}

// promotionApprover is an org member the request's rule admits.
type promotionApprover struct {
	UserID  string `json:"user_id,omitempty"`
	Email   string `json:"email,omitempty"`
	Decided bool   `json:"decided"`
}

// promotionApprovalDetail is GetPromotionApproval: one request, who may
// decide it, and whether the caller may.
type promotionApprovalDetail struct {
	Approval          promotionApproval   `json:"approval"`
	EligibleApprovers []promotionApprover `json:"eligible_approvers"`
	CallerMayDecide   bool                `json:"caller_may_decide"`
	// CallerRefusal is why not: not_pending, expired, not_an_approver,
	// requester, already_decided or not_a_person.
	CallerRefusal string `json:"caller_refusal,omitempty"`
}

func utcPtr(t *time.Time) *time.Time {
	if t == nil || t.IsZero() {
		return nil
	}
	u := t.UTC()
	return &u
}

func promotionApprovalFromWire(env string, w wirePromotionApproval) promotionApproval {
	a := promotionApproval{
		ID: w.ID, Env: env, EnvironmentID: w.EnvironmentID,
		Release: w.Version, ReleaseID: w.ReleaseID, Targets: w.Targets,
		CurrentPromotionID: w.CurrentPromotionID, FromPromotionID: w.FromPromotionID, SubjectDigest: w.SubjectDigest,
		State: w.State, StateReason: w.StateReason, SupersededBy: w.SupersededBy,
		Required: int(w.Required), Approvals: int(w.Approvals), RequesterCounts: w.RequesterCounts,
		ApproverEmails: w.ApproverEmails, ApproverRoles: w.ApproverRoles,
		Decisions:   []promotionApprovalDecision{},
		RequestedBy: firstNonEmpty(w.RequestedBy, tokenActor(w.RequestedByTokenID)), RequestedByUserID: w.RequestedByUserID, RequestedByTokenID: w.RequestedByTokenID,
		Note: w.Note, FreezeOverrideReason: w.FreezeOverrideReason,
		CreatedAt: utcPtr(w.CreatedAt), ExpiresAt: utcPtr(w.ExpiresAt), DecidedAt: utcPtr(w.DecidedAt), ClosedAt: utcPtr(w.ClosedAt),
	}
	for _, d := range w.Decisions {
		a.Decisions = append(a.Decisions, promotionApprovalDecision{UserID: d.UserID, Email: d.UserEmail, Decision: d.Decision, Note: d.Note, DecidedAt: utcPtr(d.DecidedAt)})
	}
	return a
}

// lapsed reports whether a request the control plane still calls pending is
// past its expiry: its sweep has not run yet, and it will never execute.
func (a promotionApproval) lapsed(now time.Time) bool {
	return a.State == approvalPending && a.ExpiresAt != nil && !now.Before(*a.ExpiresAt)
}

// rule is the request's rule in words: "1 of 2 approvals from role admin,
// alice@acme.com; the requester does not count (four eyes)".
func (a promotionApproval) rule() string {
	s := fmt.Sprintf("%d of %d approval(s)", a.Approvals, a.Required)
	var who []string
	if len(a.ApproverRoles) > 0 {
		who = append(who, "role "+strings.Join(a.ApproverRoles, "|"))
	}
	who = append(who, a.ApproverEmails...)
	if len(who) > 0 {
		s += " from " + strings.Join(who, ", ")
	}
	if !a.RequesterCounts {
		s += "; the requester does not count (four eyes)"
	}
	return s
}

// decideCommand is the command that approves (or denies) the request.
func (a promotionApproval) decideCommand(verb string) string {
	return fmt.Sprintf("%s env %s %s %s", Name(), verb, a.Env, a.ID)
}

// promotionApprovalStore is an env ledger that holds promotion approvals:
// only a control plane that advertises release.CapabilityEnforcesApprovals.
type promotionApprovalStore interface {
	// PromotionApprovals are env's requests in states (every state when
	// empty), newest first, at most limit.
	PromotionApprovals(ctx context.Context, env string, states []string, limit int) ([]promotionApproval, error)
	PromotionApproval(ctx context.Context, env, id string) (promotionApprovalDetail, error)
	DecidePromotionApproval(ctx context.Context, env, id, decision, note string) (promotionApproval, error)
	CancelPromotionApproval(ctx context.Context, env, id, reason string) (promotionApproval, error)
}

var _ promotionApprovalStore = (*hostedStore)(nil)

// approvalsOnControlPlane is the refusal of an approvals verb against a
// control plane that does not hold them.
func approvalsOnControlPlane(env, location, what string) error {
	where := "a control plane"
	if location != "" {
		where = "a control plane (" + location + ")"
	}
	return exitCodeError{code: exitWrong, msg: fmt.Sprintf(
		"%s: %s's ledger is %s that does not advertise %q: it neither enforces delivery_policy.approvals nor holds promotion approvals, "+
			"so there is nothing to list or decide (an approvals rule declared there in audit is recorded only). That needs a control plane that enforces approvals",
		what, env, where, release.CapabilityEnforcesApprovals)}
}

// requireApprovals refuses an approvals call to a control plane that does
// not hold them: it would answer Unimplemented.
func (s *hostedStore) requireApprovals(ctx context.Context, env, what string) error {
	enforces, err := s.advertises(ctx, release.CapabilityEnforcesApprovals)
	if err != nil {
		return undeterminedf("ask %s whether it enforces promotion approvals: %v", s.endpoint, err)
	}
	if !enforces {
		return approvalsOnControlPlane(env, s.endpoint, what)
	}
	return nil
}

// PromotionApprovals pages ListPromotionApprovals. An env the control plane
// has never heard of has none.
func (s *hostedStore) PromotionApprovals(ctx context.Context, env string, states []string, limit int) ([]promotionApproval, error) {
	if err := s.requireApprovals(ctx, env, "forge env approvals"); err != nil {
		return nil, err
	}
	id, err := s.envID(ctx, env)
	if err != nil {
		var cerr *cloud.Error
		if errors.Is(err, errHostedEnvNotFound) || (errors.As(err, &cerr) && cerr.HasCode(cloud.CodeNotFound)) {
			return []promotionApproval{}, nil
		}
		return nil, err
	}
	if limit <= 0 {
		limit = approvalListPage
	}
	out := []promotionApproval{}
	token := ""
	for len(out) < limit {
		req := map[string]any{"environmentId": id, "pageSize": min(limit-len(out), approvalListPage)}
		if len(states) > 0 {
			req["states"] = states
		}
		if token != "" {
			req["pageToken"] = token
		}
		var resp struct {
			Approvals     []wirePromotionApproval `json:"approvals,omitempty"`
			NextPageToken string                  `json:"nextPageToken,omitempty"`
		}
		if err := s.client.Call(ctx, procListPromotionApprovals, req, &resp); err != nil {
			return nil, fmt.Errorf("read %s's promotion approvals from %s: %w", env, s.endpoint, err)
		}
		for _, w := range resp.Approvals {
			out = append(out, promotionApprovalFromWire(env, w))
		}
		if resp.NextPageToken == "" || resp.NextPageToken == token {
			break
		}
		token = resp.NextPageToken
	}
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// PromotionApproval reads one request with GetPromotionApproval.
func (s *hostedStore) PromotionApproval(ctx context.Context, env, id string) (promotionApprovalDetail, error) {
	if err := s.requireApprovals(ctx, env, "forge env approvals"); err != nil {
		return promotionApprovalDetail{}, err
	}
	envID, err := s.envID(ctx, env)
	if err != nil {
		return promotionApprovalDetail{}, err
	}
	var resp struct {
		Approval          wirePromotionApproval   `json:"approval"`
		EligibleApprovers []wirePromotionApprover `json:"eligibleApprovers,omitempty"`
		CallerMayDecide   bool                    `json:"callerMayDecide,omitempty"`
		CallerRefusal     string                  `json:"callerRefusal,omitempty"`
	}
	if err := s.client.Call(ctx, procGetPromotionApproval, map[string]any{"environmentId": envID, "id": id}, &resp); err != nil {
		return promotionApprovalDetail{}, controlPlaneActError(fmt.Sprintf("read %s's promotion approval %s from %s", env, id, s.endpoint), err)
	}
	d := promotionApprovalDetail{
		Approval:          promotionApprovalFromWire(env, resp.Approval),
		EligibleApprovers: []promotionApprover{},
		CallerMayDecide:   resp.CallerMayDecide,
		CallerRefusal:     resp.CallerRefusal,
	}
	for _, a := range resp.EligibleApprovers {
		d.EligibleApprovers = append(d.EligibleApprovers, promotionApprover(a))
	}
	return d, nil
}

// DecidePromotionApproval approves or denies a pending request: a person's
// act the control plane refuses to a machine credential and to anyone its
// rule does not name (PermissionDenied, exit 9), and to a request no longer
// pending (FailedPrecondition, exit 1).
func (s *hostedStore) DecidePromotionApproval(ctx context.Context, env, id, decision, note string) (promotionApproval, error) {
	what := "forge env " + decision
	if err := s.requireApprovals(ctx, env, what); err != nil {
		return promotionApproval{}, err
	}
	envID, err := s.envID(ctx, env)
	if err != nil {
		return promotionApproval{}, err
	}
	req := map[string]any{"environmentId": envID, "id": id, "decision": decision}
	if note != "" {
		req["note"] = note
	}
	var resp struct {
		Approval wirePromotionApproval `json:"approval"`
	}
	if err := s.client.Call(ctx, procDecidePromotionApproval, req, &resp); err != nil {
		return promotionApproval{}, controlPlaneActError(fmt.Sprintf("%s %s's promotion approval %s (%s)", decision, env, id, s.endpoint), err)
	}
	return promotionApprovalFromWire(env, resp.Approval), nil
}

// CancelPromotionApproval withdraws an open request: its requester's, or
// anyone's who may promote to the env.
func (s *hostedStore) CancelPromotionApproval(ctx context.Context, env, id, reason string) (promotionApproval, error) {
	if err := s.requireApprovals(ctx, env, "forge env approvals --cancel"); err != nil {
		return promotionApproval{}, err
	}
	envID, err := s.envID(ctx, env)
	if err != nil {
		return promotionApproval{}, err
	}
	req := map[string]any{"environmentId": envID, "id": id}
	if reason != "" {
		req["reason"] = reason
	}
	var resp struct {
		Approval wirePromotionApproval `json:"approval"`
	}
	if err := s.client.Call(ctx, procCancelPromotionApproval, req, &resp); err != nil {
		return promotionApproval{}, controlPlaneActError(fmt.Sprintf("cancel %s's promotion approval %s (%s)", env, id, s.endpoint), err)
	}
	return promotionApprovalFromWire(env, resp.Approval), nil
}

// promotionApprovalStoreFor resolves env's ledger and its approvals seam.
func promotionApprovalStoreFor(ctx context.Context, env, what string) (promotionApprovalStore, error) {
	ledger, err := ledgerFor(ctx, projectDirForKCL(), env)
	if err != nil {
		return nil, undeterminedf("choose the ledger of %s: %v", env, err)
	}
	return promotionApprovalStoreOf(ctx, env, ledger, what)
}

// promotionApprovalStoreOf is ledger's approvals seam, or the refusal saying
// why it has none.
func promotionApprovalStoreOf(ctx context.Context, env string, ledger envLedger, what string) (promotionApprovalStore, error) {
	store, ok := ledger.Bindings.(promotionApprovalStore)
	switch {
	case !ok && ledger.Hosted:
		return nil, exitCodeError{code: exitWrong, msg: fmt.Sprintf("%s: --offline-ledger: promotion approvals are read and decided only on the control plane", what)}
	case !ok:
		return nil, exitCodeError{code: exitWrong, msg: fmt.Sprintf(
			"%s: %s's ledger (%s) is not a control plane, and only a control plane holds promotion approvals. An env forge promotes itself has no server "+
				"to hold a pending one, so forge refuses at render an enforcing delivery_policy.approvals rule there that needs more than the requester; "+
				"ask your own approval system with delivery_policy.approval_hook (argv) instead",
			what, env, ledgerLocation(ledger))}
	}
	if caps, ok := ledger.Bindings.(controlPlaneCapabilities); ok {
		enforces, err := caps.advertises(ctx, release.CapabilityEnforcesApprovals)
		if err != nil {
			return nil, undeterminedf("ask %s's control plane whether it enforces promotion approvals: %v", env, err)
		}
		if !enforces {
			return nil, approvalsOnControlPlane(env, ledgerLocation(ledger), what)
		}
	}
	return store, nil
}

// approvalNoteRefusal refuses a note or reason the control plane would.
func approvalNoteRefusal(what, flag, note string) error {
	switch {
	case !utf8.ValidString(note):
		return exitCodeError{code: exitWrong, msg: fmt.Sprintf("%s: %s is not valid UTF-8", what, flag)}
	case utf8.RuneCountInString(note) > approvalNoteMaxRunes:
		return exitCodeError{code: exitWrong, msg: fmt.Sprintf("%s: %s is %d characters, over the %d the control plane records; shorten it",
			what, flag, utf8.RuneCountInString(note), approvalNoteMaxRunes)}
	}
	return nil
}

// ─── forge env approvals ────────────────────────────────────────────────────

// approvalsListDocument is `forge env approvals <env> --json`.
type approvalsListDocument struct {
	Schema string `json:"schema"`
	Env    string `json:"env"`
	// States are the states listed; empty for every state.
	States    []string            `json:"states"`
	Approvals []promotionApproval `json:"approvals"`
}

func newEnvApprovalsCmd() *cobra.Command {
	var (
		all, jsonOut, cancel bool
		states               []string
		limit                int
		reason               string
	)
	cmd := &cobra.Command{
		Use:   "approvals <env> [<approval-id>] [--cancel --reason \"<why>\"]",
		Short: "Promotion approvals: list an environment's, show one, or withdraw one",
		Long: `An environment whose delivery_policy.approvals needs people's approval
(forge.Approvals: required > 1, approver_roles, requester_counts = False) has
each promotion into it refused promotion_approval_pending (exit 4) until they
approve it. The control plane files the request and names it on the refusal;
the people its rule names decide it here:

  approvals <env>                          open requests (pending, or approved and not yet executed)
  approvals <env> --all | --state <s>      every request, or those in a state
  approvals <env> <id>                     one request: its rule, decisions, who may decide, and you
  approvals <env> <id> --cancel --reason   withdraw it (its requester, or anyone who may promote there)
  approve   <env> <id> [--note "<why>"]    approve it (a person the rule names)
  deny      <env> <id> [--note "<why>"]    deny it: one deny ends it

Approving does not promote. Once the quorum is met, the requester re-runs the
same ` + "`forge env deploy`" + ` (or a ` + "`--wait`" + ` already blocking on it continues), and that
promote executes the request — every check judged again, so an approval granted
before a freeze started does not ship into it. A denied, expired, cancelled or
superseded request blocks nothing: the next deploy asks again.

Only a control plane that advertises ` + "`" + release.CapabilityEnforcesApprovals + "`" + ` holds requests; against
any other ledger these verbs say so (exit 1).`,
		Args:         cobra.RangeArgs(1, 2),
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			env := args[0]
			ctx := cmd.Context()
			out := cmd.OutOrStdout()
			if cancel {
				if len(args) != 2 {
					return exitCodeError{code: exitWrong, msg: "--cancel names the request to withdraw: forge env approvals <env> <id> --cancel --reason \"<why>\""}
				}
				return runApprovalCancel(ctx, out, env, args[1], reason, jsonOut)
			}
			if reason != "" {
				return exitCodeError{code: exitWrong, msg: "--reason is recorded with a --cancel; without --cancel it would do nothing"}
			}
			if len(args) == 2 {
				if all || len(states) > 0 {
					return exitCodeError{code: exitWrong, msg: "--all and --state filter the list; a request named by id is shown whatever its state"}
				}
				return runApprovalShow(ctx, out, env, args[1], jsonOut)
			}
			filter, err := approvalStateFilter(all, states)
			if err != nil {
				return err
			}
			store, err := promotionApprovalStoreFor(ctx, env, "forge env approvals")
			if err != nil {
				return err
			}
			list, err := store.PromotionApprovals(ctx, env, filter, limit)
			if err != nil {
				return err
			}
			doc := approvalsListDocument{Schema: approvalsListSchema, Env: env, States: filter, Approvals: list}
			if doc.States == nil {
				doc.States = []string{}
			}
			if jsonOut {
				return emitJSONDocument(doc)
			}
			renderApprovalsList(out, doc)
			return nil
		},
	}
	cmd.Flags().BoolVar(&all, "all", false, "List requests in every state (default: open ones — pending, or approved and not yet executed)")
	cmd.Flags().StringSliceVar(&states, "state", nil, "List requests in these states: "+strings.Join(approvalStates, ", "))
	cmd.MarkFlagsMutuallyExclusive("all", "state")
	cmd.Flags().IntVar(&limit, "limit", 50, "At most this many requests, newest first")
	cmd.Flags().BoolVar(&cancel, "cancel", false, "Withdraw the named request (its requester, or anyone who may promote to the env)")
	cmd.Flags().StringVar(&reason, "reason", "", "With --cancel: why, recorded with the cancellation")
	cmd.Flags().BoolVar(&jsonOut, "json", false, "Print one machine-readable document ("+approvalsListSchema+" for the list; the request itself otherwise)")
	return cmd
}

// approvalStateFilter is the list's states: open by default, every one with
// --all, or the named ones.
func approvalStateFilter(all bool, states []string) ([]string, error) {
	switch {
	case all:
		return nil, nil
	case len(states) == 0:
		return []string{approvalPending, approvalApproved}, nil
	}
	out := make([]string, 0, len(states))
	for _, s := range states {
		s = strings.ToLower(strings.TrimSpace(s))
		if !slices.Contains(approvalStates, s) {
			return nil, exitCodeError{code: exitWrong, msg: fmt.Sprintf("--state %q is not a promotion approval state (%s)", s, strings.Join(approvalStates, ", "))}
		}
		if !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out, nil
}

func renderApprovalsList(out io.Writer, doc approvalsListDocument) {
	if len(doc.Approvals) == 0 {
		which := "open"
		switch {
		case len(doc.States) == 0:
			which = ""
		case !slices.Equal(doc.States, []string{approvalPending, approvalApproved}):
			which = strings.Join(doc.States, " or ")
		}
		fmt.Fprintf(out, "%s has no %spromotion approvals.\n", doc.Env, strings.TrimSpace(which+" "))
		return
	}
	for i, a := range doc.Approvals {
		if i > 0 {
			fmt.Fprintln(out)
		}
		writeApprovalSummary(out, a)
	}
}

// writeApprovalSummary is one request in a few lines, ending with what to do
// about it.
func writeApprovalSummary(out io.Writer, a promotionApproval) {
	fmt.Fprintf(out, "%s  %s  %s → %s%s\n", a.ID, strings.ToUpper(a.State), a.Release, a.Env, approvalScope(a))
	fmt.Fprintf(out, "  rule       %s\n", a.rule())
	if a.RequestedBy != "" || a.CreatedAt != nil {
		line := "  requested  " + firstNonEmpty(a.RequestedBy, "unknown")
		if a.CreatedAt != nil {
			line += " at " + formatFloorTime(*a.CreatedAt)
		}
		if a.Note != "" {
			line += fmt.Sprintf(": %q", a.Note)
		}
		fmt.Fprintln(out, line)
	}
	if a.FreezeOverrideReason != "" {
		fmt.Fprintf(out, "  freeze     goes through a deploy freeze, override reason %q (approved with the move)\n", a.FreezeOverrideReason)
	}
	for _, d := range a.Decisions {
		fmt.Fprintf(out, "  %-9s  %s%s%s\n", decisionPast(d.Decision), firstNonEmpty(d.Email, d.UserID), decidedAt(d), quotedNote(d.Note))
	}
	switch a.State {
	case approvalPending:
		if a.ExpiresAt != nil {
			fmt.Fprintf(out, "  expires    %s\n", formatFreezeTime(a.ExpiresAt.Local()))
		}
		fmt.Fprintf(out, "  decide     %s [--note \"<why>\"]  |  %s --note \"<why>\"\n", a.decideCommand("approve"), a.decideCommand("deny"))
	case approvalApproved:
		fmt.Fprintf(out, "  next       the quorum is met: the requester re-runs the same deploy to execute it")
		if a.ExpiresAt != nil {
			fmt.Fprintf(out, " before %s", formatFreezeTime(a.ExpiresAt.Local()))
		}
		fmt.Fprintln(out)
	case approvalExecuted:
		fmt.Fprintf(out, "  executed   as promotion %s\n", a.StateReason)
	case approvalSuperseded:
		fmt.Fprintf(out, "  superseded by %s\n", firstNonEmpty(a.SupersededBy, "a newer request"))
	default:
		if a.StateReason != "" {
			fmt.Fprintf(out, "  why        %s\n", a.StateReason)
		}
	}
}

func approvalScope(a promotionApproval) string {
	if len(a.Targets) == 0 {
		return ""
	}
	return " (targets " + strings.Join(a.Targets, ", ") + ")"
}

// decisionPast is a decision as a verb in the past: approved, denied.
func decisionPast(decision string) string {
	switch decision {
	case "approve":
		return "approved"
	case "deny":
		return "denied"
	}
	return decision
}

func decidedAt(d promotionApprovalDecision) string {
	if d.DecidedAt == nil {
		return ""
	}
	return " at " + formatFloorTime(*d.DecidedAt)
}

func quotedNote(note string) string {
	if note == "" {
		return ""
	}
	return fmt.Sprintf(": %q", note)
}

func runApprovalShow(ctx context.Context, out io.Writer, env, id string, jsonOut bool) error {
	store, err := promotionApprovalStoreFor(ctx, env, "forge env approvals")
	if err != nil {
		return err
	}
	d, err := store.PromotionApproval(ctx, env, id)
	if err != nil {
		return err
	}
	if jsonOut {
		return emitJSONDocument(d)
	}
	writeApprovalSummary(out, d.Approval)
	if len(d.EligibleApprovers) > 0 {
		names := make([]string, 0, len(d.EligibleApprovers))
		for _, a := range d.EligibleApprovers {
			n := firstNonEmpty(a.Email, a.UserID)
			if a.Decided {
				n += " (decided)"
			}
			names = append(names, n)
		}
		fmt.Fprintf(out, "  approvers  %s\n", strings.Join(names, ", "))
	}
	switch {
	case d.CallerMayDecide:
		fmt.Fprintf(out, "  you        may decide it\n")
	case d.CallerRefusal != "":
		fmt.Fprintf(out, "  you        may not decide it: %s\n", callerRefusalText(d.CallerRefusal))
	}
	return nil
}

// callerRefusalText is GetPromotionApproval.caller_refusal in words.
func callerRefusalText(code string) string {
	switch code {
	case "not_pending":
		return "it is no longer pending"
	case "expired":
		return "it expired"
	case "not_an_approver":
		return "its rule does not name you (by email or org role)"
	case "requester":
		return "you requested it, and its rule does not let the requester approve (four eyes)"
	case "already_decided":
		return "you already decided it"
	case "not_a_person":
		return "only a person decides, signed in as themselves — never a machine token or an agent"
	}
	return code
}

func runApprovalCancel(ctx context.Context, out io.Writer, env, id, reason string, jsonOut bool) error {
	reason = strings.TrimSpace(reason)
	if err := approvalNoteRefusal("forge env approvals --cancel", "--reason", reason); err != nil {
		return err
	}
	store, err := promotionApprovalStoreFor(ctx, env, "forge env approvals --cancel")
	if err != nil {
		return err
	}
	a, err := store.CancelPromotionApproval(ctx, env, id, reason)
	if err != nil {
		return err
	}
	if jsonOut {
		return emitJSONDocument(a)
	}
	fmt.Fprintf(out, "Cancelled %s's promotion approval %s (%s): it is %s. The next deploy of that release asks again.\n", env, a.ID, a.Release, a.State)
	return nil
}

// ─── forge env approve | deny ───────────────────────────────────────────────

func newEnvApproveCmd() *cobra.Command { return newEnvDecideCmd("approve") }
func newEnvDenyCmd() *cobra.Command    { return newEnvDecideCmd("deny") }

// newEnvDecideCmd is `forge env approve` or `forge env deny`.
func newEnvDecideCmd(decision string) *cobra.Command {
	var (
		note    string
		jsonOut bool
	)
	short := "Approve a promotion into an environment (a person its approvals rule names)"
	effect := `Approving counts you toward the request's quorum. Approving does not promote:
once the quorum is met the requester re-runs the same deploy (or a --wait
already blocking on it continues), and that promote executes it.`
	if decision == "deny" {
		short = "Deny a promotion into an environment: one deny ends the request"
		effect = `One deny ends the request; nothing is promoted. The requester's next deploy
of that release files a new request.`
	}
	cmd := &cobra.Command{
		Use:   decision + " <env> <approval-id> [--note \"<why>\"]",
		Short: short,
		Long: `Decide a promotion approval: a request the env's control plane filed when a
promotion's delivery_policy.approvals quorum was not met (` + "`forge env approvals <env>`" + `
lists them; the refused deploy printed the id).

` + effect + `

A person's act: the control plane refuses a machine credential, software acting
for a person, anyone its rule does not name, and — under requester_counts =
False — the requester (exit 9); forge refuses it under CI, --actor or a machine
token before asking. A request no longer pending is exit 1.`,
		Args:         cobra.ExactArgs(2),
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			env, id := args[0], args[1]
			what := "forge env " + decision
			note = strings.TrimSpace(note)
			if err := approvalNoteRefusal(what, "--note", note); err != nil {
				return err
			}
			if why := automationSign("", nil); why != "" {
				return exitCodeError{code: exitNeedsHuman, msg: fmt.Sprintf(
					"%s is a person's act, and %s: a pipeline or agent never decides a promotion approval. A person the env's approvals rule names runs it from their own shell, signed in as themselves",
					what, why)}
			}
			store, err := promotionApprovalStoreFor(cmd.Context(), env, what)
			if err != nil {
				return err
			}
			a, err := store.DecidePromotionApproval(cmd.Context(), env, id, decision, note)
			if err != nil {
				return err
			}
			if jsonOut {
				return emitJSONDocument(a)
			}
			renderApprovalDecision(cmd.OutOrStdout(), decision, a)
			return nil
		},
	}
	cmd.Flags().StringVar(&note, "note", "", "Why: shown to the requester and the other approvers, and recorded")
	cmd.Flags().BoolVar(&jsonOut, "json", false, "Print the request after the decision as JSON")
	return cmd
}

func renderApprovalDecision(out io.Writer, decision string, a promotionApproval) {
	subject := fmt.Sprintf("%s's promotion approval %s (%s%s)", a.Env, a.ID, a.Release, approvalScope(a))
	switch {
	case decision == "deny":
		fmt.Fprintf(out, "Denied %s: it is %s, and nothing was promoted.\n", subject, a.State)
		fmt.Fprintf(out, "  The requester's next deploy of that release asks again.\n")
	case a.State == approvalApproved:
		fmt.Fprintf(out, "Approved %s: %d of %d — the quorum is met.\n", subject, a.Approvals, a.Required)
		fmt.Fprintf(out, "  Approving does not promote: the requester re-runs the same deploy to execute it (a --wait already blocking on it continues on its own).\n")
	case a.State == approvalPending:
		fmt.Fprintf(out, "Approved %s: %d of %d — it needs %d more.\n", subject, a.Approvals, a.Required, max(a.Required-a.Approvals, 1))
	default:
		fmt.Fprintf(out, "Approved %s: it is %s.\n", subject, a.State)
	}
}

// ─── the promote's half ─────────────────────────────────────────────────────

// describePendingApproval is what a promotion_approval_pending refusal adds
// to its message: the request, and the command that approves it.
func describePendingApproval(a promotionApproval, waited time.Duration) string {
	var b strings.Builder
	fmt.Fprintf(&b, "  approval  %s (%s): %s", a.ID, a.State, a.rule())
	if a.ExpiresAt != nil {
		fmt.Fprintf(&b, ", expires %s", formatFreezeTime(a.ExpiresAt.Local()))
	}
	if waited > 0 {
		fmt.Fprintf(&b, "\n  waited    %s; still %s", waited.Round(time.Second), a.State)
	}
	if a.State == approvalPending {
		fmt.Fprintf(&b, "\n  approve   %s [--note \"<why>\"]   (a person the rule names; never a pipeline)", a.decideCommand("approve"))
	}
	fmt.Fprintf(&b, "\n  then      re-run this same command to execute it once approved, or add --wait to block until it is decided")
	return b.String()
}

// approvalPendingOf is err's promotion_approval_pending refusal naming its
// request, or nil.
func approvalPendingOf(err error) *promoteRefusedError {
	var refused *promoteRefusedError
	if !errors.As(err, &refused) || refused.Reason != reasonPromotionApprovalPending || refused.Approval == nil {
		return nil
	}
	return refused
}

// approvalEndedError is `forge env deploy --wait` finding the request it
// waited on closed without the quorum: denied, expired, cancelled,
// superseded or failed. Nothing was promoted.
type approvalEndedError struct {
	Approval promotionApproval
	cause    *promoteRefusedError
}

// ExitCode: superseded is exitSuperseded (6), as for a wait whose promotion
// was overtaken — a promote of another move replaced the request. Every
// other end is exitRefused (4), as the approval hook's denial: declined,
// nothing recorded, and a new deploy asks again.
func (e *approvalEndedError) ExitCode() int {
	if e.Approval.State == approvalSuperseded {
		return exitSuperseded
	}
	return exitRefused
}

func (e *approvalEndedError) Unwrap() error { return e.cause }

func (e *approvalEndedError) Error() string {
	a := e.Approval
	var b strings.Builder
	fmt.Fprintf(&b, "promotion approval %s for %s → %s ended %s, so nothing was promoted", a.ID, a.Release, a.Env, strings.ToUpper(a.State))
	switch a.State {
	case approvalDenied:
		for _, d := range a.Decisions {
			if d.Decision == "deny" {
				fmt.Fprintf(&b, "\n  denied by %s%s", firstNonEmpty(d.Email, d.UserID), quotedNote(d.Note))
			}
		}
	case approvalSuperseded:
		fmt.Fprintf(&b, "\n  a promote of another move into %s superseded it (by %s)", a.Env, firstNonEmpty(a.SupersededBy, "a newer request"))
	case approvalExpired:
		if a.ExpiresAt != nil {
			fmt.Fprintf(&b, "\n  it lapsed at %s without %d approval(s)", formatFreezeTime(a.ExpiresAt.Local()), a.Required)
		}
	default:
		if a.StateReason != "" {
			fmt.Fprintf(&b, "\n  why: %s", a.StateReason)
		}
	}
	fmt.Fprintf(&b, "\n  a new deploy of the release files a new request (%s env approvals %s --all lists every one)", Name(), a.Env)
	return b.String()
}

// awaitPromotionApproval is `forge env deploy --wait` meeting
// promotion_approval_pending: it blocks on the request until it leaves
// pending, and once approved runs the same promote again (retry), which
// executes it. Denied, expired, cancelled, superseded and failed stop with an
// approvalEndedError. budget bounds the whole wait (zero: until the request
// expires, which bounds it anyway); still pending at the deadline returns the
// refusal again (exit 4), saying how long it waited. Any other err is
// returned as it is.
func awaitPromotionApproval(ctx context.Context, out io.Writer, env string, ledger envLedger, err error, budget, interval time.Duration, retry func() error) error {
	store, ok := ledger.Bindings.(promotionApprovalStore)
	if !ok {
		return err
	}
	if interval <= 0 {
		interval = approvalPollInterval
	}
	start := time.Now()
	var deadline time.Time
	if budget > 0 {
		deadline = start.Add(budget)
	}
	// A retry of an approved request that is refused pending again means
	// the move changed under it (the env moved, a newer request): the
	// loop waits on the new request, a bounded number of times.
	for attempt := 0; attempt < 3; attempt++ {
		refused := approvalPendingOf(err)
		if refused == nil {
			return err
		}
		a := *refused.Approval
		fmt.Fprintf(out, "[deploy] waiting for %s's promotion approval %s: %s (approve: %s)\n", env, a.ID, a.rule(), a.decideCommand("approve"))
		final, werr := waitApprovalDecided(ctx, store, env, a, deadline, interval)
		if werr != nil {
			return werr
		}
		refused.Approval = &final
		switch final.State {
		case approvalPending:
			refused.approvalWaited = time.Since(start)
			return refused
		case approvalApproved, approvalExecuted:
			fmt.Fprintf(out, "[deploy] %s's promotion approval %s is %s; promoting again to execute it\n", env, final.ID, final.State)
			err = retry()
		default:
			return &approvalEndedError{Approval: final, cause: refused}
		}
	}
	return err
}

// waitApprovalDecided polls a until it leaves pending, the deadline passes,
// or it lapses. A request the control plane still calls pending past its
// expiry is reported expired: it never executes.
func waitApprovalDecided(ctx context.Context, store promotionApprovalStore, env string, a promotionApproval, deadline time.Time, interval time.Duration) (promotionApproval, error) {
	end := deadline
	if a.ExpiresAt != nil && (end.IsZero() || a.ExpiresAt.Add(interval).Before(end)) {
		// One read past the expiry, to see the state the control plane
		// closed it in.
		end = a.ExpiresAt.Add(interval)
	}
	if end.IsZero() {
		end = time.Now().Add(release.MaxApprovalExpiry)
	}
	for a.State == approvalPending {
		now := time.Now()
		if a.lapsed(now) && now.After(a.ExpiresAt.Add(interval)) {
			a.State = approvalExpired
			break
		}
		if !now.Before(end) {
			if a.lapsed(now) {
				a.State = approvalExpired
			}
			break
		}
		select {
		case <-ctx.Done():
			return a, ctx.Err()
		case <-time.After(min(interval, end.Sub(now))):
		}
		d, err := store.PromotionApproval(ctx, env, a.ID)
		if err != nil {
			return a, fmt.Errorf("wait for %s's promotion approval %s: %w", env, a.ID, err)
		}
		a = d.Approval
	}
	return a, nil
}
