package accesstoken

import (
	"testing"
	"time"
)

func TestMobileGrant(t *testing.T) {
	now := time.Now()
	expiry := now.Add(time.Hour)
	good := Grant{OrgID: "org", Name: "mobile", ActingUserID: "user", Scopes: SetOf(ScopeReliantMobileRead), ClientID: ReliantMobileClientID, ExpiresAt: &expiry}
	cases := map[string]func(*Grant){
		"valid":          func(*Grant) {},
		"missing client": func(g *Grant) { g.ClientID = "" },
		"other client":   func(g *Grant) { g.ClientID = "other" },
		"audience":       func(g *Grant) { g.Audience = "https://example.org" },
		"mixed":          func(g *Grant) { g.Scopes = SetOf(ScopeReliantMobileRead, ScopeReliantAPI) },
		"other scope":    func(g *Grant) { g.Scopes = SetOf(ScopeReliantAPI) },
		"no user":        func(g *Grant) { g.ActingUserID = "" },
		"no org":         func(g *Grant) { g.OrgID = "" },
		"no expiry":      func(g *Grant) { g.ExpiresAt = nil },
		"daemon":         func(g *Grant) { g.Resource = &Resource{Kind: ResourceDaemon, ID: "d"} },
		"ephemeral":      func(g *Grant) { g.Ephemeral = true },
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			g := good
			change(&g)
			err := g.Validate(now)
			if (err == nil) != (name == "valid") {
				t.Fatalf("Validate: %v", err)
			}
		})
	}
	if !RequiresActingUser(ScopeReliantMobileRead) || ClassOf(ScopeReliantMobileRead) != ClassPersonal || !NeverOnDaemon(ScopeReliantMobileRead) {
		t.Fatal("mobile scope flags")
	}
	for _, s := range AllScopes {
		if s != ScopeReliantMobileRead && (SetOf(s).Permits(ScopeReliantMobileRead) || SetOf(ScopeReliantMobileRead).Permits(s)) {
			t.Fatalf("unexpected implication with %s", s)
		}
	}
	if (Grant{ActingUserID: "user"}).Admissible().Has(ScopeReliantMobileRead) {
		t.Fatal("wildcard admits mobile")
	}
}
