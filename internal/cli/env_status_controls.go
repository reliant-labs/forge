package cli

// `forge env status`'s deploy-controls lines: whether the env is in a deploy
// freeze (and the next one), and its open promotion approvals. Like the
// rollback floors beside them they DESCRIBE and never change the verdict, and
// a ledger that cannot say leaves its half out (null in --json), which is a
// different fact from "none".
//
// The freeze is judged where the env's freezes are: the control plane's own
// answer (ListDeployFreezes) for an env it holds them for, this machine's
// ledger and the env's declared windows for an env forge promotes itself.
// Approvals exist only on a control plane that advertises
// release.CapabilityEnforcesApprovals.
//
// A control plane that serves GetPromotionReadiness (control-plane#5656)
// adds the next promotion's readiness: the candidate, each upstream env's
// verdict and soak with the time left, the freeze and approvals as judged for
// it, and what holds it (env_readiness.go). One that predates the read
// reports a soak's progress only on the promote it refuses
// (promotion_soak_pending, which `forge env deploy` renders), so it gets no
// soak line.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/reliant-labs/forge/pkg/release"
)

// statusApprovalLimit is how many open promotion approvals status lists.
const statusApprovalLimit = 10

// envStatusDeployControls is the status document's deploy_controls.
type envStatusDeployControls struct {
	// Freeze is the env's freeze state; nil when its ledger cannot say.
	Freeze *envStatusFreeze `json:"freeze"`
	// Approvals are the env's OPEN promotion approvals (pending, or
	// approved and not yet executed), newest first; nil when its ledger
	// holds none at all (no control plane, or one that does not enforce
	// approvals), [] for none open.
	Approvals []promotionApproval `json:"approvals"`
	// Readiness is the next promotion into the env, judged by its control
	// plane without promoting (env_readiness.go); absent for a ledger that
	// cannot read it (no control plane, or one that predates the rpc).
	Readiness *promotionReadiness `json:"readiness,omitempty"`
	// Notes say why a half could not be read.
	Notes []string `json:"notes,omitempty"`
}

// envStatusFreeze is the freeze half: what holds now and what is next.
type envStatusFreeze struct {
	// JudgedBy is "forge" (this machine, before its write) or
	// "control_plane".
	JudgedBy string `json:"judged_by"`
	// Mode is the env's declared freeze mode (enforce by default): an
	// audit freeze refuses nothing.
	Mode     string                 `json:"mode"`
	Frozen   bool                   `json:"frozen"`
	InForce  []release.FreezePeriod `json:"in_force"`
	ClearsAt *time.Time             `json:"clears_at,omitempty"`
	Next     *release.FreezePeriod  `json:"next,omitempty"`
}

// envFreezeResolver is a resolver that can read an env's declared
// delivery_policy.freeze from its render.
type envFreezeResolver interface {
	DeclaredFreeze(ctx context.Context, projectDir, envName string) *release.ShapeFreeze
}

// DeclaredFreeze is the env's delivery_policy.freeze, from the render the
// resolver shares; nil when it declares none or does not render.
func (r kclTargetResolver) DeclaredFreeze(ctx context.Context, projectDir, envName string) *release.ShapeFreeze {
	entities := r.memo.render(ctx, projectDir, envName)
	if entities == nil || entities.DeliveryPolicy == nil {
		return nil
	}
	return entities.DeliveryPolicy.Freeze
}

// readStatusControls fills the records' controls for runEnvStatusRelease:
// the rollback floors (floor.go), and the deploy freeze and open approvals
// from its ledger, with the env's declared freeze from its resolver's render.
func readStatusControls(ctx context.Context, records *envStatusRecords, opts envStatusOptions, projectDir, envName string) {
	records.RollbackFloors, records.RollbackFloorsSupported = statusFloors(ctx, opts.Bindings, envName)
	records.DeployControls = statusDeployControls(ctx, opts.Bindings, envName, func() *release.ShapeFreeze {
		if fr, ok := opts.Resolver.(envFreezeResolver); ok {
			return fr.DeclaredFreeze(ctx, projectDir, envName)
		}
		return nil
	}, time.Now().UTC())
}

// statusDeployControls reads the deploy-controls lines. declared is read
// only for an env forge promotes itself (the control plane answers with the
// declaration it recorded). Nil when the ledger holds neither half.
func statusDeployControls(ctx context.Context, bindings bindingStore, env string, declared func() *release.ShapeFreeze, now time.Time) *envStatusDeployControls {
	out := &envStatusDeployControls{}
	if caps, ok := bindings.(controlPlaneCapabilities); ok {
		statusHostedControls(ctx, bindings, caps, env, out)
	} else if store, ok := bindings.(freezeStore); ok {
		statusMachineFreeze(ctx, store, env, declared, now, out)
	}
	if out.Freeze == nil && out.Approvals == nil && out.Readiness == nil && len(out.Notes) == 0 {
		return nil
	}
	return out
}

