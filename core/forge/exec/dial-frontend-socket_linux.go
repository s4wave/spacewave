//go:build linux

package space_exec

import (
	"context"
	"net"
	"os"
	"strconv"

	"github.com/pkg/errors"
	"golang.org/x/sys/unix"
)

// dialSandboxFrontendSocket connects to the per-build frontend Unix domain
// socket at socketPath without following any symlink along the path. Because
// untrusted sandbox code writes inside /run/spacewave, this opens the inode
// with O_PATH|O_NOFOLLOW and RESOLVE_NO_SYMLINKS, verifies S_IFSOCK, and dials
// /proc/self/fd/<fd> so the workload cannot redirect the Worker to another host
// socket.
func dialSandboxFrontendSocket(ctx context.Context, socketPath string) (net.Conn, error) {
	// Open the socket inode directly without following any symlinks.
	sockFD, err := unix.Openat2(unix.AT_FDCWD, socketPath, &unix.OpenHow{
		Flags:   unix.O_PATH | unix.O_NOFOLLOW | unix.O_CLOEXEC,
		Resolve: unix.RESOLVE_NO_SYMLINKS,
	})
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: socketPath, Err: err}
	}
	defer func() { _ = unix.Close(sockFD) }()

	// Refuse any non-socket file (including a symlink or plain file).
	var st unix.Stat_t
	if err := unix.Fstat(sockFD, &st); err != nil {
		return nil, &os.PathError{Op: "stat", Path: socketPath, Err: err}
	}
	if st.Mode&unix.S_IFMT != unix.S_IFSOCK {
		return nil, errors.Errorf("sandbox frontend: %s is not a socket", socketPath)
	}

	// Connect through the verified file descriptor rather than re-resolving the path.
	var dialer net.Dialer
	return dialer.DialContext(ctx, "unix", "/proc/self/fd/"+strconv.Itoa(sockFD))
}
