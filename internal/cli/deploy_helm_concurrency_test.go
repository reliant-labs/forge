package cli

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/reliant-labs/forge/internal/kclplugin"
	"github.com/reliant-labs/forge/internal/kclrender"
	"github.com/reliant-labs/forge/pkg/testkit"
)

func TestHelmChartSpecs_ConcurrentClustersRenderContract(t *testing.T) {
	testkit.Slow(t, "evaluates the KCL chart render contract")
	kclplugin.Register()
	for _, setting := range []string{"", "concurrent_clusters = False", "concurrent_clusters = True"} {
		t.Run(setting, func(t *testing.T) {
			dir := t.TempDir()
			for name, body := range map[string]string{
				"kcl.mod": "[package]\nname = \"chartconcurrency\"\nedition = \"v0.11.0\"\nversion = \"0.0.1\"\n",
				"main.k": fmt.Sprintf(`import forge
output = forge.render(forge.Bundle {
    project = "fixture"
    env = "dev"
    helm_charts = [forge.HelmChart {
        name = "fixture"
        chart = "fixture"
        repo = "https://example.test/charts"
        version = "1.0.0"
        namespace = "fixture"
        %s
    }]
})
`, setting),
			} {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			raw, err := kclrender.Run(dir, dir, nil)
			if err != nil {
				t.Fatal(err)
			}
			entities, err := parseKCLEntities(raw)
			if err != nil {
				t.Fatal(err)
			}
			specs, err := helmChartSpecsFromEntities(context.Background(), entities.HelmCharts, nil, "")
			if err != nil {
				t.Fatal(err)
			}
			if len(specs) != 1 || specs[0].ConcurrentClusters != (setting == "concurrent_clusters = True") {
				t.Fatalf("opt-in lost between KCL and apply: %+v", specs)
			}
		})
	}
}
