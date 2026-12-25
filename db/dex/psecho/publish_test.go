package psecho

import (
	"crypto/rand"
	"io"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/net/pubsub"
	"github.com/sirupsen/logrus"
)

// countSubscription counts the want lists published on it.
type countSubscription struct {
	pubsub.Subscription
	// published counts Publish calls.
	published atomic.Int32
}

// Publish counts the message.
func (s *countSubscription) Publish([]byte) error {
	s.published.Add(1)
	return nil
}

// testMessage is an authenticated pub-sub message.
type testMessage struct {
	from peer.ID
	data []byte
}

// GetFrom returns the sender.
func (m *testMessage) GetFrom() peer.ID { return m.from }

// GetAuthenticated reports a verified sender.
func (m *testMessage) GetAuthenticated() bool { return true }

// GetData returns the message body.
func (m *testMessage) GetData() []byte { return m.data }

// newTestController builds a controller without a bus that logs nothing.
func newTestController(tb testing.TB) *Controller {
	tb.Helper()
	log := logrus.New()
	log.SetOutput(io.Discard)
	c, err := NewController(logrus.NewEntry(log), nil, &Config{BucketId: "bucket"})
	if err != nil {
		tb.Fatal(err)
	}
	return c
}

// TestRemoteWantListDoesNotPublish checks that receiving a peer's want list
// does not publish the local one. Two peers that each want a block the other
// lacks would otherwise answer every announcement with another at once.
func TestRemoteWantListDoesNotPublish(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Want one block and settle its first announcement.
		c, sub := newTestController(t), &countSubscription{}
		key, _, err := crypto.GenerateEd25519Key(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		ref, err := block.BuildBlockRef([]byte("wanted"), nil)
		if err != nil {
			t.Fatal(err)
		}
		c.wants[ref.MarshalString()] = &want{ref: ref, waiters: 1, received: make(chan struct{})}
		go c.publishLoop(t.Context(), sub)
		time.Sleep(defaultPublishDebounceMs*time.Millisecond + time.Millisecond)
		synctest.Wait()
		before := sub.published.Load()
		if before == 0 {
			t.Fatal("want list was not announced")
		}

		// Receive many remote want lists before the next announcement is due.
		for i := range 50 {
			data, err := (&PubSubMessage{TimestampUnixNano: int64(i) + 1}).MarshalVT()
			if err != nil {
				t.Fatal(err)
			}
			c.handleIncomingMessage(t.Context(), &testMessage{from: "remote", data: data}, key)
			synctest.Wait()
		}
		if n := sub.published.Load() - before; n != 0 {
			t.Fatalf("remote want lists published the local list %d times", n)
		}

		// The periodic announcement still runs.
		time.Sleep(defaultPublishDebounceMs * time.Millisecond)
		synctest.Wait()
		if sub.published.Load() == before {
			t.Fatal("want list was not announced again")
		}
	})
}

// TestReannouncedWantSentOnce checks that a ref is queued once until its send
// ends, and that the stream that drains the queue returns its place.
func TestReannouncedWantSentOnce(t *testing.T) {
	// Announce the same wants many times.
	c, pid := newTestController(t), peer.ID("remote")
	refs := []*block.BlockRef{mustTestBlockRef(t, "first"), mustTestBlockRef(t, "second")}
	rp := &remotePeerState{sending: make(map[string]struct{})}
	c.remotePeers[pid] = rp
	for range 20 {
		c.queueSends(pid, refs)
	}
	if len(rp.sendQueue) != 2 || len(c.outgoing[pid]) != 2 {
		t.Fatalf("queued %d refs on %d streams, want 2 on 2", len(rp.sendQueue), len(c.outgoing[pid]))
	}

	// A ref being sent is not queued again until the send ends.
	streams := []sessionKey{{PeerID: pid, Nonce: 1}, {PeerID: pid, Nonce: 2}}
	first, state := c.nextSend(streams[0])
	if first != refs[0] || state != rp {
		t.Fatalf("took %v, want the first ref", first)
	}
	rp.enqueue(refs)
	if len(rp.sendQueue) != 1 {
		t.Fatalf("%d refs queued during a send, want 1", len(rp.sendQueue))
	}
	rp.sent(first)
	rp.enqueue(refs)
	if len(rp.sendQueue) != 2 {
		t.Fatalf("%d refs queued after a send, want 2", len(rp.sendQueue))
	}

	// Each stream returns its place when it finds the queue empty.
	for _, key := range streams {
		if ref, _ := c.nextSend(key); ref == nil {
			t.Fatal("queued ref was not taken")
		}
	}
	for _, key := range streams {
		if ref, _ := c.nextSend(key); ref != nil {
			t.Fatal("empty queue returned a ref")
		}
	}
	if len(c.outgoing) != 0 {
		t.Fatalf("ended streams keep %v", c.outgoing)
	}
}

// _ is a type assertion.
var (
	_ pubsub.Subscription = (*countSubscription)(nil)
	_ pubsub.Message      = (*testMessage)(nil)
)
