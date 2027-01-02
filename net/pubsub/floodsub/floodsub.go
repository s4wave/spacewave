package floodsub

import (
	"context"
	"sync"
	"time"

	"github.com/aperturerobotics/util/broadcast"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/hash"
	"github.com/s4wave/spacewave/net/link"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/net/protocol"
	"github.com/s4wave/spacewave/net/pubsub"
	pubmessage "github.com/s4wave/spacewave/net/pubsub/util/pubmessage"
	stream_packet "github.com/s4wave/spacewave/net/stream/packet"
	"github.com/sirupsen/logrus"
	"golang.org/x/sync/errgroup"
)

// maxMessageSize constrains the message buffer allocation size.
// Set to 2MB.
const maxMessageSize = 2000000

const (
	// FloodSubID is the FloodSub pubsub protocol identifier.
	FloodSubID = protocol.ID("bifrost/floodsub")
)

// FloodSub implements the FloodSub router.
//
// TODO bind to a specific peer
type FloodSub struct {
	// conf is the config.
	conf *Config
	// le is the logger.
	le *logrus.Entry
	// handler is the pubsub handler.
	handler pubsub.PubSubHandler
	// wakeCh wakes the execute loop.
	wakeCh chan struct{}
	// publishCh is for publishing messages.
	publishCh chan *publishChMsg
	// seen tracks recently seen message IDs until their expiry.
	// guarded by mtx
	seen seenMessages

	// peerChanges wakes subscription-readiness consumers under mtx.
	peerChanges broadcast.Broadcast
	mtx         sync.Mutex
	// peers are the complete set of executing remote peer streams that
	// FloodSub can use to contact next-hop peers. The set is the
	// "working set" of peers.
	peers map[pubsub.PeerLinkTuple]*streamHandler
	// channels are active local channel subscriptions.
	// key: channel ID
	channels map[string]map[*subscription]struct{}
	// peerChannels tracks which topics each peer is subscribed to.
	peerChannels map[string]map[pubsub.PeerLinkTuple]struct{}
	// channelsByPeer lists the topics that peerChannels records for each peer.
	channelsByPeer map[pubsub.PeerLinkTuple]map[string]struct{}

	// incSessions are sessions that were just added and haven't been executed yet.
	// if !streamHandler.initiator -> push to peers map when executing
	incSessions []*streamHandler
}

// publishChMsg is a message queued for publishing.
type publishChMsg struct {
	msg *peer.SignedMsg
	// origin is the peer that signed msg.
	origin      peer.ID
	prevHopPeer peer.ID
	channelID   string
}

// NewFloodSub constructs a new FloodSub PubSub router.
func NewFloodSub(
	ctx context.Context,
	le *logrus.Entry,
	handler pubsub.PubSubHandler,
	cc *Config,
) (pubsub.PubSub, error) {
	return &FloodSub{
		le:      le,
		conf:    cc,
		handler: handler,

		wakeCh:    make(chan struct{}, 1),
		peers:     make(map[pubsub.PeerLinkTuple]*streamHandler),
		channels:  make(map[string]map[*subscription]struct{}),
		publishCh: make(chan *publishChMsg, 16),
		seen:      newSeenMessages(),

		peerChannels:   make(map[string]map[pubsub.PeerLinkTuple]struct{}),
		channelsByPeer: make(map[pubsub.PeerLinkTuple]map[string]struct{}),
	}, nil
}

