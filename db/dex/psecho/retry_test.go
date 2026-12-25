package psecho

import (
	"context"
	"crypto/rand"
	"io"
	"net"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/aperturerobotics/controllerbus/controller"
	controllerbus_core "github.com/aperturerobotics/controllerbus/core"
	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	dex_session "github.com/s4wave/spacewave/db/dex/session"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/link"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/net/protocol"
	"github.com/s4wave/spacewave/net/stream"
)

const (
	// linkFailsOpen fails to open a stream.
	linkFailsOpen int32 = iota
	// linkFailsSend opens streams that fail every write.
	linkFailsSend
	// linkWorks opens streams whose blocks arrive on received.
	linkWorks
)

// retryLink is a link whose streams can be made to fail.
type retryLink struct {
	link.MountedLink
	// mode is one of the link constants above.
	mode atomic.Int32
	// opened counts the streams asked for.
	opened atomic.Int32
	// received has the ref of each block the remote peer received.
	received chan string
}

// GetLinkUUID returns a fixed id.
func (l *retryLink) GetLinkUUID() uint64 { return 1 }

// OpenMountedStream opens a stream that behaves as the mode says.
func (l *retryLink) OpenMountedStream(context.Context, protocol.ID, stream.OpenOpts) (link.MountedStream, error) {
	// Fail to open when asked to.
	l.opened.Add(1)
	mode := l.mode.Load()
	if mode == linkFailsOpen {
		return nil, errors.New("open failed")
	}

	// Close the remote end first when sends must fail.
	local, remote := net.Pipe()
	if mode == linkFailsSend {
		_ = remote.Close()
		return &retryStream{strm: local}, nil
	}

	// Receive blocks until the local end closes.
	go func() {
		defer remote.Close()
		sess := dex_session.NewDexSession(remote, 1024, defaultMaxBlockSize)
		for {
			_, ref, _, err := sess.ReceiveBlock(defaultMaxBlockSize)
			if err != nil {
				return
			}
			l.received <- ref.MarshalString()
		}
	}()
	return &retryStream{strm: local}, nil
}

// retryStream is a stream opened on a retryLink.
type retryStream struct {
	link.MountedStream
	// strm is the local end.
	strm stream.Stream
}

// GetStream returns the local end.
func (s *retryStream) GetStream() stream.Stream { return s.strm }

// retryBucket is a local bucket holding blocks by ref.
type retryBucket struct {
	bucket_lookup.Handle
	bucket_lookup.Lookup
	// blocks is not changed once the test starts.
	blocks map[string][]byte
}

// GetLookup returns the bucket itself.
func (b *retryBucket) GetLookup(context.Context) (bucket_lookup.Lookup, error) { return b, nil }

// LookupBlock returns a held block.
func (b *retryBucket) LookupBlock(_ context.Context, ref *block.BlockRef, _ ...bucket_lookup.LookupBlockOption) ([]byte, bool, error) {
	data, ok := b.blocks[ref.MarshalString()]
	return data, ok, nil
}

// LookupBlockExistsBatch reports which blocks are held.
func (b *retryBucket) LookupBlockExistsBatch(_ context.Context, refs []*block.BlockRef, _ ...bucket_lookup.LookupBlockOption) ([]bool, error) {
	out := make([]bool, len(refs))
	for i, ref := range refs {
		_, out[i] = b.blocks[ref.MarshalString()]
	}
	return out, nil
}

// retryBusController supplies the link and the bucket to the bus.
type retryBusController struct {
	// lnk is the link to every peer.
	lnk *retryLink
	// bkt is every bucket.
	bkt *retryBucket
}

// GetControllerInfo describes the controller.
func (r *retryBusController) GetControllerInfo() *controller.Info {
	return controller.NewInfo("psecho/retry-test", Version, "retry test link and bucket")
}

// HandleDirective resolves the link and bucket directives.
func (r *retryBusController) HandleDirective(_ context.Context, di directive.Instance) ([]directive.Resolver, error) {
	switch di.GetDirective().(type) {
	case link.EstablishLinkWithPeer:
		return directive.Resolvers(directive.NewValueResolver([]link.EstablishLinkWithPeerValue{r.lnk})), nil
	case bucket_lookup.BuildBucketLookup:
		return directive.Resolvers(directive.NewValueResolver([]bucket_lookup.BuildBucketLookupValue{r.bkt})), nil
	}
	return nil, nil
}

// Execute does nothing.
func (r *retryBusController) Execute(context.Context) error { return nil }

// Close does nothing.
func (r *retryBusController) Close() error { return nil }

// TestFailedStreamsRecoverOnAnnouncement checks that streams that fail leave
// nothing behind that stops a later announcement from getting the blocks sent.
func TestFailedStreamsRecoverOnAnnouncement(t *testing.T) {
	for name, mode := range map[string]int32{"open": linkFailsOpen, "send": linkFailsSend} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) { testFailedStreamsRecover(t, mode) })
		})
	}
}

