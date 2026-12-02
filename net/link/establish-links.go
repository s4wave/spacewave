package link

import (
	"context"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/aperturerobotics/util/broadcast"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/net/peer"
)

// ErrNoMountedLink reports an EstablishLinkWithPeer watch with no live link.
var ErrNoMountedLink = errors.New("no mounted link to peer")

// pickBestLink returns the highest-ranked live link, or nil when empty. The
// scan is O(L) over the peer's links with no allocation.
func pickBestLink(links []MountedLink) MountedLink {
	var best MountedLink
	var bestRank int
	for _, ml := range links {
		if rank := PathRank(GetPath(ml)); best == nil || rank > bestRank {
			best, bestRank = ml, rank
		}
	}
	return best
}

// bestLinkWatch tracks every MountedLink an EstablishLinkWithPeer directive
// resolves and reports the highest-ranked live link. Values arrive through
// directive callbacks, so the live set is exact and a removed link drops out
// at once.
type bestLinkWatch struct {
	// bcast guards links and err.
	bcast broadcast.Broadcast
	// links holds the live mounted links to the peer.
	links []MountedLink
	// err reports a released or failed watch.
	err error
}

// newBestLinkWatch attaches to the EstablishLinkWithPeer directive on b for
// remotePeerID and tracks its values until release.
func newBestLinkWatch(
	ctx context.Context,
	b bus.Bus,
	localPeerID, remotePeerID peer.ID,
) (*bestLinkWatch, directive.Reference, error) {
	// Start from an empty live set filled by the directive callbacks.
	w := &bestLinkWatch{}

	// Track each attached mounted link and its removal.
	di, ref, err := b.AddDirective(
		ctx,
		NewEstablishLinkWithPeer(localPeerID, remotePeerID),
		directive.NewCallbackHandler(
			func(v directive.AttachedValue) {
				if ml, ok := v.GetValue().(MountedLink); ok {
					w.track(ml)
				}
			},
			func(v directive.AttachedValue) {
				if ml, ok := v.GetValue().(MountedLink); ok {
					w.untrack(ml)
				}
			},
			nil,
		),
	)
	if err != nil {
		return nil, nil, err
	}

	// End the watch when the directive instance is disposed.
	di.AddDisposeCallback(func() {
		w.fail(ErrNoMountedLink)
	})

	// Report the resolver error an idle directive carries, matching the
	// error a one-off execution returns when no controller can resolve.
	di.AddIdleCallback(func(isIdle bool, errs []error) {
		if !isIdle {
			return
		}
		for _, err := range errs {
			if err != nil {
				w.fail(err)
				return
			}
		}
	})
	return w, ref, nil
}

// track adds an attached link to the live set.
func (w *bestLinkWatch) track(ml MountedLink) {
	w.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		for _, existing := range w.links {
			if existing == ml {
				return
			}
		}
		w.links = append(w.links, ml)
		broadcast()
	})
}

// untrack removes a detached link from the live set.
func (w *bestLinkWatch) untrack(ml MountedLink) {
	w.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		for i, existing := range w.links {
			if existing == ml {
				w.links = append(w.links[:i], w.links[i+1:]...)
				broadcast()
				return
			}
		}
	})
}

// fail ends the watch with err, waking every waiter.
func (w *bestLinkWatch) fail(err error) {
	w.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		if w.err == nil {
			w.err = err
			broadcast()
		}
	})
}

// snapshot returns the highest-ranked live link and the wait channel that
// closes when the set changes. It returns ErrNoMountedLink while no link is
// live and the terminal error after the watch ends.
func (w *bestLinkWatch) snapshot() (MountedLink, <-chan struct{}, error) {
	// Read the live set, its wait channel, and the watch error in one lock.
	var best MountedLink
	var waitCh <-chan struct{}
	var err error
	w.bcast.HoldLock(func(_ func(), getWaitCh func() <-chan struct{}) {
		best, waitCh, err = pickBestLink(w.links), getWaitCh(), w.err
	})
	return best, waitCh, err
}

// bestLinkWait returns the highest-ranked live link to the peer: the
// immediate snapshot when a link is already attached, or the first value that
// arrives. It returns the watch failure or the context error when no link
// arrives first.
func bestLinkWait(
	ctx context.Context,
	b bus.Bus,
	localPeerID, remotePeerID peer.ID,
) (MountedLink, directive.Reference, error) {
	// Attach the watch before reading its state.
	w, ref, err := newBestLinkWatch(ctx, b, localPeerID, remotePeerID)
	if err != nil {
		return nil, nil, err
	}

	// Read the live set and its wait channel in one lock.
	for {
		best, waitCh, err := w.snapshot()
		if best != nil {
			return best, ref, nil
		}
		if err != nil {
			ref.Release()
			return nil, nil, err
		}
		select {
		case <-ctx.Done():
			ref.Release()
			return nil, nil, context.Canceled
		case <-waitCh:
		}
	}
}