// Execute reconciles topology at known deadlines while continuously handling publications.
func (m *FloodSub) Execute(ctx context.Context) error {
	// Run FloodSub sessions until router shutdown closes and joins them.
	m.le.Debug("floodsub starting")
	var sessions errgroup.Group
	defer func() {
		m.Close()
		sessions.Wait()
	}()

	// Timers are armed only for pending changes and known message expirations.
	reconcile := time.NewTimer(time.Hour)
	reconcile.Stop()
	defer reconcile.Stop()

	// Track the next expiry of FloodSub message deduplication records.
	expire := time.NewTimer(time.Hour)
	expire.Stop()
	defer expire.Stop()

	// Reconcile initial subscriptions before accepting router events.
	var reconcileCh, expireCh <-chan time.Time
	published := make(map[string]struct{})
	m.reconcile(ctx, published, &sessions)

	// Dispatch publications, topology changes, and known message expirations.
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case pubMsg := <-m.publishCh:
			m.execPublish(pubMsg.prevHopPeer, pubMsg)
			if expireCh == nil {
				expire.Reset(seenMessageTTL)
				expireCh = expire.C
			}
		case <-m.wakeCh:
			if reconcileCh == nil {
				reconcile.Reset(100 * time.Millisecond)
				reconcileCh = reconcile.C
			}
		case <-reconcileCh:
			reconcileCh = nil
			m.reconcile(ctx, published, &sessions)
		case <-expireCh:
			expireCh = nil
			m.mtx.Lock()
			next := m.seen.expire(time.Now())
			m.mtx.Unlock()
			if !next.IsZero() {
				expire.Reset(time.Until(next))
				expireCh = expire.C
			}
		}
	}
}

// reconcile starts pending streams and publishes coalesced subscription changes.
// The Execute goroutine owns published and sessions.
func (m *FloodSub) reconcile(ctx context.Context, published map[string]struct{}, sessions *errgroup.Group) {
	// Hold the FloodSub topology stable while reconciling peer streams.
	m.mtx.Lock()
	defer m.mtx.Unlock()

	// Queue initial subscriptions before each stream's writer starts.
	for _, s := range m.incSessions {
		if m.peers[s.tpl] != s {
			s.stream.Close()
			continue
		}
		s.ctx, s.ctxCancel = context.WithCancel(ctx)
		initial := make([]*SubscriptionOpts, 0, len(m.channels))
		for id, refs := range m.channels {
			if len(refs) != 0 {
				initial = append(initial, &SubscriptionOpts{ChannelId: id, Subscribe: true})
			}
		}
		s.queueSubscriptions(initial)
		sessions.Go(func() error {
			// Run the peer session and report unexpected termination.
			if err := s.executeSession(); err != nil && !errors.Is(err, context.Canceled) {
				s.le.WithError(err).Debug("session exited")
			}

			// Remove the finished stream only if it is still the peer's active session.
			m.mtx.Lock()
			if m.peers[s.tpl] == s {
				delete(m.peers, s.tpl)
				m.removePeerChannelsLocked(s.tpl)
			}
			m.mtx.Unlock()
			return nil
		})
	}
	m.incSessions = nil

	// Retain only the final desired state for each peer.
	// No peer queue is awaited.
	var changes []*SubscriptionOpts
	for id, refs := range m.channels {
		_, announced := published[id]
		if len(refs) == 0 {
			if announced {
				changes = append(changes, &SubscriptionOpts{ChannelId: id})
				delete(published, id)
			}
			delete(m.channels, id)
			continue
		}
		if !announced {
			published[id] = struct{}{}
			changes = append(changes, &SubscriptionOpts{ChannelId: id, Subscribe: true})
		}
	}
	if len(changes) == 0 {
		return
	}

	// Queue the coalesced channel changes on every running peer stream.
	for _, peer := range m.peers {
		if peer.ctx != nil {
			peer.queueSubscriptions(changes)
		}
	}
}

// execPublish publishes a message.
func (m *FloodSub) execPublish(prevHopPeerID peer.ID, pubMsg *publishChMsg) {
	// Prepare the publication packet and identify its channel and origin.
	pkt := &Packet{
		Publish: []*peer.SignedMsg{
			pubMsg.msg,
		},
	}
	chid := pubMsg.channelID

	// Snapshot running channel peers other than the publication's previous hops.
	var targets []*streamHandler
	m.mtx.Lock()
	for pid := range m.peerChannels[chid] {
		if pid.PeerID == pubMsg.origin || pid.PeerID == prevHopPeerID {
			continue
		}
		// skip peers whose session has not started executing yet
		if peer, ok := m.peers[pid]; ok && peer.ctx != nil {
			targets = append(targets, peer)
		}
	}
	m.mtx.Unlock()

	// Offer the publication to each peer without waiting on a slow writer.
	for _, peer := range targets {
		if !peer.tryWritePacket(pkt) {
			peer.le.
				WithField("channel-id", chid).
				Debug("dropped publish to slow peer")
		}
	}
}

