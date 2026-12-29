package cli

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/reliant-labs/forge/pkg/release"
)

func TestDeclarationRefusalCompatibility(t *testing.T) {
	for _, value := range []string{"", "0", "invalid", "1", "true"} {
		t.Run(value, func(t *testing.T) {
			t.Setenv(strictRefusalsEnv, value)
			strict := value == "1" || value == "true"
			plane := judgesNothing()
			withDeclarationPlane(t, plane, frozenShape(), commitOf("f"))
			prev := renderKCLForDeclaration
			t.Cleanup(func() { renderKCLForDeclaration = prev })
			renderKCLForDeclaration = func(context.Context, string, string) (*KCLEntities, error) { return prodBoundTo(""), nil }
			out := captureStdout(t, func() {
				err := recordEnvBuildDeclaration(context.Background(), "prod")
				if errors.Is(err, release.ErrRefused) != strict {
					t.Errorf("build = %v, strict = %v", err, strict)
				}
			})
			if !strict && (!strings.Contains(out, "Deprecated compatibility") || !strings.Contains(out, strictRefusalsEnv)) {
				t.Errorf("missing compatibility warning: %s", out)
			}
			_, store := hostedPromoteFixture(t, "v1", "v2")
			out, err := promoteFrozen(t, store, "v3")
			if errors.Is(err, release.ErrRefused) != strict {
				t.Fatalf("promotion = %v, strict = %v\n%s", err, strict, out)
			}
			if !strict && !strings.Contains(out, "Deprecated compatibility") {
				t.Errorf("missing promotion warning: %s", out)
			}
		})
	}
}
