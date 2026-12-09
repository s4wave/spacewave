//go:build !linux

package sandbox_bwrap

import (
	"os/exec"
	"syscall"
)

// configureProcAttr is a no-op on non-Linux platforms where bwrap is unavailable.
func configureProcAttr(_ *exec.Cmd) {}

// signalProcessGroup is a no-op on non-Linux platforms.
func signalProcessGroup(_ int, _ syscall.Signal) error {
	return nil
}
