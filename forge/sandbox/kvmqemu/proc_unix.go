//go:build !windows && !js && !wasip1

package sandbox_kvmqemu

import (
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
)

// configureProcessGroup isolates the QEMU process in its own process group so
// Stop can signal the entire group cleanly.
func configureProcessGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

// signalProcessGroup delivers sig to the QEMU process group identified by pid.
func signalProcessGroup(pid int, sig syscall.Signal) error {
	// Signal the negative process group ID, falling back to direct PID signaling.
	if pid <= 0 {
		return nil
	}
	err := syscall.Kill(-pid, sig)
	if err == syscall.ESRCH {
		return nil
	}
	if err != nil {
		directErr := syscall.Kill(pid, sig)
		if directErr == syscall.ESRCH {
			return nil
		}
		return directErr
	}
	return nil
}

// processAlive reports whether a process with pid currently exists on this host.
func processAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || err == syscall.EPERM
}

// readPIDFile reads a positive integer PID from pidFile.
func readPIDFile(pidFile string) (int, bool) {
	// Parse the trimmed pidfile contents as a positive integer.
	data, err := os.ReadFile(pidFile)
	if err != nil {
		return 0, false
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || pid <= 0 {
		return 0, false
	}
	return pid, true
}
