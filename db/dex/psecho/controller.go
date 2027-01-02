package psecho

import (
	"context"
	"maps"
	"time"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/aperturerobotics/util/broadcast"
	"github.com/aperturerobotics/util/keyed"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/dex"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/link"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/net/protocol"
	"github.com/s4wave/spacewave/net/pubsub"
	"github.com/sirupsen/logrus"
)

// Version is the version of the controller implementation.
var Version = controller.MustParseVersion("0.0.1")

// ControllerID is the ID of the controller.
const ControllerID = "hydra/dex/psecho"

// syncProtocolID is the protocol ID for sync streams.
const syncProtocolID = protocol.ID("hydra/dex/psecho/sync")

// sessionKey identifies a keyed routine for stream management.
type sessionKey struct {
	// PeerID is the remote peer.
	PeerID peer.ID
	// Nonce distinguishes the peer's sessions.
	Nonce uint64
}

// want is a block this node asks its peers for.
type want struct {
	ref *block.BlockRef
	// waiters counts the lookups waiting for the block. The last to leave
	// removes the want.
	waiters int
	// received is closed once done is set.
	received chan struct{}
	// done is set with data once a peer sent the block, which takes the want
	// off the published list. Neither changes after that.
	done bool
	data []byte
}

// wantListLocked returns the refs of the wants no peer has sent yet. The
// caller holds bcast.
func (c *Controller) wantListLocked() map[string]*block.BlockRef {
	refs := make(map[string]*block.BlockRef, len(c.wants))
	for refStr, w := range c.wants {
		if !w.done {
			refs[refStr] = w.ref
		}
	}
	return refs
}

// remotePeerState tracks what a remote peer wants and what to send.
type remotePeerState struct {
	wantRefs  map[string]*block.BlockRef
	lastTS    int64
	sendQueue []*block.BlockRef
	// sending holds the key of each ref in sendQueue or being sent, so a peer
	// that announces a want again does not get the block twice.
	sending map[string]struct{}
}

// enqueue queues the refs that are neither queued nor being sent and returns
// how many it queued. The caller holds bcast.
func (p *remotePeerState) enqueue(refs []*block.BlockRef) int {
	// Queue each ref not already on its way.
	before := len(p.sendQueue)
	for _, ref := range refs {
		key := ref.MarshalString()
		if _, ok := p.sending[key]; ok {
			continue
		}
		p.sending[key] = struct{}{}
		p.sendQueue = append(p.sendQueue, ref)
	}
	return len(p.sendQueue) - before
}

// dequeue takes the oldest queued ref, or nil when none is queued. Call sent
// when done with it. The caller holds bcast.
func (p *remotePeerState) dequeue() *block.BlockRef {
	// Report an empty queue.
	if len(p.sendQueue) == 0 {
		return nil
	}

	// Take the ref out of the backing array, and drop the array once drained,
	// so neither retains a ref already sent.
	ref := p.sendQueue[0]
	p.sendQueue[0] = nil
	p.sendQueue = p.sendQueue[1:]
	if len(p.sendQueue) == 0 {
		p.sendQueue = nil
	}
	return ref
}

// dropQueue forgets the queued refs so a later want queues them again. Refs
// being sent stay marked. The caller holds bcast.
func (p *remotePeerState) dropQueue() {
	for _, ref := range p.sendQueue {
		delete(p.sending, ref.MarshalString())
	}
	p.sendQueue = nil
}

// sent lets a later want for ref queue it again. The caller holds bcast.
func (p *remotePeerState) sent(ref *block.BlockRef) {
	delete(p.sending, ref.MarshalString())
}

// Controller is the pub-sub DEX controller.
type Controller struct {
	le *logrus.Entry
	b  bus.Bus
	cc *Config

	// bcast wakes the publish loop when a want is added. Nothing else
	// broadcasts, so a peer's want list never triggers publishing this one.
	bcast broadcast.Broadcast
	// wants and all fields below it are guarded by bcast.
	wants       map[string]*want
	remotePeers map[peer.ID]*remotePeerState
	incoming    map[sessionKey]link.MountedStream
	// outgoing holds the nonces of each peer's outgoing streams. A stream
	// leaves it in the step that finds its peer's queue empty, or when it exits
	// early. The last to leave takes the queue with it, so a queued ref always
	// has a stream that will take it.
	outgoing  map[peer.ID]map[uint64]struct{}
	nextNonce uint64

	// peerID is set during Execute.
	peerID peer.ID

	incomingKeyed *keyed.Keyed[sessionKey, struct{}]
	outgoingKeyed *keyed.Keyed[sessionKey, struct{}]
}

