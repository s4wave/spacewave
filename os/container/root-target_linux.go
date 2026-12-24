//go:build linux

package os_container

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

// rootTarget is a mountpoint resolved inside a container root. It names the
// inode through an open file, so content that changes afterwards cannot move
// the mount.
type rootTarget struct {
	// fd is an O_PATH file of the mountpoint, open until close.
	fd int
	// path is the mountpoint's host path without symbolic links.
	path string
}

// openRootTarget resolves target inside root, creating what is missing. The
// kernel resolves every symbolic link and ".." against root, as it will for the
// container, so target never names a host path outside root. The mountpoint is
// a directory when dir is set and a regular file otherwise. A dangling link in
// the path is refused.
func openRootTarget(root, target string, dir bool) (*rootTarget, error) {
	// Open the root all lookups stay in.
	rootFD, err := unix.Open(root, unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: root, Err: err}
	}
	defer func() { _ = unix.Close(rootFD) }()

	// Walk the components from the root, creating the missing ones.
	names := strings.Split(strings.Trim(filepath.Clean("/"+target), "/"), "/")
	parentFD := rootFD
	for i := range names {
		// Replace the parent with the next component.
		fd, err := openRootComponent(rootFD, parentFD, names[:i+1], dir || i != len(names)-1)
		if parentFD != rootFD {
			_ = unix.Close(parentFD)
		}
		if err != nil {
			return nil, &os.PathError{Op: "resolve in container root", Path: target, Err: err}
		}
		parentFD = fd
	}

	// Name the mountpoint by its resolved host path for the later unmount.
	out := &rootTarget{fd: parentFD}
	if out.path, err = os.Readlink(out.fdPath()); err != nil {
		out.close()
		return nil, err
	}
	return out, nil
}

// openRootComponent opens the path names inside rootFD, creating its last name
// in parentFD when it does not exist.
func openRootComponent(rootFD, parentFD int, names []string, dir bool) (int, error) {
	// Open the path when it exists.
	flags := uint64(unix.O_PATH | unix.O_CLOEXEC)
	if dir {
		flags |= unix.O_DIRECTORY
	}
	how := &unix.OpenHow{Flags: flags, Resolve: unix.RESOLVE_IN_ROOT | unix.RESOLVE_NO_MAGICLINKS}
	resolved := strings.Join(names, "/")
	fd, err := unix.Openat2(rootFD, resolved, how)
	if !errors.Is(err, unix.ENOENT) {
		return fd, err
	}

	// Create the last name without following a link there, then open it as
	// above. A dangling link already has the name and still fails to open.
	name := names[len(names)-1]
	if dir {
		err = unix.Mkdirat(parentFD, name, 0o755)
	} else {
		var file int
		file, err = unix.Openat(parentFD, name, unix.O_CREAT|unix.O_EXCL|unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o644)
		if err == nil {
			_ = unix.Close(file)
		}
	}
	if err != nil && !errors.Is(err, unix.EEXIST) {
		return -1, err
	}
	return unix.Openat2(rootFD, resolved, how)
}

// fdPath names the mountpoint for a mount call.
func (t *rootTarget) fdPath() string {
	return "/proc/thread-self/fd/" + strconv.Itoa(t.fd)
}

// close releases the open file. The mount made on it stays.
func (t *rootTarget) close() { _ = unix.Close(t.fd) }
