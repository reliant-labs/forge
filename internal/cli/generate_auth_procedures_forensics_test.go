package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/reliant-labs/forge/internal/config"
	"github.com/reliant-labs/forge/internal/generator"
)

// What forge generate writes for forge.yaml's two forensics switches: the
// server's call that records failed requests, and the components' capture
// code. Every combination runs over a project generated before the call
// existed and over one that already has it, whose file must lose the call when
// a switch says so. forensics_requests leaves the decorators byte for byte as
// they are.
func TestGenerateHonoursTheForensicsSwitches(t *testing.T) {
	const call = "observe.RecordFailedRequests()"
	on, off := true, false
	generate := func(t *testing.T, dir string, cs *generator.FileChecksums, forensics, requests *bool) (procedures, decorator string) {
		t.Helper()
		cfg := &config.ProjectConfig{Name: "app", Observability: config.ObservabilityConfig{Forensics: forensics, ForensicsRequests: requests}}
		if err := stepAuthProcedures(&pipelineContext{ProjectDir: dir, ModulePath: "example.com/app", Checksums: cs, Cfg: cfg}); err != nil {
			t.Fatal(err)
		}
		if err := generateInternalPackageContracts(dir, cfg, cs); err != nil {
			t.Fatal(err)
		}
		read := func(path string) string {
			src, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(path)))
			if err != nil {
				t.Fatal(err)
			}
			return string(src)
		}
		return read(config.GoLayoutFor(dir).MiddlewareFile("procedures_gen.go")), read("internal/orders/middleware_gen.go")
	}
	project := func(t *testing.T) string {
		t.Helper()
		dir := t.TempDir()
		mustWrite(t, filepath.Join(dir, "go.mod"), "module example.com/app\n\ngo 1.24\n")
		pkg := filepath.Join(dir, "internal", "orders")
		if err := os.MkdirAll(pkg, 0o755); err != nil {
			t.Fatal(err)
		}
		mustWrite(t, filepath.Join(pkg, "contract.go"), `package orders

import "context"

type Service interface {
	Place(ctx context.Context, orderID string, qty int) error
}

type Deps struct{}
`)
		mustWrite(t, filepath.Join(pkg, "service.go"), `package orders

import "context"

type service struct{}

func New(Deps) Service { return &service{} }

func (s *service) Place(context.Context, string, int) error { return nil }
`)
		return dir
	}
	_, captures := generate(t, project(t), &generator.FileChecksums{}, nil, nil)
	if !strings.Contains(captures, `r.ID("orderID"`) {
		t.Fatalf("the decorator captures no argument by default:\n%s", captures)
	}

	for name, tc := range map[string]struct {
		forensics, requests       *bool
		wantRequests, wantCapture bool
	}{
		"neither set":                 {nil, nil, true, true},
		"requests on":                 {nil, &on, true, true},
		"requests off":                {nil, &off, false, true},
		"forensics on":                {&on, nil, true, true},
		"forensics on, requests on":   {&on, &on, true, true},
		"forensics on, requests off":  {&on, &off, false, true},
		"forensics off":               {&off, nil, false, false},
		"forensics off, requests on":  {&off, &on, false, false},
		"forensics off, requests off": {&off, &off, false, false},
	} {
		// The switch before: off is a project whose file has no call yet.
		for before, had := range map[string]*bool{"without the call": &off, "with the call": nil} {
			t.Run(name+", file "+before, func(t *testing.T) {
				dir, cs := project(t), &generator.FileChecksums{}
				existing, _ := generate(t, dir, cs, nil, had)
				if got, want := strings.Contains(existing, call), had == nil; got != want {
					t.Fatalf("the existing file has the call = %v, want %v", got, want)
				}
				procedures, decorator := generate(t, dir, cs, tc.forensics, tc.requests)
				if got := strings.Contains(procedures, call); got != tc.wantRequests {
					t.Errorf("records failed requests = %v, want %v:\n%s", got, tc.wantRequests, procedures)
				}
				if tc.wantCapture && decorator != captures {
					t.Errorf("the decorator changed:\n%s\nwant\n%s", decorator, captures)
				}
				if !tc.wantCapture && strings.Contains(decorator, "RecordForensics") {
					t.Errorf("forensics: false left capture code:\n%s", decorator)
				}
			})
		}
	}
}
