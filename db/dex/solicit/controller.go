package dex_solicit

import (
	"context"
	stderrors "errors"
	"fmt"
	"maps"
	"slices"
	"sync/atomic"
	"time"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/aperturerobotics/util/broadcast"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/dex"
	"github.com/s4wave/spacewave/net/link"
	link_solicit "github.com/s4wave/spacewave/net/link/solicit"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/net/protocol"
	"github.com/sirupsen/logrus"
)

// Version is the version of the controller implementation.
var Version = controller.MustParseVersion("0.0.1")

// ControllerID is the ID of the controller.
const ControllerID = "hydra/dex/solicit"

// DexProtocolID is the protocol ID used for solicitation.
const DexProtocolID = protocol.ID("hydra/dex")

// maxMessageSize is the max message size for packet sessions.
//
// 10MB matches block.MaxBlockSize: see that constant for the rationale on why
// 10 MiB is comfortable headroom over the largest single block any current
// producer emits (real block types stay under blob.DefChunkingMaxSize, 768
// KiB).
const maxMessageSize = 10 * 1024 * 1024

// renewGrace is how long the side with the higher peer ID waits after its
// last session with a peer ended before it offers the protocol again itself.
// The lower side offers again at once, and its stream normally arrives well
// within the grace, so the two sides rarely both open a replacement.
const renewGrace = 2 * time.Second

// renewRetryMin and renewRetryMax bound the pause before offering again while
// a peer's session has not returned. A renewal whose stream never came, such
// as one made while the link was down, is replaced by a new one.
const (
	renewRetryMin = 2 * time.Second
	renewRetryMax = 30 * time.Second
)

// renewLogAttempts is how many renewals of one recovery log at Info level.
const renewLogAttempts = 3

// ErrNoPeerSession reports a block request that no peer session was there to
// answer: none was open before the request's context ended, or the session it
// went out on closed.
var ErrNoPeerSession = errors.New("no peer session")

// ErrPeerError reports a peer's answer that its own lookup of the block
// failed.
var ErrPeerError = errors.New("peer lookup failed")

// ErrPeerDenied reports a peer's answer that the requester lacks read access.
// Unlike ErrPeerError it says nothing of the block: a grant makes the same
// read servable.
var ErrPeerDenied = errors.New("peer denied read access")

// ErrUnaskedLinked reports a peer that answered linked, with no data, to a
// request that did not let it.
var ErrUnaskedLinked = errors.New("peer answered linked to a data request")

// errSessionClosed reports a request that failed because its peer session closed.
var errSessionClosed = fmt.Errorf("%w: session closed", ErrNoPeerSession)

// Controller is the solicitation-based DEX controller.
type Controller struct {
	le *logrus.Entry
	b  bus.Bus
	cc *Config
	// authorizeRequest acquires incoming request authority, or is nil for
	// public stores.
	authorizeRequest RequestAuthorizer

	bcast broadcast.Broadcast
	// sessions holds the live sessions with each remote peer, keyed by peer ID,
	// oldest first, guarded by bcast. Requests use the one pickSession picks. A peer reached
	// over several links has a session on each, and the two sides may see
	// them start in different orders, so a new session never closes an older
	// one: each ends when its own stream does.
	sessions map[string][]*peerSession
	// renewals holds the offer made again to each peer whose last session
	// ended while the controller ran, keyed by peer ID, guarded by bcast.
	renewals map[string]directive.Reference
	// recoveries holds the recovery of each peer whose last session ended
	// while the controller ran and has not returned, keyed by peer ID,
	// guarded by bcast.
	recoveries map[string]*peerRecovery
	// sessionStarts counts the peer sessions started, guarded by bcast.
	sessionStarts uint64
	// settled reports that the solicitation has delivered a session for every
	// peer it matched, guarded by bcast.
	settled bool
	// holders holds the peers that may hold the blocks, keyed by peer ID, or
	// nil when they are unknown, guarded by bcast. See SetHolders.
	holders map[string]struct{}
	// links counts the links each holder proved its identity over, keyed by
	// transport peer ID and then holder peer ID, guarded by bcast.
	links map[string]map[string]int
	// transfer counts block payloads that actually crossed a peer stream.
	transfer      TransferSnapshot
	peerTransfers map[string]PeerTransferSnapshot
	// localSource is the store a peer's request reads first, or nil to read
	// only the bucket lookup, as SetLocalSource describes.
	localSource atomic.Pointer[func() block.StoreOps]
	// picks counts the sessions pickSession picked among several, to spread
	// its probes.
	picks atomic.Uint64
}

