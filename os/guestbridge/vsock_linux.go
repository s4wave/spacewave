//go:build linux

package guestbridge

import (
	"context"
	"net"
	"os"
	"strconv"
	"syscall"
	"time"

	"github.com/pkg/errors"
	"golang.org/x/sys/unix"
)

// vsockAddr implements net.Addr for Linux AF_VSOCK (CID, port) endpoints.
type vsockAddr struct {
	cid  uint32
	port uint32
}

// Network returns "vsock".
func (a vsockAddr) Network() string {
	return "vsock"
}

// String formats the endpoint as "vsock://<cid>:<port>".
func (a vsockAddr) String() string {
	return "vsock://" + strconv.FormatUint(uint64(a.cid), 10) + ":" + strconv.FormatUint(uint64(a.port), 10)
}

// vsockConn wraps a non-blocking Linux AF_VSOCK descriptor registered with
// Go's runtime netpoller via *os.File. Go's stdlib net.FileConn rejects
// AF_VSOCK because getsockname only recognizes inet and unix families.
type vsockConn struct {
	f      *os.File
	local  vsockAddr
	remote vsockAddr
}

// Read reads bytes from the vsock stream.
func (c *vsockConn) Read(p []byte) (int, error) {
	return c.f.Read(p)
}

// Write writes bytes to the vsock stream.
func (c *vsockConn) Write(p []byte) (int, error) {
	return c.f.Write(p)
}

// Close closes the underlying vsock file descriptor.
func (c *vsockConn) Close() error {
	return c.f.Close()
}

// LocalAddr returns the local AF_VSOCK address.
func (c *vsockConn) LocalAddr() net.Addr {
	return c.local
}

// RemoteAddr returns the remote AF_VSOCK address.
func (c *vsockConn) RemoteAddr() net.Addr {
	return c.remote
}

// SetDeadline sets both read and write deadlines on the vsock descriptor.
func (c *vsockConn) SetDeadline(t time.Time) error {
	return c.f.SetDeadline(t)
}

// SetReadDeadline sets the read deadline on the vsock descriptor.
func (c *vsockConn) SetReadDeadline(t time.Time) error {
	return c.f.SetReadDeadline(t)
}

// SetWriteDeadline sets the write deadline on the vsock descriptor.
func (c *vsockConn) SetWriteDeadline(t time.Time) error {
	return c.f.SetWriteDeadline(t)
}

// vsockListener implements net.Listener over a non-blocking AF_VSOCK socket
// using Go's runtime netpoller so Accept unblocks immediately on Close.
type vsockListener struct {
	f    *os.File
	addr vsockAddr
}

// Accept waits for and returns the next incoming AF_VSOCK connection.
func (l *vsockListener) Accept() (net.Conn, error) {
	// Poll the listening descriptor via SyscallConn until Accept4 succeeds or fails.
	raw, err := l.f.SyscallConn()
	if err != nil {
		return nil, err
	}
	var (
		nfd       int
		peerSA    unix.Sockaddr
		acceptErr error
	)
	readErr := raw.Read(func(fd uintptr) bool {
		nfd, peerSA, acceptErr = unix.Accept4(int(fd), unix.SOCK_NONBLOCK|unix.SOCK_CLOEXEC)
		return acceptErr != syscall.EAGAIN && acceptErr != syscall.EWOULDBLOCK
	})
	if readErr != nil {
		return nil, readErr
	}
	if acceptErr != nil {
		return nil, acceptErr
	}

	// Wrap the accepted non-blocking descriptor as a netpoller-backed vsockConn.
	var remote vsockAddr
	if vm, ok := peerSA.(*unix.SockaddrVM); ok {
		remote = vsockAddr{cid: vm.CID, port: vm.Port}
	}
	return &vsockConn{
		f:      os.NewFile(uintptr(nfd), remote.String()),
		local:  l.addr,
		remote: remote,
	}, nil
}

// Close closes the listening AF_VSOCK descriptor and unblocks Accept.
func (l *vsockListener) Close() error {
	return l.f.Close()
}

// Addr returns the listener's bound AF_VSOCK address.
func (l *vsockListener) Addr() net.Addr {
	return l.addr
}

