//go:build linux

package sandbox_s4fsns

import (
	"context"
	"net"
	"os"
	"strconv"

	"github.com/pkg/errors"
	"golang.org/x/sys/unix"
)

// dialBridgeSocket connects to the Unix socket at path, which must contain no
// symlink. The workload may replace the socket at any time, so this opens it
// without following a link, checks that it is a socket, and connects to the
// opened file rather than to its name.
func dialBridgeSocket(ctx context.Context, path string) (net.Conn, error) {
	// Open the socket itself. A link in its place is opened as a link and refused
	// below, and a link in place of a directory fails here.
	sock, err := unix.Openat2(unix.AT_FDCWD, path, &unix.OpenHow{
		Flags:   unix.O_PATH | unix.O_NOFOLLOW | unix.O_CLOEXEC,
		Resolve: unix.RESOLVE_NO_SYMLINKS,
	})
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	defer func() { _ = unix.Close(sock) }()
	var st unix.Stat_t
	if err := unix.Fstat(sock, &st); err != nil {
		return nil, &os.PathError{Op: "stat", Path: path, Err: err}
	}
	if st.Mode&unix.S_IFMT != unix.S_IFSOCK {
		return nil, errors.Errorf("s4fs-ns: %s is not a socket", path)
	}

	// Connect through the open file.
	var d net.Dialer
	return d.DialContext(ctx, "unix", "/proc/self/fd/"+strconv.Itoa(sock))
}
