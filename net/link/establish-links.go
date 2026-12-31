package link

import (
	"context"
	"slices"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/aperturerobotics/util/broadcast"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/net/peer"
)

// ErrNoMountedLink reports an EstablishLinkWithPeer watch with no live link.
var ErrNoMountedLink = errors.New("no mounted link to peer")

// pickBestLink returns the highest-ranked link of links whose link UUID is not
// in skip, or nil when none remains. The scan is O(L) over the peer's links,
// with no allocation; skip may be nil.
func pickBestLink(links []MountedLink, skip map[uint64]struct{}) MountedLink {
	var best MountedLink
	var bestRank int
	for _, ml := range links {
		if _, skipped := skip[ml.GetLinkUUID()]; skipped {
			continue
		}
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
// remotePeerID and tracks its values. The returned reference holds the demand
// for the link. The returned function ends the watch by dropping its callbacks,
// and the caller runs it once it stops waiting: the directive searches its
// callbacks to remove one, so each callback left behind slows every other
// caller that shares the directive.
func newBestLinkWatch(
	ctx context.Context,
	b bus.Bus,
	localPeerID, remotePeerID peer.ID,
) (*bestLinkWatch, func(), directive.Reference, error) {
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
		return nil, nil, nil, err
	}

	// End the watch when the directive instance is disposed.
	relDispose := di.AddDisposeCallback(func() {
		w.fail(ErrNoMountedLink)
	})

	// Report the resolver error an idle directive carries, matching the
	// error a one-off execution returns when no controller can resolve.
	relIdle := di.AddIdleCallback(func(isIdle bool, errs []error) {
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

	// Leave the demand to the caller, which often holds it past the watch.
	return w, func() {
		relIdle()
		relDispose()
	}, ref, nil
}

// track adds an attached link to the live set.
func (w *bestLinkWatch) track(ml MountedLink) {
	w.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		if slices.Contains(w.links, ml) {
			return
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

// wait returns the highest-ranked live link whose UUID is not in skip: at
// once when one is attached, or the first that arrives. It returns the watch
// failure, such as ErrNoMountedLink after the directive ends, or the context
// error when no link arrives first.
func (w *bestLinkWatch) wait(ctx context.Context, skip map[uint64]struct{}) (MountedLink, error) {
	for {
		// Read the live set, its wait channel, and the watch error in one lock.
		var best MountedLink
		var waitCh <-chan struct{}
		var err error
		w.bcast.HoldLock(func(_ func(), getWaitCh func() <-chan struct{}) {
			best, waitCh, err = pickBestLink(w.links, skip), getWaitCh(), w.err
		})
		if best != nil {
			return best, nil
		}
		if err != nil {
			return nil, err
		}

		// Wait for the set to change.
		select {
		case <-ctx.Done():
			return nil, context.Canceled
		case <-waitCh:
		}
	}
}