// peerRecovery restores the session with a peer whose last session ended.
type peerRecovery struct {
	// lostAt is when the last session with the peer ended.
	lostAt time.Time
	// reason is why that session ended.
	reason error
	// cancel stops the recovery.
	cancel context.CancelFunc
	// kick asks a recovery waiting before its next renewal to renew at once.
	kick chan struct{}
}

// SetLocalSource sets the store a peer's request reads before the bucket
// lookup, such as a placed store that reads through to its backend: the
// bucket lookup holds only the blocks resident in the local volumes. The
// source returns nil while it has no store, and the request then reads the
// bucket lookup alone. The source must not ask peers.
func (c *Controller) SetLocalSource(src func() block.StoreOps) {
	if src == nil {
		c.localSource.Store(nil)
		return
	}
	c.localSource.Store(&src)
}

// getLocalStore returns the store of the local source, or nil.
func (c *Controller) getLocalStore() block.StoreOps {
	src := c.localSource.Load()
	if src == nil {
		return nil
	}
	return (*src)()
}

// GetTransferSnapshot returns counters and a channel for the next change.
func (c *Controller) GetTransferSnapshot() (TransferSnapshot, <-chan struct{}) {
	var result TransferSnapshot
	var wait <-chan struct{}
	c.bcast.HoldLock(func(_ func(), getWait func() <-chan struct{}) {
		// Copy the path-class map: recordTransfer keeps writing the live one.
		result = c.transfer
		result.PathClasses = maps.Clone(c.transfer.PathClasses)
		for id, pt := range c.peerTransfers {
			_, pt.Connected = c.sessions[id]
			result.Peers = append(result.Peers, pt)
		}
		for id := range c.sessions {
			if _, exists := c.peerTransfers[id]; !exists {
				result.Peers = append(result.Peers, PeerTransferSnapshot{PeerID: id, Connected: true})
			}
		}
		wait = getWait()
	})
	return result, wait
}

// GetSessionStarts returns how many peer sessions have started.
func (c *Controller) GetSessionStarts() uint64 {
	var starts uint64
	c.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		starts = c.sessionStarts
	})
	return starts
}

// WaitSessionStart waits until a peer session starts after GetSessionStarts
// returned starts. A block every connected peer lacks may arrive with a peer
// that connects later.
func (c *Controller) WaitSessionStart(ctx context.Context, starts uint64) error {
	return c.bcast.Wait(ctx, func(_ func(), _ func() <-chan struct{}) (bool, error) {
		return c.sessionStarts != starts, nil
	})
}