// NewController constructs a new pub-sub DEX controller.
func NewController(le *logrus.Entry, b bus.Bus, cc *Config) (*Controller, error) {
	c := &Controller{
		le:          le,
		b:           b,
		cc:          cc,
		wants:       make(map[string]*want),
		remotePeers: make(map[peer.ID]*remotePeerState),
		incoming:    make(map[sessionKey]link.MountedStream),
		outgoing:    make(map[peer.ID]map[uint64]struct{}),
	}

	// Forget each stream once it ends, whether or not it failed. A failed
	// outgoing stream is not retried: the peer announces what it still wants,
	// and that starts a new one.
	c.incomingKeyed = keyed.NewKeyed(
		c.buildIncomingRoutine,
		keyed.WithExitLogger[sessionKey, struct{}](le),
		keyed.WithExitCb(func(key sessionKey, _ keyed.Routine, _ struct{}, _ error) {
			c.incomingKeyed.RemoveKey(key)
		}),
	)
	c.outgoingKeyed = keyed.NewKeyed(
		c.buildOutgoingRoutine,
		keyed.WithExitLogger[sessionKey, struct{}](le),
		keyed.WithExitCb(func(key sessionKey, _ keyed.Routine, _ struct{}, _ error) {
			c.outgoingKeyed.RemoveKey(key)
			c.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
				c.releaseOutgoingLocked(key)
			})
		}),
	)
	return c, nil
}

// Execute executes the controller goroutine.
func (c *Controller) Execute(ctx context.Context) error {
	// Resolve the configured peer and private key.
	c.le.Debug("psecho controller running")

	// Parse the configured peer id.
	peerID, err := c.cc.ParsePeerID()
	if err != nil {
		return err
	}

	// Resolve the peer and its private key, releasing the handle after use.
	pr, _, prRef, err := peer.GetPeerWithID(ctx, c.b, peerID, false, nil)
	if err != nil {
		return errors.Wrap(err, "get peer")
	}
	privKey, err := pr.GetPrivKey(ctx)
	if err != nil {
		prRef.Release()
		return err
	}
	peerID = pr.GetPeerID()
	c.peerID = peerID
	prRef.Release()

	// Bind the stream routines to the controller lifecycle.
	c.incomingKeyed.SetContext(ctx, true)
	c.outgoingKeyed.SetContext(ctx, true)

	// Subscribe to the configured pub-sub channel.
	sub, _, subRef, err := pubsub.ExBuildChannelSubscription(
		ctx, c.b, false, c.cc.GetPubsubChannelId(), privKey, nil,
	)
	if err != nil {
		return err
	}
	defer subRef.Release()

	// Register message handling and start want-list publishing.
	relHandler := sub.AddHandler(func(m pubsub.Message) {
		c.handleIncomingMessage(ctx, m, privKey)
	})
	defer relHandler()

	// Start the want-list publish loop.
	go c.publishLoop(ctx, sub)

	// Wait for controller cancellation, and close the streams that no routine
	// claims after it.
	<-ctx.Done()
	c.closeQueuedStreams()
	return ctx.Err()
}

// closeQueuedStreams closes the incoming streams that no routine has claimed.
func (c *Controller) closeQueuedStreams() {
	// Take the whole queue.
	var queued map[sessionKey]link.MountedStream
	c.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		queued = maps.Clone(c.incoming)
		clear(c.incoming)
	})

	// Close each stream outside the lock.
	for _, ms := range queued {
		ms.GetStream().Close()
	}
}

