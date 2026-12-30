package transport_controller

import (
	"context"
	"io"
	"time"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/aperturerobotics/util/broadcast"
	"github.com/aperturerobotics/util/keyed"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/link"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/net/protocol"
	"github.com/s4wave/spacewave/net/stream"
	"github.com/s4wave/spacewave/net/tptaddr"
	"github.com/s4wave/spacewave/net/transport"
	"github.com/s4wave/spacewave/net/transport/common/dialer"
	"github.com/sirupsen/logrus"
)

// streamEstablishTimeout is the max time to wait for a stream header.
var streamEstablishTimeout = time.Second * 5

// streamHandleTimeout is the max time to wait for a HandleMountedStream handler.
var streamHandleTimeout = time.Minute * 10

// streamEstablishMaxPacketSize is the maximum stream establish header size.
var streamEstablishMaxPacketSize uint64 = 100000

// Constructor constructs a transport with common parameters.
type Constructor func(
	ctx context.Context,
	le *logrus.Entry,
	pkey crypto.PrivKey,
	handler transport.TransportHandler,
) (transport.Transport, error)

// ResolvePeerDialer is a function to resolve an address for a peer.
// Called when resolving EstablishLink.
// Return nil, nil to indicate not found or unavailable.
type ResolvePeerDialer func(
	ctx context.Context,
	le *logrus.Entry,
	pkey crypto.PrivKey,
	peerID peer.ID,
) (*dialer.DialerOpts, error)

// NewResolvePeerDialerWithStaticPeerMap builds a new ResolvePeerDialer from a peer map.
func NewResolvePeerDialerWithStaticPeerMap(spm map[string]*dialer.DialerOpts) ResolvePeerDialer {
	if spm == nil {
		return nil
	}

	return func(
		ctx context.Context,
		le *logrus.Entry,
		pkey crypto.PrivKey,
		peerID peer.ID,
	) (*dialer.DialerOpts, error) {
		return spm[peerID.String()], nil
	}
}

// Controller implements a common transport controller.
type Controller struct {
	// le is the logger.
	le *logrus.Entry
	// bus is the controller bus.
	bus bus.Bus
	// ctor is the constructor.
	ctor Constructor
	// info is the controller info.
	info *controller.Info
	// lookupPeerID is the peer id to lookup on the bus.
	// may be empty
	lookupPeerID peer.ID
	// verbose enables verbose logs.
	verbose bool
	// admitPeer admits remote peers before their links mount.
	// nil admits all.
	admitPeer PeerAuthorizer
	// authorizePeer checks the peers of mounted links again.
	// nil admits all.
	authorizePeer PeerAuthorizer

	// linkDialers tracks ongoing dial attempts.
	// When a link is closed (removed from links), the associated dialer is
	// restarted (if any).
	linkDialers *keyed.KeyedRefCount[linkDialerKey, *linkDialer]

	// bcast guards the fields below.
	bcast broadcast.Broadcast
	// execCtx is the controller execute context.
	// nil until resolved
	execCtx context.Context
	// peerID is the local peer id.
	// empty until tpt is constructed
	peerID peer.ID
	// tpt is the transport.
	// nil until resolved
	tpt transport.Transport
	// loopback is the transport's link to its own peer, whose streams the
	// controller mounts as it mounts a remote peer's. Resolving
	// EstablishLinkWithPeer to the local peer returns it.
	// nil while tpt is nil
	loopback *mountedLink
	// links is the set of active links, keyed by link uuid.
	links map[uint64]*registeredLink
	// linksByPeerID is the set of links keyed by peer id.
	linksByPeerID map[peer.ID][]*registeredLink
	// authEpoch counts Reauthorize calls, so a link admitted before the
	// latest one is authorized again before it mounts.
	authEpoch uint64
}