// recordTransfer runs outside the peer's write lock to preserve lock
// ordering. pathClass is the link class the payload crossed.
func (c *Controller) recordTransfer(
	peerID string,
	pathClass link.Path,
	uploaded, downloaded int,
) {
	if uploaded < 0 {
		uploaded = 0
	}
	if downloaded < 0 {
		downloaded = 0
	}
	if uploaded == 0 && downloaded == 0 {
		return
	}
	c.bcast.HoldLock(func(changed func(), _ func() <-chan struct{}) {
		// Update the controller payload totals and activity time.
		c.transfer.UploadedBytes += uint64(uploaded)     //nolint:gosec // negative callback values are normalized above.
		c.transfer.DownloadedBytes += uint64(downloaded) //nolint:gosec // negative callback values are normalized above.
		c.transfer.LastActivity = time.Now()

		// Retain the path-class totals alongside the payload totals.
		if c.transfer.PathClasses == nil {
			c.transfer.PathClasses = make(map[link.Path]PathClassTransfer)
		}
		pc := c.transfer.PathClasses[pathClass]
		pc.UploadedBytes += uint64(uploaded)     //nolint:gosec // negative callback values are normalized above.
		pc.DownloadedBytes += uint64(downloaded) //nolint:gosec // negative callback values are normalized above.
		c.transfer.PathClasses[pathClass] = pc

		// Retain the peer payload totals and notify transfer watchers.
		if c.peerTransfers == nil {
			c.peerTransfers = make(map[string]PeerTransferSnapshot)
		}
		pt := c.peerTransfers[peerID]
		pt.PeerID = peerID
		pt.UploadedBytes += uint64(uploaded)     //nolint:gosec // negative callback values are normalized above.
		pt.DownloadedBytes += uint64(downloaded) //nolint:gosec // negative callback values are normalized above.
		c.peerTransfers[peerID] = pt
		changed()
	})
}

// NewController constructs a new solicitation-based DEX controller.
func NewController(le *logrus.Entry, b bus.Bus, cc *Config) (*Controller, error) {
	return NewControllerWithRequestAuthorizer(le, b, cc, nil)
}

// NewControllerWithRequestAuthorizer constructs a DEX controller with an incoming request policy.
func NewControllerWithRequestAuthorizer(le *logrus.Entry, b bus.Bus, cc *Config, authorizeRequest RequestAuthorizer) (*Controller, error) {
	// Construct the exchange without starting its solicitation.
	return &Controller{
		le:               le,
		b:                b,
		cc:               cc,
		authorizeRequest: authorizeRequest,
		sessions:         make(map[string][]*peerSession),
		renewals:         make(map[string]directive.Reference),
		recoveries:       make(map[string]*peerRecovery),
	}, nil
}

// Execute executes the controller goroutine.
func (c *Controller) Execute(ctx context.Context) error {
	// Resolve the remote peer filter.
	c.le.Debug("dex solicit controller running")
	peerID, err := c.cc.ParsePeerID()
	if err != nil {
		return err
	}

	// Publish the solicitation protocol for the configured logical store.
	di, solicitRef, err := c.addSolicitation(ctx, peerID, false)
	if err != nil {
		return errors.Wrap(err, "add solicit protocol directive")
	}
	defer solicitRef.Release()
	defer c.releaseRenewals()
	defer c.stopRecoveries()

	// Track settlement. Idle callbacks follow the value callbacks queued
	// before them, so an idle solicitation has registered its sessions. Once
	// the controller stops, no session can arrive.
	defer c.setSettled(true)
	releaseIdle := di.AddIdleCallback(func(idle bool, _ []error) {
		c.setSettled(idle)
	})
	defer releaseIdle()

	// Wait for controller cancellation.
	<-ctx.Done()
	return ctx.Err()
}

// addSolicitation offers the DEX protocol to remotePeer, or to every peer when
// it is empty, and starts a peer session on each stream it matches. A unique
// offer is never merged into an equivalent existing one, so it carries a new
// incarnation.
func (c *Controller) addSolicitation(ctx context.Context, remotePeer peer.ID, unique bool) (directive.Instance, directive.Reference, error) {
	newDir := link_solicit.NewSolicitProtocol
	if unique {
		newDir = link_solicit.NewUniqueSolicitProtocol
	}
	dir := newDir(
		DexProtocolID,
		solicitationContext(c.cc),
		remotePeer,
		c.cc.GetTransportId(),
	)
	return c.b.AddDirective(
		ctx,
		dir,
		directive.NewTypedCallbackHandler[link_solicit.SolicitMountedStream](
			func(v directive.TypedAttachedValue[link_solicit.SolicitMountedStream]) {
				c.handleSolicitedStream(ctx, v.GetValue())
			},
			nil, nil, nil,
		),
	)
}

