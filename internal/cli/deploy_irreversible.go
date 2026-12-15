package cli

// IRREVERSIBLE WORKLOADS on a backwards deploy (forge.OnExternal.irreversible).
//
// Rolling an env back is deploying an earlier release: the plan labels it
// BEHIND, the env's rollback floors bound it, and every OnExternal workload's
// `deploy` hook runs again with that release's image or file artifact. That is
// a real rollback for an image, a function bundle or a static site. It is not
// for an artifact a platform never takes back: App Store Connect and Google
// Play refuse a build number they have seen, so re-running the upload with an
// older build fails mid-deploy, after the promotion is recorded, with the
// store's error instead of forge's.
//
// So a workload that declares `irreversible` is judged with the plan, before
// any approval or write, the way a rollback floor is: when the deploy moves
// the env BEHIND and would hand the workload a different artifact than the one
// the env runs now, it is refused with the workload's own reason. The rest of
// the env can still roll back without it (`--target`), and a workload whose
// artifact did not change between the two releases moves nothing and is
// admitted. A floor is the wrong tool here: a floor binds the whole env, while
// this binds one workload's artifact, and it is a fact about the platform, not
// a decision anyone could lift.

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/reliant-labs/forge/pkg/release"
)

// releaseGetter reads one release by version: what this check needs of the
// env's release ledger.
type releaseGetter interface {
	Get(ctx context.Context, version string) (*release.Release, error)
}

// refuseIrreversibleRollback refuses a backwards deploy that would move an
// irreversible workload to an earlier release's artifact. entities is the
// env's render (nil when the env has none: nothing to judge). The two
// releases are read only when the plan is BEHIND and an irreversible workload
// is in scope; a release the ledger cannot read proves nothing shipped, and is
// no refusal.
func refuseIrreversibleRollback(ctx context.Context, plan promotePlan, entities *KCLEntities, releases releaseGetter) error {
	if plan.Direction != promoteDirectionBehind || entities == nil || releases == nil {
		return nil
	}
	inScope := func(name string) bool {
		if len(plan.Scope) == 0 {
			return true
		}
		for _, s := range plan.Scope {
			if s == name {
				return true
			}
		}
		return false
	}
	var judged []WorkloadEntity
	for _, w := range entities.Workloads {
		if rt := w.Runtime.External; rt != nil && strings.TrimSpace(rt.Irreversible) != "" && inScope(w.Name) {
			judged = append(judged, w)
		}
	}
	if len(judged) == 0 {
		return nil
	}
	// What the env RUNS: the bound release, or the live one when the bound
	// one's apply failed.
	running := plan.Current.Release
	if plan.Current.NotApplied {
		running = plan.Current.LiveRelease
	}
	if running == "" {
		return nil
	}
	current, err := releases.Get(ctx, running)
	if err != nil || current == nil {
		return nil
	}
	target, err := releases.Get(ctx, plan.Target.Release)
	if err != nil || target == nil {
		return nil
	}
	var (
		refusals []string
		blocked  = map[string]bool{}
	)
	for _, w := range judged {
		have := workloadArtifactIdentity(*current, w)
		want := workloadArtifactIdentity(*target, w)
		if have == "" || have == want {
			continue
		}
		blocked[w.Name] = true
		refusals = append(refusals, fmt.Sprintf("%s runs %s from %s, and %s would hand it %s: %s",
			w.Name, have, current.Version, target.Version, emptyAsNone(want), strings.TrimSpace(w.Runtime.External.Irreversible)))
	}
	if len(refusals) == 0 {
		return nil
	}
	var rest []string
	for _, w := range entities.Workloads {
		if !blocked[w.Name] && inScope(w.Name) {
			rest = append(rest, w.Name)
		}
	}
	for _, f := range entities.Frontends {
		if inScope(f.Name) {
			rest = append(rest, f.Name)
		}
	}
	sort.Strings(rest)
	blockedNames := make([]string, 0, len(blocked))
	for name := range blocked {
		blockedNames = append(blockedNames, name)
	}
	sort.Strings(blockedNames)
	return &irreversibleRollbackError{Env: plan.Env, Version: target.Version, Workloads: blockedNames, Rest: rest, clauses: refusals}
}

// ReasonIrreversibleRollback is the --json error_reason of a backwards deploy
// refused because a workload's artifact cannot be taken back.
const ReasonIrreversibleRollback = "irreversible_rollback"

// irreversibleRollbackError is the refusal, with what an automated caller (a
// pipeline, the platform's rollback after a regressed check) needs to act on
// it without reading the sentence: the workloads that cannot go back, and the
// scoped deploy that rolls back everything else (next_actions in --json).
type irreversibleRollbackError struct {
	Env, Version string
	// Workloads are the irreversible workloads the deploy would move back.
	Workloads []string
	// Rest are the env's other components in scope: what --target rolls back.
	Rest    []string
	clauses []string
}

func (e *irreversibleRollbackError) Error() string {
	next := "ship a newer build instead"
	if cmds := e.NextActions(); len(cmds) > 0 {
		next = fmt.Sprintf("roll back the rest of the env without it (%s), and ship a newer build instead", cmds[0])
	}
	return fmt.Sprintf("%s cannot roll back to %s: %s. Nothing was built or written; %s",
		e.Env, e.Version, strings.Join(e.clauses, "; "), next)
}

// ExitCode: we looked, and this deploy cannot be made; waiting changes nothing.
func (e *irreversibleRollbackError) ExitCode() int { return exitWrong }

// NextActions is the scoped rollback of everything else, when there is any.
func (e *irreversibleRollbackError) NextActions() []string {
	if len(e.Rest) == 0 {
		return nil
	}
	return []string{fmt.Sprintf("forge env deploy %s %s --target %s", e.Env, e.Version, strings.Join(e.Rest, ","))}
}

// workloadArtifactIdentity is what a release ships for w, in one comparable
// string: its file artifacts (`<workload>/<path>`, a store build) by version
// and hash, else its image by digest. "" when the release records neither.
func workloadArtifactIdentity(r release.Release, w WorkloadEntity) string {
	var files []string
	for name, a := range r.Artifacts {
		if a.Kind == release.KindFile && strings.HasPrefix(name, w.Name+"/") {
			files = append(files, fmt.Sprintf("%s version %s (%s)", name, emptyAsNone(a.Version), shortIntegrity(a.Integrity)))
		}
	}
	if len(files) > 0 {
		sort.Strings(files)
		return strings.Join(files, ", ")
	}
	if w.Image == "" {
		return ""
	}
	if a, ok := r.Artifacts[w.Image]; ok && a.Kind == release.KindOCI {
		if d := a.Digests[release.SharedVariant]; d != "" {
			return w.Image + "@" + d
		}
	}
	return ""
}

func emptyAsNone(s string) string {
	if s == "" {
		return "none"
	}
	return s
}

func shortIntegrity(sum string) string {
	if len(sum) > len("sha256:")+12 {
		return sum[:len("sha256:")+12]
	}
	return sum
}
