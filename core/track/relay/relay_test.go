package track_relay_test

import (
	"bytes"
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aperturerobotics/controllerbus/bus"
	cbc "github.com/aperturerobotics/controllerbus/core"
	"github.com/s4wave/spacewave/core/track"
	track_client "github.com/s4wave/spacewave/core/track/client"
	track_relay "github.com/s4wave/spacewave/core/track/relay"
	track_server "github.com/s4wave/spacewave/core/track/server"
	"github.com/s4wave/spacewave/core/transport"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/link"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/net/protocol"
	"github.com/s4wave/spacewave/net/stream"
	"github.com/s4wave/spacewave/net/transport/inproc"
	"github.com/sirupsen/logrus"
)

// TestTrackRelayFanOutAndDemand verifies that 1 upstream source -> 1 relay ->
// 3 downstream viewers activates upstream only once, delivers identical frame
// bytes to all 3 viewers, and deactivates upstream when all viewers leave.
func TestTrackRelayFanOutAndDemand(t *testing.T) {
	// Start three SessionTransports on one shared in-process network: source, relay, viewer.
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	netw := inproc.NewNetwork()
	srcBus, srcST := newTestPeer(t, ctx, netw)
	relayBus, relayST := newTestPeer(t, ctx, netw)
	viewerBus, viewerST := newTestPeer(t, ctx, netw)

	// Serve a demand-aware synthetic upstream track on srcST.
	const upstreamProto = protocol.ID("test/track-relay/upstream/1")
	const relayProto = protocol.ID("test/track-relay/downstream/1")
	payload := []byte("compressed-jpeg-frame-bytes")
	upstream := newCountingSource(payload)
	le := logrus.NewEntry(logrus.New())
	admitAll := func(_ context.Context, _ bus.Bus, ms link.MountedStream) (stream.Stream, error) {
		return ms.GetStream(), nil
	}
	go func() {
		_ = track_server.Serve(ctx, le, srcST.GetChildBus(), admitAll, upstreamProto, upstream, 1, nil)
	}()

	// Serve the track relay on relayST pointing at srcST.
	relaySrc := track_relay.NewSource(le, relayBus, relayST.GetPeerID(), srcST.GetPeerID(), upstreamProto, 1)
	go func() {
		_ = track_server.Serve(ctx, le, relayST.GetChildBus(), admitAll, relayProto, relaySrc, 1, nil)
	}()
	_ = srcBus

	// Confirm upstream stays idle while zero viewers are subscribed.
	time.Sleep(100 * time.Millisecond)
	if got := upstream.activations.Load(); got != 0 {
		t.Fatalf("upstream activated %d times with 0 viewers, want 0", got)
	}

	// Connect 3 concurrent viewers to the relay and wait for each to receive payload.
	viewerCtx, cancelViewers := context.WithCancel(ctx)
	var wg sync.WaitGroup
	errs := make(chan error, 3)
	gotFrame := make(chan struct{}, 3)
	for range 3 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			delivered := false
			err := track_client.Subscribe(
				viewerCtx, viewerBus, viewerST.GetPeerID(), relayST.GetPeerID(), relayProto, 1,
				func(stream.Stream) error { return nil },
				func(pkt *track.Packet) error {
					if !delivered && bytes.Equal(pkt.Frame.GetData(), payload) {
						delivered = true
						gotFrame <- struct{}{}
					}
					return nil
				},
			)
			if err != nil && viewerCtx.Err() == nil {
				errs <- err
			}
		}()
	}

	// Wait for all 3 viewers to receive the identical compressed frame bytes.
	for range 3 {
		select {
		case err := <-errs:
			t.Fatal(err)
		case <-gotFrame:
		case <-ctx.Done():
			t.Fatal("timed out waiting for relayed frames")
		}
	}
	if got := upstream.activations.Load(); got != 1 {
		t.Fatalf("upstream activations = %d with 3 viewers, want 1", got)
	}

	// Disconnect all 3 viewers and verify upstream deactivates back to idle.
	cancelViewers()
	wg.Wait()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if !upstream.active.Load() {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatal("upstream source did not deactivate after all viewers disconnected")
}

// newTestPeer starts a SessionTransport attached to netw.
func newTestPeer(t *testing.T, ctx context.Context, netw *inproc.Network) (bus.Bus, *transport.SessionTransport) {
	t.Helper()
	le := logrus.NewEntry(logrus.New())
	b, _, err := cbc.NewCoreBus(ctx, le)
	if err != nil {
		t.Fatal(err)
	}
	privKey, _, err := crypto.GenerateEd25519Key(nil)
	if err != nil {
		t.Fatal(err)
	}
	st, err := transport.NewSessionTransport(
		le, b, privKey, "", "",
		transport.WithPeerAuthorizer(func(context.Context, peer.ID) error { return nil }),
		transport.WithInprocNetwork(netw),
	)
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = st.Execute(ctx) }()
	if err := st.AwaitReady(ctx); err != nil {
		t.Fatal(err)
	}
	return b, st
}

// countingSource emits payload while active and counts activations.
type countingSource struct {
	payload     []byte
	active      atomic.Bool
	activations atomic.Int32
}

// newCountingSource builds a synthetic demand-aware track.Source.
func newCountingSource(payload []byte) *countingSource {
	return &countingSource{payload: payload}
}

// CanRequestKeyframe reports false.
func (*countingSource) CanRequestKeyframe() bool { return false }

// RequestKeyframe is a no-op.
func (*countingSource) RequestKeyframe() {}

// SetActive records upstream demand transitions.
func (c *countingSource) SetActive(active bool) {
	c.active.Store(active)
	if active {
		c.activations.Add(1)
	}
}

// ReadFrame emits one keyframe every 20ms while active.
func (c *countingSource) ReadFrame(ctx context.Context) (*track.GroupHeader, *track.Frame, error) {
	for {
		if c.active.Load() {
			select {
			case <-ctx.Done():
				return nil, nil, ctx.Err()
			case <-time.After(20 * time.Millisecond):
				return &track.GroupHeader{Format: []byte("jpeg")}, &track.Frame{Keyframe: true, Data: c.payload}, nil
			}
		}
		select {
		case <-ctx.Done():
			return nil, nil, ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
}

// Close is a no-op.
func (*countingSource) Close() error { return nil }