// publishLoop publishes the want list when a want is added, and again on each
// debounce interval while it is not empty. Pub-sub messages can be lost, such
// as before the subscription is established, so announcing again ensures
// delivery.
func (c *Controller) publishLoop(ctx context.Context, sub pubsub.Subscription) {
	// Arm the timer only while a want is outstanding.
	debounce := time.Duration(c.cc.GetPublishDebounceMsOrDefault()) * time.Millisecond
	timer := time.NewTimer(debounce)
	timer.Stop()
	defer timer.Stop()

	// Publish on each addition and interval until the controller stops.
	for {
		// Read the want list with the channel that reports the next addition,
		// so a want added while publishing is published next.
		var ch <-chan struct{}
		var refs map[string]*block.BlockRef
		c.bcast.HoldLock(func(_ func(), getWaitCh func() <-chan struct{}) {
			ch = getWaitCh()
			refs = c.wantListLocked()
		})

		// Publish it, unless nothing is wanted.
		var again <-chan time.Time
		if len(refs) != 0 {
			if err := c.publishWantList(sub, refs); err != nil {
				c.le.WithError(err).Warn("publish wantlist failed")
			}
			timer.Reset(debounce)
			again = timer.C
		}

		// Wait for another want or the next announcement.
		select {
		case <-ctx.Done():
			return
		case <-ch:
		case <-again:
		}
	}
}

// HandleDirective asks if the handler can resolve the directive.
func (c *Controller) HandleDirective(
	ctx context.Context,
	di directive.Instance,
) ([]directive.Resolver, error) {
	switch d := di.GetDirective().(type) {
	case dex.LookupBlockFromNetwork:
		return c.resolveLookupBlockFromNetwork(ctx, di, d)
	case link.HandleMountedStream:
		return c.resolveHandleMountedStream(ctx, di, d)
	}
	return nil, nil
}

// resolveHandleMountedStream resolves a HandleMountedStream directive.
func (c *Controller) resolveHandleMountedStream(
	_ context.Context,
	_ directive.Instance,
	dir link.HandleMountedStream,
) ([]directive.Resolver, error) {
	if dir.HandleMountedStreamProtocolID() != syncProtocolID {
		return nil, nil
	}
	return directive.Resolvers(directive.NewValueResolver(
		[]link.MountedStreamHandler{c},
	)), nil
}

// HandleMountedStream handles an incoming mounted stream.
func (c *Controller) HandleMountedStream(
	ctx context.Context,
	ms link.MountedStream,
) error {
	// Register the incoming stream under a fresh session key.
	from := ms.GetPeerID()
	var key sessionKey
	c.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		c.nextNonce++
		key = sessionKey{PeerID: from, Nonce: c.nextNonce}
		c.incoming[key] = ms
	})
	c.incomingKeyed.SetKey(key, true)
	return nil
}

// handleIncomingMessage processes a pub-sub message from a remote peer.
func (c *Controller) handleIncomingMessage(
	ctx context.Context,
	m pubsub.Message,
	privKey crypto.PrivKey,
) {
	// Ignore unauthenticated messages and echoes of the local peer's
	// messages.
	if !m.GetAuthenticated() || m.GetFrom().MatchesPrivateKey(privKey) {
		return
	}

	// Decode the authenticated pub-sub message.
	var msg PubSubMessage
	if err := msg.UnmarshalVT(m.GetData()); err != nil {
		c.le.WithError(err).Warn("cannot parse pubsub message")
		return
	}

	// Read the sender identity and message timestamp.
	from := m.GetFrom()
	ts := msg.GetTimestampUnixNano()

	// Reconcile the remote peer want-list snapshot.
	c.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		// Reconcile the remote peer state against the message snapshot.
		rp, ok := c.remotePeers[from]
		if msg.GetWantEmpty() {
			delete(c.remotePeers, from)
			return
		}
		if !ok {
			rp = &remotePeerState{
				wantRefs: make(map[string]*block.BlockRef),
				sending:  make(map[string]struct{}),
			}
			c.remotePeers[from] = rp
		}
		if ts <= rp.lastTS {
			return
		}
		rp.lastTS = ts

		// Replace wantlist with snapshot from message, without the refs that
		// name no block: one would fail the batch check of all the others.
		rp.wantRefs = make(map[string]*block.BlockRef, len(msg.GetWantRefs()))
		for _, ref := range msg.GetWantRefs() {
			if ref.Validate(false) != nil {
				continue
			}
			rp.wantRefs[ref.MarshalString()] = ref
		}

		// Process clear refs.
		for _, ref := range msg.GetClearRefs() {
			delete(rp.wantRefs, ref.MarshalString())
		}
	})

	// Check the local bucket and queue blocks for the remote peer.
	c.checkAndQueueBlocks(ctx, from)
}

