//go:build linux

package sandbox_kvmqemu

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

// configureOwnedProcess isolates cmd in its own process group and has the kernel
// kill it when the thread that starts it exits.
func configureOwnedProcess(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
}

// readProcessTable returns every visible host process by PID.
func readProcessTable() (map[int]hostProcess, error) {
	// List the numeric entries of /proc.
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, err
	}
	table := make(map[int]hostProcess, len(entries))
	for _, entry := range entries {
		// Skip an entry that is not a process.
		pid, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}

		// Skip a process that exited during the listing.
		stat, err := os.ReadFile(filepath.Join("/proc", entry.Name(), "stat"))
		if err != nil {
			continue
		}
		ppid, ok := parseStatPPID(string(stat))
		if !ok {
			continue
		}

		// Record the process with its command line.
		table[pid] = hostProcess{pid: pid, ppid: ppid, command: processCommand(pid)}
	}
	return table, nil
}

// parseStatPPID returns the parent PID from a /proc/<pid>/stat line. The command
// name is in parentheses and can itself hold spaces and parentheses.
func parseStatPPID(stat string) (int, bool) {
	// Skip past the command name.
	i := strings.LastIndexByte(stat, ')')
	if i < 0 {
		return 0, false
	}

	// Read the second field after it, which follows the state.
	fields := strings.Fields(stat[i+1:])
	if len(fields) < 2 {
		return 0, false
	}
	ppid, err := strconv.Atoi(fields[1])
	return ppid, err == nil
}

// processCommand returns pid's argument vector joined with spaces, or empty for
// a process that has exited, including one that awaits reaping.
func processCommand(pid int) string {
	data, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "cmdline"))
	if err != nil {
		return ""
	}
	return string(bytes.ReplaceAll(bytes.TrimRight(data, "\x00"), []byte{0}, []byte{' '}))
}
