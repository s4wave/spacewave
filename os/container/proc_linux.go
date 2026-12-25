//go:build linux

package os_container

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

// procReadOnly lists the parts of /proc that change the whole host. A PID
// namespace hides other processes but not these.
var procReadOnly = []string{"/proc/bus", "/proc/fs", "/proc/irq", "/proc/sys", "/proc/sysrq-trigger"}

// procHidden lists the parts of /proc that show the host's memory, keys, timers
// or hardware.
var procHidden = []string{
	"/proc/acpi", "/proc/allocinfo", "/proc/asound", "/proc/interrupts", "/proc/kcore", "/proc/keys",
	"/proc/kpagecgroup", "/proc/kpagecount", "/proc/kpageflags", "/proc/latency_stats", "/proc/pagetypeinfo",
	"/proc/sched_debug", "/proc/scsi", "/proc/slabinfo", "/proc/timer_list", "/proc/timer_stats", "/proc/vmallocinfo",
}

// mountProc mounts the processes of the PID namespace pids at /proc of this
// thread's root, creating the directory when it is missing. The container's root
// user is the host's, so the host's controls are read-only and its state is
// hidden, its files behind null, a detached mount of the host's null device. It
// needs Linux 6.17, the first that mounts the processes of another namespace.
func mountProc(pids, null int) error {
	// Make the mount.
	fs, err := unix.Fsopen("proc", unix.FSOPEN_CLOEXEC)
	if err != nil {
		return os.NewSyscallError("open proc", err)
	}
	defer func() { _ = unix.Close(fs) }()
	if err := unix.FsconfigSetFd(fs, "pidns", pids); err != nil {
		return os.NewSyscallError("choose the processes of proc", err)
	}
	if err := unix.FsconfigCreate(fs); err != nil {
		return os.NewSyscallError("create proc", err)
	}
	mount, err := unix.Fsmount(fs, unix.FSMOUNT_CLOEXEC, unix.MOUNT_ATTR_NOSUID|unix.MOUNT_ATTR_NODEV|unix.MOUNT_ATTR_NOEXEC)
	if err != nil {
		return os.NewSyscallError("mount proc", err)
	}
	defer func() { _ = unix.Close(mount) }()

	// Attach it and close the way to the host.
	at, err := openRootTarget("/", "/proc", true)
	if err != nil {
		return err
	}
	defer at.close()
	if err := unix.MoveMount(mount, "", at.fd, "", unix.MOVE_MOUNT_F_EMPTY_PATH|unix.MOVE_MOUNT_T_EMPTY_PATH); err != nil {
		return &os.PathError{Op: "attach mount", Path: "/proc", Err: err}
	}
	return protectProc(null)
}

// protectProc makes the host's controls read-only and hides its state, with the
// detached mount null over each file.
func protectProc(null int) error {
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

	// Cover the rest with an empty directory or file. The first file takes null
	// itself, and the others bind that one.
	covered := ""
	for _, name := range procHidden {
		info, err := os.Lstat(name)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err == nil && info.IsDir() {
			err = unix.Mount("tmpfs", name, "tmpfs", unix.MS_RDONLY|flags, "size=0")
		} else if err == nil && covered == "" {
			err = unix.MoveMount(null, "", unix.AT_FDCWD, name, unix.MOVE_MOUNT_F_EMPTY_PATH)
			covered = name
		} else if err == nil {
			err = unix.Mount(covered, name, "", unix.MS_BIND, "")
		}
		if err != nil {
			return &os.PathError{Op: "hide", Path: name, Err: err}
		}
	}
	return nil
}
