package cmdutil

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/reliant-labs/forge/internal/dirpath"
)

// The resolution root: the directory project lookup starts from.
//
// Every forge command locates its project by looking at — or walking up from —
// one directory. Historically that directory was always os.Getwd(), which made
// the process-global CWD the only way to target a project. That is fine for a
// one-shot binary and wrong for an in-process embedder: forge/cli exports
// NewRootCmd precisely so other cobra CLIs can mount forge as a subcommand, and
// a server-shaped embedder (reliant's daemon) serves commands for any project on
// the machine. os.Chdir is the only CWD-based answer available to such a caller,
// and it is unsafe under concurrency AND changes the meaning of every relative
// path in flight elsewhere in the process.
//
// So the root is injectable here instead, at the one place os.Getwd() is
// consulted. --project-dir / -C on the root command sets it.
//
// CONCURRENCY — read this before relying on it. The override below is
// PROCESS-GLOBAL, not per-invocation. The mutex makes concurrent access
// memory-safe (no data race, no torn read), but it does NOT make two concurrent
// forge invocations carrying DIFFERENT -C values independent: the second Set
// wins for both. An in-process embedder running commands concurrently must
// still serialize forge invocations.
//
// What this does buy over os.Chdir, which is the reason it exists: serializing
// forge calls behind a mutex is now sufficient. Under os.Chdir it was not —
// chdir also broke unrelated relative-path work on every OTHER goroutine in the
// process, which no amount of forge-side locking could contain.
//
// Making this genuinely per-invocation requires threading the root through the
// ~15 call sites of findProjectConfigFile/ProjectRoot/FindProjectRoot (or a
// resolver on the cobra command's context, which those leaf helpers do not
// currently receive). See projectDirConcurrency in project_dir_test.go.
var (
	projectDirMu       sync.RWMutex
	projectDirOverride string // absolute, or "" meaning "use os.Getwd()"

	// typedWorkingDir is the working directory as the shell had it, and
	// realWorkingDir the path UseRealProjectDir replaced it with.
	typedWorkingDir, realWorkingDir string
)

// SetProjectDir installs dir as the resolution root for subsequent project
// lookups. A relative dir resolves against the current working directory. An
// empty dir clears the override, restoring os.Getwd() resolution.
//
// It rejects a path that is not an existing directory, so a mistyped -C fails
// loudly here rather than degrading into a confusing "no project found" (or,
// worse, a silent fallback to "." at one of the call sites that ignores the
// lookup error).
func SetProjectDir(dir string) error {
	if dir == "" {
		projectDirMu.Lock()
		projectDirOverride = ""
		projectDirMu.Unlock()
		return nil
	}

	abs, err := filepath.Abs(dir)
	if err != nil {
		return fmt.Errorf("resolve project dir %q: %w", dir, err)
	}
	info, err := os.Stat(abs)
	if err != nil {
		return fmt.Errorf("project dir %q: %w", dir, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("project dir %q is not a directory", dir)
	}

	projectDirMu.Lock()
	projectDirOverride = abs
	projectDirMu.Unlock()
	return nil
}

// ProjectDirOverride reports the installed resolution root, if any.
func ProjectDirOverride() (string, bool) {
	projectDirMu.RLock()
	defer projectDirMu.RUnlock()
	return projectDirOverride, projectDirOverride != ""
}

// StartDir returns the directory a command was pointed at, spelled as the user
// has it: the --project-dir override when one is installed, otherwise
// os.Getwd(), which answers $PWD, so a shell that entered a directory through a
// symlink is at the link. A name taken from the directory comes from here.
func StartDir() (string, error) {
	if dir, ok := ProjectDirOverride(); ok {
		return dir, nil
	}
	dir, err := os.Getwd()
	projectDirMu.RLock()
	defer projectDirMu.RUnlock()
	if err == nil && dir == realWorkingDir {
		return typedWorkingDir, nil
	}
	return dir, err
}

// ProjectLink returns the symlink the project was reached through, when its own
// directory is one and leads to projectDir. docker compose names a project
// after its directory, and prefixes its containers and volumes with the name,
// so a compose command keeps the spelling the user's own `docker compose` sees.
func ProjectLink(projectDir string) (link string, ok bool) {
	dir, err := StartDir()
	if err != nil {
		return "", false
	}
	root := FindProjectRootFrom(dir)
	if root == "" {
		return "", false
	}
	real := dirpath.Real(root)
	return root, real != root && real == projectDir
}

// ResolutionRoot returns the directory project lookup should start from:
// StartDir, except in a project whose own directory is a symlink (or, outside
// a project, at one), where it is the same place under the real directory.
// This is the single seam every project-locating helper goes through.
func ResolutionRoot() (string, error) {
	dir, err := StartDir()
	if err != nil {
		return "", err
	}
	return throughProjectLink(dir), nil
}

// UseRealProjectDir makes os.Getwd() answer the real directory, as
// ResolutionRoot does, when the working directory is in a project whose own
// directory is a symlink. It covers this process and the tools it runs; the
// process stays in the same directory. Without it the two disagree: `go list`
// reports packages under $PWD, the link, and none of them is inside the root
// forge resolved.
//
// Outside a project the path stays as typed: `project new` and `obs init` name
// the project after it.
func UseRealProjectDir() error {
	dir, err := os.Getwd()
	if err != nil {
		return err
	}
	real := throughProjectLink(dir)
	if FindProjectRootFrom(dir) == "" {
		real = dir
	}
	// Set even when they are equal: an embedder runs several commands in one
	// process, and an earlier one's link is not this one's.
	projectDirMu.Lock()
	typedWorkingDir, realWorkingDir = dir, real
	projectDirMu.Unlock()
	if real == dir {
		return nil
	}
	if err := os.Chdir(real); err != nil {
		return err
	}
	return os.Setenv("PWD", real)
}

// throughProjectLink is dir with the link its project's directory is, if it is
// one, resolved. The project is looked up from dir as it is: a linked directory
// inside a project belongs to that project, not to whatever holds its target.
func throughProjectLink(dir string) string {
	root := FindProjectRootFrom(dir)
	if root == "" {
		root = dir
	}
	if real := dirpath.Real(root); real != root {
		return filepath.Join(real, strings.TrimPrefix(dir, root))
	}
	return dir
}