// addPeerChannelLocked records that a peer subscribed to chid and reports
// whether the subscription is new. Expects m.mtx to be held.
func (m *FloodSub) addPeerChannelLocked(tpl pubsub.PeerLinkTuple, chid string) bool {
	// Record the peer under the channel.
	peers := m.peerChannels[chid]
	if peers == nil {
		peers = make(map[pubsub.PeerLinkTuple]struct{})
		m.peerChannels[chid] = peers
	}
	if _, ok := peers[tpl]; ok {
		return false
	}
	peers[tpl] = struct{}{}

	// Record the channel under the peer.
	channels := m.channelsByPeer[tpl]
	if channels == nil {
		channels = make(map[string]struct{})
		m.channelsByPeer[tpl] = channels
	}
	channels[chid] = struct{}{}
	return true
}

// removePeerChannelLocked removes a peer's subscription to chid and reports
// whether there was one. Expects m.mtx to be held.
func (m *FloodSub) removePeerChannelLocked(tpl pubsub.PeerLinkTuple, chid string) bool {
	// Remove the peer from the channel.
	peers := m.peerChannels[chid]
	if _, ok := peers[tpl]; !ok {
		return false
	}
	delete(peers, tpl)
	if len(peers) == 0 {
		delete(m.peerChannels, chid)
	}

	// Remove the channel from the peer.
	channels := m.channelsByPeer[tpl]
	delete(channels, chid)
	if len(channels) == 0 {
		delete(m.channelsByPeer, tpl)
	}
	return true
}

// removePeerChannelsLocked removes a peer from all peer channel subscriptions.
// It visits only that peer's channels. Expects m.mtx to be held.
func (m *FloodSub) removePeerChannelsLocked(tpl pubsub.PeerLinkTuple) {
	for chid := range m.channelsByPeer[tpl] {
		m.removePeerChannelLocked(tpl, chid)
	}
}

// AddSubscription adds a channel subscription, returning a subscription handle.
func (m *FloodSub) AddSubscription(ctx context.Context, privKey crypto.PrivKey, channelID string) (pubsub.Subscription, error) {
	// Require a channel identifier for the FloodSub subscription.
	if channelID == "" {
		return nil, errors.New("channel id must be specified")
	}

	// Derive the subscription peer identity from its signing key.
	peerID, err := peer.IDFromPrivateKey(privKey)
	if err != nil {
		return nil, err
	}

	// Construct the local channel subscription and its handler set.
	ns := &subscription{
		ctx:       ctx,
		m:         m,
		channelID: channelID,
		handlers:  make(map[*subscriptionHandler]struct{}),
		privKey:   privKey,
		peerID:    peerID,
	}

	// Register the subscription and announce a newly active channel.
	m.mtx.Lock()
	subs := m.channels[channelID]
	if subs == nil {
		subs = make(map[*subscription]struct{})
		defer m.wake()
		m.channels[channelID] = subs
		m.le.
			WithField("channel-id", channelID).
			WithField("sub-peer-id", peerID.String()).
			Info("subscribed to channel")
	}
	subs[ns] = struct{}{}
	m.mtx.Unlock()
	return ns, nil
}

// AddPeerStream adds a negotiated peer stream.
// The pubsub should communicate over the stream.
func (m *FloodSub) AddPeerStream(
	tpl pubsub.PeerLinkTuple,
	initiator bool,
	mstrm link.MountedStream,
) {
	// Wrap the negotiated peer stream with its publication and subscription queues.
	le := m.le.WithField("peer", tpl.PeerID.String())
	sh := &streamHandler{
		m:      m,
		le:     le,
		tpl:    tpl,
		peerID: mstrm.GetPeerID(),

		packetCh:  make(chan *Packet, 32),
		subWake:   make(chan struct{}, 1),
		stream:    stream_packet.NewSession(mstrm.GetStream(), maxMessageSize),
		initiator: initiator,
	}

	// Replace the previous peer session under the FloodSub topology lock.
	m.mtx.Lock()
	if e, ok := m.peers[tpl]; ok {
		if e.ctxCancel != nil {
			e.ctxCancel()
		}
	}
	m.peers[tpl] = sh

	// Schedule the new peer session for execution and wake reconciliation.
	m.incSessions = append(m.incSessions, sh)
	m.mtx.Unlock()
	m.wake()
}

