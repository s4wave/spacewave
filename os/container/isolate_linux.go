//go:build linux

package os_container

import (
	"errors"
	"os"
	"os/exec"
	"strconv"

	"golang.org/x/sys/unix"
)

// keptCapabilities lists what root keeps for managing the files, users and
// processes of the container. Without CAP_SYS_ADMIN and CAP_SYS_CHROOT it cannot
// change its mounts or its root.
var keptCapabilities = []uintptr{
	unix.CAP_AUDIT_WRITE, unix.CAP_CHOWN, unix.CAP_DAC_OVERRIDE, unix.CAP_FOWNER, unix.CAP_FSETID, unix.CAP_KILL,
	unix.CAP_NET_BIND_SERVICE, unix.CAP_NET_RAW, unix.CAP_SETFCAP, unix.CAP_SETGID, unix.CAP_SETPCAP, unix.CAP_SETUID,
}

// startIsolated starts cmd, which has namespaces of its own and a chroot, and
// finishes its isolation before its first instruction: the host's file system
// leaves its mount namespace, it gets a /proc, and its root user cannot have more
// than keptCapabilities unless privileged is set. No file of the container takes
// part in this, since the workload may have written it.
//
// It must run on the locked thread that owns the mounts, which gives up the
// right to pass on more capabilities.
func startIsolated(cmd *exec.Cmd, privileged bool) error {
	// Bound what the program can have, and start it stopped.
	if !privileged {
		if err := dropCapabilities(); err != nil {
			return err
		}
	}
	cmd.SysProcAttr.Ptrace = true
	if err := cmd.Start(); err != nil {
		return err
	}

	// Finish its root and let it run.
	pid := cmd.Process.Pid
	err := waitTraced(pid)
	if err == nil {
		err = finishRoot(pid)
	}
	if err == nil {
		err = os.NewSyscallError("ptrace detach", unix.PtraceDetach(pid))
	}
	if err != nil {
		_ = cmd.Process.Kill()
		return errors.Join(err, cmd.Wait())
	}
	return nil
}

// dropCapabilities removes every capability not in keptCapabilities from what
// this thread's children can have. The thread keeps its own.
func dropCapabilities() error {
	// Pass on none past the bounding set.
	if err := unix.Prctl(unix.PR_CAP_AMBIENT, unix.PR_CAP_AMBIENT_CLEAR_ALL, 0, 0, 0); err != nil {
		return os.NewSyscallError("clear ambient capabilities", err)
	}
	header := unix.CapUserHeader{Version: unix.LINUX_CAPABILITY_VERSION_3}
	var data [2]unix.CapUserData
	if err := unix.Capget(&header, &data[0]); err != nil {
		return os.NewSyscallError("capget", err)
	}
	data[0].Inheritable, data[1].Inheritable = 0, 0
	if err := unix.Capset(&header, &data[0]); err != nil {
		return os.NewSyscallError("capset", err)
	}

	// Shrink the bounding set. The kernel refuses the first number past its last
	// capability.
	kept := make(map[uintptr]struct{}, len(keptCapabilities))
	for _, capability := range keptCapabilities {
		kept[capability] = struct{}{}
	}
	for capability := uintptr(0); ; capability++ {
		if _, keep := kept[capability]; keep {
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

// waitTraced waits until the child pid, which asked to be traced, stops at its
// first instruction. It leaves the exit status of a child that ended to others.
func waitTraced(pid int) error {
	for {
		// Look at the child's next state without taking it.
		var info unix.Siginfo
		err := unix.Waitid(unix.P_PID, pid, &info, unix.WSTOPPED|unix.WEXITED|unix.WNOWAIT, nil)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil {
			return os.NewSyscallError("wait for the container to start", err)
		}
		const trapped = 4 // CLD_TRAPPED
		if info.Code != trapped {
			return errors.New("the container ended while it started")
		}
		return nil
	}
}

// finishRoot makes the root directory of the stopped process pid the root of its
// mount namespace and mounts its /proc.
func finishRoot(pid int) (err error) {
	// Open what the thread needs from both namespaces.
	proc := "/proc/" + strconv.Itoa(pid)
	paths := []string{proc + "/root", proc + "/ns/mnt", proc + "/ns/pid", "/", "/proc/thread-self/ns/mnt"}
	fds := make([]int, len(paths))
	for i, path := range paths {
		flags := unix.O_RDONLY | unix.O_CLOEXEC
		if i == 0 || i == 3 {
			flags = unix.O_PATH | unix.O_DIRECTORY | unix.O_CLOEXEC
		}
		if fds[i], err = unix.Open(path, flags, 0); err != nil {
			return &os.PathError{Op: "open", Path: path, Err: err}
		}
		defer unix.Close(fds[i]) //nolint:errcheck // nothing was written
	}
	root, mounts, pids, hostRoot, hostMounts := fds[0], fds[1], fds[2], fds[3], fds[4]

	// Take the host's null device, since the workload can choose what is at
	// /dev/null in the container.
	null, err := unix.OpenTree(unix.AT_FDCWD, "/dev/null", unix.OPEN_TREE_CLONE|unix.OPEN_TREE_CLOEXEC)
	if err != nil {
		return &os.PathError{Op: "clone mount", Path: "/dev/null", Err: err}
	}
	defer func() { _ = unix.Close(null) }()

	// Work in the container's mount namespace, and return to the thread's own.
	if err := unix.Setns(mounts, unix.CLONE_NEWNS); err != nil {
		return os.NewSyscallError("enter the container's mount namespace", err)
	}
	defer func() {
		back := unix.Setns(hostMounts, unix.CLONE_NEWNS)
		if back == nil {
			back = unix.Fchdir(hostRoot)
		}
		if back == nil {
			back = unix.Chroot(".")
		}
		err = errors.Join(err, os.NewSyscallError("leave the container's mount namespace", back))
	}()
	if err := pivotRoot(root); err != nil {
		return err
	}
	return mountProc(pids, null)
}

// pivotRoot makes the mounts at and below the open directory root the only ones of
// this thread's mount namespace. The thread's root and working directory become
// that root.
func pivotRoot(root int) error {
	// Exchange the roots. The old one ends up on top of the new one.
	old, err := unix.Open("/", unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return os.NewSyscallError("open the host's root", err)
	}
	defer func() { _ = unix.Close(old) }()
	if err := unix.Fchdir(root); err != nil {
		return os.NewSyscallError("enter the container's root", err)
	}
	err = unix.PivotRoot(".", ".")

	// A host that runs from its initramfs cannot exchange the first root. Cover it
	// instead. Only a process with rights over the mounts could uncover it.
	if errors.Is(err, unix.EINVAL) {
		if err := unix.Mount(".", "/", "", unix.MS_MOVE, ""); err != nil {
			return os.NewSyscallError("cover the host's root", err)
		}
		if err := unix.Chroot("."); err != nil {
			return os.NewSyscallError("enter the covering root", err)
		}
		return os.NewSyscallError("enter the covering root", unix.Chdir("/"))
	}
	if err != nil {
		return os.NewSyscallError("pivot root", err)
	}

	// Detach the old root with every host mount below it.
	if err := unix.Fchdir(old); err != nil {
		return os.NewSyscallError("enter the host's root", err)
	}
	if err := unix.Unmount(".", unix.MNT_DETACH); err != nil {
		return os.NewSyscallError("detach the host's root", err)
	}
	return os.NewSyscallError("enter the container's root", unix.Chdir("/"))
}
