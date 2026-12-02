package link

import (
	"context"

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
	// Acquire the highest-ranked live peer link, or wait for the first one.
	mlnk, ref, err := bestLinkWait(ctx, b, localPeerID, remotePeerID)
	if err != nil {
		return nil, func() {}, err
	}

	// Open the mounted stream and release the link reference on failure.
	mstrm, err := mlnk.OpenMountedStream(ctx, protocolID, openOpts)
	if err != nil {
		ref.Release()
		return nil, func() {}, err
	}

	return mstrm, ref.Release, nil
}