func statusHostedControls(ctx context.Context, bindings bindingStore, caps controlPlaneCapabilities, env string, out *envStatusDeployControls) {
	if reader, ok := bindings.(promotionReadinessReader); ok {
		switch r, err := reader.PromotionReadiness(ctx, env); {
		case errors.Is(err, errReadinessUnsupported):
			// A control plane that predates the read: the lines below
			// say what it can.
		case err != nil:
			out.Notes = append(out.Notes, fmt.Sprintf("could not read the next promotion's readiness: %v", err))
		default:
			out.Readiness = r
		}
	}
	if judges, err := caps.advertises(ctx, release.CapabilityEnforcesDeployFreeze); err != nil {
		out.Notes = append(out.Notes, fmt.Sprintf("could not ask the control plane what it enforces: %v", err))
		return
	} else if reader, ok := bindings.(interface {
		deployFreezeState(ctx context.Context, env string, all bool) (hostedFreezeState, error)
	}); judges && ok {
		state, err := reader.deployFreezeState(ctx, env, false)
		if err != nil {
			out.Notes = append(out.Notes, fmt.Sprintf("could not read the deploy freezes: %v", err))
		} else {
			f := &envStatusFreeze{JudgedBy: "control_plane", Mode: string(release.DeliveryEnforce), InForce: state.Active, Next: state.Next}
			if state.Declared != nil && state.Declared.Mode != "" {
				f.Mode = string(state.Declared.Mode)
			}
			if f.Frozen = len(f.InForce) > 0; f.Frozen && !state.ClearsAt.IsZero() {
				at := state.ClearsAt
				f.ClearsAt = &at
			}
			out.Freeze = f
		}
	}
	store, ok := bindings.(promotionApprovalStore)
	if !ok {
		return
	}
	if enforces, err := caps.advertises(ctx, release.CapabilityEnforcesApprovals); err != nil || !enforces {
		return
	}
	open, err := store.PromotionApprovals(ctx, env, []string{approvalPending, approvalApproved}, statusApprovalLimit)
	if err != nil {
		out.Notes = append(out.Notes, fmt.Sprintf("could not read the promotion approvals: %v", err))
		return
	}
	out.Approvals = open
}

func statusMachineFreeze(ctx context.Context, store freezeStore, env string, declared func() *release.ShapeFreeze, now time.Time, out *envStatusDeployControls) {
	adhoc, err := store.DeployFreezes(ctx, env, false)
	if err != nil {
		out.Notes = append(out.Notes, fmt.Sprintf("could not read the deploy freezes: %v", err))
		return
	}
	var decl *release.ShapeFreeze
	if declared != nil {
		decl = declared()
	}
	standing := release.StandingDeployFreezes(adhoc, now)
	f := &envStatusFreeze{JudgedBy: "forge", Mode: string(release.DeliveryEnforce), InForce: release.FreezesInForce(decl, standing, now), Next: nextFreeze(decl, standing, now)}
	if decl != nil && decl.Mode != "" {
		f.Mode = string(decl.Mode)
	}
	if f.InForce == nil {
		f.InForce = []release.FreezePeriod{}
	}
	if f.Frozen = len(f.InForce) > 0; f.Frozen {
		at := release.FreezeClearsAt(decl, standing, now).UTC()
		f.ClearsAt = &at
	}
	out.Freeze = f
}

// writeStatusDeployControls is the deploy-controls lines of the records block.
func writeStatusDeployControls(w io.Writer, c *envStatusDeployControls) {
	if c == nil {
		return
	}
	if f := c.Freeze; f != nil {
		audit := ""
		if f.Mode != string(release.DeliveryEnforce) {
			audit = fmt.Sprintf(" [%s: refuses nothing]", f.Mode)
		}
		switch {
		case f.Frozen && f.ClearsAt != nil:
			fmt.Fprintf(w, "  freeze        FROZEN until %s by %s%s\n", formatFreezeTime(f.ClearsAt.Local()), describeFreezes(f.InForce), audit)
		case f.Frozen:
			fmt.Fprintf(w, "  freeze        FROZEN by %s%s\n", describeFreezes(f.InForce), audit)
		default:
			fmt.Fprintf(w, "  freeze        not frozen%s\n", audit)
		}
		if f.Next != nil {
			fmt.Fprintf(w, "  next freeze   %s, %s – %s\n", describeFreezes([]release.FreezePeriod{*f.Next}), formatFreezeTime(f.Next.Start.Local()), formatFreezeTime(f.Next.End.Local()))
		}
	}
	switch {
	case c.Approvals == nil:
	case len(c.Approvals) == 0:
		fmt.Fprintf(w, "  approvals     none open\n")
	default:
		for _, a := range c.Approvals {
			line := fmt.Sprintf("  approvals     %s %s: %s, %s", a.ID, a.State, a.Release, a.rule())
			switch a.State {
			case approvalPending:
				line += " — " + a.decideCommand("approve")
			case approvalApproved:
				line += " — approved: the requester re-runs the deploy to execute it"
			}
			fmt.Fprintln(w, line)
		}
	}
	writeStatusReadiness(w, c.Readiness, time.Now())
	for _, n := range c.Notes {
		fmt.Fprintf(w, "  controls      %s\n", n)
	}
}
