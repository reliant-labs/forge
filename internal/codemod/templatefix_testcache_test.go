package codemod

import (
	"strings"
	"testing"

	"github.com/reliant-labs/forge/internal/templates"
)

// Each Taskfile family's render, reverted to the pre-v1.34.0 -count=1 lanes
// and comment, converges back to the render byte for byte.
func TestTemplateFix_TaskfileCacheableTestLanes(t *testing.T) {
	t.Parallel()
	const (
		unit     = `go test {{.GOTESTRACE}} -json {{if not .GOTESTRACE}}-covermode=atomic -coverprofile="{{.RUN}}/unit/`
		unitOld  = `go test {{.GOTESTRACE}} -count=1 -json {{if not .GOTESTRACE}}-covermode=atomic -coverprofile="{{.RUN}}/unit/`
		integ    = `go test {{.GOTESTRACE}} -json {{if not .GOTESTRACE}}-covermode=atomic -coverprofile="{{.RUN}}/integration/`
		integOld = `go test {{.GOTESTRACE}} -count=1 -json {{if not .GOTESTRACE}}-covermode=atomic -coverprofile="{{.RUN}}/integration/`
		// The service Taskfile names the tag ahead of the json flag.
		svcInteg    = `go test {{.GOTESTRACE}} -tags=integration -json `
		svcIntegOld = `go test {{.GOTESTRACE}} -tags=integration -count=1 -json `
	)
	for _, tc := range []struct {
		tmpl     string
		integ    string
		integOld string
	}{
		{"Taskfile.yml.tmpl", svcInteg, svcIntegOld},
		{"Taskfile.cli.yml.tmpl", integ, integOld},
		{"Taskfile.library.yml.tmpl", integ, integOld},
	} {
		t.Run(tc.tmpl, func(t *testing.T) {
			t.Parallel()
			out, err := templates.ProjectTemplates().Render(tc.tmpl, map[string]any{"Name": "demo", "ProjectName": "demo", "FrontendName": ""})
			if err != nil {
				t.Fatal(err)
			}
			render := string(out)
			old := oldify(t, render, taskfileCacheAnchor+taskfileCacheComment, taskfileCacheAnchor)
			old = oldify(t, old, unit, unitOld)
			old = oldify(t, old, tc.integ, tc.integOld)
			assertConverges(t, "taskfile-cacheable-test-lanes", "Taskfile.yml", old, render)
			// test:e2e reads a running stack and keeps its -count=1.
			for _, l := range strings.Split(render, "\n") {
				if strings.Contains(l, "--lane e2e") && !strings.Contains(l, " -count=1 ") {
					t.Fatalf("the render lost test:e2e's -count=1: %s", l)
				}
			}
		})
	}

	// A project's own lane (integration-closed-loop) and the e2e lane keep
	// their -count=1; a Taskfile with no old lane is left alone.
	const custom = `      - '{{.FORGE}} test capture --run "{{.RUN}}" --lane integration-closed-loop -- go test -count=1 -json ./internal/app/'` + "\n" +
		`      - '{{.FORGE}} test capture --run "{{.RUN}}" --lane e2e -- go test -tags=e2e -v -count=1 -json ./e2e/...'` + "\n"
	if got, _, _ := rewriteTaskfileCacheableTestLanes("Taskfile.yml", []byte(custom)); got != nil {
		t.Fatalf("a project lane or e2e was rewritten: %s", got)
	}
}
