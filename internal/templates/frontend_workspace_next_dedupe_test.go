package templates

import (
	"strings"
	"testing"
)

// A workspace Next app resolves the runtime's peers from itself when
// packages/* imports them, in every output mode; outside a workspace the
// config is unchanged. TestE2EWorkspaceNextAppCallsASharedHook builds one.
func TestNextConfigResolvesSharedPackagePeersFromTheApp(t *testing.T) {
	t.Parallel()
	for _, output := range []string{"static", "standalone", "server"} {
		for _, workspaces := range []bool{false, true} {
			b, err := FrontendTemplates().Render("nextjs/next.config.ts.tmpl", FrontendTemplateData{
				FrontendName: "web", Output: output, Workspaces: workspaces,
			})
			if err != nil {
				t.Fatal(err)
			}
			got := string(b)
			for _, want := range []string{
				"webpack: (config, { webpack }) => {", "sharedPackages", `"@tanstack/react-query",`, `"react",`,
				"if (resolveData.context.startsWith(sharedPackages)) resolveData.context = __dirname;",
			} {
				if strings.Contains(got, want) != workspaces {
					t.Errorf("output %s, workspaces %v: contains %q = %v", output, workspaces, want, !workspaces)
				}
			}
		}
	}
}
