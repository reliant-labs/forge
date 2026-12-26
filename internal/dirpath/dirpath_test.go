package dirpath

import (
	"os"
	"path/filepath"
	"testing"
)

// linkedDir makes dir reachable three ways: itself, below a link further up,
// and as a link.
func linkedDir(t *testing.T) (dir, below, link string) {
	t.Helper()
	tmp, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir = filepath.Join(tmp, "parent", "dir")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	above := filepath.Join(tmp, "above")
	link = filepath.Join(tmp, "link")
	for name, target := range map[string]string{above: filepath.Dir(dir), link: dir} {
		if err := os.Symlink(target, name); err != nil {
			t.Skipf("no symlinks here: %v", err)
		}
	}
	return dir, filepath.Join(above, "dir"), link
}

func TestRealResolvesOnlyALinkItself(t *testing.T) {
	dir, below, link := linkedDir(t)
	missing := filepath.Join(dir, "missing")
	for in, want := range map[string]string{dir: dir, below: below, link: dir, missing: missing} {
		if got := Real(in); got != want {
			t.Errorf("Real(%s) = %s, want %s", in, got, want)
		}
	}
}

func TestRelComparesDirectories(t *testing.T) {
	dir, below, link := linkedDir(t)
	sub := filepath.Join("a", "missing.go")
	for _, root := range []string{dir, below, link} {
		for _, typed := range []string{dir, below, link} {
			if got, ok := Rel(root, filepath.Join(typed, sub)); !ok || got != sub {
				t.Errorf("Rel(%s, %s) = %q, %v; want %q", root, filepath.Join(typed, sub), got, ok, sub)
			}
			if got, ok := Rel(root, typed); !ok || got != "." {
				t.Errorf("Rel(%s, %s) = %q, %v; want .", root, typed, got, ok)
			}
		}
		for _, outside := range []string{filepath.Dir(dir), dir + "-sibling", t.TempDir()} {
			if got, ok := Rel(root, outside); ok {
				t.Errorf("Rel(%s, %s) = %q, want outside", root, outside, got)
			}
		}
		if got, ok := Rel(root, filepath.Join(root, "..name")); !ok || got != "..name" {
			t.Errorf("a name that starts with two dots is inside, got %q, %v", got, ok)
		}
	}
}
