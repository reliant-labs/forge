package accesstoken

import (
	"errors"
	"slices"
	"testing"
	"time"
)

// db:branch parses, mints and follows admin:invoke, so a store's CHECK, which
// lists the set in AllScopes order, moves no existing member.
func TestDBBranchScope_ParseAndIsInTheClosedSet(t *testing.T) {
	got, ok := ParseScope("db:branch")
	if !ok || got != ScopeDBBranch {
		t.Fatalf("ParseScope(db:branch) = %q, %v", got, ok)
	}
	if set, err := NewSet([]string{"db:branch"}); err != nil || !set.Has(ScopeDBBranch) {
		t.Fatalf("NewSet(db:branch) = %v, %v", set, err)
	}
	if i := slices.Index(AllScopes, ScopeDBBranch); i < 1 || AllScopes[i-1] != ScopeAdminInvoke {
		t.Errorf("db:branch must follow admin:invoke, the member before it: %v", AllScopes)
	}
	// An org automation token may hold it (a scheduled base refresh); the
	// control plane decides whether an act also needs a person.
	if RequiresActingUser(ScopeDBBranch) || RegistryOnly(ScopeDBBranch) || IsOAuthClientScope(ScopeDBBranch) {
		t.Error("db:branch acts as a person, is registry-only or is an OAuth client scope")
	}
}

// Sensitive: held only by a grant naming it, never through a bundle, never
// on a daemon, elevatable like db:query, never minted for a CI identity.
func TestDBBranchScope_ClassAndFlags(t *testing.T) {
	if got := ClassOf(ScopeDBBranch); got != ClassSensitive {
		t.Errorf("ClassOf(db:branch) = %s, want sensitive", got)
	}
	if got := BundlesOf(ScopeDBBranch); len(got) != 0 {
		t.Errorf("BundlesOf(db:branch) = %v, want none", got)
	}
	for _, b := range AllBundles {
		if ExpandBundle(b).Permits(ScopeDBBranch) {
			t.Errorf("the %s bundle reaches db:branch", b)
		}
	}
	if !NeverOnDaemon(ScopeDBBranch) {
		t.Error("db:branch rides a daemon: an agent's credential would copy an env's data")
	}
	if !Elevatable(ScopeDBBranch) {
		t.Error("db:branch is not elevatable: a person holding the grant could not step up to it")
	}
	if FederationOf(ScopeDBBranch) != FederationNone || ClusterFederatable(ScopeDBBranch) {
		t.Error("db:branch is federatable")
	}
}

// It implies nothing and nothing implies it: deploy:write and db:query are
// the two a reader would guess, and neither does.
func TestDBBranchScope_Permits(t *testing.T) {
	for _, other := range AllScopes {
		if got, want := SetOf(ScopeDBBranch).Permits(other), other == ScopeDBBranch; got != want {
			t.Errorf("db:branch permits %s = %v, want %v", other, got, want)
		}
		if other != ScopeDBBranch && SetOf(other).Permits(ScopeDBBranch) {
			t.Errorf("%s permits db:branch", other)
		}
	}
	if SetOf(ScopeDeployWrite, ScopeDBQuery, ScopeTokenWrite).Covers(SetOf(ScopeDBBranch)) {
		t.Error("deploy:write, db:query and token:write let a holder mint db:branch")
	}
}

// It may be granted org-wide or confined to one (source) environment, and
// binds to nothing else.
func TestDBBranchScope_GrantRules(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	env := &Resource{Kind: ResourceEnvironment, ID: "env-prod"}
	for name, g := range map[string]Grant{
		"org-wide":    {OrgID: "org", Name: "branches", Scopes: SetOf(ScopeDBBranch)},
		"env-bound":   {OrgID: "org", Name: "prod branches", Scopes: SetOf(ScopeDBBranch), Resource: env},
		"as a person": {OrgID: "org", Name: "prod branches", Scopes: SetOf(ScopeDBBranch), ActingUserID: "u", Resource: env},
	} {
		if err := g.Validate(now); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	for _, r := range []*Resource{
		{Kind: ResourcePort, ID: PortResourceID("d1", 8080)},
		{Kind: ResourceConnector, ID: "c"},
	} {
		g := Grant{OrgID: "org", Name: "x", Scopes: SetOf(ScopeDBBranch), ActingUserID: "u", Resource: r}
		if err := g.Validate(now); !errors.Is(err, ErrInvalidGrant) {
			t.Errorf("db:branch bound to a %s: Validate = %v, want ErrInvalidGrant", r.Kind, err)
		}
	}
	p := &Principal{Scopes: SetOf(ScopeDBBranch), Resource: env}
	if !p.MayReadEnvironment("env-prod") || p.MayReadEnvironment("env-staging") {
		t.Error("an env-bound db:branch token escaped its environment")
	}
}