// checkAndQueueBlocks checks the local bucket for wanted blocks and queues them.
func (c *Controller) checkAndQueueBlocks(ctx context.Context, pid peer.ID) {
	// Snapshot the wanted refs that are not already on their way.
	var wants []*block.BlockRef
	c.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		rp, ok := c.remotePeers[pid]
		if !ok {
			return
		}
		for key, ref := range rp.wantRefs {
			if _, ok := rp.sending[key]; !ok {
				wants = append(wants, ref)
			}
		}
	})
	if len(wants) == 0 {
		return
	}

	// Open the bucket lookup handle for existence checks.
	lk, rel, err := c.getBucketLookup(ctx)
	if err != nil || lk == nil {
		return
	}
	defer rel()

	// Keep only the wanted blocks stored locally.
	queued, err := filterLocalExistingBlocks(ctx, lk, wants)
	if err != nil {
		c.le.WithError(err).Warn("failed to check local wanted blocks")
		return
	}
	if len(queued) == 0 {
		return
	}

	// Send the peer the blocks this node holds.
	c.queueSends(pid, queued)
}

// queueSends queues refs for a peer and starts a stream for each ref it
// queued, up to the peer's stream limit.
func (c *Controller) queueSends(pid peer.ID, refs []*block.BlockRef) {
	// Queue the refs and reserve a place for each stream to start.
	maxStreams := int(c.cc.GetMaxConcurrentStreamsOrDefault())
	var starts []sessionKey
	c.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		// Skip a peer that no longer wants anything.
		rp, ok := c.remotePeers[pid]
		if !ok {
			return
		}

		// Reserve places while the peer has room; running streams take the rest.
		for range rp.enqueue(refs) {
			streams := c.outgoing[pid]
			if len(streams) >= maxStreams {
				return
			}
			if streams == nil {
				streams = make(map[uint64]struct{}, 1)
				c.outgoing[pid] = streams
			}
			c.nextNonce++
			streams[c.nextNonce] = struct{}{}
			starts = append(starts, sessionKey{PeerID: pid, Nonce: c.nextNonce})
		}
	})

	// Start the streams without holding bcast.
	for _, key := range starts {
		c.outgoingKeyed.SetKey(key, true)
	}
}

// nextSend takes the next ref queued for the stream's peer and the state to
// report it sent to. With none queued it returns nil and ends the stream's
// place in outgoing.
func (c *Controller) nextSend(key sessionKey) (ref *block.BlockRef, rp *remotePeerState) {
	c.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		if rp = c.remotePeers[key.PeerID]; rp != nil {
			ref = rp.dequeue()
		}
		if ref == nil {
			c.releaseOutgoingLocked(key)
		}
	})
	return ref, rp
}

// releaseOutgoingLocked ends a stream's place in outgoing, once however often
// it is called. When the peer's last stream leaves refs queued, it drops them
// so the peer's next announcement queues them on new streams. The caller holds
// bcast.
func (c *Controller) releaseOutgoingLocked(key sessionKey) {
	// Skip a stream that already left.
	streams := c.outgoing[key.PeerID]
	if _, ok := streams[key.Nonce]; !ok {
		return
	}

	// Leave the queue to the peer's other streams, if any.
	delete(streams, key.Nonce)
	if len(streams) != 0 {
		return
	}

	// Drop the queue that no stream is left to take.
	delete(c.outgoing, key.PeerID)
	if rp := c.remotePeers[key.PeerID]; rp != nil {
		rp.dropQueue()
	}
}

// GetControllerInfo returns information about the controller.
func (c *Controller) GetControllerInfo() *controller.Info {
	return controller.NewInfo(
		ControllerID,
		Version,
		"pub-sub data exchange controller",
	)
}

// Close releases any resources used by the controller.
func (c *Controller) Close() error {
	return nil
}

// _ is a type assertion
var _ link.MountedStreamHandler = (*Controller)(nil)

// _ is a type assertion
var _ controller.Controller = (*Controller)(nil)
