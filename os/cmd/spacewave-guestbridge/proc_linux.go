package main

import (
	"errors"
	"os"
	"runtime"
	"slices"
	"syscall"

	"golang.org/x/sys/unix"
)

// procReadOnly lists the parts of /proc that change the whole host. A PID
// namespace hides other processes but not these.
var procReadOnly = []string{"/proc/bus", "/proc/fs", "/proc/irq", "/proc/sys", "/proc/sysrq-trigger"}

// procHidden lists the parts of /proc that show the host's memory, keys, timers
// or hardware.
var procHidden = []string{
	"/proc/acpi", "/proc/asound", "/proc/interrupts", "/proc/kcore", "/proc/keys", "/proc/latency_stats",
	"/proc/sched_debug", "/proc/scsi", "/proc/timer_list", "/proc/timer_stats",
}

// keptCapabilities lists what root keeps for managing files, users and processes
// of the sandbox. Without CAP_SYS_ADMIN nobody can undo the mounts below.
var keptCapabilities = []uintptr{
	unix.CAP_AUDIT_WRITE, unix.CAP_CHOWN, unix.CAP_DAC_OVERRIDE, unix.CAP_FOWNER, unix.CAP_FSETID, unix.CAP_KILL,
	unix.CAP_NET_BIND_SERVICE, unix.CAP_NET_RAW, unix.CAP_SETFCAP, unix.CAP_SETGID, unix.CAP_SETPCAP, unix.CAP_SETUID,
	unix.CAP_SYS_CHROOT,
}

// mountProc gives the sandbox a /proc when this process is the first of a PID
// namespace that has none. Shells, Go and other tools read their own process
// there. Only a process inside the namespace can mount it. A virtual machine's
// init and other sandboxes mount it before they start this command.
//
// Commands run as the host's root unless the sandbox has its own users, so the
// host's controls in /proc are read-only and the rights to mount or trace the
// host are given up. This process starts again to give them up in every thread.
// On an error the sandbox has no /proc.
func mountProc() error {
	// Keep a /proc someone else mounted, or this process before it started again.
	if os.Getpid() != 1 {
		return nil
	}
	if _, err := os.Lstat("/proc/self"); err == nil {
		return nil
	}

	// Mount the processes of this namespace.
	if err := os.MkdirAll("/proc", 0o555); err != nil {
		return err
	}
	if err := unix.Mount("proc", "/proc", "proc", unix.MS_NOSUID|unix.MS_NODEV|unix.MS_NOEXEC, ""); err != nil {
		return &os.PathError{Op: "mount", Path: "/proc", Err: err}
	}

	// Close the way to the host and start again. Exec returns only on failure.
	err := protectProc()
	if err == nil {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		if err = dropCapabilities(); err == nil {
			err = os.NewSyscallError("exec", syscall.Exec("/proc/self/exe", os.Args, os.Environ()))
		}
	}
	return errors.Join(err, os.NewSyscallError("unmount /proc", unix.Unmount("/proc", unix.MNT_DETACH)))
}

// protectProc makes the host's controls read-only and hides its state.
func protectProc() error {
	// Mount each control onto itself without write access.
	const flags = unix.MS_NOSUID | unix.MS_NODEV | unix.MS_NOEXEC
	for _, name := range procReadOnly {
		err := unix.Mount(name, name, "", unix.MS_BIND|unix.MS_REC, "")
		if errors.Is(err, unix.ENOENT) {
			continue
		}
		if err == nil {
			err = unix.Mount("", name, "", unix.MS_BIND|unix.MS_REMOUNT|unix.MS_RDONLY|flags, "")
		}
		if err != nil {
			return &os.PathError{Op: "protect", Path: name, Err: err}
		}
	}

	// Cover the rest with an empty directory or file.
	for _, name := range procHidden {
		info, err := os.Lstat(name)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err == nil && info.IsDir() {
			err = unix.Mount("tmpfs", name, "tmpfs", unix.MS_RDONLY|flags, "size=0")
		} else if err == nil {
			err = unix.Mount("/dev/null", name, "", unix.MS_BIND, "")
		}
		if err != nil {
			return &os.PathError{Op: "hide", Path: name, Err: err}
		}
	}
	return nil
}

// dropCapabilities removes every capability not kept from the bounding set of
// this thread, which bounds what the program it executes next can have.
func dropCapabilities() error {
	for capability := uintptr(0); ; capability++ {
		// The kernel refuses the first number past its last capability.
		if slices.Contains(keptCapabilities, capability) {
			continue
		}
		err := unix.Prctl(unix.PR_CAPBSET_DROP, capability, 0, 0, 0)
		if errors.Is(err, unix.EINVAL) {
			return nil
		}
		if err != nil {
			return os.NewSyscallError("drop capability", err)
		}
	}
}
