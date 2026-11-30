//go:build linux || darwin

package airbuild

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"syscall"
	"time"
)

func prepareBuild(cmd *exec.Cmd) {
	// Never signal air's group, which also contains this forge process.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

func signalBuild(cmd *exec.Cmd, sig os.Signal) error {
	if s, ok := sig.(syscall.Signal); ok {
		err := syscall.Kill(-cmd.Process.Pid, s)
		if errors.Is(err, syscall.ESRCH) {
			return nil // no group members remain; the unreaped leader pins its ID
		}
		return err
	}
	return cmd.Process.Signal(sig)
}

// finishBuild runs before reapBuild. Until that final Wait, an exited leader
// reserves the group ID, so no signal can reach a reused process group. Killing
// is asynchronous: inspect the group until every member has exited (zombies
// are no longer build work; only their own parent can reap them).
func finishBuild(cmd *exec.Cmd) error {
	err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	if errors.Is(err, syscall.ESRCH) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("kill build group: %w", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		alive, err := buildGroupAlive(cmd.Process.Pid)
		if err != nil {
			return fmt.Errorf("inspect build group: %w", err)
		}
		if !alive {
			return nil
		}
		if time.Now().After(deadline) {
			return errors.New("build group still running after SIGKILL")
		}
		time.Sleep(time.Millisecond)
	}
}