// NewController constructs a new transport controller.
func NewController(
	le *logrus.Entry,
	bus bus.Bus,
	info *controller.Info,
	peerID peer.ID,
	verbose bool,
	ctor Constructor,
	opts ...Option,
) *Controller {
	c := &Controller{
		le:           le,
		bus:          bus,
		ctor:         ctor,
		info:         info,
		lookupPeerID: peerID,
		verbose:      verbose,

		links:         make(map[uint64]*registeredLink),
		linksByPeerID: make(map[peer.ID][]*registeredLink),
	}
	for _, opt := range opts {
		c.admitPeer, c.authorizePeer = opt.admitPeer, opt.authorizePeer
	}
	c.linkDialers = keyed.NewKeyedRefCount(c.buildLinkDialer)
	return c
}

// GetControllerID returns the controller ID.
func (c *Controller) GetControllerID() string {
	return c.info.GetId()
}

// GetControllerInfo returns information about the controller.
func (c *Controller) GetControllerInfo() *controller.Info {
	return c.info.Clone()
}

// GetPeerLinks returns all links with the peer.
func (c *Controller) GetPeerLinks(peerID peer.ID) []link.Link {
	var lnks []link.Link
	c.bcast.HoldLock(func(broadcast func(), getWaitCh func() <-chan struct{}) {
		for _, lnk := range c.links {
			if lnk.lnk.GetRemotePeer() == peerID {
				lnks = append(lnks, lnk.lnk)
			}
		}
	})
	return lnks
}

// GetPeerBestPathWithWait returns the highest-ranked live link path to peerID,
// whether any live link exists, and a wait channel that closes when the
// transport link set changes.
func (c *Controller) GetPeerBestPathWithWait(peerID peer.ID) (link.Path, bool, <-chan struct{}) {
	// Snapshot the best link path for peerID alongside the link-change wait channel.
	var best link.Path
	var found bool
	var waitCh <-chan struct{}
	c.bcast.HoldLock(func(_ func(), getWaitCh func() <-chan struct{}) {
		waitCh = getWaitCh()
		for _, reg := range c.linksByPeerID[peerID] {
			path := link.GetPath(reg.lnk)
			if !found || link.PathRank(path) > link.PathRank(best) {
				best = path
				found = true
			}
		}
	})
	return best, found, waitCh
}

// GetLinkedPeerIDsSnapshotWithWait returns linked peer IDs and a wait channel
// that closes when the transport link set changes.
func (c *Controller) GetLinkedPeerIDsSnapshotWithWait(peerIDs []peer.ID) (map[peer.ID]struct{}, <-chan struct{}) {
	linked := make(map[peer.ID]struct{}, len(peerIDs))
	var waitCh <-chan struct{}
	c.bcast.HoldLock(func(_ func(), getWaitCh func() <-chan struct{}) {
		waitCh = getWaitCh()
		for _, peerID := range peerIDs {
			if len(c.linksByPeerID[peerID]) != 0 {
				linked[peerID] = struct{}{}
			}
		}
	})
	return linked, waitCh
}

// GetAllLinkedPeerIDsSnapshotWithWait returns all currently linked remote peer
// IDs and a wait channel that closes when the transport link set changes.
func (c *Controller) GetAllLinkedPeerIDsSnapshotWithWait() (map[peer.ID]struct{}, <-chan struct{}) {
	var linked map[peer.ID]struct{}
	var waitCh <-chan struct{}
	c.bcast.HoldLock(func(_ func(), getWaitCh func() <-chan struct{}) {
		waitCh = getWaitCh()
		linked = make(map[peer.ID]struct{}, len(c.linksByPeerID))
		for peerID, lnks := range c.linksByPeerID {
			if len(lnks) != 0 {
				linked[peerID] = struct{}{}
			}
		}
	})
	return linked, waitCh
}

