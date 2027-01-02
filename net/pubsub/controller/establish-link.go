package pubsub_controller

import (
	"context"

	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/s4wave/spacewave/net/link"
	"github.com/s4wave/spacewave/net/pubsub"
)

// establishLinkHandler handles EstablishLink values.
type establishLinkHandler struct {
	// c is the controller.
	c *Controller
	// ref is the reference, nil until it is added. Guarded by c.bcast.
	ref directive.Reference
	// disposed is set once the directive is disposed. Guarded by c.bcast.
	disposed bool
}

// newEstablishLinkHandler constructs a new establishLinkHandler.
func newEstablishLinkHandler(c *Controller) *establishLinkHandler {
	return &establishLinkHandler{
		c: c,
	}
}

// handleEstablishLink handles an EstablishLink directive.
func (c *Controller) handleEstablishLink(ctx context.Context, di directive.Instance) {
	// Watch the directive's links without keeping the directive alive.
	handler := newEstablishLinkHandler(c)
	ref := di.AddReference(ctx, handler, true)
	if ref == nil {
		return
	}

	// Keep the reference until the controller closes or the directive is
	// disposed, which may already have happened.
	c.bcast.HoldLock(func(broadcast func(), getWaitCh func() <-chan struct{}) {
		if handler.disposed {
			return
		}
		handler.ref = ref
		if c.cleanupRefs == nil {
			c.cleanupRefs = make(map[directive.Reference]struct{})
		}
		c.cleanupRefs[ref] = struct{}{}
	})
}

// HandleValueAdded is called when a value is added to the directive.
func (e *establishLinkHandler) HandleValueAdded(inst directive.Instance, val directive.AttachedValue) {
	// Require the added directive value to identify a mounted link.
	vl, ok := val.GetValue().(link.MountedLink)
	if !ok {
		e.c.le.Warn("EstablishLink value was not a Link")
		return
	}

	// A loopback link pairs no two peers, so pubsub opens no session on it.
	if link.IsLoopback(vl) {
		return
	}
	e.c.le.Debugf("got link with uuid %v", vl.GetLinkUUID())

	// Attempt to open the stream.
	e.c.bcast.HoldLock(func(broadcast func(), getWaitCh func() <-chan struct{}) {
		e.c.incLinks = append(e.c.incLinks, vl)
		broadcast()
	})
}

// HandleValueRemoved is called when a value is removed from the directive.
func (e *establishLinkHandler) HandleValueRemoved(inst directive.Instance, val directive.AttachedValue) {
	// Require the removed directive value to identify a mounted link.
	vl, ok := val.GetValue().(link.MountedLink)
	if !ok {
		return
	}

	// Remove the pending mounted link and cancel any active stream tracker.
	e.c.le.Debugf("lost link with uuid %v", vl.GetLinkUUID())
	tpl := pubsub.NewPeerLinkTuple(vl)
	e.c.bcast.HoldLock(func(broadcast func(), getWaitCh func() <-chan struct{}) {
		for i, l := range e.c.incLinks {
			if l == vl {
				e.c.incLinks[i] = e.c.incLinks[len(e.c.incLinks)-1]
				e.c.incLinks[len(e.c.incLinks)-1] = nil
				e.c.incLinks = e.c.incLinks[:len(e.c.incLinks)-1]
				break
			}
		}
		if v, ok := e.c.links[tpl]; ok {
			v.ctxCancel()
		}
	})
}

// HandleInstanceDisposed is called when a directive instance is disposed.
// Disposal will occur if Close() is called on the directive instance.
func (e *establishLinkHandler) HandleInstanceDisposed(inst directive.Instance) {
	e.c.bcast.HoldLock(func(broadcast func(), getWaitCh func() <-chan struct{}) {
		e.disposed = true
		delete(e.c.cleanupRefs, e.ref)
		e.ref = nil
	})
}

// _ is a type assertion
var _ directive.ReferenceHandler = (*establishLinkHandler)(nil)
