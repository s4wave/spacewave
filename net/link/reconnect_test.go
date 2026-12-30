//go:build !tinygo

package link_test

import (
	"context"
	"encoding/binary"
	"io"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/s4wave/spacewave/net/link"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/net/protocol"
	"github.com/s4wave/spacewave/net/stream"
)

// frameProtocolID is the protocol of the test's framed streams.
const frameProtocolID = protocol.ID("test/frames")

// frameHandler hands each accepted stream to the test.
type frameHandler struct {
	// streams carries the accepted streams.
	streams chan stream.Stream
}

// HandleMountedStream passes the stream to the test.
func (h *frameHandler) HandleMountedStream(_ context.Context, ms link.MountedStream) error {
	h.streams <- ms.GetStream()
	return nil
}

// acceptFrames serves the frame protocol on the peer.
func (p *linkTestPeer) acceptFrames(t *testing.T) *frameHandler {
	t.Helper()
	h := &frameHandler{streams: make(chan stream.Stream, 4)}
	rel, err := p.tb.Bus.AddHandler(directive.NewFuncHandler(
		func(_ context.Context, di directive.Instance) ([]directive.Resolver, error) {
			dir, ok := di.GetDirective().(link.HandleMountedStream)
			if !ok || dir.HandleMountedStreamProtocolID() != frameProtocolID {
				return nil, nil
			}
			return directive.R(directive.NewValueResolver([]link.MountedStreamHandler{h}), nil)
		},
	))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(rel)
	return h
}

// openFrames opens a framed stream to remote and returns both of its ends.
func (p *linkTestPeer) openFrames(t *testing.T, ctx context.Context, remote peer.ID, h *frameHandler) (near, far stream.Stream, release func()) {
	t.Helper()
	ms, release, err := link.OpenStreamWithPeerEx(ctx, p.tb.Bus, frameProtocolID, p.tb.PeerID, remote, 0, stream.OpenOpts{})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case far = <-h.streams:
	case <-ctx.Done():
		t.Fatal("remote peer accepted no stream")
	}
	return ms.GetStream(), far, release
}

// linkSubscription records the links a peer's demand offers while it is held.
type linkSubscription struct {
	// ref holds the demand.
	ref directive.Reference
	// events counts the notifications.
	events atomic.Int32
	// added carries the UUID of each offered link.
	added chan uint64
}

// subscribeLinks holds demand for remote and records its links.
func (p *linkTestPeer) subscribeLinks(t *testing.T, ctx context.Context, remote peer.ID) *linkSubscription {
	t.Helper()
	s := &linkSubscription{added: make(chan uint64, 16)}
	_, ref, err := p.tb.Bus.AddDirective(
		ctx,
		link.NewEstablishLinkWithPeer(p.tb.PeerID, remote),
		directive.NewTypedCallbackHandler[link.MountedLink](
			func(v directive.TypedAttachedValue[link.MountedLink]) {
				s.events.Add(1)
				s.added <- v.GetValue().GetLinkUUID()
			},
			func(directive.TypedAttachedValue[link.MountedLink]) { s.events.Add(1) },
			func() { s.events.Add(1) },
			nil,
		),
	)
	if err != nil {
		t.Fatal(err)
	}
	s.ref = ref
	return s
}

// next returns the UUID of the next offered link.
func (s *linkSubscription) next(t *testing.T, ctx context.Context) uint64 {
	t.Helper()
	select {
	case uuid := <-s.added:
		return uuid
	case <-ctx.Done():
		t.Fatal("no link was offered")
		return 0
	}
}

// closeLinks closes every link the peer has with remote.
func (p *linkTestPeer) closeLinks(remote peer.ID) {
	for _, lnk := range p.ctrl.GetPeerLinks(remote) {
		_ = lnk.Close()
	}
}

// hasDemand reports whether the peer's bus holds demand for remote.
func (p *linkTestPeer) hasDemand(remote peer.ID) bool {
	for _, di := range p.tb.Bus.GetDirectives() {
		if dir, ok := di.GetDirective().(link.EstablishLinkWithPeer); ok && dir.EstablishLinkTargetPeerId() == remote {
			return true
		}
	}
	return false
}

// checkFrameOrder sends count numbered frames and checks that they arrive in order.
func checkFrameOrder(t *testing.T, near, far stream.Stream, count uint32) {
	t.Helper()
	sent := make(chan error, 1)
	go func() {
		for i := range count {
			if _, err := near.Write(binary.LittleEndian.AppendUint32(nil, i)); err != nil {
				sent <- err
				return
			}
		}
		sent <- nil
	}()
	var frame [4]byte
	for want := range count {
		if _, err := io.ReadFull(far, frame[:]); err != nil {
			t.Fatal(err)
		}
		if got := binary.LittleEndian.Uint32(frame[:]); got != want {
			t.Fatalf("frame %d arrived in place of %d", got, want)
		}
	}
	if err := <-sent; err != nil {
		t.Fatal(err)
	}
}

