package link_holdopen_controller

import (
	"context"

	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/s4wave/spacewave/net/link"
)

// handleEstablishLink handles an EstablishLink directive.
func (c *Controller) handleEstablishLink(
	ctx context.Context,
	di directive.Instance,
	d link.EstablishLinkWithPeer,
) {
	// Register a value handler for the target peer.
	handler := newEstablishLinkHandler(ctx, c, c.le, di, d.EstablishLinkTargetPeerId())

	// Retain the directive reference until controller close.
	ref := di.AddReference(ctx, handler, true)
	if ref == nil {
		return
	}

	// Store the reference for cleanup, unless the directive was disposed
	// meanwhile.
	handler.mtx.Lock()
	defer handler.mtx.Unlock()
	if handler.disposed {
		return
	}
	handler.ref = ref
	c.mtx.Lock()
	defer c.mtx.Unlock()
	if c.cleanupRefs == nil {
		c.cleanupRefs = make(map[directive.Reference]struct{})
	}
	c.cleanupRefs[ref] = struct{}{}
}
