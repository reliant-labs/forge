package accesstoken

import (
	"reflect"
	"slices"
	"testing"
)

func TestMLRemediateScope_ParseAndIsInTheClosedSet(t *testing.T) {
	got, ok := ParseScope("ml:remediate")
	if !ok || got != ScopeMLRemediate {
		t.Fatalf("ParseScope(ml:remediate) = %q, %v", got, ok)
	}
	if RequiresActingUser(ScopeMLRemediate) || RegistryOnly(ScopeMLRemediate) || IsOAuthClientScope(ScopeMLRemediate) {
		t.Error("ml:remediate acts as a person, is registry-only or is an OAuth client scope")
	}
	// Appended last, so a store's CHECK, which lists the set in this order,
	// moves no existing member.
	if AllScopes[len(AllScopes)-1] != ScopeMLRemediate {
		t.Errorf("ml:remediate is not appended last: %v", AllScopes)
	}
}

// The executor's credential is a machine's: in no bundle, never elevated,
// never on a daemon, and no CI identity is ever minted it.
func TestMLRemediateScope_IsAMachineCredential(t *testing.T) {
	if got := ClassOf(ScopeMLRemediate); got != ClassStandard {
		t.Errorf("ClassOf(ml:remediate) = %s, want standard", got)
	}
	for _, b := range AllBundles {
		if ExpandBundle(b).Has(ScopeMLRemediate) {
			t.Errorf("bundle %s holds ml:remediate", b)
		}
	}
	if Elevatable(ScopeMLRemediate) {
		t.Error("ml:remediate is elevatable")
	}
	if !NeverOnDaemon(ScopeMLRemediate) {
		t.Error("ml:remediate may ride a daemon")
	}
	if FederationOf(ScopeMLRemediate) != FederationNone || Federatable(ScopeMLRemediate, true) {
		t.Error("ml:remediate is CI-federatable")
	}
	if slices.Contains(FederatableScopes(true), ScopeMLRemediate) || slices.Contains(FederatableScopes(false), ScopeMLRemediate) {
		t.Error("a CI identity is offered ml:remediate")
	}
	for _, other := range AllScopes {
		if got, want := SetOf(ScopeMLRemediate).Permits(other), other == ScopeMLRemediate; got != want {
			t.Errorf("ml:remediate permits %s = %v, want %v", other, got, want)
		}
		if other != ScopeMLRemediate && SetOf(other).Permits(ScopeMLRemediate) {
			t.Errorf("%s permits ml:remediate", other)
		}
	}
}

// The cluster class holds exactly ml:remediate, and nothing CI-federatable.
func TestClusterFederatableScopes(t *testing.T) {
	if got, want := ClusterFederatableScopes(), []Scope{ScopeMLRemediate}; !reflect.DeepEqual(got, want) {
		t.Fatalf("ClusterFederatableScopes() = %v, want %v", got, want)
	}
	for _, s := range AllScopes {
		if ClusterFederatable(s) && (Federatable(s, true) || Federatable(s, false)) {
			t.Errorf("%s is both cluster- and CI-federatable", s)
		}
	}
	if ClusterFederatable(Scope("ml:nope")) {
		t.Error("an unknown scope is cluster-federatable")
	}
}

// A row claiming the cluster class is refused unless it is a machine
// credential: the guard, not the row, decides.
func TestClusterFederatable_GuardRefusesAWrongRow(t *testing.T) {
	saved := catalog
	t.Cleanup(func() { catalog = saved })
	catalog = slices.Clone(saved)
	for i := range catalog {
		if catalog[i].scope == ScopeTestsWrite || catalog[i].scope == ScopeDeployRead || catalog[i].scope == ScopeApprovalsDecide {
			catalog[i].clusterFederatable = true
		}
	}
	for _, s := range []Scope{ScopeTestsWrite, ScopeDeployRead, ScopeApprovalsDecide} {
		if ClusterFederatable(s) {
			t.Errorf("%s (a bundled, personal or member scope) passed the cluster guard", s)
		}
	}
}
