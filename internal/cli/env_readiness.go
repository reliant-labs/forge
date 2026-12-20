package cli

// PROMOTION READINESS: whether the next promotion into an env could happen
// now, and what holds it, read without promoting (control-plane
// DeployService.GetPromotionReadiness, control-plane#5656).
//
// The control plane judges it with Promote's own checks in a read-only
// transaction, so a readiness read and a promote at the same instant refuse
// with the same reason and the same eligible_at. It judges every check, not
// only the first (a frozen release still shows its soak), and names the
// checks it cannot judge without a promote (not_judged): "ready" means no
// judged check refuses, never that the promote will succeed.
//
// `forge env status` shows it in its Records block, beside the freeze and
// approvals lines (env_status_controls.go). It describes and never changes
// the exit code, and a control plane that predates the rpc (Unimplemented)
// leaves it out without a word.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/reliant-labs/forge/internal/cloud"
	"github.com/reliant-labs/forge/pkg/release"
)

const procGetPromotionReadiness = "controlplane.v1.DeployService/GetPromotionReadiness"

// wireDuration is a google.protobuf.Duration as protojson writes it: a
// decimal number of seconds with an "s" suffix ("2520s", "0.5s").
type wireDuration time.Duration

func (d *wireDuration) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return fmt.Errorf("duration: %w", err)
	}
	if s == "" {
		*d = 0
		return nil
	}
	secs, err := strconv.ParseFloat(strings.TrimSuffix(s, "s"), 64)
	if err != nil || !strings.HasSuffix(s, "s") {
		return fmt.Errorf("duration %q is not protojson seconds", s)
	}
	*d = wireDuration(time.Duration(secs * float64(time.Second)))
	return nil
}

// wireReadinessUpstream is controlplane.v1 PromotionReadinessUpstream.
type wireReadinessUpstream struct {
	Environment string       `json:"environment"`
	Verdict     string       `json:"verdict,omitempty"`
	PromotionID string       `json:"promotionId,omitempty"`
	Soak        string       `json:"soak,omitempty"`
	RanFor      wireDuration `json:"ranFor,omitempty"`
	Required    wireDuration `json:"required,omitempty"`
	EligibleAt  *time.Time   `json:"eligibleAt,omitempty"`
	Satisfied   bool         `json:"satisfied,omitempty"`
}

// wireReadinessHealthGate is PromotionReadinessHealthGate.
type wireReadinessHealthGate struct {
	Mode     string                  `json:"mode,omitempty"`
	Require  string                  `json:"require,omitempty"`
	MinSoak  string                  `json:"minSoak,omitempty"`
	After    []string                `json:"after,omitempty"`
	Outcome  string                  `json:"outcome,omitempty"`
	Upstream []wireReadinessUpstream `json:"upstream,omitempty"`
}

// wireReadinessFreeze is PromotionReadinessFreeze.
type wireReadinessFreeze struct {
	Mode          string             `json:"mode,omitempty"`
	Override      string             `json:"override,omitempty"`
	AllowRollback bool               `json:"allowRollback,omitempty"`
	Active        []wireFreezePeriod `json:"active,omitempty"`
	ClearsAt      *time.Time         `json:"clearsAt,omitempty"`
	Next          *wireFreezePeriod  `json:"next,omitempty"`
	Outcome       string             `json:"outcome,omitempty"`
}

// wireReadinessApprovals is PromotionReadinessApprovals.
type wireReadinessApprovals struct {
	Mode     string `json:"mode,omitempty"`
	Required int32  `json:"required,omitempty"`
	Enforced bool   `json:"enforced,omitempty"`
}

// wirePromotionReadiness is GetPromotionReadinessResponse.
type wirePromotionReadiness struct {
	Version       string                   `json:"version,omitempty"`
	ReleaseID     string                   `json:"releaseId,omitempty"`
	CandidateFrom string                   `json:"candidateFrom,omitempty"`
	NoCandidate   string                   `json:"noCandidate,omitempty"`
	Ready         bool                     `json:"ready,omitempty"`
	NoOp          bool                     `json:"noOp,omitempty"`
	Blocking      *wirePromoteRefusal      `json:"blocking,omitempty"`
	Refusals      []wirePromoteRefusal     `json:"refusals,omitempty"`
	HealthGate    *wireReadinessHealthGate `json:"healthGate,omitempty"`
	Freeze        *wireReadinessFreeze     `json:"freeze,omitempty"`
	Approvals     *wireReadinessApprovals  `json:"approvals,omitempty"`
	NotJudged     []string                 `json:"notJudged,omitempty"`
	Now           *time.Time               `json:"now,omitempty"`
}

