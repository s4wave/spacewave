package host

import (
	"context"
	"io"
	"sync/atomic"

	"github.com/aperturerobotics/starpc/srpc"
	"github.com/libp2p/go-yamux/v5"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_rpc "github.com/s4wave/spacewave/db/unixfs/rpc"
	unixfs_rpc_server "github.com/s4wave/spacewave/db/unixfs/rpc/server"
	"github.com/s4wave/spacewave/os/guestbridge"
)

// ErrMountEnded is returned by Mount.Err when the guest or the connection ended
// a mount without giving a reason.
var ErrMountEnded = errors.New("guestbridge: guest mount ended")

// ErrMountRefused is returned when the guest reports that it cannot make a mount.
var ErrMountRefused = errors.New("guestbridge: guest refused mount")

// Mount is one guest mount whose tree this process serves.
type Mount struct {
	// cancel ends the Mount RPC, which makes the guest unmount.
	cancel context.CancelFunc
	// done closes once the tree is no longer served.
	done chan struct{}
	// err is why the mount ended, read only after done closes.
	err error
}

// MountUnixFS mounts cursor at target inside the guest and serves it until the
// mount is closed or the connection ends. It returns once the guest can read
// the tree, or with the reason it cannot. The guest sees only this tree and gets
// no path or credential of this host. A readOnly tree is enforced here as well,
// so a guest that remounts it writable still cannot write. The caller owns
// cursor and must keep it until Done closes.
func (c *Client) MountUnixFS(ctx context.Context, target string, cursor unixfs.FSCursor, readOnly bool) (*Mount, error) {
	// Check the request before the guest sees it.
	if cursor == nil {
		return nil, errors.New("guestbridge: mount cursor is required")
	}
	if err := guestbridge.CheckMountTarget(target); err != nil {
		return nil, err
	}

	// Open the RPC on its own lifetime, so ctx bounds only the setup.
	mountCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	stream, err := c.rpc.Mount(mountCtx)
	if err != nil {
		cancel()
		return nil, errors.Wrap(err, "guestbridge: open mount stream")
	}
	if err := stream.Send(&guestbridge.MountFrame{
		Kind: guestbridge.MountFrameKind_MOUNT_FRAME_KIND_OPEN,
		Open: &guestbridge.MountOpen{Target: target, ReadOnly: readOnly},
	}); err != nil {
		cancel()
		return nil, errors.Wrap(err, "guestbridge: send mount open frame")
	}

	// Take the guest's answer from the frames between the connection's data.
	ready := make(chan struct{}, 1)
	var guestErr atomic.Pointer[string]
	conn := guestbridge.NewMountConn(stream, func(frame *guestbridge.MountFrame) {
		switch frame.GetKind() {
		case guestbridge.MountFrameKind_MOUNT_FRAME_KIND_READY:
			select {
			case ready <- struct{}{}:
			default:
			}
		case guestbridge.MountFrameKind_MOUNT_FRAME_KIND_ERROR:
			msg := frame.GetErrorMessage()
			guestErr.CompareAndSwap(nil, &msg)
			cancel()
		}
	})

	// Serve the tree on the connection the guest opens back through the stream.
	newService := unixfs_rpc_server.NewFSCursorService
	if readOnly {
		newService = unixfs_rpc_server.NewReadOnlyFSCursorService
	}
	service := newService(cursor)
	mux, mc, err := openMountConn(mountCtx, conn, service, nil)
	if err != nil {
		cancel()
		return nil, err
	}

	// End the mount when either side ends the connection.
	m := &Mount{cancel: cancel, done: make(chan struct{})}
	go func() {
		// Answer the guest until the connection ends, then release it.
		defer close(m.done)
		_ = srpc.NewServer(mux).AcceptMuxedConn(mountCtx, mc)
		cancel()
		_ = mc.Close()
		_ = conn.Close()
		service.Release(false)

		// Record the guest's reason when it gave one.
		m.err = ErrMountEnded
		if msg := guestErr.Load(); msg != nil {
			m.err = errors.Wrap(ErrMountRefused, *msg)
		}
	}()

	// Wait for the guest to mount the tree, and take it down if it cannot.
	select {
	case <-ready:
		return m, nil
	case <-m.done:
		return nil, errors.Wrapf(m.err, "guestbridge: mount %s", target)
	case <-ctx.Done():
		m.Close()
		return nil, errors.Wrapf(ctx.Err(), "guestbridge: mount %s", target)
	}
}

// cursorService is a tree service that ends with its connection.
type cursorService interface {
	unixfs_rpc.SRPCFSCursorServiceServer
	// Release drops every client, and the root cursor too when releaseRoot is set.
	Release(releaseRoot bool)
}

// openMountConn opens the connection on which the guest calls service. A nil conf
// uses the defaults. When it fails, it releases service but not its root cursor.
func openMountConn(ctx context.Context, conn io.ReadWriteCloser, service cursorService, conf *yamux.Config) (srpc.Mux, srpc.MuxedConn, error) {
	// Register the only service the guest can call.
	mux := srpc.NewMux()
	if err := unixfs_rpc.SRPCRegisterFSCursorService(mux, service); err != nil {
		service.Release(false)
		return nil, nil, err
	}

	// Accept the guest's calls on conn.
	mc, err := srpc.NewMuxedConnWithRwc(ctx, conn, false, conf)
	if err != nil {
		service.Release(false)
		return nil, nil, errors.Wrap(err, "guestbridge: open mount connection")
	}
	return mux, mc, nil
}

// MountTmpfs mounts an empty in-memory filesystem at target inside the guest. It
// lasts until the guest stops.
func (c *Client) MountTmpfs(ctx context.Context, target string, readOnly bool) error {
	// Send the request on a stream that ends with this call.
	if err := guestbridge.CheckMountTarget(target); err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stream, err := c.rpc.Mount(ctx)
	if err != nil {
		return errors.Wrap(err, "guestbridge: open mount stream")
	}
	if err := stream.Send(&guestbridge.MountFrame{
		Kind: guestbridge.MountFrameKind_MOUNT_FRAME_KIND_OPEN,
		Open: &guestbridge.MountOpen{Target: target, ReadOnly: readOnly, Tmpfs: true},
	}); err != nil {
		return errors.Wrap(err, "guestbridge: send mount open frame")
	}

	// Wait for the guest to confirm the mount.
	frame, err := stream.Recv()
	if err != nil {
		return errors.Wrapf(err, "guestbridge: mount %s", target)
	}
	if frame.GetKind() != guestbridge.MountFrameKind_MOUNT_FRAME_KIND_READY {
		return errors.Wrapf(ErrMountRefused, "%s: %s", target, frame.GetErrorMessage())
	}
	return nil
}

// Done closes once the guest mount has ended and its tree is no longer served.
func (m *Mount) Done() <-chan struct{} {
	return m.done
}

// Err returns why the mount ended. It is nil until Done closes.
func (m *Mount) Err() error {
	select {
	case <-m.done:
		return m.err
	default:
		return nil
	}
}

// Close ends the mount and waits until its tree is no longer served.
func (m *Mount) Close() {
	m.cancel()
	<-m.done
}
