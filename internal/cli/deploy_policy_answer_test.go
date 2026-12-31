package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"testing"

	"github.com/reliant-labs/forge/internal/deploytarget"
	"github.com/reliant-labs/forge/pkg/release"
)

// policyAnswerCaller answers a promote with a fixed deliveryPolicy.
type policyAnswerCaller struct{ policy string }

func (c policyAnswerCaller) Call(_ context.Context, proc string, _, out any) error {
	answer := `{}`
	switch proc {
	case "controlplane.v1.DeployService/EnsureEnvironment":
		answer = `{"environment":{"id":"env-1","name":"prod"}}`
	case "controlplane.v1.DeployService/Promote":
		answer = `{"promotion":{"id":"prm-2","environmentId":"env-1","releaseVersion":"v2","kind":"DEPLOY_PROMOTION_KIND_PROMOTE","createdAt":"2026-01-01T00:00:00Z"}` + c.policy + `}`
	}
	return json.Unmarshal([]byte(answer), out)
}

// A promotion that keeps the env's policy although the release declares a
// looser one succeeds, so the control plane's sentence is all that says so.
func TestHostedPromotePrintsWhatBecameOfALooserPolicy(t *testing.T) {
	for name, tc := range map[string]struct{ policy, want string }{
		"kept":               {`,"deliveryPolicy":{"result":"DELIVERY_POLICY_RESULT_KEPT","message":"prod keeps its policy"}`, "warning: prod keeps its policy\n"},
		"loosened":           {`,"deliveryPolicy":{"result":"DELIVERY_POLICY_RESULT_LOOSENED","message":"prod is loosened"}`, "note: prod is loosened\n"},
		"nothing was looser": {``, ""},
	} {
		t.Run(name, func(t *testing.T) {
			var warn bytes.Buffer
			store := &hostedStore{client: policyAnswerCaller{tc.policy}, project: "acme", kind: deploytarget.HostedEnvPersistent, warn: &warn}
			if _, err := store.Append(context.Background(), release.Promotion{Env: "prod", Release: "v2", Kind: release.KindPromote}, appendGuard{}); err != nil {
				t.Fatalf("the promotion failed: %v", err)
			}
			if got := warn.String(); got != tc.want {
				t.Errorf("printed %q, want %q", got, tc.want)
			}
		})
	}
}
