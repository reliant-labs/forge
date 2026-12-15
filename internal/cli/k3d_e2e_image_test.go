package cli

import (
	"os"
	"strings"
	"testing"
)

// e2eK3sImage is the k3s every e2e test that creates its own k3d cluster
// (k3dCreateArgs) runs: the k3s a forge-declared cluster runs by default
// (Cluster.image in kcl/schema.k, the scaffolded deploy/k3d.yaml), so those
// tests exercise the Kubernetes forge's users get.
//
// WHY PINNED. With no --image, `k3d cluster create` runs the k3s the installed
// k3d defaults to, so the tests' Kubernetes was the runner's, not forge's.
// The GitHub runners install k3d v5.8.3, whose default is k3s v1.31.5, and
// JobSet v0.13.0's CRD (the one Kubeflow Trainer 2.4.0 brings, the tested
// row in internal/mldiscover/tested.go) does not install there: its CEL rule
// reads metadata.namespace of an embedded ObjectMeta, which that apiserver
// rejects (`undefined field 'namespace'`). Every ML e2e test that applies
// JobSet failed on the nightly with it (forge#948) while passing on hosts
// whose newer k3d defaults to a newer k3s.
const e2eK3sImage = "rancher/k3s:v1.36.3-k3s1"

// TestK3dE2EImageIsForgesClusterDefault keeps e2eK3sImage on the k3s a
// forge-declared cluster runs: bumping forge's default moves the e2e clusters
// with it, or this fails naming the file that disagrees.
func TestK3dE2EImageIsForgesClusterDefault(t *testing.T) {
	for _, tc := range []struct{ file, line string }{
		{"../../kcl/schema.k", `image: str = "` + e2eK3sImage + `"`},
		{"../templates/deploy/k3d.yaml.tmpl", "image: " + e2eK3sImage},
	} {
		raw, err := os.ReadFile(tc.file)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(raw), tc.line) {
			t.Errorf("%s does not declare %q: forge's default k3s moved; move e2eK3sImage (internal/cli/k3d_e2e_image_test.go) with it", tc.file, tc.line)
		}
	}
}
