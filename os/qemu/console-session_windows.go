//go:build windows

package os_qemu

import (
	"os"
	"os/exec"
	"syscall"
)

const (
	// windowsCreateNewProcessGroup detaches a child process from the caller's console group.
	windowsCreateNewProcessGroup = 0x00000200
	// windowsStillActive is the STILL_ACTIVE (259) exit code returned by GetExitCodeProcess.
	windowsStillActive = 259
)

// detachProcess places cmd in a new process group on Windows.
func detachProcess(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windowsCreateNewProcessGroup}
}

// terminatePID asks the Windows process to exit.
func terminatePID(pid int) error {
	return killPID(pid)
}

// killPID terminates the Windows process identified by pid.
func killPID(pid int) error {
	proc, err := os.FindProcess(pid)
	if err != nil {
		return err
	}
	return proc.Kill()
}

// isPIDAlive checks whether pid is still running on Windows.
func isPIDAlive(pid int) bool {
	// Open a query handle to inspect the process exit status.
	if pid <= 0 {
		return false
	}
	h, err := syscall.OpenProcess(syscall.PROCESS_QUERY_INFORMATION, false, uint32(pid))
	if err != nil {
		return false
	}
	defer func() { _ = syscall.CloseHandle(h) }()

	// Treat only STILL_ACTIVE as a live process.
	var code uint32
	if err := syscall.GetExitCodeProcess(h, &code); err != nil {
		return false
	}
	return code == windowsStillActive
}