// handleSolicitedStream processes a new solicited stream from a DEX peer.
func (c *Controller) handleSolicitedStream(ctx context.Context, sms link_solicit.SolicitMountedStream) {
	// Accept the solicited stream and identify the remote peer.
	ms, taken, err := sms.AcceptMountedStream()
	if err != nil || taken {
		return
	}

	// Identify the accepted stream in peer session logs.
	ml := ms.GetLink()
	remotePeer := ms.GetPeerID().String()
	le := c.le.WithField("remote-peer", remotePeer)

	// Construct the session with cleanup bound to its identity.
	var sess *peerSession
	sess = newPeerSession(c, le, ms, func() {
		// Drop the session, and log why it ended unless the controller did.
		reason := sess.getEndErr()
		last := c.removeSession(remotePeer, sess)
		if ctx.Err() != nil {
			le.WithError(reason).Debug("dex peer session ended with the controller")
			return
		}
		if !last {
			le.WithError(reason).Info("dex peer session ended; another session with the peer remains")
			return
		}
		le.WithError(reason).Warn("dex peer session ended; restoring it")
		c.startRecovery(ctx, ml.GetRemotePeer(), ml.GetLocalPeer() < ml.GetRemotePeer(), reason)
	})

	// Make sess the newest session with this peer, ending its recovery.
	var restored *peerRecovery
	c.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		c.sessions[remotePeer] = append(c.sessions[remotePeer], sess)
		c.sessionStarts++
		if rec := c.recoveries[remotePeer]; rec != nil {
			delete(c.recoveries, remotePeer)
			restored = rec
		}
		broadcast()
	})

	// Start the peer session.
	if restored != nil {
		restored.cancel()
		le.WithField("lost-for", time.Since(restored.lostAt).Round(time.Millisecond).String()).
			Info("dex peer session restored")
	} else {
		le.Info("dex peer session started")
	}
	sess.start(ctx)
}

// startRecovery restores the session with remotePeer after its last session
// ended for reason. The solicit controller opens one stream for each pair of
// offers on a link, so a link that outlives its session carries no other
// stream until one side makes a new offer. Either side may be the one that
// noticed, so both renew: the side with the lower peer ID at once, the other
// after renewGrace if no session arrived meanwhile. A renewal is repeated with
// a backoff until a session with the peer starts or the controller stops.
func (c *Controller) startRecovery(ctx context.Context, remotePeer peer.ID, lower bool, reason error) {
	// Register the recovery unless a session already returned.
	id := remotePeer.String()
	rctx, cancel := context.WithCancel(ctx)
	rec := &peerRecovery{lostAt: time.Now(), reason: reason, cancel: cancel, kick: make(chan struct{}, 1)}
	var prev *peerRecovery
	var restored bool
	c.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		// A session that already returned needs no recovery.
		if len(c.sessions[id]) != 0 {
			restored = true
			return
		}
		if c.recoveries == nil {
			c.recoveries = make(map[string]*peerRecovery)
		}
		prev = c.recoveries[id]
		c.recoveries[id] = rec
		broadcast()
	})
	if prev != nil {
		prev.cancel()
	}
	if restored {
		cancel()
		return
	}

	// Renew until a session with the peer starts.
	go c.runRecovery(ctx, rctx, remotePeer, rec, lower)
}

// runRecovery renews the offer to remotePeer until rctx ends. ctx is the
// controller lifetime, which the renewed offers and their sessions share.
func (c *Controller) runRecovery(ctx, rctx context.Context, remotePeer peer.ID, rec *peerRecovery, lower bool) {
	// Wait out the grace period first, unless this side renews at once.
	le := c.le.WithField("remote-peer", remotePeer.String())
	var wait time.Duration
	if !lower {
		wait = renewGrace
	}
	kick := rec.kick
	for attempt := 1; ; attempt++ {
		// Wait out the grace or backoff, unless a read asks for the peer.
		if wait > 0 {
			timer := time.NewTimer(wait)
			select {
			case <-rctx.Done():
				timer.Stop()
				return
			case <-kick:
				timer.Stop()
				kick = nil
			case <-timer.C:
			}
		}
		if rctx.Err() != nil {
			return
		}

		// Offer the protocol to the peer under a new incarnation.
		entry := le.WithField("attempt", attempt).WithField("lower-peer-id", lower)
		if attempt <= renewLogAttempts {
			entry.Info("dex offering the protocol again to restore the peer session")
		} else {
			entry.Debug("dex offering the protocol again to restore the peer session")
		}
		c.renewSolicitation(ctx, remotePeer)
		wait = min(renewRetryMin<<min(attempt-1, 8), renewRetryMax)
	}
}

