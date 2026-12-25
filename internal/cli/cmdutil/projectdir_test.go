package cmdutil

import (
	"os"
	"path/filepath"
	"testing"
)

// The resolution root is walked by many commands, and filepath.WalkDir finds
// nothing under a root that is a symlink. It must be the real directory, both
// for a shell that entered the project through a link ($PWD is the link) and
// for -C naming one.
func TestResolutionRootResolvesASymlinkedProject(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "project")
	if err := os.Symlink(root, link); err != nil {
		t.Skipf("no symlinks here: %v", err)
	}
	check := func(what string) {
		t.Helper()
		if got, err := ResolutionRoot(); err != nil || got != root {
			t.Errorf("%s: ResolutionRoot() = %q, %v; want %q", what, got, err, root)
		}
	}

	t.Chdir(link)
	check("cwd through a symlink")

	t.Chdir(t.TempDir())
	t.Cleanup(func() { _ = SetProjectDir("") })
	if err := SetProjectDir(link); err != nil {
		t.Fatal(err)
	}
	check("-C a symlink")
}
