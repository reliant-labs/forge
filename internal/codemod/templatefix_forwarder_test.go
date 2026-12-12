package codemod

import (
	"bytes"
	"testing"
)

func TestRewriteForwarderCredentialOwner(t *testing.T) {
	src := []byte("services:\n  otel-forwarder:\n    image: collector\n  db:\n    image: postgres\n")
	out, _, next := rewriteForwarderCredentialOwner("docker-compose.yml", src)
	if next != "" || !bytes.Contains(out, []byte("    user: \"${FORGE_OTEL_USER:-10001:10001}\"\n")) {
		t.Fatalf("rewrite = %s, next = %s", out, next)
	}
	if again, _, next := rewriteForwarderCredentialOwner("docker-compose.yml", out); again != nil || next != "" {
		t.Fatalf("not idempotent: %s, %s", again, next)
	}
	if out, _, next := rewriteForwarderCredentialOwner("docker-compose.yml", []byte("  otel-forwarder:\n    user: custom\n")); out != nil || next == "" {
		t.Fatalf("custom identity must require manual reconciliation: %s, %s", out, next)
	}
}