// Execute executes the transport controller and the transport.
func (c *Controller) Execute(ctx context.Context) error {
	// Acquire a handle to the node.
	localPeer, _, localPeerRef, err := peer.GetPeerWithID(ctx, c.bus, c.lookupPeerID, false, nil)
	if err != nil {
		return err
	}

	// Get the priv key and release the peer
	privKey, err := localPeer.GetPrivKey(ctx)
	localPeerRef.Release()
	if err != nil {
		return err
	}

	// Derive the local peer identity from the transport private key.
	localPeerID, err := peer.IDFromPrivateKey(privKey)
	if err != nil {
		return err
	}

	// Construct the transport
	handler := c.buildTransportHandler(ctx)
	tpt, err := c.ctor(
		ctx,
		c.le,
		privKey,
		handler,
	)
	if err != nil {
		return err
	}
	defer tpt.Close()

	// store the transport
	handler.setTransport(tpt)

	// Prepare the transport execution context and its cancellation.
	if c.verbose {
		c.le.Debug("executing transport")
	}
	execCtx, execCtxCancel := context.WithCancel(ctx)
	defer execCtxCancel()

	// Publish the running transport and its loopback link.
	c.bcast.HoldLock(func(broadcast func(), getWaitCh func() <-chan struct{}) {
		// Set the state the resolvers wait on, then wake them.
		c.execCtx = execCtx
		c.peerID = localPeerID
		c.tpt = tpt
		c.loopback = newMountedLink(c.le, c.verbose, link.NewLoopbackLink(execCtx, localPeerID, tpt.GetUUID(),
			func(lnk link.Link, strm stream.Stream, opts stream.OpenOpts) {
				c.HandleIncomingStream(execCtx, tpt, lnk, strm, opts)
			}))
		broadcast()
	})

	// clear the transport state on exit
	defer func() {
		c.bcast.HoldLock(func(broadcast func(), getWaitCh func() <-chan struct{}) {
			// Clear the stopped transport and flush its remaining established links.
			c.execCtx = nil
			c.peerID = ""
			c.tpt = nil
			c.loopback = nil
			for _, link := range c.links {
				c.flushEstablishedLink(link, true)
			}
			broadcast()
		})
	}()

	// start link dialers
	c.linkDialers.SetContext(execCtx, true)
	defer c.linkDialers.ClearContext()

	// execute the transport routine
	err = tpt.Execute(execCtx)
	if err != nil {
		return err
	}

	// Transport exited w/o an error
	<-ctx.Done()
	return context.Canceled
}

// GetTransport returns the controlled transport.
// This may be nil until the transport is constructed.
func (c *Controller) GetTransport(ctx context.Context) (transport.Transport, error) {
	var tpt transport.Transport
	err := c.bcast.Wait(ctx, func(_ func(), _ func() <-chan struct{}) (bool, error) {
		tpt = c.tpt
		return tpt != nil && c.peerID != "", nil
	})
	return tpt, err
}

// waitLoopback waits for the transport and returns its loopback link, with a
// channel that closes when the transport stops and the link with it.
func (c *Controller) waitLoopback(ctx context.Context) (*mountedLink, <-chan struct{}, error) {
	var lb *mountedLink
	var done <-chan struct{}
	err := c.bcast.Wait(ctx, func(_ func(), _ func() <-chan struct{}) (bool, error) {
		lb = c.loopback
		if lb == nil {
			return false, nil
		}
		done = c.execCtx.Done()
		return true, nil
	})
	return lb, done, err
}

// HandleDirective asks if the handler can resolve the directive.
// If the handler can resolve the directive, the handler returns a resolver.
// Otherwise, the handler returns nil.
// Any unexpected errors are returned for logging.
// It is safe to add a reference to the directive during this call.
func (c *Controller) HandleDirective(ctx context.Context, di directive.Instance) ([]directive.Resolver, error) {
	dir := di.GetDirective()
	switch d := dir.(type) {
	case link.EstablishLinkWithPeer:
		return c.resolveEstablishLink(ctx, di, d)
	case transport.LookupTransport:
		return c.resolveLookupTransport(ctx, d)
	case tptaddr.DialTptAddr:
		return c.resolveDialTptAddr(ctx, di, d)
	}

	return nil, nil
}

// HandleIncomingStream handles an incoming stream from a link. It negotiates
// the protocol for the stream, acquires a handler for the protocol, and hands
// the stream to the protocol handler, then returns.
//
// rctx is the link Context, which is canceled when the link is closed.
func (c *Controller) HandleIncomingStream(
	rctx context.Context,
	tpt transport.Transport,
	lnk link.Link,
	strm stream.Stream,
	strmOpts stream.OpenOpts,
) {
	// Assert EstablishLink to keep the stream open during the header exchange.
	_, elRef, err := c.bus.AddDirective(
		rctx,
		link.NewEstablishLinkWithPeer(lnk.GetLocalPeer(), lnk.GetRemotePeer()),
		nil,
	)
	if err == nil {
		defer elRef.Release()
	}

	// Negotiate the stream and hand it to its protocol handler.
	c.serveIncomingStream(rctx, lnk, strm, strmOpts)
}

