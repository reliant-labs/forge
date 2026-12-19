package codegen

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/reliant-labs/forge/internal/checksums"
	"github.com/reliant-labs/forge/internal/goexec"
)

// A node handed g.Probes serves them only when the code it hands them to
// takes the probe routes (Front). One that only reads the surface — its
// Drainer and ready checks, here through a helper package — leaves its root
// a probe listener of its own; forge used to drop it (bug 3d1fe61f: reliant's
// daemon-gateway root lost the port its kubelet probes).
func TestGenerateGraph_ProbesHandedOnServeOnlyWhereFrontIsTaken(t *testing.T) {
	if testing.Short() {
		t.Skip("normal graph assembly loads Go packages; runs in task test")
	}
	dir := t.TempDir()
	write := func(name, src string) {
		t.Helper()
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	forgeDir, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	sum, err := os.ReadFile(filepath.Join(forgeDir, "go.sum"))
	if err != nil {
		t.Fatal(err)
	}
	write("go.mod", fmt.Sprintf("module example.com/test\n\ngo %s\n\nrequire github.com/reliant-labs/forge v1.7.0\nreplace github.com/reliant-labs/forge => %s\n", pkgGoVersion(t, forgeDir), filepath.ToSlash(forgeDir)))
	write("go.sum", string(sum))
	write("pkg/config/config.go", "package config\ntype Config struct{}\n")
	// The process's readiness, read off the probe surface's parts.
	write("internal/publichealth/publichealth.go", `package publichealth

import (
	"context"

	"github.com/reliant-labs/forge/pkg/serverkit"
)

type Check func(context.Context) error

func ReadinessCheck(p *serverkit.Probes) Check {
	return func(context.Context) error {
		if p == nil || p.Drainer == nil {
			return nil
		}
		_ = p.ReadyChecks()
		return nil
	}
}
`)
	write("internal/app/providers.go", `package app

import (
	"context"

	"github.com/reliant-labs/forge/pkg/serverkit"

	"example.com/test/internal/publichealth"
)

// Gateway reads the probes (its readiness) without serving them.
type Gateway struct{ ready publichealth.Check }
type GatewayDeps struct{ Readiness publichealth.Check }

func NewGateway(d GatewayDeps) (*Gateway, error) { return &Gateway{ready: d.Readiness}, nil }
func (*Gateway) Run(context.Context) error      { return nil }

// Relay is handed the whole surface and reads only its drainer.
type Relay struct{ d *serverkit.Drainer }
type RelayDeps struct{ Probes *serverkit.Probes }

func NewRelay(d RelayDeps) (*Relay, error) {
	if d.Probes == nil {
		return &Relay{}, nil
	}
	return &Relay{d: d.Probes.Drainer}, nil
}
func (*Relay) Run(context.Context) error { return nil }

// APIListener serves the probes: it takes their routes.
type APIListener struct{ *serverkit.Listener }
type APIListenerDeps struct{ Probes *serverkit.Probes }

func NewAPIListener(d APIListenerDeps) (*APIListener, error) {
	l, err := serverkit.NewListener(serverkit.ListenerDeps{Front: d.Probes.Front()})
	return &APIListener{l}, err
}

// Opaque keeps the surface where forge cannot follow it.
type Opaque struct{ p *serverkit.Probes }
type OpaqueDeps struct{ Probes *serverkit.Probes }

func NewOpaque(d OpaqueDeps) (*Opaque, error) {
	o := &Opaque{}
	o.p = d.Probes
	return o, nil
}
func (*Opaque) Run(context.Context) error { return nil }
`)
	compose := `package app

import (
	"github.com/reliant-labs/forge/pkg/serverkit"

	"example.com/test/internal/publichealth"
)

func (g *Graph) newGateway() (*Gateway, error) {
	return NewGateway(GatewayDeps{Readiness: publichealth.ReadinessCheck(g.Probes)})
}

func (g *Graph) newRelay() (*Relay, error) { return NewRelay(RelayDeps{Probes: g.Probes}) }

func (g *Graph) newAPIListener() (*APIListener, error) {
	return NewAPIListener(APIListenerDeps{Probes: g.Probes})
}

func (g *Graph) newSideListener() (*SideListener, error) {
	l, err := serverkit.NewProbeListener(serverkit.ProbeListenerDeps{Probes: g.Probes})
	return &SideListener{l}, err
}

func (g *Graph) newOpaque() (*Opaque, error) { return NewOpaque(OpaqueDeps{Probes: g.Probes}) }
`
	write("internal/app/compose.go", compose)
	write("internal/app/roots.go", `package app

import "github.com/reliant-labs/forge/pkg/serverkit"

type SideListener struct{ *serverkit.Listener }
type SideListenerDeps struct{}

func NewSideListener(SideListenerDeps) (*SideListener, error) { return nil, nil }

//forge:root gateway
type GatewayRoot struct{ Gateway *Gateway }

//forge:root relay
type RelayRoot struct{ Relay *Relay }

//forge:root api
type APIRoot struct{ API *APIListener }

//forge:root side
type SideRoot struct{ Side *SideListener }

//forge:root opaque
type OpaqueRoot struct{ Opaque *Opaque }
`)
	// The graph is typed only when the module loads as it stands: complete
	// its requirements from the module cache (generate scrubs -mod=mod).
	tidy := exec.Command("go", "mod", "tidy")
	tidy.Dir, tidy.Env = dir, goexec.WithTrimpath(append(os.Environ(), "GOFLAGS=-mod=mod", "GOPROXY=off"))
	if out, err := tidy.CombinedOutput(); err != nil {
		t.Fatalf("go mod tidy: %v\n%s", err, out)
	}
	var warn strings.Builder
	in := GraphGenInput{GenContext: GenContext{ProjectDir: dir, ModulePath: "example.com/test", Checksums: &checksums.FileChecksums{Disowned: map[string]checksums.DisownedEntry{"internal/app/compose.go": {Reason: "owned composition"}}}}, Warnings: &warn}
	if err := GenerateGraph(in); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(dir, "internal/app/graph_gen.go"))
	if err != nil {
		t.Fatal(err)
	}
	graph := string(b)
	for root, wantListener := range map[string]bool{
		"GatewayRoot": true,  // reads the probes through a helper package
		"RelayRoot":   true,  // handed them, reads one field
		"APIRoot":     false, // its listener takes Front
		"SideRoot":    false, // serverkit.NewProbeListener takes Front
		"OpaqueRoot":  false, // forge cannot tell: assumed served, and said so
	} {
		run := funcBody(t, graph, "func (g *Graph) Run"+root+"(")
		if got := strings.Contains(run, "g.probeListener()"); got != wantListener {
			t.Errorf("Run%s starts a probe listener = %v, want %v:\n%s", root, got, wantListener, run)
		}
		plan := funcBody(t, graph, "func Plan"+root+"(")
		if got := strings.Contains(plan, `"probe_listener"`); got != wantListener {
			t.Errorf("Plan%s lists the probe listener = %v, want %v:\n%s", root, got, wantListener, plan)
		}
	}
	w := warn.String()
	if !strings.Contains(w, "newOpaque hands g.Probes to OpaqueDeps.Probes") || !strings.Contains(w, "root opaque gets no probe listener") || !strings.Contains(w, "g.Probes.Drainer") {
		t.Errorf("want a warning naming newOpaque, the root it costs a probe listener, and the fix; got:\n%s", w)
	}
	for _, quiet := range []string{"newGateway", "newRelay", "newAPIListener", "newSideListener"} {
		if strings.Contains(w, quiet) {
			t.Errorf("warning names %s, whose use of g.Probes forge followed:\n%s", quiet, w)
		}
	}
}

// funcBody is the source of the func declared at header, through its closing
// brace.
func funcBody(t *testing.T, src, header string) string {
	t.Helper()
	i := strings.Index(src, header)
	if i < 0 {
		t.Fatalf("no %q in:\n%s", header, src)
	}
	end := strings.Index(src[i:], "\n}\n")
	if end < 0 {
		t.Fatalf("%q has no closing brace", header)
	}
	return src[i : i+end+3]
}
