//go:build e2e

package cli

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/reliant-labs/forge/internal/testhost"
)

// requireK3dImages makes every image `k3d cluster create` pulls present in
// docker's store before the test creates a cluster: e2eK3sImage (the k3s
// k3dCreateArgs runs, in place of the installed k3d's default), the k3d-tools
// and k3d-proxy helpers at the installed k3d's version, and the registry.
//
// k3d itself pulls them once per cluster, with no retry, so one EOF from
// ghcr.io failed TestE2EDirectApplyEnvInstallsNoFlux on main (Actions run
// 46923913273, control-plane#4636). Here they are pulled once per test binary
// with bounded retries (testhost.RequireImages); a registry that stays
// unreachable through them skips the test naming the registry and image, the
// rule for a failure the host causes. Anything else (a missing daemon, an
// image the registry says does not exist) fails as before.
func requireK3dImages(t *testing.T) {
	t.Helper()
	requireDockerDaemon(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "k3d", "version").CombinedOutput()
	if err != nil {
		t.Fatalf("k3d version: %v\n%s", err, out)
	}
	refs, err := testhost.K3dImages(string(out), os.Getenv)
	if err != nil {
		t.Fatal(err)
	}
	for i, ref := range refs {
		if strings.HasPrefix(ref, "docker.io/rancher/k3s:") {
			refs[i] = "docker.io/" + e2eK3sImage
		}
	}
	testhost.RequireImages(t, refs...)
}

// k3dCreateArgs is `k3d cluster create name` on e2eK3sImage, followed by
// args. Every e2e test creating its own k3d cluster builds its command here,
// so none runs on whatever k3s the host's k3d defaults to (forge#948).
func k3dCreateArgs(name string, args ...string) []string {
	return append([]string{"cluster", "create", name, "--image", e2eK3sImage}, args...)
}