// serveIncomingStream negotiates and dispatches an incoming stream whose
// caller holds the link's demand meanwhile.
func (c *Controller) serveIncomingStream(
	rctx context.Context,
	lnk link.Link,
	strm stream.Stream,
	strmOpts stream.OpenOpts,
) {
	// Bound the stream header exchange and mounted handler lookup.
	handleDeadline := time.Now().Add(streamHandleTimeout)
	readDeadline := time.Now().Add(streamEstablishTimeout)
	_ = strm.SetReadDeadline(readDeadline)

	// process stream establish header;
	streamEst, err := readStreamEstablishHeader(strm)
	if err != nil {
		if err != io.EOF && err != context.Canceled {
			c.le.WithError(err).Warn("unable to read stream establish header")
		}
		strm.Close()
		return
	}
	_ = strm.SetDeadline(time.Time{})

	// received stream establish header, now, create handlestream directive
	pid := protocol.ID(streamEst.GetProtocolId())
	if err := pid.Validate(); err != nil {
		c.le.
			WithError(err).
			WithField("stream-protocol-id", streamEst.GetProtocolId()).
			Warn("failed to validate protocol id")
		strm.Close()
		return
	}

	// An unreliable stream continues as a message stream on the control
	// stream.
	if streamEst.GetUnreliable() {
		msgLink, ok := lnk.(link.MessageLink)
		if !ok {
			c.le.WithField("protocol-id", pid).Warn("link does not support unreliable streams")
			strm.Close()
			return
		}
		msgs, err := msgLink.AcceptMessageStream(strm)
		if err != nil {
			c.le.WithError(err).WithField("protocol-id", pid).Warn("unable to accept unreliable stream")
			strm.Close()
			return
		}
		strm, strmOpts.Unreliable = msgs, true
	}

	// Wrap the incoming link and stream for the mounted protocol handler.
	var mlnk link.MountedLink = newMountedLink(c.le, c.verbose, lnk)
	var mstrm link.MountedStream = newMountedStream(strm, strmOpts, pid, mlnk)

	// bus is the controller bus
	le := c.loggerForLink(lnk).WithField("protocol-id", pid)
	if c.verbose {
		le.Debug("accepted stream")
	}

	// Request a mounted stream handler for the negotiated protocol and peers.
	dir := link.NewHandleMountedStream(pid, lnk.GetLocalPeer(), mstrm.GetPeerID())

	// Resolve the mounted stream handler before the lookup deadline.
	handleMsCtx, handleMsCtxCancel := context.WithDeadline(rctx, handleDeadline)
	dval, _, dref, err := bus.ExecOneOff(handleMsCtx, c.bus, dir, nil, nil)
	handleMsCtxCancel()
	if err != nil {
		le.WithError(err).Warn("error retrieving stream handler for stream")
		strm.Close()
		return
	}
	defer dref.Release()

	// Require the resolved value to implement the mounted stream handler contract.
	mhnd, ok := dval.GetValue().(link.MountedStreamHandler)
	if !ok {
		c.le.
			WithError(err).
			WithField("protocol-id", pid).
			Warn("stream handler retrieved is not a link.MountedStreamHandler")
		strm.Close()
		return
	}

	// Close the stream when the link closes without parking a goroutine.
	stopCloseOnLinkDone := context.AfterFunc(rctx, func() {
		_ = mstrm.GetStream().Close()
	})

	// Hand the mounted stream to its protocol handler and close it on failure.
	if err := mhnd.HandleMountedStream(rctx, mstrm); err != nil {
		stopCloseOnLinkDone()
		c.le.
			WithError(err).
			WithField("protocol-id", pid).
			Warn("stream handler returned an error")
		strm.Close()
		return
	}

	// stream is now handled by the handler.
}