// dialVsock connects to a Linux AF_VSOCK endpoint identified by cid and port.
func dialVsock(ctx context.Context, cid, port uint32) (net.Conn, error) {
	// Check context cancellation and open a non-blocking AF_VSOCK stream socket.
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	fd, err := unix.Socket(unix.AF_VSOCK, unix.SOCK_STREAM|unix.SOCK_NONBLOCK|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return nil, errors.Wrap(err, "guestbridge: open AF_VSOCK socket")
	}

	// Start the non-blocking connect before registering with the netpoller so
	// epoll never captures a stale unconnected socket state.
	remote := vsockAddr{cid: cid, port: port}
	sa := &unix.SockaddrVM{
		CID:  cid,
		Port: port,
	}
	connErr := unix.Connect(fd, sa)
	if connErr != nil && !errors.Is(connErr, syscall.EINPROGRESS) {
		_ = unix.Close(fd)
		return nil, errors.Wrapf(connErr, "guestbridge: connect vsock %d:%d", cid, port)
	}

	// Wrap the connecting descriptor in an os.File and wait for handshake completion.
	f := os.NewFile(uintptr(fd), remote.String())
	if errors.Is(connErr, syscall.EINPROGRESS) {
		// Unblock the netpoller wait immediately if ctx cancels or expires.
		stopCancel := context.AfterFunc(ctx, func() {
			_ = f.SetWriteDeadline(time.Now())
		})
		if dl, ok := ctx.Deadline(); ok {
			_ = f.SetWriteDeadline(dl)
		}
		raw, rawErr := f.SyscallConn()
		if rawErr != nil {
			stopCancel()
			_ = f.Close()
			return nil, errors.Wrap(rawErr, "guestbridge: vsock syscall conn")
		}
		var connectErr error
		polled := false
		writeErr := raw.Write(func(u uintptr) bool {
			// Check SO_ERROR first so an early ECONNRESET/ETIMEDOUT returns
			// immediately instead of restarting connect on a closed vsock socket.
			soErr, optErr := unix.GetsockoptInt(int(u), unix.SOL_SOCKET, unix.SO_ERROR)
			if optErr != nil {
				connectErr = optErr
				return true
			}
			if soErr != 0 {
				connectErr = syscall.Errno(soErr)
				return true
			}
			if _, peerErr := unix.Getpeername(int(u)); peerErr == nil {
				return true
			} else if !errors.Is(peerErr, syscall.ENOTCONN) {
				connectErr = peerErr
				return true
			}
			if !polled {
				polled = true
				return false
			}
			connectErr = syscall.ECONNRESET
			return true
		})
		stopCancel()
		_ = f.SetWriteDeadline(time.Time{})
		if writeErr != nil {
			_ = f.Close()
			return nil, errors.Wrapf(writeErr, "guestbridge: connect vsock %d:%d", cid, port)
		}
		if connectErr != nil {
			_ = f.Close()
			return nil, errors.Wrapf(connectErr, "guestbridge: connect vsock %d:%d", cid, port)
		}
	}

	// Read the assigned local AF_VSOCK address when available and return the net.Conn.
	var local vsockAddr
	if lsa, err := unix.Getsockname(fd); err == nil {
		if vm, ok := lsa.(*unix.SockaddrVM); ok {
			local = vsockAddr{cid: vm.CID, port: vm.Port}
		}
	}
	return &vsockConn{
		f:      f,
		local:  local,
		remote: remote,
	}, nil
}

// listenVsock binds and listens on a Linux AF_VSOCK socket for cid and port.
// Passing cid == 0 binds VMADDR_CID_ANY.
func listenVsock(cid, port uint32) (net.Listener, error) {
	// Open a non-blocking close-on-exec AF_VSOCK stream socket.
	fd, err := unix.Socket(unix.AF_VSOCK, unix.SOCK_STREAM|unix.SOCK_NONBLOCK|unix.SOCK_CLOEXEC, 0)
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

	// Wrap the listening descriptor in a netpoller-backed vsockListener.
	addr := vsockAddr{cid: bindCID, port: port}
	return &vsockListener{
		f:    os.NewFile(uintptr(fd), addr.String()),
		addr: addr,
	}, nil
}
