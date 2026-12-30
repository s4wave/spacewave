package transport_controller

import (
	"context"
	"slices"

	"github.com/aperturerobotics/util/ccontainer"
	"github.com/aperturerobotics/util/keyed"
	"github.com/aperturerobotics/util/promise"
	"github.com/s4wave/spacewave/net/link"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/net/transport"
	"github.com/s4wave/spacewave/net/transport/common/dialer"
	"github.com/sirupsen/logrus"
)

// linkDialerKey is the peer ID and link address tuple.
type linkDialerKey struct {
	// peerID is the authenticated destination identity.
	peerID peer.ID
	// dialAddress identifies the transport endpoint.
	dialAddress string
}

// maxLostDuringDial bounds the lost links a dialer remembers while it dials.
// Only a loss in the moment between a dial and its publication matters.
const maxLostDuringDial = 8

// linkDialer owns the dial request for one peer address. It dials until it
// publishes a live link, and the loss of that link starts it again.
type linkDialer struct {
	// le reports dial progress.
	le *logrus.Entry
	// waitTransport waits for a ready transport.
	waitTransport func(context.Context) (transport.Transport, error)
	// publishLink records a returned link or waits for an incoming peer link.
	// It reports false when the returned link was lost before its publication.
	publishLink func(context.Context, *linkDialer, link.Link) (bool, error)
	// key identifies the requested peer and address.
	key linkDialerKey
	// opts is resolved by the caller that requested this dialer.
	opts *promise.Promise[*dialer.DialerOpts]
	// lnk records the local link whose loss must restart this dialer.
	lnk *ccontainer.CContainer[link.Link]
	// lost holds the UUIDs of the peer's newest links lost while lnk is empty.
	// The controller's link index lock guards it.
	lost []uint64
}

// buildLinkDialer constructs a new link dialer.
func (c *Controller) buildLinkDialer(key linkDialerKey) (keyed.Routine, *linkDialer) {
	// Allocate the keyed dialer state and result container.
	ld := &linkDialer{le: c.le, waitTransport: c.GetTransport, publishLink: c.publishDialedLink, key: key, opts: promise.NewPromise[*dialer.DialerOpts]()}
	ld.lnk = ccontainer.NewCContainer[link.Link](nil)
	return ld.executeLinkDialer, ld
}

// executeLinkDialer executes the link dialer.
func (l *linkDialer) executeLinkDialer(
	ctx context.Context,
) error {
	// Wait for the transport needed by this dial attempt.
	tpt, err := l.waitTransport(ctx)
	if err != nil {
		return err
	}

	// Require a transport implementation that can dial peers.
	tptDialer, ok := tpt.(dialer.TransportDialer)
	if !ok {
		return dialer.ErrNotTransportDialer
	}

	// Wait for the caller to provide dial options.
	dialOpts, err := l.opts.Await(ctx)
	if err != nil {
		return err
	}

	// Scope the dial attempt to the routine context.
	subCtx, subCtxCancel := context.WithCancel(ctx)
	defer subCtxCancel()

	// Dial until a link is published while it is live.
	dialer := dialer.NewDialer(l.le, tptDialer, dialOpts, l.key.peerID, l.key.dialAddress)
	for {
		// Execute the dial with the resolved address and peer.
		lnk, err := dialer.Execute(subCtx)

		// Normalize cancellation before returning dial errors.
		if ctx.Err() != nil {
			return context.Canceled
		}
		if err != nil {
			return err
		}

		// Record the dial result through the link index owner's publication operation.
		if live, err := l.publishLink(ctx, l, lnk); live || err != nil {
			return err
		}
	}
}

// awaitLink waits until this dial request has a live link.
func (l *linkDialer) awaitLink(ctx context.Context) (link.Link, error) {
	return l.lnk.WaitValue(ctx, nil)
}

// awaitLinkChange waits until the live link of this dial request differs from
// prev and returns it, or nil while the request has no live link.
func (l *linkDialer) awaitLinkChange(ctx context.Context, prev link.Link) (link.Link, error) {
	return l.lnk.WaitValueChange(ctx, prev, nil)
}

// setLink publishes a live link to the holders of this dial request.
// The controller's link index lock must be held by the caller.
func (l *linkDialer) setLink(lnk link.Link) {
	l.lost = nil
	l.lnk.SetValue(lnk)
}

// clearLink forgets a lost link and reports whether it belonged to this dialer.
// A link lost while the dialer has none may be the one its dial is about to
// return, so the dialer remembers it. The controller's link index lock must be
// held by the caller.
func (l *linkDialer) clearLink(lnk link.Link) bool {
	// Forget the published link.
	current := l.lnk.GetValue()
	if current == lnk {
		l.lnk.SetValue(nil)
		return true
	}

	// Remember the loss for a dial in progress, dropping the oldest.
	if current == nil {
		if len(l.lost) == maxLostDuringDial {
			l.lost = slices.Delete(l.lost, 0, 1)
		}
		l.lost = append(l.lost, lnk.GetUUID())
	}
	return false
}

// acquireLinkDialer holds an address dial request and supplies its options.
func (c *Controller) acquireLinkDialer(peerID peer.ID, address string, opts *dialer.DialerOpts) (*linkDialer, func()) {
	ref, dial, _ := c.linkDialers.AddKeyRef(linkDialerKey{peerID: peerID, dialAddress: address})
	dial.opts.SetResult(opts, nil)
	return dial, ref.Release
}

// publishDialedLink records a dial result while excluding concurrent link
// removal. It reports false for a link that was removed first: no later loss
// would clear it, so its dialer would offer a closed link and never redial.
func (c *Controller) publishDialedLink(ctx context.Context, dial *linkDialer, lnk link.Link) (bool, error) {
	// Incoming dials publish through the transport handler instead of returning a link.
	// Retain that local link so its loss restarts this standing dial request.
	if lnk == nil {
		for {
			var waitCh <-chan struct{}
			c.bcast.HoldLock(func(_ func(), getWaitCh func() <-chan struct{}) {
				waitCh = getWaitCh()
				if links := c.linksByPeerID[dial.key.peerID]; len(links) != 0 {
					lnk = links[0].lnk
					// Publish under the owner lock so link removal cannot miss this dialer.
					dial.setLink(lnk)
				}
			})
			if lnk != nil {
				return true, nil
			}
			select {
			case <-ctx.Done():
				return false, ctx.Err()
			case <-waitCh:
			}
		}
	}

	// Publish an outgoing link returned directly by the transport.
	// Publish under the owner lock so link removal cannot interleave.
	var live bool
	c.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		if live = !slices.Contains(dial.lost, lnk.GetUUID()); live {
			dial.setLink(lnk)
		}
	})
	return live, nil
}

// _ is a type assertion.
var _ keyed.Routine = (*linkDialer)(nil).executeLinkDialer
