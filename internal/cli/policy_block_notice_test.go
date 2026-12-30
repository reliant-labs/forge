package cli

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/reliant-labs/forge/pkg/release"
)

// policyOf is the default delivery policy changed by edit, as the render
// resolves a declared block.
func policyOf(edit func(*release.ShapeDeliveryPolicy)) *release.ShapeDeliveryPolicy {
	p := release.DefaultDeliveryPolicy()
	if edit != nil {
		edit(&p)
	}
	return &p
}

// TestRenderWarnsOfAPolicyBlockItDoesNotRecord: `forge env render`'s notes say
// so for a block with only defaults, and nothing for any other env.
func TestRenderWarnsOfAPolicyBlockItDoesNotRecord(t *testing.T) {
	dora := func(p *release.ShapeDeliveryPolicy) {
		p.Dora = &release.ShapeDoraPolicy{CountAsFailure: []string{"rollback"}, FailureWindow: "24h"}
	}
	for name, tc := range map[string]struct {
		e    *KCLEntities
		warn bool
	}{
		"only defaults":    {&KCLEntities{ControlPlane: &ControlPlaneEntity{}, DeliveryPolicy: policyOf(nil)}, true},
		"no block":         {&KCLEntities{ControlPlane: &ControlPlaneEntity{}}, false},
		"scaffolded block": {&KCLEntities{ControlPlane: &ControlPlaneEntity{}, DeliveryPolicy: policyOf(dora)}, false},
		"no control plane": {&KCLEntities{DeliveryPolicy: policyOf(nil)}, false},
	} {
		t.Run(name, func(t *testing.T) {
			var out bytes.Buffer
			writeDeclarationRenderNotices(&out, "prod", tc.e)
			got := out.String()
			if !tc.warn {
				if strings.Contains(got, "delivery_policy block") {
					t.Fatalf("warned: %s", got)
				}
				return
			}
			for _, want := range []string{"Warning: env prod's delivery_policy block", "does not record", "only audits", `warn_severity = "medium"`} {
				if strings.Count(got, want) != 1 {
					t.Errorf("want %q once in: %s", want, got)
				}
			}
		})
	}
}

// TestDeployWarnsOfAPolicyBlockItDoesNotRecord: a deploy says it once, and goes
// on. A release whose bundle sealed a policy is not warned about the
// checkout's block.
func TestDeployWarnsOfAPolicyBlockItDoesNotRecord(t *testing.T) {
	sealed := releaseShape("api", release.UnitApplierHub)
	sealed.DeliveryPolicy = policyOf(func(p *release.ShapeDeliveryPolicy) { p.VulnGate.WarnSeverity = "medium" })
	for name, tc := range map[string]struct {
		shape release.Shape
		block *release.ShapeDeliveryPolicy
		warn  int
	}{
		"only defaults":              {releaseShape("api", release.UnitApplierHub), policyOf(nil), 1},
		"no block":                   {releaseShape("api", release.UnitApplierHub), nil, 0},
		"the release sealed a block": {sealed, policyOf(nil), 0},
	} {
		t.Run(name, func(t *testing.T) {
			plane := newDeclarationPlane()
			withDeclarationPlane(t, plane, tc.shape, commitOf("a"))
			noteBundleRecorded(t, "v1.0.0", plane.recordBundle(t, "v1.0.0", tc.shape, release.Provenance{Commit: commitOf("a")}))
			e := prodBoundTo("")
			e.DeliveryPolicy = tc.block
			var err error
			out := captureStdout(t, func() {
				_, err = declareForPromotion(context.Background(), "prod", "v1.0.0", envLedger{Hosted: true, Rendered: e}, nil)
			})
			if err != nil {
				t.Fatalf("the deploy was stopped: %v", err)
			}
			if n := strings.Count(out, "delivery_policy block"); n != tc.warn {
				t.Errorf("warned %d time(s), want %d:\n%s", n, tc.warn, out)
			}
			if _, ok := plane.declared(t); !ok {
				t.Error("nothing was declared")
			}
		})
	}
}
