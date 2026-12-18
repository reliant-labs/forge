package deploy

import (
	"reflect"
	"strings"
	"testing"

	"github.com/reliant-labs/forge/pkg/deploy/v1alpha1"
	"github.com/reliant-labs/forge/pkg/release"
)

func adminPort() v1alpha1.Port {
	return v1alpha1.Port{Name: v1alpha1.AdminPortName, Port: int32(release.DefaultAdminPort), AppProtocol: "h2c"}
}

// The renderer, the release shape and the control plane name the admin port
// alike.
func TestAdminPortName_MatchesRelease(t *testing.T) {
	if v1alpha1.AdminPortName != release.AdminPortName {
		t.Fatalf("v1alpha1.AdminPortName %q != release.AdminPortName %q", v1alpha1.AdminPortName, release.AdminPortName)
	}
}

// §8 case 9 (NetworkPolicy): the admin port is admitted ONLY from the control
// plane's executor range — never from the workload's namespace, never from
// anywhere — and from no one at all when the context names no range. The
// Service still carries it, so the control plane can resolve the pod's port.
func TestNetworkPolicy_AdminPortOnlyFromExecutor(t *testing.T) {
	api := svc("api", httpPort(true), v1alpha1.Port{Name: "grpc", Port: 9090}, adminPort())
	for name, tc := range map[string]struct {
		cidrs []string
		want  []any // the admin rule's from, nil: no admin rule
	}{
		"hosted executor range": {cidrs: []string{"10.20.0.0/16"}, want: []any{map[string]any{"ipBlock": map[string]any{"cidr": "10.20.0.0/16"}}}},
		"no range":              {},
	} {
		t.Run(name, func(t *testing.T) {
			c := ctx
			c.AdminSourceCIDRs = tc.cidrs
			objs, err := RenderWorkloads([]v1alpha1.Workload{api}, v1alpha1.ProfileRestricted, c)
			if err != nil {
				t.Fatal(err)
			}
			o := objects(t, objs)
			rules, _ := get(o["NetworkPolicy/api-ingress"], "spec", "ingress").([]any)
			var adminRule map[string]any
			for _, r := range rules {
				rule := r.(map[string]any)
				for _, p := range rule["ports"].([]any) {
					if p.(map[string]any)["port"] == float64(release.DefaultAdminPort) {
						if adminRule != nil || len(rule["ports"].([]any)) != 1 {
							t.Fatalf("the admin port shares a rule or appears twice: %v", rules)
						}
						adminRule = rule
					}
				}
			}
			switch {
			case tc.want == nil && adminRule != nil:
				t.Fatalf("no executor range, yet the admin port is admitted: %v", adminRule)
			case tc.want != nil && !reflect.DeepEqual(adminRule["from"], tc.want):
				t.Fatalf("admin rule = %v, want from %v", adminRule, tc.want)
			}
			found := false
			for _, p := range get(o["Service/api"], "spec", "ports").([]any) {
				if p.(map[string]any)["name"] == v1alpha1.AdminPortName {
					found = p.(map[string]any)["appProtocol"] == "h2c"
				}
			}
			if !found {
				t.Fatalf("the Service lacks the h2c admin port: %v", get(o["Service/api"], "spec", "ports"))
			}
		})
	}
}

// §8 case 9 (refusal): nothing may expose the admin port, and a context's
// executor range must be a CIDR.
func TestAdminPort_Refusals(t *testing.T) {
	exposed := adminPort()
	exposed.Expose = true
	_, err := RenderWorkloads([]v1alpha1.Workload{svc("api", exposed)}, v1alpha1.ProfileRestricted, ctx)
	if err == nil || !strings.Contains(err.Error(), v1alpha1.ErrAdminPortRouted.Error()) {
		t.Fatalf("exposing the admin port: err = %v, want %v", err, v1alpha1.ErrAdminPortRouted)
	}
	if err := (v1alpha1.WorkloadSpec{Kind: v1alpha1.KindService, Image: testImage, Ports: []v1alpha1.Port{exposed}}).Validate(v1alpha1.ProfileFull); err == nil || !strings.Contains(err.Error(), v1alpha1.ErrAdminPortRouted.Error()) {
		t.Fatalf("Validate = %v, want ErrAdminPortRouted", err)
	}
	c := ctx
	c.AdminSourceCIDRs = []string{"10.0.0.0/33"}
	if _, err := RenderWorkloads([]v1alpha1.Workload{svc("api", adminPort())}, v1alpha1.ProfileRestricted, c); err == nil {
		t.Fatal("a malformed AdminSourceCIDRs entry must be refused")
	}
}

// §8 case 9 (routes the KCL check cannot see): a Gateway API route or an
// Ingress, raw forge.Manifests included, that sends traffic to a workload's
// admin port — by number or, for an Ingress, by the port's name — is found;
// a route to the workload's own port, or to a Service with no admin port, is
// not.
func TestAdminPortRoutes(t *testing.T) {
	route := func(kind, svc string, port int) map[string]any {
		return map[string]any{"kind": kind, "metadata": map[string]any{"name": "r", "namespace": "acme"}, "spec": map[string]any{
			"rules": []any{map[string]any{"backendRefs": []any{map[string]any{"name": svc, "port": float64(port)}}}}}}
	}
	ingress := func(svc string, port map[string]any) map[string]any {
		return map[string]any{"kind": "Ingress", "metadata": map[string]any{"name": "i"}, "spec": map[string]any{
			"rules": []any{map[string]any{"http": map[string]any{"paths": []any{map[string]any{"backend": map[string]any{"service": map[string]any{"name": svc, "port": port}}}}}}}}}
	}
	got := AdminPortRoutes([]map[string]any{
		route("HTTPRoute", "api", 9444),
		route("GRPCRoute", "api", 8080),
		route("HTTPRoute", "cache", 9444),
		ingress("api", map[string]any{"name": "forge-admin"}),
		ingress("api", map[string]any{"number": float64(8080)}),
	}, 9444, []string{"api"})
	want := []string{"HTTPRoute acme/r → api:9444", "Ingress i → api:forge-admin"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("AdminPortRoutes = %v, want %v", got, want)
	}
	if got := AdminPortRoutes([]map[string]any{route("HTTPRoute", "api", 9444)}, 9444, nil); got != nil {
		t.Fatalf("no admin services: %v", got)
	}
}