// stopRecoveries stops every recovery when the controller stops.
func (c *Controller) stopRecoveries() {
	var recs []*peerRecovery
	c.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		for id, rec := range c.recoveries {
			recs = append(recs, rec)
			delete(c.recoveries, id)
		}
	})
	for _, rec := range recs {
		rec.cancel()
	}
}

// kickRecoveries asks each recovery waiting before its next renewal to renew
// at once, so a waiting read whose holder lost its session hurries it back.
func (c *Controller) kickRecoveries() {
	c.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		for _, rec := range c.recoveries {
			select {
			case rec.kick <- struct{}{}:
			default:
			}
		}
	})
}

// renewSolicitation offers the protocol to remotePeer again under a new
// incarnation, replacing the previous renewal for remotePeer.
func (c *Controller) renewSolicitation(ctx context.Context, remotePeer peer.ID) {
	// Skip the renewal once the controller stops.
	if ctx.Err() != nil {
		return
	}

	// Offer the protocol to remotePeer under a new incarnation. An equivalent
	// offer would merge into the previous renewal and keep its incarnation,
	// whose pair already had its stream, so the renewal is unique.
	_, ref, err := c.addSolicitation(ctx, remotePeer, true)
	if err != nil {
		c.le.WithField("remote-peer", remotePeer.String()).WithError(err).Warn("dex solicitation renewal failed")
		return
	}

	// Replace the previous renewal for remotePeer. The released offer leaves
	// its accepted streams running.
	var prev directive.Reference
	c.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		prev = c.renewals[remotePeer.String()]
		c.renewals[remotePeer.String()] = ref
	})
	if prev != nil {
		prev.Release()
	}
}

// releaseRenewals releases every renewed offer when the controller stops.
func (c *Controller) releaseRenewals() {
	var refs []directive.Reference
	c.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		for id, ref := range c.renewals {
			refs = append(refs, ref)
			delete(c.renewals, id)
		}
	})
	for _, ref := range refs {
		ref.Release()
	}
}

// setSettled records whether the solicitation has settled.
func (c *Controller) setSettled(settled bool) {
	c.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		if c.settled != settled {
			c.settled = settled
			broadcast()
		}
	})
}

// removeSession removes an ended session with remotePeer, so requests fall
// back to the newest session that remains. It reports whether it removed the
// last session with remotePeer.
func (c *Controller) removeSession(remotePeer string, sess *peerSession) bool {
	var last bool
	c.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		peerSessions := slices.DeleteFunc(c.sessions[remotePeer], func(s *peerSession) bool {
			return s == sess
		})
		if len(peerSessions) == 0 {
			delete(c.sessions, remotePeer)
			last = true
		} else {
			c.sessions[remotePeer] = peerSessions
		}
		broadcast()
	})
	return last
}

