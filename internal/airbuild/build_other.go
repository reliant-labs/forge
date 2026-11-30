//go:build !linux && !darwin

package airbuild

import (
	"os"
	"os/exec"
)

func prepareBuild(*exec.Cmd) {}

func signalBuild(cmd *exec.Cmd, sig os.Signal) error {
	return cmd.Process.Signal(sig)
}

func killBuild(cmd *exec.Cmd) error {
	return cmd.Process.Kill()
}
