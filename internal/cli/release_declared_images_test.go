package cli

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/reliant-labs/forge/internal/kclplugin"
	releasepkg "github.com/reliant-labs/forge/pkg/release"
)

const (
	declaredTagRef    = "docker.io/library/nginx:1.27"
	declaredDigestRef = "docker.io/library/redis@sha256:2222222222222222222222222222222222222222222222222222222222222222"
	declaredTagDigest = "sha256:1111111111111111111111111111111111111111111111111111111111111111"
)

// writeImageOnlyProject is a project whose only env builds no image: two
// workloads running published ones, pinned by tag and by digest.
func writeImageOnlyProject(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	write := func(rel, content string) {
		t.Helper()
		path := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("forge.yaml", "name: imageonly\nmodule_path: github.com/example/imageonly\n")
	write("deploy/kcl/kcl.mod", "[package]\nname = \"imageonly-deploy\"\nedition = \"v0.11.0\"\nversion = \"0.0.1\"\n")
	write("deploy/kcl/prod/main.k", `import forge
import forge.workloads as fw

_target = forge.ClusterTarget {cluster = "k3d-imageonly", namespace = "imageonly-prod"}

output = forge.render(forge.Bundle {
    project = "imageonly"
    cluster_target = _target
    workloads = [w | {runtime = forge.OnCluster {target = _target}} for w in [
        fw.Workload {name = "web", image = "`+declaredTagRef+`"}
        fw.Workload {name = "cache", image = "`+declaredDigestRef+`"}
    ]]
})
`)
	return dir
}

// stubDeclaredRegistry answers for the tag-pinned image only: a digest pin
// must be recorded without asking a registry.
func stubDeclaredRegistry(t *testing.T) *int {
	t.Helper()
	asked := new(int)
	previous := externalImageDigestResolver
	externalImageDigestResolver = func(_ context.Context, ref string) (string, []string, error) {
		*asked++
		if ref != declaredTagRef {
			return "", nil, fmt.Errorf("the registry was asked for %s", ref)
		}
		return declaredTagDigest, []string{"linux/amd64"}, nil
	}
	t.Cleanup(func() { externalImageDigestResolver = previous })
	return asked
}

// An env that only runs published images could not be deployed: the cut found
// no image of its own and refused. It now records each declared image, a tag
// resolved at the cut, and the promoted env renders those bytes.
func TestImageOnlyEnv_CutRecordsAndRenderPinsDeclaredImages(t *testing.T) {
	if testing.Short() {
		t.Skip("evaluates KCL and runs the CLI; runs in task test")
	}
	kclplugin.Register()
	dir := writeImageOnlyProject(t)
	t.Chdir(dir)
	useLedgerHome(t, t.TempDir())
	asked := stubDeclaredRegistry(t)

	// A PR gate preflights the cut, offline: no registry is asked.
	if out, err := runForge(t, "env", "build", "prod", "--release", "v1", "--plan"); err != nil {
		t.Fatalf("forge env build prod --release v1 --plan: %v\n%s", err, out)
	}
	if *asked != 0 {
		t.Errorf("--plan asked the registry %d time(s)", *asked)
	}
	out, err := runForge(t, "env", "build", "prod", "--release", "v1")
	if err != nil {
		t.Fatalf("forge env build prod --release v1: %v\n%s", err, out)
	}
	if *asked != 1 {
		t.Errorf("registry lookups = %d, want 1, for the tag", *asked)
	}
	ledger, err := ledgerFor(context.Background(), dir, "prod")
	if err != nil {
		t.Fatal(err)
	}
	rel, err := ledger.Releases.Get(context.Background(), "v1")
	if err != nil || rel == nil {
		t.Fatalf("release v1: %v, %v", rel, err)
	}
	redisRepo, redisDigest, _ := strings.Cut(declaredDigestRef, "@")
	for repo, want := range map[string]struct{ digest, declared string }{
		"docker.io/library/nginx": {declaredTagDigest, "1.27"},
		redisRepo:                 {redisDigest, redisDigest},
	} {
		got := rel.Artifacts[repo]
		if got.Digests[releasepkg.SharedVariant] != want.digest || got.Version != want.declared {
			t.Errorf("%s: recorded %+v, want digest %s declared as %s", repo, got, want.digest, want.declared)
		}
	}

	pins, err := promoteTargetPins(context.Background(), dir, "prod", *rel)
	if err != nil {
		t.Fatal(err)
	}
	// The ledger the cut wrote to, as `forge env deploy prod v1` promotes.
	if _, err := ledger.Bindings.Append(context.Background(), releasepkg.Promotion{
		Env: "prod", Release: "v1", Kind: releasepkg.KindPromote, Resolved: pins,
	}, appendGuard{}); err != nil {
		t.Fatalf("write promotion: %v", err)
	}
	rendered, stderr, err := runRenderCapturingProcessStdout(t, dir, "prod")
	if err != nil {
		t.Fatalf("forge env render prod: %v\n%s", err, stderr)
	}
	for _, want := range []string{declaredTagRef + "@" + declaredTagDigest, declaredDigestRef} {
		if !strings.Contains(rendered, "image: "+want) {
			t.Errorf("render does not run %s:\n%s", want, rendered)
		}
	}

	// Another tag than the release recorded: never the old tag's bytes, and
	// never the new tag unpinned under a release that does not hold it.
	mainK := filepath.Join(dir, "deploy/kcl/prod/main.k")
	body, err := os.ReadFile(mainK)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(mainK, []byte(strings.Replace(string(body), "nginx:1.27", "nginx:1.28", 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	_, stderr, err = runRenderCapturingProcessStdout(t, dir, "prod")
	if err == nil || !strings.Contains(err.Error(), `recorded "1.27"`) {
		t.Errorf("render of a changed tag under release v1: err = %v, want it refused, naming the recorded tag\n%s", err, stderr)
	}
}

func TestRecordDeclaredImages(t *testing.T) {
	cluster := func(name, image string) WorkloadEntity {
		return WorkloadEntity{Name: name, Runtime: RuntimeEntity{Type: RuntimeCluster}, PublishedImages: []string{image}}
	}

	t.Run("an env that builds an image records no published one", func(t *testing.T) {
		built := WorkloadEntity{Name: "api", Image: "ghcr.io/acme/api", Build: BuildConfigEntity{Type: "go"}, Runtime: RuntimeEntity{Type: RuntimeCluster}}
		artifacts := map[string]releasepkg.Artifact{}
		entities := &KCLEntities{Workloads: []WorkloadEntity{built, cluster("cache", declaredDigestRef)}}
		if err := recordDeclaredImages(context.Background(), entities, artifacts); err != nil || len(artifacts) != 0 {
			t.Fatalf("artifacts = %+v, err = %v, want none", artifacts, err)
		}
	})

	t.Run("one repository declared two ways is refused", func(t *testing.T) {
		stubDeclaredRegistry(t)
		entities := &KCLEntities{Workloads: []WorkloadEntity{
			cluster("web", declaredTagRef), cluster("old", "docker.io/library/nginx:1.26"),
		}}
		err := recordDeclaredImages(context.Background(), entities, map[string]releasepkg.Artifact{})
		if err == nil || !strings.Contains(err.Error(), "one image per repository") {
			t.Fatalf("err = %v, want the two declarations refused", err)
		}
	})

	t.Run("a reference with no tag or digest is refused", func(t *testing.T) {
		stubDeclaredRegistry(t)
		entities := &KCLEntities{Workloads: []WorkloadEntity{cluster("web", "docker.io/library/nginx")}}
		err := recordDeclaredImages(context.Background(), entities, map[string]releasepkg.Artifact{})
		if err == nil || !strings.Contains(err.Error(), "names no tag or digest") {
			t.Fatalf("err = %v, want the untagged reference refused", err)
		}
	})

	t.Run("a release that already pins an image is left as it was", func(t *testing.T) {
		stubDeclaredRegistry(t)
		artifacts := map[string]releasepkg.Artifact{"ghcr.io/acme/base": {
			Kind: releasepkg.KindOCI, Mode: releasepkg.ModeShared,
			Digests: map[string]string{releasepkg.SharedVariant: declaredTagDigest},
		}}
		entities := &KCLEntities{Workloads: []WorkloadEntity{cluster("web", "docker.io/library/nginx:nope")}}
		// A model release is promotable on its own too.
		models := map[string]releasepkg.Artifact{releasepkg.VariantArtifactName(testCarRepo, releasepkg.ModelcarVariant("m")): {
			Kind: releasepkg.KindOCI, Mode: releasepkg.ModeVariant, Digests: map[string]string{releasepkg.ModelcarVariant("m"): declaredTagDigest},
		}}
		if err := recordDeclaredImages(context.Background(), entities, models); err != nil || len(models) != 1 {
			t.Fatalf("artifacts = %+v, err = %v, want the model release left as it was", models, err)
		}
		if err := recordDeclaredImages(context.Background(), entities, artifacts); err != nil || len(artifacts) != 1 {
			t.Fatalf("artifacts = %+v, err = %v, want the release left as it was", artifacts, err)
		}
	})

	// releaseCoverageGaps reads this, so a deploy with no version cuts a new
	// release instead of reusing one of another declaration.
	t.Run("another declaration than the release recorded is a coverage gap", func(t *testing.T) {
		recorded := map[string]releasepkg.Artifact{"docker.io/library/nginx": {Kind: releasepkg.KindOCI, Version: "1.27"}}
		same := &KCLEntities{Workloads: []WorkloadEntity{cluster("web", declaredTagRef)}}
		if gaps := releaseCoverageGaps(same, recorded, "prod"); len(gaps) != 0 {
			t.Errorf("gaps = %v for the declaration the release recorded", gaps)
		}
		changed := &KCLEntities{Workloads: []WorkloadEntity{
			cluster("web", "docker.io/library/nginx:1.28"), cluster("cache", declaredDigestRef),
		}}
		if gaps := releaseCoverageGaps(changed, recorded, "prod"); len(gaps) != 2 {
			t.Errorf("gaps = %v, want the changed tag and the added image", gaps)
		}
	})

	t.Run("a tag the registry does not have refuses the cut", func(t *testing.T) {
		stubDeclaredRegistry(t)
		entities := &KCLEntities{Workloads: []WorkloadEntity{cluster("web", "docker.io/library/nginx:nope")}}
		err := recordDeclaredImages(context.Background(), entities, map[string]releasepkg.Artifact{})
		if err == nil || !strings.Contains(err.Error(), "docker.io/library/nginx:nope") {
			t.Fatalf("err = %v, want it to name the reference", err)
		}
	})
}

// An env declared as a document rather than KCL reports them the same way.
func TestImageOnlyEnv_AnEnvDocumentReportsPublishedImages(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "deploy", "envs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "deploy", "envs", "prod.json"), []byte(`{
  "apiVersion": "forge.dev/env/v1",
  "project": "imageonly",
  "env": "prod",
  "workloads": [{"name": "web", "kind": "service", "spec": {"kind": "service", "image": "`+declaredTagRef+`"},
    "runtime": {"type": "cluster", "cluster": "k3d-imageonly", "namespace": "imageonly-prod"}}]
}`), 0o644); err != nil {
		t.Fatal(err)
	}
	entities, err := RenderKCL(context.Background(), dir, "prod")
	if err != nil {
		t.Fatal(err)
	}
	if got := publishedImages(entities); len(got) != 1 || got[0].ref != declaredTagRef {
		t.Errorf("published images = %+v, want %s", got, declaredTagRef)
	}
}
