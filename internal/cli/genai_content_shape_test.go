package cli

import (
	"reflect"
	"strings"
	"testing"

	"github.com/reliant-labs/forge/pkg/release"
)

// Only an env with a switch on carries genai_content, and it alone keeps the
// policy from collapsing to nil.
func TestShapeGenAIContentOf(t *testing.T) {
	obs := func(c *GenAIContentEntity) *KCLEntities {
		return &KCLEntities{Observability: &ObservabilityEntity{Enabled: true, Policy: &ObservabilityPolicyEntity{Enabled: true}, GenAIContent: c}}
	}
	off := &GenAIContentEntity{Messages: "off", ToolIO: "off", Sample: 1, MaxAttributeBytes: 65536, RetentionDays: 14}
	if p := shapeObservabilityPolicyOf(obs(off)); p != nil {
		t.Errorf("both switches off: policy %+v, want nil", p)
	}
	if p := shapeObservabilityPolicyOf(obs(nil)); p != nil {
		t.Errorf("a render that predates genai_content: policy %+v, want nil", p)
	}
	tools := *off
	tools.ToolIO, tools.Sample, tools.Redact = "on", 0.5, []string{`sk-[A-Za-z0-9]+`}
	want := &release.ShapeObservabilityPolicy{Enabled: true, GenAIContent: &release.ShapeGenAIContent{
		ToolIO: true, Sample: 0.5, MaxAttributeBytes: 65536, RetentionDays: 14, Redact: []string{`sk-[A-Za-z0-9]+`}}}
	if got := shapeObservabilityPolicyOf(obs(&tools)); !reflect.DeepEqual(got, want) {
		t.Errorf("tool_io on: got %+v want %+v", got, want)
	}
}

// TestGenAIContent_DecodesFromRealKCL: forge.GenAIContent reaches the entity
// and the shape, its defaults hold, and its checks refuse a bad declaration.
func TestGenAIContent_DecodesFromRealKCL(t *testing.T) {
	if testing.Short() {
		t.Skip("renders KCL; runs in the full tier")
	}
	dir := workloadURLProject(t, "dev", `    project = "acme"
    observability = forge.Observability {
        local_port = 4318
        genai_content = forge.GenAIContent {messages = "on", sample = 0.25, redact = ['(?i)ssn:\s*\d{3}-\d{2}-\d{4}']}
    }`)
	entities, err := RenderKCL(t.Context(), dir, "dev")
	if err != nil {
		t.Fatal(err)
	}
	want := &GenAIContentEntity{Messages: "on", ToolIO: "off", Sample: 0.25, MaxAttributeBytes: 65536, RetentionDays: 14,
		Redact: []string{`(?i)ssn:\s*\d{3}-\d{2}-\d{4}`}}
	if got := entities.Observability.GenAIContent; !reflect.DeepEqual(got, want) {
		t.Errorf("entity = %+v, want %+v", got, want)
	}
	p := shapeObservabilityPolicyOf(entities)
	if p == nil || p.GenAIContent == nil || !p.GenAIContent.Messages || p.GenAIContent.ToolIO {
		t.Fatalf("shape policy = %+v", p)
	}
	if err := (release.Shape{Kind: release.EnvSelfManaged, ObservabilityPolicy: p}).Validate(); err != nil {
		t.Errorf("the projected shape does not validate: %v", err)
	}

	defaults := workloadURLProject(t, "dev", `    project = "acme"
    observability = forge.Observability {local_port = 4318}`)
	entities, err = RenderKCL(t.Context(), defaults, "dev")
	if err != nil {
		t.Fatal(err)
	}
	// Capturing nothing renders nothing, as before the field.
	if c := entities.Observability.GenAIContent; c != nil || shapeGenAIContentOf(entities) != nil {
		t.Errorf("default genai_content = %+v, want none rendered and no shape", c)
	}

	for _, bad := range []string{`sample = 0`, `max_attribute_bytes = 100`, `retention_days = 401`, `redact = [""]`, `messages = "yes"`} {
		dir := workloadURLProject(t, "dev", `    project = "acme"
    observability = forge.Observability {
        local_port = 4318
        genai_content = forge.GenAIContent {`+bad+`}
    }`)
		if _, err := RenderKCL(t.Context(), dir, "dev"); err == nil || !strings.Contains(err.Error(), "GenAIContent") && !strings.Contains(err.Error(), "messages") {
			t.Errorf("%s: RenderKCL err = %v, want a GenAIContent check failure", bad, err)
		}
	}
}
