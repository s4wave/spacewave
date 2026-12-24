//go:build windows || js || wasip1

package sandbox_kvmqemu

import (
	"os"
	"syscall"
)

// signalProcessGroup terminates the process on Windows.
func signalProcessGroup(pid int, _ syscall.Signal) error {
	if pid <= 0 {
		return nil
	}
	proc, err := os.FindProcess(pid)
	if err != nil {
		return nil
	}
	return proc.Kill()
}
