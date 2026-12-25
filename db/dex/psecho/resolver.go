package psecho

import (
	"context"

	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/dex"
)

// lookupResolver resolves a LookupBlockFromNetwork directive via want-list.
type lookupResolver struct {
	c   *Controller
	ref *block.BlockRef
}

// resolveLookupBlockFromNetwork resolves a LookupBlockFromNetwork directive.
func (c *Controller) resolveLookupBlockFromNetwork(
	_ context.Context,
	_ directive.Instance,
	dir dex.LookupBlockFromNetwork,
) ([]directive.Resolver, error) {
	// Resolve a lookup that specifies a block.
	ref := dir.LookupBlockFromNetworkRef()
	if ref.GetEmpty() {
		return nil, nil
	}
	return directive.Resolvers(&lookupResolver{c: c, ref: ref}), nil
}

// Resolve asks peers for the block and emits it once one sends it. The block
// is served and not stored: a peer sends no references, and a stored block
// without them would hide its children from the collector.
func (r *lookupResolver) Resolve(ctx context.Context, handler directive.ResolverHandler) error {
	// Join the want for the block, adding it to the want list if new, and
	// leave it on return. The last waiter removes it.
	refStr := r.ref.MarshalString()
	var w *want
	r.c.bcast.HoldLock(func(bcast func(), _ func() <-chan struct{}) {
		w = r.c.wants[refStr]
		if w == nil {
			w = &want{ref: r.ref, received: make(chan struct{})}
			r.c.wants[refStr] = w
			bcast()
		}
		w.waiters++
	})
	defer r.c.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		w.waiters--
		if w.waiters == 0 {
			delete(r.c.wants, refStr)
		}
	})

	// Wait for a peer to send the block.
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-w.received:
		handler.AddValue(dex.NewLookupBlockFromNetworkValue(w.data, nil))
		return nil
	}
}

// _ is a type assertion
var _ directive.Resolver = (*lookupResolver)(nil)