// fetchBlock requests a block from the settled peer sessions. It never waits
// for a peer to connect. A read, with read set, returns the holders' verdict:
// the block, nil when each holder answered that it lacks the block, or a
// *block.UnavailableError naming the block and the holders that did not
// answer. With unknown holders a read that no peer session was there to ask
// is unavailable too. An existence check returns what the connected peers
// answered, so with no peer connected it reports the block missing. A read
// under block.WithWaitingRead that finds the block unavailable hurries the
// peer recoveries, waits for the sessions or the holders to change, and asks
// again until a verdict, or until ctx ends. linked admits the peers that may
// answer linked (peerBlockFanout).
func (c *Controller) fetchBlock(ctx context.Context, ref *block.BlockRef, read bool, linked func(peer.ID) bool) (*DexMessage, error) {
	waiting := read && block.IsWaitingRead(ctx)
	for {
		// Settle the peer sessions, keeping the wait channel a change to
		// them or to the holders closes.
		sessions, changed, err := c.waitSessions(ctx, nil)
		if err != nil {
			return nil, fmt.Errorf("%w: %w", ErrNoPeerSession, err)
		}

		// Ask the settled peer sessions for the block and judge the answers.
		f := peerBlockFanout{sessions: sessions, ref: ref, hops: c.cc.GetMaxForwardHops(), linked: linked}
		answers := f.run(ctx)
		var found *DexMessage
		if read {
			found, err = c.verdict(ref, answers, true)
		} else {
			found, err = answers.result(ref)
		}
		if p := getReadProgress(ctx); p != nil && err != nil && peerRefused(err) {
			p.refuse()
		}

		// Return the verdict unless a waiting read can expect a change.
		if !waiting || err == nil || !errors.Is(err, block.ErrUnavailable) || ctx.Err() != nil {
			if found == nil && err == nil {
				c.le.
					WithField("session-count", len(sessions)).
					WithField("ref", ref.String()).
					Debug("dex block unavailable")
			}
			return found, err
		}

		// Hurry the peer recoveries and wait for the next change.
		c.kickRecoveries()
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("%w: %w", err, context.Cause(ctx))
		case <-changed:
		}
	}
}

// forwardToPeers forwards a block request to other connected peers,
// excluding the session that originated the request. It returns what the
// connected peers answered, not the holders' verdict: the origin, which it
// does not ask, answers for itself.
func (c *Controller) forwardToPeers(ctx context.Context, ref *block.BlockRef, hops uint32, exclude *peerSession) (*DexMessage, error) {
	sessions, _, err := c.waitSessions(ctx, exclude)
	if err != nil {
		return nil, err
	}
	return peerBlockFanout{sessions: sessions, ref: ref, hops: hops}.run(ctx).result(ref)
}

// hasOpenSession reports whether any peer has an open session now.
func (c *Controller) hasOpenSession() bool {
	var open bool
	c.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		for _, peerSessions := range c.sessions {
			for _, sess := range peerSessions {
				if !sess.closed.Load() {
					open = true
					return
				}
			}
		}
	})
	return open
}

// waitSessions waits until the solicitation has settled and returns the
// session pickSession picks with each peer other than the peer of exclude,
// with the broadcast wait channel taken with them, which the next change to
// the sessions, the holders or their links closes. A peer the solicitation is
// still negotiating with may hold the block, so a read must not report a miss
// before then. It never waits for a peer to connect.
func (c *Controller) waitSessions(ctx context.Context, exclude *peerSession) ([]*peerSession, <-chan struct{}, error) {
	// Snapshot the open sessions and the wait channel under one lock once
	// the solicitation settled.
	var sessions []*peerSession
	var changed <-chan struct{}
	err := c.bcast.Wait(ctx, func(_ func(), getWaitCh func() <-chan struct{}) (bool, error) {
		// Hold the read until the solicitation settled.
		if !c.settled {
			return false, nil
		}

		// Pick one open session with each peer, taking the wait channel
		// with the snapshot.
		sessions = sessions[:0]
		for _, peerSessions := range c.sessions {
			if slices.Contains(peerSessions, exclude) {
				continue
			}
			// A closed session awaiting removal cannot answer, so
			// ask the open session pickSession picks.
			if peerSession := c.pickSession(peerSessions); peerSession != nil {
				sessions = append(sessions, peerSession)
			}
		}
		changed = getWaitCh()
		return true, nil
	})

	// Report why ctx ended: the broadcast wait reports context.Canceled even
	// for a deadline, which callers bounding a peer read must tell apart from
	// their own cancellation.
	if err != nil && ctx.Err() != nil {
		err = context.Cause(ctx)
	}
	return sessions, changed, err
}