// testFailedStreamsRecover announces the same wants while streams fail as mode
// says, then again once they work.
func testFailedStreamsRecover(t *testing.T, mode int32) {
	// Hold more wanted blocks than the peer may have streams, so failed streams
	// strand some in the queue.
	c := newTestController(t)
	lnk := &retryLink{received: make(chan string, 64)}
	bkt := &retryBucket{blocks: make(map[string][]byte)}
	var wants []*block.BlockRef
	for _, data := range []string{"a", "b", "c", "d", "e", "f", "g"} {
		ref := mustTestBlockRef(t, data)
		wants = append(wants, ref)
		bkt.blocks[ref.MarshalString()] = []byte(data)
	}

	// Run the streams on a bus that supplies the link and bucket.
	b, _, err := controllerbus_core.NewCoreBus(t.Context(), c.le)
	if err != nil {
		t.Fatal(err)
	}
	rel, err := b.AddController(t.Context(), &retryBusController{lnk: lnk, bkt: bkt}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer rel()
	c.b, c.peerID = b, "local"
	c.outgoingKeyed.SetContext(t.Context(), true)

	// The controller compares each sender with its own key.
	key, _, err := crypto.GenerateEd25519Key(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}

	// announce delivers the want list and waits for its streams to end.
	pid, ts := peer.ID("remote"), int64(0)
	announce := func() {
		ts++
		data, err := (&PubSubMessage{TimestampUnixNano: ts, WantRefs: wants}).MarshalVT()
		if err != nil {
			t.Fatal(err)
		}
		c.handleIncomingMessage(t.Context(), &testMessage{from: pid, data: data}, key)
		synctest.Wait()
	}

	// Fail more announcements than the peer has places for streams.
	lnk.mode.Store(mode)
	for i := range 2 * defaultMaxConcurrentStreams {
		// Each announcement starts new streams.
		before := lnk.opened.Load()
		announce()
		if lnk.opened.Load() == before {
			t.Fatalf("announcement %d opened no stream", i+1)
		}

		// Failed streams leave no place, key or queued ref.
		rp := c.remotePeers[pid]
		if n := len(c.outgoing); n != 0 {
			t.Fatalf("announcement %d: failed streams keep %d peers in outgoing", i+1, n)
		}
		if n := len(c.outgoingKeyed.GetKeys()); n != 0 {
			t.Fatalf("announcement %d: %d failed streams keep their key", i+1, n)
		}
		if len(rp.sendQueue) != 0 || len(rp.sending) != 0 {
			t.Fatalf("announcement %d: %d refs queued and %d marked", i+1, len(rp.sendQueue), len(rp.sending))
		}
	}

	// The next announcement delivers every block once.
	lnk.mode.Store(linkWorks)
	announce()
	got := make(map[string]int)
	for range len(lnk.received) {
		got[<-lnk.received]++
	}
	for _, ref := range wants {
		if n := got[ref.MarshalString()]; n != 1 {
			t.Errorf("block %s arrived %d times, want 1", ref.MarshalString(), n)
		}
	}
	if len(c.outgoing) != 0 {
		t.Errorf("ended streams keep %v", c.outgoing)
	}
}

// TestLastFailedStreamDropsQueue checks that a failed stream leaves the queue to
// the peer's other streams, that only the last to leave drops it, and that a
// ref still being sent stays marked.
func TestLastFailedStreamDropsQueue(t *testing.T) {
	// Queue three refs on three streams and take one.
	c, pid := newTestController(t), peer.ID("remote")
	rp := &remotePeerState{sending: make(map[string]struct{})}
	c.remotePeers[pid] = rp
	c.queueSends(pid, []*block.BlockRef{
		mustTestBlockRef(t, "first"), mustTestBlockRef(t, "second"), mustTestBlockRef(t, "third"),
	})
	taken, _ := c.nextSend(sessionKey{PeerID: pid, Nonce: 1})

	// Leave twice with two of the streams; the third still has the queue.
	for _, nonce := range []uint64{1, 1, 2, 2} {
		c.releaseOutgoingLocked(sessionKey{PeerID: pid, Nonce: nonce})
	}
	if len(c.outgoing[pid]) != 1 || len(rp.sendQueue) != 2 {
		t.Fatalf("%d streams and %d refs left, want 1 and 2", len(c.outgoing[pid]), len(rp.sendQueue))
	}

	// The last to leave drops the queue but not the mark of the taken ref.
	c.releaseOutgoingLocked(sessionKey{PeerID: pid, Nonce: 3})
	if len(c.outgoing) != 0 || rp.sendQueue != nil {
		t.Fatalf("%d peers and %d refs left, want none", len(c.outgoing), len(rp.sendQueue))
	}
	if _, ok := rp.sending[taken.MarshalString()]; !ok || len(rp.sending) != 1 {
		t.Fatalf("marked refs = %v, want only the taken ref", rp.sending)
	}
}

// TestDeliverEmptyBlockTwice checks that a nil block settles its want once.
func TestDeliverEmptyBlockTwice(t *testing.T) {
	c, ref := newTestController(t), mustTestBlockRef(t, "wanted")
	c.wants[ref.MarshalString()] = &want{ref: ref, waiters: 1, received: make(chan struct{})}
	if !c.deliver(ref, nil) || c.deliver(ref, nil) {
		t.Fatal("want was not settled exactly once")
	}
	if n := len(c.wantListLocked()); n != 0 {
		t.Fatalf("%d settled wants are still announced", n)
	}
}

// _ is a type assertion.
var (
	_ link.MountedLink      = (*retryLink)(nil)
	_ link.MountedStream    = (*retryStream)(nil)
	_ bucket_lookup.Handle  = (*retryBucket)(nil)
	_ bucket_lookup.Lookup  = (*retryBucket)(nil)
	_ controller.Controller = (*retryBusController)(nil)
	_ io.Closer             = (*retryBusController)(nil)
)
