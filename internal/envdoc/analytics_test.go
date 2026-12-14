package envdoc

import (
	"strings"
	"testing"
)

// An env document's analytics mode is a privacy ceiling: a value KCL would
// refuse must be refused here too, never read as the default, identified.
func TestAnalyticsModeIsHeldToTheSchemaChecks(t *testing.T) {
	for _, bad := range []string{
		`{mode: aggregated}`, `{mode: 1}`, `{mode: identified, properties: [error_code]}`, `{mode: "off", properties: [error_code]}`,
		`{mode: aggregate, properties: ["product.error_code"]}`, `{mode: aggregate, properties: ["has space"]}`,
		`{mode: aggregate, properties: [a, a]}`, `{mode: aggregate, properties: error_code}`,
	} {
		dir := t.TempDir()
		writeDoc(t, dir, "prod.yaml", monitoringOnly+"  analytics: "+bad+"\n")
		if _, _, err := Load(dir, "prod", Options{}); err == nil || !strings.Contains(err.Error(), "analytics") {
			t.Errorf("%s: Load err = %v, want an analytics refusal", bad, err)
		}
	}
	for _, good := range []string{`{mode: aggregate, properties: [error_code, "plan:tier"]}`, `{mode: "off"}`, `{mode: full}`, `{counts: []}`} {
		dir := t.TempDir()
		writeDoc(t, dir, "prod.yaml", monitoringOnly+"  analytics: "+good+"\n")
		if _, _, err := Load(dir, "prod", Options{}); err != nil {
			t.Errorf("%s: Load = %v", good, err)
		}
	}
}
