package accesstoken

import (
	"slices"
	"testing"
	"time"
)

// TestObsContentRead_IsItsOwnAuthority pins obs:content:read
// (docs/proposals/llm-agent-observability.md, decision 4): it parses, it is
// appended last to AllScopes, it implies nothing and nothing implies it (the
// obs scopes and db:query above all), and it binds to one environment.
func TestObsContentRead_IsItsOwnAuthority(t *testing.T) {
	got, ok := ParseScope("obs:content:read")
	if !ok || got != ScopeObsContentRead {
		t.Fatalf("ParseScope(obs:content:read) = %q, %v", got, ok)
	}
	if i := slices.Index(AllScopes, ScopeObsContentRead); i < 1 || AllScopes[i-1] != ScopeRunbooksReview {
		t.Errorf("obs:content:read is not appended after runbooks:review: %v", AllScopes)
	}
	if !SetOf(ScopeObsContentRead).Permits(ScopeObsContentRead) {
		t.Error("obs:content:read must permit itself")
	}
	for _, other := range AllScopes {
		if other == ScopeObsContentRead {
			continue
		}
		if SetOf(other).Permits(ScopeObsContentRead) {
			t.Errorf("%s permitted obs:content:read", other)
		}
		if SetOf(ScopeObsContentRead).Permits(other) {
			t.Errorf("obs:content:read permitted %s", other)
		}
	}
	if SetOf(ScopeObsRead, ScopeObsTriage, ScopeObsWrite, ScopeDBQuery).Permits(ScopeObsContentRead) {
		t.Error("every obs scope and db:query together must not permit reading content")
	}
	if SetOf(ScopeObsWrite).Covers(SetOf(ScopeObsContentRead)) || SetOf(ScopeObsContentRead).Covers(SetOf(ScopeObsRead)) {
		t.Error("obs:write and obs:content:read must not let a holder mint the other")
	}

	now := time.Now()
	env := &Resource{Kind: ResourceEnvironment, ID: "env-prod"}
	for _, g := range []Grant{
		{OrgID: "org", Name: "bound", Scopes: SetOf(ScopeObsContentRead), Resource: env},
		{OrgID: "org", Name: "unbound", Scopes: SetOf(ScopeObsContentRead)},
	} {
		if err := g.Validate(now); err != nil {
			t.Errorf("%s obs:content:read grant refused: %v", g.Name, err)
		}
	}
	for _, kind := range []ResourceKind{ResourcePort, ResourceConnector} {
		g := Grant{OrgID: "org", Name: "x", Scopes: SetOf(ScopeObsContentRead), ActingUserID: "u", Resource: &Resource{Kind: kind, ID: "r"}}
		if err := g.Validate(now); err == nil {
			t.Errorf("obs:content:read accepted a %s binding", kind)
		}
	}
	p := &Principal{Scopes: SetOf(ScopeObsContentRead), Resource: env}
	if !p.MayReadEnvironment("env-prod") || p.MayReadEnvironment("env-staging") {
		t.Error("an env-bound obs:content:read token escaped its environment")
	}
}

// TestObsContentRead_HeldOnlyByAPersonsGrant: sensitive, in no bundle and not
// membership-implied, so nobody holds it until an admin grants it; elevatable
// and admissible on a daemon, which carries it only within its person's
// authority (a daemon never exceeds its person), and not person-only.
func TestObsContentRead_HeldOnlyByAPersonsGrant(t *testing.T) {
	if c := ClassOf(ScopeObsContentRead); c != ClassSensitive {
		t.Errorf("class = %s, want sensitive", c)
	}
	for _, b := range AllBundles {
		if ExpandBundle(b).Has(ScopeObsContentRead) {
			t.Errorf("bundle %s carries obs:content:read: it is held by grant only", b)
		}
	}
	if !Elevatable(ScopeObsContentRead) {
		t.Error("obs:content:read must be elevatable: a person holding the grant may exchange for it")
	}
	if NeverOnDaemon(ScopeObsContentRead) || personOnly(ScopeObsContentRead) {
		t.Error("obs:content:read must ride a daemon acting for a person who holds the grant")
	}
	if RequiresActingUser(ScopeObsContentRead) || RegistryOnly(ScopeObsContentRead) {
		t.Error("obs:content:read is neither person-acting nor registry-only")
	}
	daemon := Grant{ActingUserID: "user", Resource: &Resource{Kind: ResourceDaemon, ID: "d1"}}
	if !daemon.Admissible().Has(ScopeObsContentRead) {
		t.Error("a daemon credential acting for its person cannot carry obs:content:read")
	}
	onDaemon := Grant{OrgID: "org", Name: "managed", Scopes: SetOf(ScopeDaemonConnect, ScopeObsContentRead), ActingUserID: "u",
		Resource: &Resource{Kind: ResourceDaemon, ID: "d"}}
	if err := onDaemon.Validate(time.Now()); err != nil {
		t.Errorf("obs:content:read on a daemon-bound token: %v", err)
	}
}
