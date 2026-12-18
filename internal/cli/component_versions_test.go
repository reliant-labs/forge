package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/spf13/pflag"

	"github.com/reliant-labs/forge/internal/obsout"
	"github.com/reliant-labs/forge/internal/releasetimeline"
	"github.com/reliant-labs/forge/pkg/release"
)

func TestComponentVersionFlagParses(t *testing.T) {
	t.Parallel()
	var f componentVersionsFlag
	fs := pflag.NewFlagSet("t", pflag.ContinueOnError)
	registerComponentVersionFlag(fs, &f, "")
	if err := fs.Parse([]string{"--component-version", "reliant=v1.60.0", "--component-version=web=v2+build.1"}); err != nil {
		t.Fatal(err)
	}
	if got := f.versions(); got["reliant"] != "v1.60.0" || got["web"] != "v2+build.1" || len(got) != 2 {
		t.Fatalf("versions = %v", got)
	}
	// Repeating a component with the same version is harmless.
	if err := f.Set("reliant=v1.60.0"); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"reliant", "reliant=", "Reliant=v1", "=v1", "reliant=v1 x", "reliant=v1.61.0"} {
		if err := f.Set(bad); err == nil {
			t.Errorf("--component-version %q was accepted", bad)
		}
	}
	var none componentVersionsFlag
	if none.versions() != nil {
		t.Fatal("no flag must record no component versions")
	}
}

func TestComponentVersionRequiresRelease(t *testing.T) {
	t.Parallel()
	opts := buildOptions{env: "prod", componentVersions: componentVersionsFlag{"reliant": "v1.60.0"}}
	if err := validateReleaseFlags(opts); err == nil || !strings.Contains(err.Error(), "--release") {
		t.Fatalf("--component-version without --release: %v", err)
	}
	opts.release = "v1.59.1-rc.1"
	if err := validateReleaseFlags(opts); err != nil {
		t.Fatal(err)
	}
}

func TestEnvBuildAndRecordDeclareComponentVersion(t *testing.T) {
	t.Parallel()
	if newEnvBuildCmd().Flags().Lookup(componentVersionFlag) == nil {
		t.Error("forge env build has no --component-version")
	}
	if newReleaseRecordCmd().Flags().Lookup(componentVersionFlag) == nil {
		t.Error("forge release record has no --component-version")
	}
}

// A snapshot release's component versions ride BESIDE the document the
// control plane decodes strictly, never in it, and are read back into the
// decoded release.
func TestSnapshotCutSendsComponentVersionsBesideTheDocument(t *testing.T) {
	t.Parallel()
	r := snapshotCatalogRelease(t)
	r.ComponentVersions = map[string]string{"reliant": "v1.60.0"}
	fake := &snapshotCaller{capable: true}
	if _, err := (&hostedStore{client: fake}).Cut(context.Background(), r); err != nil {
		t.Fatal(err)
	}
	doc, _ := json.Marshal(fake.cut["snapshotRelease"])
	if strings.Contains(string(doc), "component_versions") {
		t.Fatalf("the snapshot document names component_versions: %s", doc)
	}
	beside, _ := fake.cut["componentVersions"].(map[string]any)
	if beside["reliant"] != "v1.60.0" {
		t.Fatalf("componentVersions beside the document = %v", fake.cut["componentVersions"])
	}
	if r.ComponentVersions == nil {
		t.Fatal("Cut modified its release")
	}

	// Read back: the document carries none, the release's column does.
	raw, _ := json.Marshal(fake.cut["snapshotRelease"])
	got, err := releaseFromWire(wireRelease{Version: r.Version, SnapshotRelease: raw, ComponentVersions: map[string]string{"reliant": "v1.60.0"}})
	if err != nil {
		t.Fatal(err)
	}
	if got.ComponentVersions["reliant"] != "v1.60.0" {
		t.Fatalf("read back = %v", got.ComponentVersions)
	}
}

