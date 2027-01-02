package floodsub

import (
	"strconv"
	"testing"

	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/net/pubsub"
)

// TestReplacedStreamCannotSubscribe checks that a late packet on a replaced
// stream leaves no subscription behind, since only the current stream's end
// removes the peer's subscriptions.
func TestReplacedStreamCannotSubscribe(t *testing.T) {
	// Replace a peer's stream.
	m := newTestFloodSub(t)
	tpl := pubsub.PeerLinkTuple{PeerID: peer.ID("remote"), LinkID: 1}
	old := &streamHandler{m: m, le: m.le, tpl: tpl}
	current := &streamHandler{m: m, le: m.le, tpl: tpl}
	m.peers[tpl] = current

	// Read a subscription from each.
	old.handleSubscriptions([]*SubscriptionOpts{{ChannelId: "old", Subscribe: true}})
	current.handleSubscriptions([]*SubscriptionOpts{{ChannelId: "current", Subscribe: true}})
	if _, ok := m.peerChannels["old"]; ok {
		t.Error("the replaced stream subscribed its peer")
	}
	if _, ok := m.peerChannels["current"]; !ok {
		t.Error("the current stream did not subscribe its peer")
	}
}

// BenchmarkPeerDisconnect measures removing a peer with one channel while other
// peers subscribe to many.
func BenchmarkPeerDisconnect(b *testing.B) {
	for _, n := range []int{1_000, 10_000} {
		b.Run("channels="+strconv.Itoa(n), func(b *testing.B) {
			// Subscribe another peer to every channel.
			m := newBenchFloodSub(b)
			busy := &streamHandler{m: m, le: m.le, tpl: pubsub.PeerLinkTuple{PeerID: peer.ID("busy"), LinkID: 1}}
			m.peers[busy.tpl] = busy
			subs := make([]*SubscriptionOpts, n)
			for i := range subs {
				subs[i] = &SubscriptionOpts{ChannelId: strconv.Itoa(i), Subscribe: true}
			}
			busy.handleSubscriptions(subs)

			// Subscribe and remove the peer.
			s := &streamHandler{m: m, le: m.le, tpl: pubsub.PeerLinkTuple{PeerID: peer.ID("remote"), LinkID: 2}}
			m.peers[s.tpl] = s
			for b.Loop() {
				s.handleSubscriptions(subs[:1])
				m.mtx.Lock()
				m.removePeerChannelsLocked(s.tpl)
				m.mtx.Unlock()
			}
		})
	}
}
