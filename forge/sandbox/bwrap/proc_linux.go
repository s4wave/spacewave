//go:build linux

package sandbox_bwrap

import (
	"os/exec"
	"syscall"
)

// configureProcAttr places the bwrap child in its own process group so Stop
// terminates the entire sandbox process tree.
func configureProcAttr(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Setpgid: true,
	}
}

// signalProcessGroup delivers sig to the process group led by pid.
func signalProcessGroup(pid int, sig syscall.Signal) error {
	if pid <= 0 {
		return nil
	}
	return syscall.Kill(-pid, sig)
}
