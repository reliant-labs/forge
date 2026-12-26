package cmdutil

import (
	"os"
	"path/filepath"
	"testing"
)

func mustSymlink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("no symlinks here: %v", err)
	}
}

// projectTree is a real directory holding <root>/shop, a project with a
// sub-directory, when project is set.
func projectTree(t *testing.T, project bool) (root string) {
	t.Helper()
	tmp, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root = filepath.Join(tmp, "parent", "shop")
	if err := os.MkdirAll(filepath.Join(root, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if project {
		if err := os.WriteFile(filepath.Join(root, "forge.yaml"), []byte("name: shop\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// The resolution root is walked by many commands, and filepath.WalkDir finds
// nothing under a root that is a symlink. Only that link is resolved: a path
// that needs nothing stays as the user has it.
func TestResolutionRootThroughLinks(t *testing.T) {
	root := projectTree(t, true)
	bare := projectTree(t, false)
	tmp := t.TempDir()
	above, link, bareLink := filepath.Join(tmp, "above"), filepath.Join(tmp, "link"), filepath.Join(tmp, "bare")
	mustSymlink(t, filepath.Dir(root), above)
	mustSymlink(t, root, link)
	mustSymlink(t, bare, bareLink)
	// A directory of the project that is a link belongs to the project, not
	// to whatever holds its target.
	inside := filepath.Join(root, "linked")
	mustSymlink(t, t.TempDir(), inside)

	for _, tc := range []struct{ name, dir, want, project string }{
		{"no link", root, root, root},
		{"a link above the project", filepath.Join(above, "shop"), filepath.Join(above, "shop"), filepath.Join(above, "shop")},
		{"the project is a link", link, root, root},
		{"below a project that is a link", filepath.Join(link, "sub"), filepath.Join(root, "sub"), root},
		{"a linked directory inside the project", inside, inside, root},
		{"no project, at a link", bareLink, bare, ""},
	} {
		check := func(t *testing.T) {
			t.Helper()
			if got, err := ResolutionRoot(); err != nil || got != tc.want {
				t.Errorf("ResolutionRoot() = %q, %v; want %q", got, err, tc.want)
			}
			if got, err := FindProjectRoot(); err != nil || got != tc.project {
				t.Errorf("FindProjectRoot() = %q, %v; want %q", got, err, tc.project)
			}
			if got, err := StartDir(); err != nil || got != tc.dir {
				t.Errorf("StartDir() = %q, %v; want it as typed, %q", got, err, tc.dir)
			}
		}
		t.Run(tc.name+", working directory", func(t *testing.T) {
			t.Chdir(tc.dir)
			check(t)
		})
		t.Run(tc.name+", -C", func(t *testing.T) {
			t.Chdir(t.TempDir())
			t.Cleanup(func() { _ = SetProjectDir("") })
			if err := SetProjectDir(tc.dir); err != nil {
				t.Fatal(err)
			}
			check(t)
		})
	}
}

// Commands also ask os.Getwd, and the tools they run read $PWD. Both have to
// name the directory ResolutionRoot names, and only for a linked project: a
// directory that is not one yet gives the new project its name.
func TestUseRealProjectDir(t *testing.T) {
	root := projectTree(t, true)
	bare := projectTree(t, false)
	tmp := t.TempDir()
	link, bareLink := filepath.Join(tmp, "link"), filepath.Join(tmp, "bare")
	mustSymlink(t, root, link)
	mustSymlink(t, bare, bareLink)

	for _, tc := range []struct{ name, dir, want string }{
		{"linked project", link, root},
		{"below it", filepath.Join(link, "sub"), filepath.Join(root, "sub")},
		{"no project", bareLink, bareLink},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Chdir(tc.dir)
			if err := UseRealProjectDir(); err != nil {
				t.Fatal(err)
			}
			if got, err := os.Getwd(); err != nil || got != tc.want {
				t.Errorf("os.Getwd() = %q, %v; want %q", got, err, tc.want)
			}
			if got, err := StartDir(); err != nil || got != tc.dir {
				t.Errorf("StartDir() = %q, %v; want it as typed, %q", got, err, tc.dir)
			}
			got, ok := ProjectLink(root)
			if want := tc.want != tc.dir; ok != want || (ok && got != link) {
				t.Errorf("ProjectLink = %q, %v; want the link: %v", got, ok, want)
			}

			// The next command in this process, at the project's own path.
			t.Chdir(root)
			if err := UseRealProjectDir(); err != nil {
				t.Fatal(err)
			}
			if got, ok := ProjectLink(root); ok {
				t.Errorf("ProjectLink at the real path = %q, left over from the command before", got)
			}
		})
	}
}
