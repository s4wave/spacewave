package link

import (
	"context"
	"errors"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/net/protocol"
	"github.com/s4wave/spacewave/net/stream"
)

// OpenStreamWithPeerEx executes a OpenStreamWithPeer directive, choosing the
// highest-ranked live link to the peer so a local or LAN link overrides a
// cloud or relayed one. Returns a release function for the reference to the
// link used for the stream.
func OpenStreamWithPeerEx(
	ctx context.Context,
	b bus.Bus,
	protocolID protocol.ID,
	localPeerID, remotePeerID peer.ID,
	transportID uint64,
	openOpts stream.OpenOpts,
) (MountedStream, func(), error) {
	// Hold the demand for the peer's link and watch its live links.
	w, endWatch, ref, err := newBestLinkWatch(ctx, b, localPeerID, remotePeerID)
	if err != nil {
		return nil, func() {}, err
	}

	// End the watch with the open. An open stream needs only the demand.
	mstrm, err := openOnBestLink(ctx, w, protocolID, openOpts)
	endWatch()
	if err != nil {
		ref.Release()
		return nil, func() {}, err
	}
	return mstrm, ref.Release, nil
}

// openOnBestLink opens a stream on the highest-ranked live link of w. A link
// that closed before the controller withdrew it is skipped for the next live
// link, or for the one the held directive dials next.
func openOnBestLink(
	ctx context.Context,
	w *bestLinkWatch,
	protocolID protocol.ID,
	openOpts stream.OpenOpts,
) (MountedStream, error) {
	var closed map[uint64]struct{}
	for {
		// Open on the best link that has not failed as closed.
		mlnk, err := w.wait(ctx, closed)
		if err != nil {
			return nil, err
		}
		mstrm, err := mlnk.OpenMountedStream(ctx, protocolID, openOpts)
		if err == nil {
			return mstrm, nil
		}
		if !errors.Is(err, ErrLinkClosed) {
			return nil, err
		}

		// Skip the closed link from now on.
		if closed == nil {
			closed = make(map[uint64]struct{}, 1)
		}
		closed[mlnk.GetLinkUUID()] = struct{}{}
	}
}
