package guest

import (
	"context"
	stderrors "errors"

	"github.com/aperturerobotics/starpc/srpc"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_rpc "github.com/s4wave/spacewave/db/unixfs/rpc"
	unixfs_rpc_client "github.com/s4wave/spacewave/db/unixfs/rpc/client"
	"github.com/s4wave/spacewave/os/guestbridge"
)

// Mounter makes the guest's filesystem mounts.
type Mounter interface {
	// MountUnixFS mounts root at target, creating target when it is missing.
	MountUnixFS(ctx context.Context, target string, root *unixfs.FSHandle, readOnly bool) (Mounted, error)
	// MountTmpfs mounts an empty in-memory filesystem at target, creating target
	// when it is missing.
	MountTmpfs(target string, readOnly bool) error
}

// Mounted is one live UnixFS mount.
type Mounted interface {
	// Done closes when the mount stops answering the kernel.
	Done() <-chan struct{}
	// Unmount detaches the mount, even while a guest process uses it, and waits
	// for its server to stop.
	Unmount() error
}

// activeMount is the current mount at one target.
type activeMount struct {
	// cancel ends the mount.
	cancel context.CancelFunc
	// done closes once the target is unmounted.
	done chan struct{}
}

// SetMounter replaces the platform's mounter. Nil refuses every mount. Call it
// before serving.
func (s *Server) SetMounter(mounter Mounter) {
	s.mounter = mounter
}

// Mount mounts the tree the host serves on this stream, and unmounts it when the
// stream ends. A guest restored from a checkpoint still holds the mounts of the
// host that took it. Their streams are dead, so a new mount at the same target
// replaces the old one.
func (s *Server) Mount(stream guestbridge.SRPCGuestBridgeService_MountStream) error {
	// Receive the request and refuse a target the guest cannot mount at.
	first, err := stream.Recv()
	if err != nil {
		return errors.Wrap(err, "guestbridge: receive mount open frame")
	}
	var guestErr error
	open := first.GetOpen()
	conn := guestbridge.NewMountConn(stream, func(*guestbridge.MountFrame) {})
	if first.GetKind() != guestbridge.MountFrameKind_MOUNT_FRAME_KIND_OPEN {
		guestErr = errors.New("guestbridge: first mount frame must be OPEN")
	} else if err := guestbridge.CheckMountTarget(open.GetTarget()); err != nil {
		guestErr = err
	} else if s.mounter == nil {
		guestErr = errors.New("guestbridge: this guest cannot mount filesystems")
	}
	if guestErr != nil {
		return refuseMount(conn, guestErr)
	}

	// Make the mount, and hold a tree until the stream ends.
	if !open.GetTmpfs() {
		return s.serveMount(stream.Context(), conn, open)
	}
	if err := s.mounter.MountTmpfs(open.GetTarget(), open.GetReadOnly()); err != nil {
		return refuseMount(conn, err)
	}
	return conn.SendControl(&guestbridge.MountFrame{Kind: guestbridge.MountFrameKind_MOUNT_FRAME_KIND_READY})
}

// refuseMount tells the host why the mount failed or stopped.
func refuseMount(conn *guestbridge.MountConn, err error) error {
	return conn.SendControl(&guestbridge.MountFrame{
		Kind:         guestbridge.MountFrameKind_MOUNT_FRAME_KIND_ERROR,
		ErrorMessage: err.Error(),
	})
}

// serveMount mounts the tree served over conn at open's target and blocks until
// the host ends the stream or the mount stops.
func (s *Server) serveMount(ctx context.Context, conn *guestbridge.MountConn, open *guestbridge.MountOpen) error {
	// Take the target over from any earlier mount.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	release, err := s.claimTarget(ctx, open.GetTarget(), cancel)
	if err != nil {
		return refuseMount(conn, err)
	}
	defer release()

	// Open the connection that carries the tree. Closing it ends the RPC.
	mc, err := srpc.NewMuxedConnWithRwc(ctx, conn, true, nil)
	if err != nil {
		return refuseMount(conn, errors.Wrap(err, "guestbridge: open mount connection"))
	}
	defer mc.Close()

	// Report a failure before the connection closes.
	if err := s.mountTree(ctx, conn, mc, open); err != nil {
		return refuseMount(conn, err)
	}
	return nil
}

// mountTree mounts the tree that mc serves until ctx or mc ends. It returns nil
// when the host ended the mount.
func (s *Server) mountTree(ctx context.Context, conn *guestbridge.MountConn, mc srpc.MuxedConn, open *guestbridge.MountOpen) error {
	// Require a directory before mounting the tree.
	client := unixfs_rpc.NewSRPCFSCursorServiceClient(srpc.NewClientWithMuxedConn(mc))
	root, err := unixfs_rpc_client.BuildFSHandle(ctx, client)
	if err != nil {
		return errors.Wrap(err, "guestbridge: open mount tree")
	}
	defer root.Release()
	nodeType, err := root.GetNodeType(ctx)
	if err != nil {
		return errors.Wrap(err, "guestbridge: read mount tree")
	}
	if !nodeType.GetIsDirectory() {
		return errors.New("guestbridge: mount tree is not a directory")
	}

	// Mount the tree, then tell the host the guest can read it.
	mounted, err := s.mounter.MountUnixFS(ctx, open.GetTarget(), root, open.GetReadOnly())
	if err != nil {
		return errors.Wrapf(err, "guestbridge: mount %s", open.GetTarget())
	}
	if err := conn.SendControl(&guestbridge.MountFrame{Kind: guestbridge.MountFrameKind_MOUNT_FRAME_KIND_READY}); err != nil {
		return stderrors.Join(err, mounted.Unmount())
	}

	// Watch for the end of the connection. The host opens no stream on it, so
	// accepting returns only when it closes.
	closed := make(chan struct{})
	go func() {
		defer close(closed)
		_, _ = mc.AcceptStream()
	}()

	// Unmount when the host or the connection ends the stream.
	select {
	case <-ctx.Done():
		_ = mounted.Unmount()
		return nil
	case <-closed:
		_ = mounted.Unmount()
		return nil
	case <-mounted.Done():
		return stderrors.Join(errors.New("guestbridge: mount stopped: "+open.GetTarget()), mounted.Unmount())
	}
}

// claimTarget makes the caller the only mount at target. It ends the mount that
// held target and waits until that one is unmounted. release gives target up.
func (s *Server) claimTarget(ctx context.Context, target string, cancel context.CancelFunc) (release func(), err error) {
	// Replace the current holder, one at a time.
	claim := &activeMount{cancel: cancel, done: make(chan struct{})}
	for {
		s.mountMtx.Lock()
		held := s.mounts[target]
		if held == nil {
			s.mounts[target] = claim
			s.mountMtx.Unlock()
			break
		}
		s.mountMtx.Unlock()
		held.cancel()
		select {
		case <-held.done:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}

	// Give the target up before waking the next claimant.
	return func() {
		s.mountMtx.Lock()
		delete(s.mounts, target)
		s.mountMtx.Unlock()
		close(claim.done)
	}, nil
}
