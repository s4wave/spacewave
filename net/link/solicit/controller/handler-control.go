package link_solicit_controller

import (
	"context"

	"github.com/s4wave/spacewave/net/link"
	stream_packet "github.com/s4wave/spacewave/net/stream/packet"
)

// controlStreamMountedHandler implements MountedStreamHandler for control streams.
type controlStreamMountedHandler struct {
	c *Controller
}

// HandleMountedStream handles an incoming control stream.
func (h *controlStreamMountedHandler) HandleMountedStream(
	ctx context.Context,
	ms link.MountedStream,
) error {
	// Identify the link carrying the mounted control stream.
	lnk := ms.GetLink()
	uuid := lnk.GetLinkUUID()

	// Find the controller's tracked state for the control stream's link.
	var ls *linkState
	h.c.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		ls = h.c.links[uuid]
	})

	// Track the mounted link when its establishment watcher has not added it.
	if ls == nil {
		// The EstablishLinkWithPeer watcher has not yet tracked the link.
		// Add the link now from the mounted stream's link info. The stream's
		// context ends with the link, so it drops this registration then,
		// whether or not the watcher ever adds and removes its own.
		h.c.addLink(lnk)
		context.AfterFunc(ctx, func() { h.c.removeLink(uuid) })

		// Retrieve the newly tracked link state before starting its control session.
		h.c.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
			ls = h.c.links[uuid]
		})
		if ls == nil {
			return nil
		}
	}

	// Start the packet session that exchanges control messages on the link.
	sess := stream_packet.NewSession(
		ms.GetStream(),
		maxExchangeMessageSize(h.c.maxHashes),
	)
	go h.c.runControlStream(ctx, ls, sess)
	return nil
}

// _ is a type assertion
var _ link.MountedStreamHandler = (*controlStreamMountedHandler)(nil)
