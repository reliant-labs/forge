package templates

import (
	"strings"
	"testing"
)

// A module path does not say whether its owner is an organization, and GitHub
// ignores an organization as a code owner. An active `* @example` would read
// as protection and give none, so the starter must hold no active rule.
func TestCodeownersStarterSetsNoOwner(t *testing.T) {
	t.Parallel()
	body, err := CITemplates("github").Render("CODEOWNERS.tmpl", CIWorkflowData{GitHubOwner: "example"})
	if err != nil {
		t.Fatal(err)
	}
	for line := range strings.Lines(string(body)) {
		if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "#") {
			t.Errorf("active rule %q: the scaffold cannot know a team or a person to name", line)
		}
	}
	if want := "\n# * @example/your-team\n"; !strings.Contains(string(body), want) {
		t.Errorf("no commented example of a team as owner %q in:\n%s", want, body)
	}
}
