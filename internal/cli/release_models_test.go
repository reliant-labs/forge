package cli

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/reliant-labs/forge/pkg/release"
)

const (
	testModelRepo = "registry.example/acme/models/support-assistant"
	testCarRepo   = "registry.example/acme/modelcars/support-assistant"
)

var (
	testModelDigest = "sha256:" + strings.Repeat("a", 64)
	testCarDigest   = "sha256:" + strings.Repeat("b", 64)
)

// stubModelRegistry answers both registry reads from fixed digests, so no
// test reaches a network.
func stubModelRegistry(t *testing.T, pack, car string) {
	t.Helper()
	prevPack, prevCar := modelDigestResolver, externalImageDigestResolver
	t.Cleanup(func() { modelDigestResolver, externalImageDigestResolver = prevPack, prevCar })
	modelDigestResolver = func(_ context.Context, ref string) (string, error) {
		if !strings.HasPrefix(ref, testModelRepo+"@") {
			return "", fmt.Errorf("unexpected ModelPack lookup %s", ref)
		}
		return pack, nil
	}
	externalImageDigestResolver = func(_ context.Context, ref string) (string, []string, error) {
		if !strings.HasPrefix(ref, testCarRepo+"@") {
			return "", nil, fmt.Errorf("unexpected image lookup %s", ref)
		}
		return car, []string{"linux/amd64"}, nil
	}
}

func modelEntities() *KCLEntities {
	return &KCLEntities{Models: []ModelOutput{{Name: "support-assistant", Ref: testModelRepo + "@" + testModelDigest, Modelcar: testCarRepo + "@" + testCarDigest, Contract: "openai-chat"}}}
}

func TestHarvestModelArtifactsRecordsBothDigestsAsModelVariants(t *testing.T) {
	stubModelRegistry(t, testModelDigest, testCarDigest)
	got, err := harvestModelArtifacts(context.Background(), modelEntities())
	if err != nil {
		t.Fatal(err)
	}
	r := release.Release{Version: "v14", Artifacts: got}
	want := []release.ModelRecord{{Name: "support-assistant", Repository: testModelRepo, Digest: testModelDigest, ModelcarRepository: testCarRepo, ModelcarDigest: testCarDigest}}
	if m := r.Models(); len(m) != 1 || m[0] != want[0] {
		t.Fatalf("Models() = %+v", m)
	}
	car := got[release.VariantArtifactName(testCarRepo, release.ModelcarVariant("support-assistant"))]
	if car.Kind != release.KindOCI || car.Mode != release.ModeVariant || len(car.Platforms) != 1 {
		t.Fatalf("modelcar entry %+v", car)
	}
	if len(r.SharedDigests()) != 0 || countOCIArtifacts(r) != 0 {
		t.Fatal("a model is counted or pinned as a workload image")
	}
	if none, err := harvestModelArtifacts(context.Background(), &KCLEntities{}); err != nil || len(none) != 0 {
		t.Fatalf("an env with no models recorded %v (%v)", none, err)
	}
}

func TestHarvestModelArtifactsFailsClosed(t *testing.T) {
	cases := map[string]struct {
		mutate    func(*ModelOutput)
		pack, car string
		want      string
	}{
		"tagged ref":           {func(m *ModelOutput) { m.Ref = testModelRepo + ":v1" }, testModelDigest, testCarDigest, "not digest-pinned"},
		"tag beside digest":    {func(m *ModelOutput) { m.Modelcar = testCarRepo + ":v1@" + testCarDigest }, testModelDigest, testCarDigest, "carries a tag"},
		"pack moved":           {func(*ModelOutput) {}, "sha256:" + strings.Repeat("c", 64), testCarDigest, "not the declared digest"},
		"modelcar moved":       {func(*ModelOutput) {}, testModelDigest, "sha256:" + strings.Repeat("c", 64), "not the declared digest"},
		"modelcar is the pack": {func(m *ModelOutput) { m.Modelcar = m.Ref }, testModelDigest, testCarDigest, "modelcar is the ModelPack itself"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			stubModelRegistry(t, tc.pack, tc.car)
			e := modelEntities()
			tc.mutate(&e.Models[0])
			if _, err := harvestModelArtifacts(context.Background(), e); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
}

// TestModelInputBindsModelcarThroughExternalImagePath pins what a
// `model:<name>` release input becomes in a snapshot: KCL resolves it to the
// modelcar reference, and the existing external-image path binds the slot to
// a registry-verified oci artifact at that digest, keeping no tag.
func TestModelInputBindsModelcarThroughExternalImagePath(t *testing.T) {
	stubModelRegistry(t, testModelDigest, testCarDigest)
	key := release.ConsumerKey{Cluster: "gpu", Workload: "support-assistant"}
	entities := &KCLEntities{ReleaseManifestConsumers: []releaseManifestConsumer{{Name: key.Workload, Cluster: key.Cluster, ReleaseInputs: map[string]string{"input:support-assistant": testCarRepo + "@" + testCarDigest}}}}
	candidate := release.Snapshot{Artifacts: map[release.ArtifactID]release.SnapshotArtifact{}}
	run := &compositionRun{Entities: entities}
	if err := addSelectedCompositionBinding(context.Background(), &candidate, run, entities, buildOptions{release: "v14"}, nil, key, "input:support-assistant"); err != nil {
		t.Fatal(err)
	}
	b := candidate.Bindings[0]
	a := candidate.Artifacts[b.Artifact]
	if a.Kind != release.KindOCI || a.Location != testCarRepo || a.Content != testCarDigest || a.Origin.External == nil || b.Tag != "" {
		t.Fatalf("binding %+v artifact %+v", b, a)
	}
}

func TestRenderReleasesShowListsModels(t *testing.T) {
	var out bytes.Buffer
	doc := releasesShowDoc{Env: "prod", Models: []release.ModelRecord{{Name: "support-assistant", Repository: testModelRepo, Digest: testModelDigest, ModelcarRepository: testCarRepo, ModelcarDigest: testCarDigest}}}
	renderReleasesShow(&out, doc)
	want := "models\n  support-assistant  " + testModelRepo + "@" + testModelDigest + "  modelcar " + testCarRepo + "@" + testCarDigest + "\n"
	if !strings.Contains(out.String(), want) {
		t.Fatalf("show lacks the models block:\n%s", out.String())
	}
}

func TestObsStatusShowsModelsOfReleaseInForce(t *testing.T) {
	h := newObsCheckHarness()
	var asked string
	h.releaseModels = func(_ context.Context, env, version string) ([]release.ModelRecord, error) {
		asked = env + "/" + version
		return []release.ModelRecord{{Name: "support-assistant", Repository: testModelRepo, Digest: testModelDigest}}, nil
	}
	out, errOut, err := h.run(t, cloudFacts(), statusCaller(), nil, "status", "prod", "--json")
	if err != nil {
		t.Fatalf("%v\n%s", err, errOut)
	}
	cur := decode(t, out)["current_release"].(map[string]any)
	models, _ := cur["models"].([]any)
	if asked != "prod/v2" || len(models) != 1 || models[0].(map[string]any)["digest"] != testModelDigest {
		t.Fatalf("asked %q, current_release = %v", asked, cur)
	}
	text, _, err := h.run(t, cloudFacts(), statusCaller(), nil, "status", "prod")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, "models:\n  support-assistant  "+testModelRepo+"@"+testModelDigest) {
		t.Fatalf("text lacks the models line:\n%s", text)
	}
}