// promotionReadiness is the readiness of the next promotion into an env, as
// `forge env status --json` carries it (records.deploy_controls.readiness).
type promotionReadiness struct {
	// Version is the release judged: the request's, or the default
	// candidate (CandidateFrom "health_gate_after": the newest release an
	// env the target follows runs now). Empty with NoCandidate, which says
	// why nothing was judged.
	Version       string `json:"version,omitempty"`
	ReleaseID     string `json:"release_id,omitempty"`
	CandidateFrom string `json:"candidate_from,omitempty"`
	NoCandidate   string `json:"no_candidate,omitempty"`
	// Ready: a release was judged and no check judged here refuses it.
	Ready bool `json:"ready"`
	// NoOp: the env already runs it; no gate was judged.
	NoOp bool `json:"no_op"`
	// Blocking is the refusal a promote now would return; Refusals every
	// refusal the judged checks give, in Promote's order.
	Blocking   *promoteRefusalJSON         `json:"blocking,omitempty"`
	Refusals   []*promoteRefusalJSON       `json:"refusals"`
	HealthGate *promotionReadinessGate     `json:"health_gate,omitempty"`
	Freeze     *promotionReadinessFreeze   `json:"freeze,omitempty"`
	Approvals  *promotionReadinessApproval `json:"approvals,omitempty"`
	// NotJudged are Promote's checks this read cannot judge (they turn on
	// the promote request itself).
	NotJudged []string   `json:"not_judged"`
	Now       *time.Time `json:"now,omitempty"`
}

// promotionReadinessGate is the env's health gate as judged for the release.
type promotionReadinessGate struct {
	Mode     string                       `json:"mode,omitempty"`
	Require  string                       `json:"require,omitempty"`
	MinSoak  string                       `json:"min_soak,omitempty"`
	After    []string                     `json:"after"`
	Outcome  string                       `json:"outcome,omitempty"`
	Upstream []promotionReadinessUpstream `json:"upstream"`
}

// promotionReadinessUpstream is one env of health_gate.after.
type promotionReadinessUpstream struct {
	Environment string `json:"environment"`
	Verdict     string `json:"verdict,omitempty"`
	PromotionID string `json:"promotion_id,omitempty"`
	// Soak is met | pending | not_ran | failed | cut_short (empty when the
	// gate declares no soak).
	Soak       string     `json:"soak,omitempty"`
	RanFor     string     `json:"ran_for,omitempty"`
	Required   string     `json:"required,omitempty"`
	EligibleAt *time.Time `json:"eligible_at,omitempty"`
	Satisfied  bool       `json:"satisfied"`

	ranFor, required time.Duration
}

// promotionReadinessFreeze is the env's freezes as judged for the release.
type promotionReadinessFreeze struct {
	Mode          string                 `json:"mode,omitempty"`
	Override      string                 `json:"override,omitempty"`
	AllowRollback bool                   `json:"allow_rollback"`
	Active        []release.FreezePeriod `json:"active"`
	ClearsAt      *time.Time             `json:"clears_at,omitempty"`
	Next          *release.FreezePeriod  `json:"next,omitempty"`
	// Outcome is empty when no freeze is in force; else refused, rollback
	// or audit.
	Outcome string `json:"outcome,omitempty"`
}

// promotionReadinessApproval is the env's declared delivery_policy.approvals.
type promotionReadinessApproval struct {
	Mode     string `json:"mode,omitempty"`
	Required int    `json:"required"`
	// Enforced: this control plane collects and enforces approvals.
	Enforced bool `json:"enforced"`
}