// A release forge built (no snapshot document) sends them the same way, and
// a legacy row reads them back; a malformed set is dropped, never fatal.
func TestLegacyCutSendsAndReadsComponentVersions(t *testing.T) {
	t.Parallel()
	r := release.Release{
		Version: "v1", Project: "p", CreatedAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
		Artifacts: map[string]release.Artifact{"api": {
			Kind: release.KindOCI, Mode: release.ModeShared,
			Digests: map[string]string{release.SharedVariant: "sha256:" + strings.Repeat("a", 64)},
		}},
		ComponentVersions: map[string]string{"reliant": "v1.60.0"},
	}
	fake := &snapshotCaller{}
	if _, err := (&hostedStore{client: fake}).Cut(context.Background(), r); err != nil {
		t.Fatal(err)
	}
	if beside, _ := fake.cut["componentVersions"].(map[string]any); beside["reliant"] != "v1.60.0" {
		t.Fatalf("componentVersions = %v", fake.cut["componentVersions"])
	}
	// A cut that records none sends no field at all.
	r.ComponentVersions = nil
	fake = &snapshotCaller{}
	if _, err := (&hostedStore{client: fake}).Cut(context.Background(), r); err != nil {
		t.Fatal(err)
	}
	if _, ok := fake.cut["componentVersions"]; ok {
		t.Fatalf("a cut without component versions sent the field: %v", fake.cut)
	}

	row := wireRelease{Version: "v1", Artifacts: releaseToWire(r), ComponentVersions: map[string]string{"reliant": "v1.60.0"}}
	got, err := releaseFromWire(row)
	if err != nil || got.ComponentVersions["reliant"] != "v1.60.0" {
		t.Fatalf("read back = %v, %v", got.ComponentVersions, err)
	}
	row.ComponentVersions = map[string]string{"Bad Name": "v1"}
	if got, err := releaseFromWire(row); err != nil || got.ComponentVersions != nil {
		t.Fatalf("a malformed set must be dropped: %v, %v", got.ComponentVersions, err)
	}
}

func TestReleasesListShowsTheComponentVersions(t *testing.T) {
	t.Parallel()
	e := releasetimeline.Entry{Kind: releasetimeline.KindPromotion, Env: "prod", Version: "v1.59.1-rc.1", Live: true,
		ComponentVersions: map[string]string{"reliant": "v1.60.0"}}
	if got := releaseLabel(e); got != "v1.59.1-rc.1 (reliant v1.60.0) (live)" {
		t.Errorf("releaseLabel = %q", got)
	}
	if got := releaseLabel(releasetimeline.Entry{Version: "v2"}); got != "v2" {
		t.Errorf("releaseLabel without components = %q", got)
	}
	if got := releaseLabel(releasetimeline.Entry{}); got != "-" {
		t.Errorf("releaseLabel of a row with no version = %q", got)
	}
	if got := describeEntry(e); !strings.HasPrefix(got, "v1.59.1-rc.1 (reliant v1.60.0)  ") {
		t.Errorf("describeEntry = %q", got)
	}

	var text bytes.Buffer
	renderReleasesShow(&text, releasesShowDoc{Env: "prod", Entry: e})
	if !strings.HasPrefix(text.String(), "v1.59.1-rc.1 (reliant v1.60.0)  ") {
		t.Errorf("show = %q", text.String())
	}

	// --json carries the field, and --fields can select it.
	doc := releasesListDoc{Env: "prod", Entries: []releasetimeline.Entry{e}}
	fields, err := releasesListSchema.ParseFields("entries.version,entries.component_versions")
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := releasesListSchema.Write(&out, doc, fields); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), `"reliant": "v1.60.0"`) {
		t.Errorf("list --json = %s", out.String())
	}
	for _, s := range []obsout.Schema{releasesAtSchema, releasesShowSchema} {
		if _, err := s.ParseFields(map[string]string{schemaReleasesAt: "live.component_versions", schemaReleasesShow: "entry.component_versions"}[s.Name]); err != nil {
			t.Errorf("%s: %v", s.Name, err)
		}
	}
}

func TestReleaseRecordCarriesComponentVersions(t *testing.T) {
	t.Parallel()
	rel := recordedRelease(recordInput{project: "p", env: "prod", version: "v1", commit: strings.Repeat("a", 40),
		components: map[string]string{"reliant": "v1.60.0"}})
	if err := rel.Validate(); err != nil {
		t.Fatal(err)
	}
	if rel.ComponentVersions["reliant"] != "v1.60.0" {
		t.Fatalf("recorded release = %+v", rel)
	}
	var text bytes.Buffer
	printReleaseRecord(&text, releaseRecordResult{Env: "prod", Version: "v1", ComponentVersions: rel.ComponentVersions})
	if !strings.Contains(text.String(), "ships    reliant v1.60.0") {
		t.Errorf("record output = %q", text.String())
	}
}