// HandleDirective asks if the handler can resolve the directive.
func (c *Controller) HandleDirective(
	ctx context.Context,
	di directive.Instance,
) ([]directive.Resolver, error) {
	switch d := di.GetDirective().(type) {
	case dex.LookupBlockFromNetwork:
		return c.resolveLookupBlockFromNetwork(ctx, di, d)
	}
	return nil, nil
}

// resolveLookupBlockFromNetwork resolves a LookupBlockFromNetwork directive.
func (c *Controller) resolveLookupBlockFromNetwork(
	_ context.Context,
	_ directive.Instance,
	dir dex.LookupBlockFromNetwork,
) ([]directive.Resolver, error) {
	// Skip a lookup that identifies no block.
	ref := dir.LookupBlockFromNetworkRef()
	if ref.GetEmpty() {
		return nil, nil
	}

	// Ask for the subtree too when the lookup carries a budget.
	r := &lookupResolver{c: c, ref: ref}
	if sub, ok := dir.(dex.LookupSubtreeFromNetwork); ok && sub.LookupSubtreeBytes() != 0 {
		r.subtree = &subtreeAsk{
			budget: min(sub.LookupSubtreeBytes(), maxSubtreeBytes),
			have:   sub.LookupSubtreeHave,
		}
	}
	return directive.Resolvers(r), nil
}

// lookupResolver resolves a block lookup from network peers.
type lookupResolver struct {
	c   *Controller
	ref *block.BlockRef
	// subtree, when set, asks for the blocks under ref as well.
	subtree *subtreeAsk
}

// Resolve resolves the values, emitting them to the handler.
func (r *lookupResolver) Resolve(ctx context.Context, handler directive.ResolverHandler) error {
	// Ask the settled peer sessions for the block. The resolver does not wait
	// for a peer, so a lookup that ends at idle still completes offline.
	sessions, _, err := r.c.waitSessions(ctx, nil)
	if err != nil {
		return err
	}
	f := peerBlockFanout{sessions: sessions, ref: r.ref, hops: r.c.cc.GetMaxForwardHops(), subtree: r.subtree}
	answers := f.run(ctx)
	found, err := r.c.verdict(r.ref, answers, false)
	blocks := answers.blocks

	// Emit the result, including a miss or a failed exchange.
	switch {
	case err != nil:
		handler.AddValue(dex.NewLookupBlockFromNetworkValue(nil, err))
	case found == nil:
		handler.AddValue(dex.NewLookupBlockFromNetworkValue(nil, nil))
	case found.GetRefsKnown():
		handler.AddValue(dex.NewLookupSubtreeFromNetworkValue(found.GetData(), found.GetRefs(), blocks))
	default:
		handler.AddValue(dex.NewLookupBlockFromNetworkValue(found.GetData(), nil))
	}
	return nil
}

// peerBlockFanout requests one block from several peer sessions at once.
type peerBlockFanout struct {
	sessions []*peerSession
	ref      *block.BlockRef
	hops     uint32
	// linked, when set, admits each peer that may answer linked, with the
	// refs and no data. Every other peer is asked for the data, and its
	// linked answer fails its request, so the fanout takes another peer's
	// data or reports the block unavailable.
	linked func(peer.ID) bool
	// subtree, when set, asks every peer for the blocks under ref as well.
	// The first peer to verify the ref with blocks to follow claims the
	// fanout and streams them, and the others stop at the ref.
	subtree *subtreeAsk
}

// fanoutResult is one peer's answer to a fanout request.
type fanoutResult struct {
	remote string
	resp   *DexMessage
	blocks []*block.PutBatchEntry
	err    error
	// claimed is set on the answer of the peer that claimed the fanout's
	// subtree, and on every answer of a fanout that asks for none.
	claimed bool
}