// durationText is d for a reader: "42m", "1h", "1h30m", "10m5s".
func durationText(d time.Duration) string {
	if d <= 0 {
		return "0s"
	}
	s := d.Round(time.Second).String()
	if strings.HasSuffix(s, "m0s") {
		s = strings.TrimSuffix(s, "0s")
	}
	if strings.HasSuffix(s, "h0m") {
		s = strings.TrimSuffix(s, "0m")
	}
	return s
}

func (s *hostedStore) readinessFromWire(env string, w wirePromotionReadiness) promotionReadiness {
	r := promotionReadiness{
		Version: w.Version, ReleaseID: w.ReleaseID, CandidateFrom: w.CandidateFrom, NoCandidate: w.NoCandidate,
		Ready: w.Ready, NoOp: w.NoOp, Refusals: []*promoteRefusalJSON{}, NotJudged: w.NotJudged, Now: utcPtr(w.Now),
	}
	if r.NotJudged == nil {
		r.NotJudged = []string{}
	}
	if w.Blocking != nil {
		r.Blocking = s.wireRefusalJSON(env, *w.Blocking)
	}
	for _, x := range w.Refusals {
		r.Refusals = append(r.Refusals, s.wireRefusalJSON(env, x))
	}
	if g := w.HealthGate; g != nil {
		rg := &promotionReadinessGate{Mode: g.Mode, Require: g.Require, MinSoak: g.MinSoak, After: g.After, Outcome: g.Outcome, Upstream: []promotionReadinessUpstream{}}
		if rg.After == nil {
			rg.After = []string{}
		}
		for _, u := range g.Upstream {
			ru := promotionReadinessUpstream{Environment: u.Environment, Verdict: u.Verdict, PromotionID: u.PromotionID, Soak: u.Soak,
				EligibleAt: utcPtr(u.EligibleAt), Satisfied: u.Satisfied, ranFor: time.Duration(u.RanFor), required: time.Duration(u.Required)}
			if ru.ranFor > 0 {
				ru.RanFor = ru.ranFor.String()
			}
			if ru.required > 0 {
				ru.Required = ru.required.String()
			}
			rg.Upstream = append(rg.Upstream, ru)
		}
		r.HealthGate = rg
	}
	if f := w.Freeze; f != nil {
		rf := &promotionReadinessFreeze{Mode: f.Mode, Override: f.Override, AllowRollback: f.AllowRollback, Active: freezePeriodsFromWire(f.Active), ClearsAt: utcPtr(f.ClearsAt), Outcome: f.Outcome}
		if rf.Active == nil {
			rf.Active = []release.FreezePeriod{}
		}
		if f.Next != nil {
			next := freezePeriodFromWire(*f.Next)
			rf.Next = &next
		}
		r.Freeze = rf
	}
	if a := w.Approvals; a != nil {
		r.Approvals = &promotionReadinessApproval{Mode: a.Mode, Required: int(a.Required), Enforced: a.Enforced}
	}
	return r
}

// wireRefusalJSON is one refusal the readiness read carries, as the deploy's
// --json refusal object.
func (s *hostedStore) wireRefusalJSON(env string, w wirePromoteRefusal) *promoteRefusalJSON {
	r := &promoteRefusedError{Reason: w.Reason}
	s.adoptWireRefusal(env, r, w)
	return r.toJSON()
}

// errReadinessUnsupported is a control plane that predates GetPromotionReadiness.
var errReadinessUnsupported = errors.New("the control plane does not serve GetPromotionReadiness")

// PromotionReadiness reads GetPromotionReadiness for the env's default
// candidate. errReadinessUnsupported when the control plane predates it; nil
// readiness for an env it has never heard of.
func (s *hostedStore) PromotionReadiness(ctx context.Context, env string) (*promotionReadiness, error) {
	id, err := s.envID(ctx, env)
	if err != nil {
		var cerr *cloud.Error
		if errors.Is(err, errHostedEnvNotFound) || (errors.As(err, &cerr) && cerr.HasCode(cloud.CodeNotFound)) {
			return nil, nil
		}
		return nil, err
	}
	var resp wirePromotionReadiness
	if err := s.client.Call(ctx, procGetPromotionReadiness, map[string]any{"environmentId": id}, &resp); err != nil {
		var cerr *cloud.Error
		if errors.As(err, &cerr) && cerr.HasCode(cloud.CodeUnimplemented) {
			return nil, errReadinessUnsupported
		}
		return nil, fmt.Errorf("read the readiness of %s's next promotion from %s: %w", env, s.endpoint, err)
	}
	r := s.readinessFromWire(env, resp)
	return &r, nil
}

