//go:build linux

package os_container

import (
	"errors"
	"os"
	"strconv"

	"golang.org/x/sys/unix"
)

// heldMount is an attached mount held by an open file. The workload can rename
// the directories above a mount, so its path may not lead to it later.
type heldMount struct {
	// target is the path the mount was attached at.
	target string
	// fd is an O_PATH file of the mount's root.
	fd int
}

// newMount returns a new detached mount of the file system type name with the
// given options and MOUNT_ATTR flags. An option without a value is a flag. The
// caller closes it, which unmounts it unless it was attached.
func newMount(name string, attrs int, options ...[2]string) (int, error) {
	// Configure the file system.
	fs, err := unix.Fsopen(name, unix.FSOPEN_CLOEXEC)
	if err != nil {
		return -1, &os.PathError{Op: "open file system", Path: name, Err: err}
	}
	defer func() { _ = unix.Close(fs) }()
	if attrs&unix.MOUNT_ATTR_RDONLY != 0 {
		options = append(options, [2]string{"ro"})
	}
	for _, option := range options {
		if option[1] == "" {
			err = unix.FsconfigSetFlag(fs, option[0])
		} else {
			err = unix.FsconfigSetString(fs, option[0], option[1])
		}
		if err != nil {
			return -1, &os.PathError{Op: "set " + option[0] + " of", Path: name, Err: err}
		}
	}

	// Create it and its mount.
	if err := unix.FsconfigCreate(fs); err != nil {
		return -1, &os.PathError{Op: "create", Path: name, Err: err}
	}
	fd, err := unix.Fsmount(fs, unix.FSMOUNT_CLOEXEC, attrs)
	if err != nil {
		return -1, &os.PathError{Op: "mount", Path: name, Err: err}
	}
	return fd, nil
}

// attachMount attaches the detached mount fd to the opened mountpoint at and
// takes ownership of fd. No step names a path, so a change of the content below
// the root cannot move the mount.
func attachMount(fd int, at *rootTarget) (*heldMount, error) {
	if err := unix.MoveMount(fd, "", at.fd, "", unix.MOVE_MOUNT_F_EMPTY_PATH|unix.MOVE_MOUNT_T_EMPTY_PATH); err != nil {
		_ = unix.Close(fd)
		return nil, &os.PathError{Op: "attach mount", Path: at.path, Err: err}
	}
	return &heldMount{target: at.path, fd: fd}, nil
}

// path names the root of the mount for this thread.
func (m *heldMount) path() string { return "/proc/thread-self/fd/" + strconv.Itoa(m.fd) }

// sync stores what was written through the mount and returns the first error of
// a write since the mount was last synced.
func (m *heldMount) sync() error {
	// Open the root for real, since fd allows no more than naming it.
	dir, err := unix.Openat(m.fd, ".", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return &os.PathError{Op: "open", Path: m.target, Err: err}
	}
	defer func() { _ = unix.Close(dir) }()
	return os.NewSyscallError("syncfs", unix.Syncfs(dir))
}

// unmount detaches the mount wherever it is now and closes fd. The file system
// ends when nothing uses it any more.
func (m *heldMount) unmount() error {
	// A mount the kernel already detached is not one of this namespace.
	err := unix.Unmount(m.path(), unix.MNT_DETACH)
	if errors.Is(err, unix.EINVAL) {
		err = nil
	}
	_ = unix.Close(m.fd)
	return os.NewSyscallError("umount", err)
}