// TestSlowReaderDisconnectAndReconnect drops a peer that never reads while a
// write to it is pending, reconnects another peer, and then the first. The
// subscription that was closed before the drop must stay silent, its demand
// must stay gone, and the other peer's frames must stay in order.
func TestSlowReaderDisconnectAndReconnect(t *testing.T) {
	// Connect one peer to a slow reader and to another peer.
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	local, slow, other := newLinkTestPeer(t, ctx), newLinkTestPeer(t, ctx), newLinkTestPeer(t, ctx)
	wireInproc(ctx, local, slow)
	wireInproc(ctx, local, other)
	slowFrames, otherFrames := slow.acceptFrames(t), other.acceptFrames(t)

	// Fill the stream to the slow reader until its write is pending.
	slowSub := local.subscribeLinks(t, ctx, slow.tb.PeerID)
	firstLink := slowSub.next(t, ctx)
	slowNear, _, releaseSlow := local.openFrames(t, ctx, slow.tb.PeerID, slowFrames)
	var written atomic.Int64
	pending := make(chan error, 1)
	go func() {
		buf := make([]byte, 4096)
		for {
			n, err := slowNear.Write(buf)
			written.Add(int64(n))
			if err != nil {
				pending <- err
				return
			}
		}
	}()
	for last := int64(-1); last != written.Load(); time.Sleep(250 * time.Millisecond) {
		last = written.Load()
	}

	// The other peer's stream flows beside the pending write.
	otherSub := local.subscribeLinks(t, ctx, other.tb.PeerID)
	defer otherSub.ref.Release()
	otherLink := otherSub.next(t, ctx)
	near, far, releaseOther := local.openFrames(t, ctx, other.tb.PeerID, otherFrames)
	checkFrameOrder(t, near, far, 1000)

	// Close the subscription, then drop the slow reader.
	slowSub.ref.Release()
	releaseSlow()
	events := slowSub.events.Load()
	slow.closeLinks(local.tb.PeerID)
	select {
	case err := <-pending:
		if err == nil {
			t.Fatal("pending write to a dropped peer succeeded")
		}
	case <-ctx.Done():
		t.Fatal("pending write outlived its link")
	}

	// Drop the other peer too. Its held subscription offers a new link.
	other.closeLinks(local.tb.PeerID)
	if next := otherSub.next(t, ctx); next == otherLink {
		t.Fatal("closed link was offered again")
	}
	releaseOther()
	near, far, releaseOther = local.openFrames(t, ctx, other.tb.PeerID, otherFrames)
	defer releaseOther()
	checkFrameOrder(t, near, far, 1000)

	// Nothing brought the slow reader back or woke its closed subscription.
	if local.hasDemand(slow.tb.PeerID) || len(local.ctrl.GetPeerLinks(slow.tb.PeerID)) != 0 {
		t.Fatal("closed subscription kept its peer")
	}

	// New demand reaches the slow reader on a new link.
	again := local.subscribeLinks(t, ctx, slow.tb.PeerID)
	defer again.ref.Release()
	if next := again.next(t, ctx); next == firstLink {
		t.Fatal("closed link was offered to new demand")
	}
	near, far, releaseSlow = local.openFrames(t, ctx, slow.tb.PeerID, slowFrames)
	defer releaseSlow()
	checkFrameOrder(t, near, far, 1000)
	if got := slowSub.events.Load(); got != events {
		t.Fatalf("closed subscription got %d late notifications", got-events)
	}
}

// TestShutdownEndsPendingWrite stops the transport while a write is pending
// and checks that the write ends and no link remains.
func TestShutdownEndsPendingWrite(t *testing.T) {
	// Block a write to a peer that never reads.
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	local, slow := newLinkTestPeer(t, ctx), newLinkTestPeer(t, ctx)
	wireInproc(ctx, local, slow)
	near, _, release := local.openFrames(t, ctx, slow.tb.PeerID, slow.acceptFrames(t))
	defer release()
	var writer sync.WaitGroup
	writer.Go(func() {
		buf := make([]byte, 4096)
		for {
			if _, err := near.Write(buf); err != nil {
				return
			}
		}
	})
	time.Sleep(250 * time.Millisecond)

	// Stop the transport and join the writer.
	local.stop()
	done := make(chan struct{})
	go func() { writer.Wait(); close(done) }()
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal("pending write outlived its transport")
	}

	// The stopped controller holds no link.
	for len(local.ctrl.GetPeerLinks(slow.tb.PeerID)) != 0 {
		select {
		case <-time.After(10 * time.Millisecond):
		case <-ctx.Done():
			t.Fatal("stopped transport kept its link")
		}
	}
}
