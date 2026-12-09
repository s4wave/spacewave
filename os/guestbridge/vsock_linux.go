//go:build linux

package guestbridge

import (
	"context"
	"net"
	"os"
	"strconv"

	"github.com/pkg/errors"
	"golang.org/x/sys/unix"
)

// dialVsock connects to a Linux AF_VSOCK endpoint identified by cid and port.
func dialVsock(ctx context.Context, cid, port uint32) (net.Conn, error) {
	// Check context cancellation before opening the vsock socket.
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	fd, err := unix.Socket(unix.AF_VSOCK, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return nil, errors.Wrap(err, "guestbridge: open AF_VSOCK socket")
	}

	// Connect to the guest CID and port, closing the descriptor on failure.
	sa := &unix.SockaddrVM{
		CID:  cid,
		Port: port,
	}
	if err := unix.Connect(fd, sa); err != nil {
		_ = unix.Close(fd)
		return nil, errors.Wrapf(err, "guestbridge: connect vsock %d:%d", cid, port)
	}

	// Wrap the connected descriptor as a standard net.Conn.
	f := os.NewFile(uintptr(fd), "vsock:"+strconv.FormatUint(uint64(cid), 10)+":"+strconv.FormatUint(uint64(port), 10))
	conn, err := net.FileConn(f)
	_ = f.Close()
	if err != nil {
		return nil, errors.Wrap(err, "guestbridge: wrap vsock net.Conn")
	}
	return conn, nil
}

// listenVsock binds and listens on a Linux AF_VSOCK socket for cid and port.
// Passing cid == 0 binds VMADDR_CID_ANY.
func listenVsock(cid, port uint32) (net.Listener, error) {
	// Open a close-on-exec AF_VSOCK stream socket.
	fd, err := unix.Socket(unix.AF_VSOCK, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return nil, errors.Wrap(err, "guestbridge: open AF_VSOCK listener socket")
	}
	bindCID := cid
	if bindCID == 0 {
		bindCID = unix.VMADDR_CID_ANY
	}

	// Bind and begin listening for host connections.
	sa := &unix.SockaddrVM{
		CID:  bindCID,
		Port: port,
	}
	if err := unix.Bind(fd, sa); err != nil {
		_ = unix.Close(fd)
		return nil, errors.Wrapf(err, "guestbridge: bind vsock %d:%d", bindCID, port)
	}
	if err := unix.Listen(fd, 16); err != nil {
		_ = unix.Close(fd)
		return nil, errors.Wrapf(err, "guestbridge: listen vsock %d:%d", bindCID, port)
	}

	// Wrap the listening descriptor as a standard net.Listener.
	f := os.NewFile(uintptr(fd), "vsock-listen:"+strconv.FormatUint(uint64(port), 10))
	ln, err := net.FileListener(f)
	_ = f.Close()
	if err != nil {
		return nil, errors.Wrap(err, "guestbridge: wrap vsock net.Listener")
	}
	return ln, nil
}
