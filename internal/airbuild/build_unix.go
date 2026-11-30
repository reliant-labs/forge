//go:build linux || darwin

package airbuild

import (
	"os"
	"os/exec"
	"syscall"
)

func prepareBuild(cmd *exec.Cmd) {
	// Never signal air's group, which also contains this forge process.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

func signalBuild(cmd *exec.Cmd, sig os.Signal) error {
	if s, ok := sig.(syscall.Signal); ok {
		return syscall.Kill(-cmd.Process.Pid, s)
	}
	return cmd.Process.Signal(sig)
}

func killBuild(cmd *exec.Cmd) error {
	return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
}
