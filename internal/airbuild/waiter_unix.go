//go:build linux || darwin

package airbuild

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

// waiterScript watches air itself ($2, identified by its start time $3),
// not the build-group leader: air can reap that shell while a descendant
// still holds its output pipe open. A superseded hold must survive that reap.
// Removal of tmp_dir ($1) or air's exit ends the wait with build status $4.
const waiterScript = `while [ -d "$1" ]; do p=$(ps -o lstart= -p "$2" 2>/dev/null) || break; [ "$p" = "$3" ] || break; s=$(ps -o stat= -p "$2" 2>/dev/null) || break; case "$s" in *Z*) break;; esac; sleep 1; done; exit "$4"`

// execWaiter replaces this process with waiterScript under /bin/sh, so a held
// build costs a shell (about a megabyte) rather than a forge (tens of
// megabytes) for the rest of the air session: one is left per failed build.
// It returns only when it could not exec; the caller then holds in-process.
func execWaiter(out string, code int, runner string) error {
	sh, err := exec.LookPath("/bin/sh")
	if err != nil {
		return err
	}
	for _, tool := range []string{"ps", "sleep"} {
		if _, err := exec.LookPath(tool); err != nil {
			return err
		}
	}
	pid, _, ok := strings.Cut(runner, "@")
	air, err := strconv.Atoi(pid)
	if !ok || err != nil || air <= 1 {
		return errors.New("no air process to wait on")
	}
	// The runner was captured before announcing the hold. Its group leader
	// may already have been reaped, so never look it up again here.
	start, err := exec.Command("ps", "-o", "lstart=", "-p", pid).Output()
	if err != nil {
		return err
	}
	dir, err := filepath.Abs(filepath.Dir(out))
	if err != nil {
		return err
	}
	argv := []string{"sh", "-c", waiterScript, "forge-air-build-held", dir, pid, strings.TrimRight(string(start), "\n"), strconv.Itoa(code)}
	return syscall.Exec(sh, argv, os.Environ()) //nolint:gosec // a fixed script; the arguments are numbers and a path
}
