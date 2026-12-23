//go:build !windows

package os_qemu

import (
	"os/exec"
	"syscall"

	"github.com/pkg/errors"
)

// detachProcess places cmd in a new session so it outlives the caller.
func detachProcess(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
}

// terminatePID sends SIGTERM to pid.
func terminatePID(pid int) error {
	return syscall.Kill(pid, syscall.SIGTERM)
}

// killPID sends SIGKILL to pid.
func killPID(pid int) error {
	return syscall.Kill(pid, syscall.SIGKILL)
}

// isPIDAlive checks whether pid exists using kill(pid, 0).
func isPIDAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}