// DialPeerAddr pushes a new dialer dialing a peer at an address.
// Waits for the transport to be constructed.
// Waits for the link to be established and returns the link.
// If the transport is not a TransportDialer, returns ErrNotTransportDialer.
func (c *Controller) DialPeerAddr(ctx context.Context, peerID peer.ID, opts *dialer.DialerOpts) (link.Link, error) {
	// Validate the peer address and identity before requesting a dial.
	if err := opts.Validate(); err != nil {
		return nil, err
	}
	if err := peerID.Validate(); err != nil {
		return nil, err
	}

	// Wait for the transport that will perform the peer dial.
	tpt, err := c.GetTransport(ctx)
	if err != nil {
		return nil, err
	}

	// Require the constructed transport to support peer address dialing.
	if _, ok := tpt.(dialer.TransportDialer); !ok {
		return nil, dialer.ErrNotTransportDialer
	}

	// Keep the peer address dialer referenced while waiting for its link.
	dial, release := c.acquireLinkDialer(peerID, opts.GetAddress(), opts)
	defer release()
	return dial.awaitLink(ctx)
}

// flushEstablishedLink closes an established link and cleans it up.
// mtx is locked by caller
func (c *Controller) flushEstablishedLink(el *registeredLink, hasNextLink bool) {
	// Report the established link loss through its identifying logger.
	le := c.loggerForLink(el.lnk)
	le.Info("link lost/closed")

	// Remove the closed link from the controller link index.
	delete(c.links, el.lnk.GetUUID())

	// Remove the closed link from its remote peer link group.
	peerID := el.lnk.GetRemotePeer()
	peerLinks := c.linksByPeerID[peerID]
	for i, plnk := range peerLinks {
		if plnk == el {
			if len(peerLinks) == 1 {
				peerLinks = nil
			} else {
				peerLinks[i] = peerLinks[len(peerLinks)-1]
				peerLinks[len(peerLinks)-1] = nil
				peerLinks = peerLinks[:len(peerLinks)-1]
			}
			break
		}
	}
	if len(peerLinks) == 0 {
		delete(c.linksByPeerID, peerID)
	} else {
		c.linksByPeerID[peerID] = peerLinks
	}

	// Retire the link's worker, which ends its streams and closes it.
	// Every link to one peer shares one EstablishLinkWithPeer instance, so
	// keep its demand while another link to the peer remains: closing it
	// would dispose the instance and close those healthy links with it.
	el.session.retire(hasNextLink || len(peerLinks) != 0)

	// clear lnk from any dialers that were resolved with it.
	c.linkDialers.RestartAllRoutines(func(lk linkDialerKey, ld *linkDialer) bool {
		if lk.peerID != peerID {
			return false
		}
		return ld.clearLink(el.lnk) && !hasNextLink
	})
}

// loggerForLink wraps a logger with fields identifying the link.
func (c *Controller) loggerForLink(lnk link.Link) *logrus.Entry {
	return c.le.
		WithField("link-uuid", lnk.GetUUID()).
		WithField("link-peer", lnk.GetRemotePeer().String()).
		WithField("tpt-uuid", lnk.GetTransportUUID())
}

// Close releases any resources used by the controller.
// Error indicates any issue encountered releasing.
func (c *Controller) Close() error {
	return nil
}

// authorizeLinkPeer checks a peer against the current authorization revision.
func (c *Controller) authorizeLinkPeer(ctx context.Context, remotePeer peer.ID) (uint64, error) {
	// Capture the revision before invoking the configured peer authorizer.
	var epoch uint64
	c.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		epoch = c.authEpoch
	})

	// Return the authorization decision with the revision it checked.
	return epoch, c.admitPeer(ctx, remotePeer)
}

