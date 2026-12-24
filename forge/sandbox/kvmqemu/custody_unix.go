//go:build !linux && !windows && !js && !wasip1

package sandbox_kvmqemu

import (
	"os/exec"
	"strconv"
	"strings"
	"syscall"
)

// configureOwnedProcess isolates cmd in its own process group. This platform has
// no parent-death signal, so ReapOrphans stops a VM that outlives its daemon.
func configureOwnedProcess(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

// readProcessTable returns every visible host process by PID.
func readProcessTable() (map[int]hostProcess, error) {
	// Read the PID, parent, and full command of every process.
	out, err := exec.Command("ps", "-axww", "-o", "pid=,ppid=,command=").Output()
	if err != nil {
		return nil, err
	}
	table := make(map[int]hostProcess)
	for line := range strings.Lines(string(out)) {
		pidField, rest, _ := strings.Cut(strings.TrimSpace(line), " ")
		ppidField, command, _ := strings.Cut(strings.TrimSpace(rest), " ")
		pid, pidErr := strconv.Atoi(pidField)
		ppid, ppidErr := strconv.Atoi(ppidField)
		if pidErr == nil && ppidErr == nil {
			table[pid] = hostProcess{pid: pid, ppid: ppid, command: strings.TrimSpace(command)}
		}
	}
	return table, nil
}

// processCommand returns pid's command line, or empty for a process that has
// exited.
func processCommand(pid int) string {
	out, err := exec.Command("ps", "-ww", "-o", "command=", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}
