//go:build windows || js || wasip1

package sandbox_kvmqemu

import (
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
)

// configureProcessGroup is a no-op on Windows.
func configureProcessGroup(_ *exec.Cmd) {}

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

// processAlive reports false on Windows stubs.
func processAlive(_ int) bool {
	return false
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
