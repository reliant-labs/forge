// Package dirpath compares and resolves directories a project can be reached
// by under more than one name: through a symlink or a junction, or by a
// Windows short name (RUNNER~1).
package dirpath

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// Real is dir, or the directory it leads to when dir itself is a symlink.
// Resolve a directory before walking it: filepath.WalkDir does not follow a
// root that is a symlink, so it visits the link alone and finds nothing, with
// no error.
//
// Any other path is left as it is. A link further up does not stop a walk, and
// on Windows filepath.EvalSymlinks also respells a path that has no link at all
// (RUNNER~1 becomes runneradmin) and fails on one below a junction.
func Real(dir string) string {
	info, err := os.Lstat(dir)
	if err != nil || info.Mode()&fs.ModeSymlink == 0 {
		return dir
	}
	if real, err := filepath.EvalSymlinks(dir); err == nil {
		return real
	}
	return dir
}

// Rel is path relative to root, and whether path is root or inside it. Where
// the names say it is outside, the directories are compared, so a path that
// spells root another way is still inside. path itself need not exist.
func Rel(root, path string) (string, bool) {
	rel, err := filepath.Rel(root, path)
	if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return rel, true
	}
	want, err := os.Stat(root)
	if err != nil {
		return "", false
	}
	rest := "."
	for dir := filepath.Clean(path); ; dir = filepath.Dir(dir) {
		if got, err := os.Stat(dir); err == nil && os.SameFile(got, want) {
			return rest, true
		}
		if filepath.Dir(dir) == dir {
			return "", false
		}
		rest = filepath.Join(filepath.Base(dir), rest)
	}
}
