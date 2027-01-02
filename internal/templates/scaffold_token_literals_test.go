package templates

import (
	"io/fs"
	"regexp"
	"strings"
	"testing"
)

// A made-up token written whole into a scaffolded file fails the project's own
// secret scan: gitleaks cannot tell it from a real one. This is its jwt rule.
// Build such a value from its parts.
func TestScaffoldedFilesCarryNoWholeJWT(t *testing.T) {
	t.Parallel()
	jwt := regexp.MustCompile(`\bey[a-zA-Z0-9]{17,}\.ey[a-zA-Z0-9/\\_-]{17,}\.(?:[a-zA-Z0-9/\\_-]{10,}={0,2})?`)
	scanned := 0
	err := fs.WalkDir(templateFS, ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		// Skills are read from the binary, never written into a project.
		if strings.Contains(name, "/skills/") {
			return nil
		}
		body, err := templateFS.ReadFile(name)
		if err != nil {
			return err
		}
		scanned++
		for i, line := range strings.Split(string(body), "\n") {
			if jwt.MatchString(line) {
				t.Errorf("%s:%d carries a whole JWT", name, i+1)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if scanned == 0 {
		t.Fatal("scanned no templates")
	}
}