// Publish writes to the channel with a private key.
func (m *FloodSub) Publish(
	ctx context.Context,
	channelID string,
	privKey crypto.PrivKey,
	data []byte,
) error {
	// Select the configured publication hash, defaulting to SHA256.
	pht := m.conf.GetPublishHashType()
	if pht == hash.HashType_HashType_UNKNOWN {
		pht = hash.HashType_HashType_SHA256
	}

	// Sign the channel publication with its selected hash algorithm.
	msg, inner, err := pubmessage.NewPubMessage(channelID, privKey, pht, data)
	if err != nil {
		return err
	}

	// Identify the publishing peer from its signing key.
	pid, err := peer.IDFromPrivateKey(privKey)
	if err != nil {
		return err
	}

	// Deliver the signed publication through FloodSub's normal message path.
	m.handleValidMessage(ctx, pid, pid, msg.ComputeMessageID(), msg, inner)
	return nil
}

// Close closes the pubsub.
func (m *FloodSub) Close() {
	// Cancel active peer sessions under the FloodSub topology lock.
	m.mtx.Lock()
	for pid, s := range m.peers {
		if s.ctxCancel != nil {
			s.ctxCancel()
		}
		delete(m.peers, pid)
	}

	// Close queued peer streams and clear the pending session list.
	for _, s := range m.incSessions {
		if s.stream != nil {
			s.stream.Close()
		}
	}
	m.incSessions = nil
	m.mtx.Unlock()
}

// hasSeen reports whether a valid message with msgID was already handled.
func (m *FloodSub) hasSeen(msgID string) bool {
	m.mtx.Lock()
	defer m.mtx.Unlock()
	return m.seen.has(msgID, time.Now())
}

// handleValidMessage handles a valid message, repeating it to other peers and handlers.
// origin is the peer that signed pkt and msgID is pkt's message ID.
func (m *FloodSub) handleValidMessage(
	ctx context.Context,
	prevHopPeer peer.ID,
	origin peer.ID,
	msgID string,
	pkt *peer.SignedMsg,
	pktInner *pubmessage.PubMessageInner,
) {
	// Identify the publication channel for local delivery and forwarding.
	channelID := pktInner.GetChannel()

	// Record the message ID and report whether it was already seen.
	m.mtx.Lock()
	added := m.seen.add(msgID, time.Now())
	m.mtx.Unlock()
	if !added {
		return
	}
	msg := pubmessage.NewMessage(origin, pktInner)

	// Snapshot the subscriptions, then deliver to each handler set.
	// Handlers must not block, so they run on the calling goroutine.
	m.mtx.Lock()
	subs := make([]*subscription, 0, len(m.channels[channelID]))
	for sub := range m.channels[channelID] {
		subs = append(subs, sub)
	}
	m.mtx.Unlock()
	for _, ss := range subs {
		ss.mtx.Lock()
		for s := range ss.handlers {
			s.cb(msg)
		}
		ss.mtx.Unlock()
	}

	// Queue the validated publication for forwarding until the caller cancels.
	select {
	case m.publishCh <- &publishChMsg{
		msg:         pkt,
		origin:      origin,
		channelID:   channelID,
		prevHopPeer: prevHopPeer,
	}:
	case <-ctx.Done():
	}
}

// wake wakes the controller.
func (m *FloodSub) wake() {
	select {
	case m.wakeCh <- struct{}{}:
	default:
	}
}

// WaitForPeerSubscription waits until a peer announces channelID.
// It observes the router's subscription state without polling or publishing probes.
func (m *FloodSub) WaitForPeerSubscription(ctx context.Context, channelID string, id peer.ID) error {
	for {
		m.mtx.Lock()
		var wait <-chan struct{}
		m.peerChanges.HoldLock(func(_ func(), getWait func() <-chan struct{}) { wait = getWait() })
		found := false
		for tuple := range m.peerChannels[channelID] {
			if tuple.PeerID == id {
				found = true
				break
			}
		}
		m.mtx.Unlock()
		if found {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-wait:
		}
	}
}

// _ is a type assertion
var _ pubsub.PubSub = (*FloodSub)(nil)
