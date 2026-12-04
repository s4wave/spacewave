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
	// Watch the peer's live links for as long as the stream needs its link.
	w, ref, err := newBestLinkWatch(ctx, b, localPeerID, remotePeerID)
	if err != nil {
		return nil, func() {}, err
	}

	// Open on the highest-ranked live link. A link that closed before the
	// controller withdrew it is skipped for the next live link, or for the
	// one the held directive dials next.
	var closed map[uint64]struct{}
	for {
		mlnk, err := w.wait(ctx, closed)
		if err != nil {
			ref.Release()
			return nil, func() {}, err
		}
		mstrm, err := mlnk.OpenMountedStream(ctx, protocolID, openOpts)
		if err == nil {
			return mstrm, ref.Release, nil
		}
		if !errors.Is(err, ErrLinkClosed) {
			ref.Release()
			return nil, func() {}, err
		}
		if closed == nil {
			closed = make(map[uint64]struct{}, 1)
		}
		closed[mlnk.GetLinkUUID()] = struct{}{}
	}
}
