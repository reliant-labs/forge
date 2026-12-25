package buildtarget

import (
	"context"
	gofs "io/fs"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/tonistiigi/fsutil"
)

// visitedFS records every path the walk reaches, sent or not.
type visitedFS struct {
	fsutil.FS
	visited []string
}

func (v *visitedFS) Walk(ctx context.Context, target string, fn gofs.WalkDirFunc) error {
	return v.FS.Walk(ctx, target, func(path string, entry gofs.DirEntry, err error) error {
		v.visited = append(v.visited, filepath.ToSlash(path))
		return fn(path, entry, err)
	})
}

// An excluded directory is entered only when a `!` pattern might bring back
// something beneath it: skipping one it should not would hide a secret.
func TestSentFilesEntersAnExcludedDirectoryOnlyWhenItCouldHoldAnException(t *testing.T) {
	tree := []string{"a/b/c", "a/b/d", "a/other/x", "build/deep/keep.txt", "build/deep/x.o", "core/main.c"}
	root := t.TempDir()
	for _, path := range tree {
		full := filepath.Join(root, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for name, tc := range map[string]struct {
		patterns       []string
		sent           []string
		never, visited []string
	}{
		"a plain exception": {patterns: []string{"*", "!core"}, sent: []string{"core/main.c"},
			never: []string{"build/deep", "build/deep/x.o", "a/b"}},
		"a trailing ** is no wildcard": {patterns: []string{"*", "!core/**"}, sent: []string{"core/main.c"},
			never: []string{"build/deep"}},
		"a nested exception": {patterns: []string{"*", "!a/b/c"}, sent: []string{"a/b/c"},
			visited: []string{"a/b/d"}, never: []string{"a/other/x", "build/deep"}},
		"a ** exception can match anywhere": {patterns: []string{"*", "!**/keep.txt"}, sent: []string{"build/deep/keep.txt"},
			visited: []string{"build/deep/x.o", "a/other/x", "core/main.c"}},
		"a * exception can match anywhere": {patterns: []string{"*", "!b*/deep/keep.txt"}, sent: []string{"build/deep/keep.txt"},
			visited: []string{"a/other/x"}},
	} {
		t.Run(name, func(t *testing.T) {
			local, err := fsutil.NewFS(root)
			if err != nil {
				t.Fatal(err)
			}
			source := &visitedFS{FS: local}
			sent, err := sentFiles(context.Background(), source, tc.patterns)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(sent, tc.sent) {
				t.Errorf("sent %v, want %v", sent, tc.sent)
			}
			for _, path := range tc.visited {
				if !slices.Contains(source.visited, path) {
					t.Errorf("%s was not visited: %v", path, source.visited)
				}
			}
			for _, path := range tc.never {
				if slices.Contains(source.visited, path) {
					t.Errorf("%s was visited, though nothing could bring it back", path)
				}
			}
		})
	}
}