// fanoutAnswers is what the sessions of one fanout answered.
type fanoutAnswers struct {
	// asked counts the sessions asked.
	asked int
	// found is the verified response returned, or nil when no peer served
	// the block.
	found *DexMessage
	// blocks are the subtree blocks streamed with found.
	blocks []*block.PutBatchEntry
	// missed lists the remote peers that answered that they lack the block.
	missed []string
	// failed lists the remote peers whose request failed, sorted.
	failed []string
	// err joins every failed request, or is nil when every request was
	// answered.
	err error
}

// result returns what the asked peers answered: the block, a
// *block.UnavailableError naming the peers whose request failed when no peer
// served it and a request failed, so a dropped link or a timeout is never
// mistaken for a missing block, and nil when every asked peer answered that
// it lacks the block.
func (a fanoutAnswers) result(ref *block.BlockRef) (*DexMessage, error) {
	if a.found != nil {
		return a.found, nil
	}
	if a.err != nil {
		return nil, &block.UnavailableError{Ref: ref, Unanswered: a.failed, Cause: a.err}
	}
	return nil, nil
}

// run requests the block from every session and waits until each answers,
// its session closes, or ctx ends. It returns the first verified response,
// or, once a peer claimed the subtree, that peer's response and blocks, and
// cancels the other requests, which tells their peers to stop serving them.
// Should the claiming peer fail, it returns another peer's verified response.
// Without a response it returns which peers answered a miss and every
// peer's failure, so the caller can tell why each one did not serve it.
func (f peerBlockFanout) run(ctx context.Context) fanoutAnswers {
	// Scope the peer requests to this fanout.
	answers := fanoutAnswers{asked: len(f.sessions)}
	if len(f.sessions) == 0 {
		return answers
	}
	reqCtx, reqCancel := context.WithCancel(ctx)
	defer reqCancel()

	// Fan out the request to every session.
	var subtreeClaimed atomic.Bool
	results := make(chan fanoutResult, len(f.sessions))
	for _, sess := range f.sessions {
		go func() {
			// Let this peer stream the subtree only if no other peer
			// claimed it first.
			remote := sess.ms.GetPeerID()
			linkedOK := f.linked != nil && f.linked(remote)
			claimed, sub := f.subtree == nil, f.subtree
			if sub != nil {
				ask := *sub
				ask.claim = func() bool {
					claimed = subtreeClaimed.CompareAndSwap(false, true)
					return claimed
				}
				sub = &ask
			}

			// Ask, and report the answer with whether it claimed.
			resp, blocks, err := sess.requestBlock(reqCtx, f.ref, f.hops, linkedOK, sub)
			if err != nil {
				sess.le.WithError(err).Debug("dex block request failed")
			}
			results <- fanoutResult{remote: remote.String(), resp: resp, blocks: blocks, err: err, claimed: claimed}
		}()
	}

	// Return the claiming peer's response, or the first while no peer
	// claimed the subtree, recording the misses and every failure.
	var errs []error
	var fallback *DexMessage
	for range f.sessions {
		res := <-results
		switch {
		case res.resp != nil && (res.claimed || !subtreeClaimed.Load()):
			answers.found, answers.blocks = res.resp, res.blocks
			return answers
		case res.resp != nil:
			fallback = res.resp
		case res.err == nil:
			answers.missed = append(answers.missed, res.remote)
		default:
			answers.failed = append(answers.failed, res.remote)
			errs = append(errs, res.err)
		}
	}

	// Report another peer's answer, or the misses and failures.
	if fallback != nil {
		answers.found = fallback
		return answers
	}
	slices.Sort(answers.failed)
	answers.err = stderrors.Join(errs...)
	return answers
}

// GetControllerInfo returns information about the controller.
func (c *Controller) GetControllerInfo() *controller.Info {
	return controller.NewInfo(
		ControllerID,
		Version,
		"solicitation-based data exchange controller",
	)
}

// Close releases any resources used by the controller.
func (c *Controller) Close() error {
	return nil
}

// _ is a type assertion
var (
	_ controller.Controller = (*Controller)(nil)
	_ directive.Resolver    = (*lookupResolver)(nil)
)
