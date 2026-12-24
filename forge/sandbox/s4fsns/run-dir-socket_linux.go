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

// dialRunDirSocket connects to GuestBridgeSocketName in runDir. The workload can
// replace that file at any time, so this opens it without following a link,
// checks that it is a socket, and connects to the opened file rather than to its
// name.
func dialRunDirSocket(ctx context.Context, runDir string) (net.Conn, error) {
	// Open the directory, which the host created and the workload cannot replace.
	dir, err := unix.Open(runDir, unix.O_PATH|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: runDir, Err: err}
	}
	defer func() { _ = unix.Close(dir) }()

	// Open the socket itself. A link is opened as a link and refused below.
	sock, err := unix.Openat2(dir, GuestBridgeSocketName, &unix.OpenHow{
		Flags:   unix.O_PATH | unix.O_NOFOLLOW | unix.O_CLOEXEC,
		Resolve: unix.RESOLVE_BENEATH,
	})
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: GuestBridgeSocketName, Err: err}
	}
	defer func() { _ = unix.Close(sock) }()
	var st unix.Stat_t
	if err := unix.Fstat(sock, &st); err != nil {
		return nil, &os.PathError{Op: "stat", Path: GuestBridgeSocketName, Err: err}
	}
	if st.Mode&unix.S_IFMT != unix.S_IFSOCK {
		return nil, errors.Errorf("s4fs-ns: %s is not a socket", GuestBridgeSocketName)
	}

	// Connect through the open file.
	var d net.Dialer
	return d.DialContext(ctx, "unix", "/proc/self/fd/"+strconv.Itoa(sock))
}