// mountLink registers an admitted link, repeating authorization if its epoch changed.
func (c *Controller) mountLink(
	ctx context.Context,
	waitTransport func(context.Context) (transport.Transport, error),
	lnk link.Link,
	epoch uint64,
	authorizeAgain func(link.Link),
) {
	// Capture the link identity before updating the live indexes.
	le := c.loggerForLink(lnk)
	luuid := lnk.GetUUID()
	remotePeer := lnk.GetRemotePeer()

	// Await the constructed transport before accepting the link.
	if _, err := waitTransport(ctx); err != nil {
		le.WithError(err).Warn("link established while transport exited, closing link")
		go lnk.Close()
		return
	}

	// Reconcile the link under the controller broadcast lock.
	c.bcast.HoldLockMaybeAsync(func(broadcast func(), getWaitCh func() <-chan struct{}) {
		// Require an active execution context before registering links.
		execCtx := c.execCtx
		if execCtx == nil {
			le.Warn("link established while transport exited, closing link")
			go lnk.Close()
			return
		}

		// Reject self-dialed links before registration.
		if remotePeer == c.peerID {
			le.Warn("self-dial detected, closing link")
			go lnk.Close()
			return
		}

		// Authorize again when the admitted peers changed meanwhile.
		if c.authEpoch != epoch {
			authorizeAgain(lnk)
			return
		}

		// Reconcile an existing registration before accepting the incoming link.
		el, elOk := c.links[luuid]
		if elOk {
			if el.lnk == lnk {
				// Ignore duplicate callbacks for the same link instance.
				le.Debug("duplicate handle-link-established call")
				return
			}

			// Close the previous link before replacing it.
			le.Debug("closing existing link identical to incoming link")
			c.flushEstablishedLink(el, true)
			broadcast()
		}

		// Build the mounted and established link state.
		mlnk := newMountedLink(c.le, c.verbose, lnk)
		session, err := newEstablishedLink(c.le, execCtx, c.bus, lnk, c.serveIncomingStream, c.removeExitedLink)
		if err != nil {
			c.le.WithError(err).Warn("unable to construct established link")
			go lnk.Close()
			return
		}

		// Publish the new link in both indexes.
		el = &registeredLink{lnk: lnk, mlnk: mlnk, session: session}
		c.links[luuid] = el
		c.linksByPeerID[remotePeer] = append(c.linksByPeerID[remotePeer], el)

		// Report the established link and wake transport state subscribers.
		le.Info("link established")
		broadcast()
	})
}

// removeLink unregisters a lost link and wakes link subscribers.
func (c *Controller) removeLink(lnk link.Link) {
	// Unregister the mounted link.
	c.bcast.HoldLockMaybeAsync(func(broadcast func(), getWaitCh func() <-chan struct{}) {
		// Remove the link by UUID on the common loss path. A replacement
		// registered under the same UUID is not the lost link.
		luuid := lnk.GetUUID()
		if el, elOk := c.links[luuid]; elOk && el.lnk == lnk {
			delete(c.links, luuid)
			c.flushEstablishedLink(el, false)
			broadcast()
			return
		}

		// Fall back to identity comparison if the UUID changed.
		for k, l := range c.links {
			if l.lnk == lnk {
				delete(c.links, k)
				c.flushEstablishedLink(l, false)
				broadcast()
				break
			}
		}
	})
}

// removeExitedLink unregisters a link whose accept loop exited while it is
// still the registered entry. A link lost before mountLink registered it
// reports no later loss, so this removes the entry that would otherwise
// advertise a closed link to the peer forever.
func (c *Controller) removeExitedLink(session *establishedLink) {
	c.bcast.HoldLockMaybeAsync(func(broadcast func(), _ func() <-chan struct{}) {
		el, ok := c.links[session.lnk.GetUUID()]
		if ok && el.session == session {
			c.flushEstablishedLink(el, false)
			broadcast()
		}
	})
}

// snapshotPeerLinks copies a peer's mounted entries and subscribes under the index lock.
func (c *Controller) snapshotPeerLinks(peerID peer.ID, values []*registeredLink) ([]*registeredLink, <-chan struct{}) {
	var waitCh <-chan struct{}
	c.bcast.HoldLock(func(_ func(), getWaitCh func() <-chan struct{}) {
		values = append(values, c.linksByPeerID[peerID]...)
		waitCh = getWaitCh()
	})
	return values, waitCh
}

// _ is a type assertion.
var _ transport.Controller = (*Controller)(nil)