// promotionReadinessReader is a ledger that can read promotion readiness:
// only a control plane.
type promotionReadinessReader interface {
	PromotionReadiness(ctx context.Context, env string) (*promotionReadiness, error)
}

var _ promotionReadinessReader = (*hostedStore)(nil)

// writeStatusReadiness is the readiness lines of the records block.
func writeStatusReadiness(w io.Writer, r *promotionReadiness, now time.Time) {
	if r == nil {
		return
	}
	switch {
	case r.Version == "":
		fmt.Fprintf(w, "  next promote  no candidate: %s\n", firstNonEmpty(r.NoCandidate, "nothing to judge"))
		return
	case r.NoOp:
		fmt.Fprintf(w, "  next promote  %s%s: the env already runs it\n", r.Version, readinessFrom(r))
		return
	case r.Ready:
		fmt.Fprintf(w, "  next promote  %s%s: READY — no check judged here refuses it\n", r.Version, readinessFrom(r))
	default:
		line := fmt.Sprintf("  next promote  %s%s: BLOCKED", r.Version, readinessFrom(r))
		if b := r.Blocking; b != nil {
			line += " (" + b.Reason
			if b.EligibleAt != nil {
				line += ", eligible at " + formatFreezeTime(b.EligibleAt.Local()) + eligibleIn(*b.EligibleAt, now)
			}
			line += ")"
		}
		if n := len(r.Refusals); n > 1 {
			line += fmt.Sprintf(", %d refusals", n)
		}
		fmt.Fprintln(w, line)
	}
	if g := r.HealthGate; g != nil {
		for _, u := range g.Upstream {
			fmt.Fprintf(w, "    upstream    %s\n", readinessUpstreamText(r.Version, g, u, now))
		}
	}
	if f := r.Freeze; f != nil && f.Outcome != "" {
		line := fmt.Sprintf("    freeze      %s", f.Outcome)
		if len(f.Active) > 0 {
			line += " — " + describeFreezes(f.Active)
		}
		if f.ClearsAt != nil {
			line += ", clears " + formatFreezeTime(f.ClearsAt.Local()) + eligibleIn(*f.ClearsAt, now)
		}
		fmt.Fprintln(w, line)
	}
	if a := r.Approvals; a != nil && a.Mode != "" && a.Mode != string(release.DeliveryOff) {
		state := "enforced here"
		if !a.Enforced {
			state = "declared only: this control plane does not enforce approvals"
		}
		fmt.Fprintf(w, "    approvals   %s, %d required (%s)\n", a.Mode, a.Required, state)
	}
	if len(r.NotJudged) > 0 {
		fmt.Fprintf(w, "    not judged  %s (the promote itself judges them)\n", strings.Join(r.NotJudged, ", "))
	}
}

func readinessFrom(r *promotionReadiness) string {
	if r.CandidateFrom == "health_gate_after" {
		return " (newest in health_gate.after)"
	}
	return ""
}

// readinessUpstreamText is one env of the health gate: its verdict and soak.
func readinessUpstreamText(version string, g *promotionReadinessGate, u promotionReadinessUpstream, now time.Time) string {
	mark := "✗"
	if u.Satisfied {
		mark = "✓"
	}
	s := fmt.Sprintf("%s %s: %s", mark, u.Environment, firstNonEmpty(u.Verdict, "no verdict"))
	switch {
	case u.Soak == "":
	case u.required > 0:
		s += fmt.Sprintf(", soak %s (ran %s of %s", u.Soak, durationText(u.ranFor), durationText(u.required))
		if u.EligibleAt != nil && u.Soak == release.SoakPending {
			s += ", until " + formatFreezeTime(u.EligibleAt.Local()) + eligibleIn(*u.EligibleAt, now)
		}
		s += ")"
	default:
		s += fmt.Sprintf(", %s ran there: %s", version, u.Soak)
	}
	return s
}
