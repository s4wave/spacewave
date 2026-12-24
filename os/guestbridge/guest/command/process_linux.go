//go:build linux

package guest_command

import (
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

// checkPlatform reports whether this platform can supervise commands.
func checkPlatform() error { return nil }

// newGroupAttr starts a process as the leader of its own process group.
func newGroupAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setpgid: true}
}

// awaitExit blocks until the child pid exits and leaves it unreaped, so its
// process group ID cannot be reused yet.
func awaitExit(pid int) {
	var info unix.Siginfo
	for {
		if err := unix.Waitid(unix.P_PID, pid, &info, unix.WEXITED|unix.WNOWAIT, nil); err != unix.EINTR {
			return
		}
	}
}

// terminateGroup asks every process of the group to terminate.
func terminateGroup(pgid int) { _ = unix.Kill(-pgid, unix.SIGTERM) }

// killGroup kills every process of the group.
func killGroup(pgid int) { _ = unix.Kill(-pgid, unix.SIGKILL) }

// reapGroup reaps the group's processes that became children of this process
// when their parents died, and returns when none is left. That happens when
// this process is the first of its PID namespace, where nothing else reaps
// them. Elsewhere it returns at once.
func reapGroup(pgid int) {
	for {
		if _, err := unix.Wait4(-pgid, nil, 0, nil); err != nil && err != unix.EINTR {
			return
		}
	}
}

// exitStatus returns the exit code and the ending signal of an exited process,
// with 128 plus the signal as the code of a process a signal ended.
func exitStatus(state *os.ProcessState) (int32, int32) {
	status, ok := state.Sys().(syscall.WaitStatus)
	if ok && status.Signaled() {
		sig := int32(status.Signal()) //nolint:gosec // signal numbers are below 128
		return 128 + sig, sig
	}
	return int32(state.ExitCode()), 0 //nolint:gosec // exit codes are below 256
}
