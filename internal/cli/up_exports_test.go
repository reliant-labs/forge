package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/reliant-labs/forge/internal/clickstack"
	"github.com/reliant-labs/forge/pkg/deploy"
)

type exportCred = struct {
	Name string `json:"name"`
	Key  string `json:"key"`
}

func exportsEntities() *KCLEntities {
	return &KCLEntities{
		Workloads: []WorkloadEntity{
			{Name: "api", Runtime: RuntimeEntity{Type: RuntimeHost}},
			{Name: "otel-forwarder", Runtime: RuntimeEntity{Type: RuntimeCompose, Compose: &ComposeRuntime{Service: clickstack.ForwarderService}}},
		},
		Observability: &ObservabilityEntity{
			Enabled:     true,
			Signals:     ObservabilitySignalsEntity{Traces: true, Metrics: true, Logs: true},
			Destination: &ObservabilityDestEntity{Endpoint: "https://otlp.example.com", Protocol: "http/protobuf"},
			Exports: []ObservabilityExportEntity{
				{Name: "honeycomb", Kind: "otlp", Signals: []string{"traces", "logs"}, Endpoint: "http://localhost:4320", Protocol: "http/protobuf", Credential: &exportCred{Name: "honeycomb", Key: "HONEYCOMB_HEADERS"}},
				{Name: "errors", Kind: "sentry", Signals: []string{"traces", "logs"}, OrgSlug: "acme", Credential: &exportCred{Name: "sentry-export", Key: "SENTRY_TOKEN"}},
			},
		},
	}
}

// The forwarder renders each export as an exporter reading its credential from
// a file under the mount it already has, and an export on this machine is
// reached through the host alias, like the destination.
func TestForwarderConfigRendersExports(t *testing.T) {
	e := exportsEntities()
	cfg, err := forwarderConfig(e.Observability, deploy.ForwarderLogs{})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"otlphttp/export_honeycomb:", "sentry/export_errors:",
		"endpoint: http://host.docker.internal:4320",
		"${file:" + exportCredentialMount + "/honeycomb}",
		"${file:" + exportCredentialMount + "/errors}",
	} {
		if !strings.Contains(cfg, want) {
			t.Errorf("forwarder config lacks %q:\n%s", want, cfg)
		}
	}
	if strings.Contains(cfg, "HONEYCOMB_HEADERS") || strings.Contains(cfg, "SENTRY_TOKEN") {
		t.Errorf("the config names a secret-store key, not a file:\n%s", cfg)
	}
}

// The values come from the env's secret store, are written beside the declared
// log parsing (never into the config), and a removed export's file is deleted.
func TestWriteExportCredentials(t *testing.T) {
	dir := t.TempDir()
	e := exportsEntities()
	store := map[string]string{"HONEYCOMB_HEADERS": `{"x-honeycomb-team":"k"}`, "SENTRY_TOKEN": "sentry-token"}
	changed, err := writeExportCredentials(dir, e, store)
	if err != nil || changed {
		t.Fatalf("first write: changed=%v err=%v (a first write is read at start, not a reload)", changed, err)
	}
	read := func(name string) string {
		b, err := os.ReadFile(filepath.Join(dir, clickstack.TelemetryIncludeDir, "exports", name))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	if got := read("honeycomb"); got != store["HONEYCOMB_HEADERS"] {
		t.Errorf("honeycomb credential = %q", got)
	}
	if got := read("errors"); got != "sentry-token" {
		t.Errorf("errors credential = %q (no newline may be added)", got)
	}
	store["SENTRY_TOKEN"] = "rotated"
	if changed, err := writeExportCredentials(dir, e, store); err != nil || !changed {
		t.Fatalf("a rotated credential: changed=%v err=%v, want a reload", changed, err)
	}
	e.Observability.Exports = e.Observability.Exports[:1]
	if _, err := writeExportCredentials(dir, e, store); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, clickstack.TelemetryIncludeDir, "exports", "errors")); !os.IsNotExist(err) {
		t.Errorf("a removed export's credential file survives: %v", err)
	}
}

// A credential the secret store lacks is refused with the command that sets
// it, not started as a forwarder the backend refuses silently.
func TestWriteExportCredentialsRefusesAMissingValue(t *testing.T) {
	_, err := writeExportCredentials(t.TempDir(), exportsEntities(), map[string]string{"HONEYCOMB_HEADERS": "{}"})
	if err == nil || !strings.Contains(err.Error(), "forge secret set") || !strings.Contains(err.Error(), "SENTRY_TOKEN") {
		t.Fatalf("err = %v, want one naming the missing key and the command", err)
	}
}

// `forge env up` checks each export's key in the store before it starts
// anything, exactly as it does the destination's.
func TestLaunchSecretRefsIncludeExportCredentials(t *testing.T) {
	var keys []string
	for _, r := range secretRefsForLaunch(exportsEntities()) {
		keys = append(keys, r.SecretKey)
	}
	if got := strings.Join(keys, ","); got != "HONEYCOMB_HEADERS,SENTRY_TOKEN" {
		t.Errorf("launch refs = %q", got)
	}
}
