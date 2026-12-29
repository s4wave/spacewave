package track_relay_test

import (
	"bytes"
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/s4wave/spacewave/media/track"
	track_client "github.com/s4wave/spacewave/media/track/client"
	track_relay "github.com/s4wave/spacewave/media/track/relay"
	track_server "github.com/s4wave/spacewave/media/track/server"
	"github.com/s4wave/spacewave/net/link"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/net/protocol"
	"github.com/s4wave/spacewave/net/stream"
	net_testbed "github.com/s4wave/spacewave/net/testbed"
	"github.com/s4wave/spacewave/net/transport/inproc"
	"github.com/sirupsen/logrus"
)

// TestTrackRelayFanOutAndDemand verifies that 1 upstream source -> 1 relay ->
// 3 downstream viewers activates upstream only once, delivers identical frame
// bytes to all 3 viewers, and deactivates upstream when all viewers leave.
func TestTrackRelayFanOutAndDemand(t *testing.T) {
	// Start three in-process track sessions on one shared network: source, relay, viewer.
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	netw := inproc.NewNetwork()
	srcSess := newTestSession(t, ctx, netw)
	relaySess := newTestSession(t, ctx, netw)
	viewerSess := newTestSession(t, ctx, netw)

	// Serve a demand-aware synthetic upstream track on srcSess.
	const upstreamProto = protocol.ID("test/track-relay/upstream/1")
	const relayProto = protocol.ID("test/track-relay/downstream/1")
	payload := []byte("compressed-frame-payload-bytes-0123456789")
	upstream := newCountingSource(payload)
	le := logrus.NewEntry(logrus.New())
	admitAll := func(_ context.Context, _ bus.Bus, ms link.MountedStream) (stream.Stream, error) {
		return ms.GetStream(), nil
	}
	go func() {
		_ = track_server.Serve(ctx, le, srcSess.GetChildBus(), admitAll, upstreamProto, upstream, 1, nil)
	}()

	// Serve a passthrough relay on relaySess pointing at srcSess.
	relaySrc := track_relay.NewSource(le, relaySess.GetChildBus(), relaySess.GetPeerID(), srcSess.GetPeerID(), upstreamProto, 1)
	go func() {
		_ = track_server.Serve(ctx, le, relaySess.GetChildBus(), admitAll, relayProto, relaySrc, 1, nil)
	}()

	// Connect 3 concurrent viewers to the relay.
	viewerCtx, cancelViewers := context.WithCancel(ctx)
	defer cancelViewers()
	gotFrame := make(chan struct{}, 3)
	errs := make(chan error, 3)
	var wg sync.WaitGroup
	for range 3 {
		wg.Go(func() {
			delivered := false
			err := track_client.Subscribe(
				viewerCtx, viewerSess.GetChildBus(), viewerSess.GetPeerID(), relaySess.GetPeerID(), relayProto, 1,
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
		})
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

// testSession implements track.Session over an inproc network without core/transport.
type testSession struct {
	// b is the peer controller bus carrying links and handlers.
	b bus.Bus
	// peerID is the peer identity on the inproc network.
	peerID peer.ID
	// tracks routes incoming track groups to local viewers.
	tracks *track.SubscriptionRegistry
}

// newTestSession starts an in-process Bifrost peer and publishes track.LookupSession.
func newTestSession(t *testing.T, ctx context.Context, netw *inproc.Network) *testSession {
	// Construct a net testbed peer and attach an inproc transport to netw.
	t.Helper()
	le := logrus.NewEntry(logrus.New())
	tb, err := net_testbed.NewTestbed(ctx, le, net_testbed.TestbedOpts{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)
	ctrl := inproc.BuildInprocController(le, tb.Bus, tb.PeerID, &inproc.Config{})
	relCtrl, err := tb.Bus.AddController(ctx, ctrl, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(relCtrl)
	raw, err := ctrl.GetTransport(ctx)
	if err != nil {
		t.Fatal(err)
	}
	tpt, ok := raw.(*inproc.Inproc)
	if !ok {
		t.Fatal("unexpected transport type from inproc controller")
	}
	detach, err := netw.Attach(ctx, tpt)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(detach)

	// Register the track subscription router and answer track.LookupSession on tb.Bus.
	sess := &testSession{
		b:      tb.Bus,
		peerID: tb.PeerID,
		tracks: track.NewSubscriptionRegistry(tb.PeerID),
	}
	relTracks, err := tb.Bus.AddHandler(sess.tracks)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(relTracks)
	relLookup, err := tb.Bus.AddHandler(directive.NewFuncHandler(func(_ context.Context, di directive.Instance) ([]directive.Resolver, error) {
		dir, ok := di.GetDirective().(track.LookupSession)
		if !ok || dir.LookupTrackSessionPeerID() != sess.peerID {
			return nil, nil
		}
		return directive.R(directive.NewValueResolver([]track.Session{sess}), nil)
	}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(relLookup)
	return sess
}

// GetChildBus returns the in-process peer bus.
func (s *testSession) GetChildBus() bus.Bus { return s.b }

// GetPeerID returns the in-process peer ID.
func (s *testSession) GetPeerID() peer.ID { return s.peerID }

// RegisterTrackSubscription registers a local viewer on this peer track registry.
func (s *testSession) RegisterTrackSubscription(
	ctx context.Context,
	control link.MountedStream,
	readGroup func(context.Context, *track.GroupReader),
) (*track.Subscription, func(), error) {
	return s.tracks.Register(ctx, control, readGroup)
}

// AdmitStream admits every incoming stream in this unit test.
func (*testSession) AdmitStream(_ context.Context, ms link.MountedStream) (stream.Stream, error) {
	return ms.GetStream(), nil
}

// AdmitSpaceStream admits every incoming stream in this unit test.
func (*testSession) AdmitSpaceStream(_ context.Context, ms link.MountedStream, _ string) (stream.Stream, error) {
	return ms.GetStream(), nil
}

// countingSource emits payload while active and counts activations.
type countingSource struct {
	// payload is the synthetic compressed frame body emitted on each tick.
	payload []byte
	// active tracks whether at least one viewer is subscribed.
	active atomic.Bool
	// activations counts false-to-true demand transitions.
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

// _ is a type assertion.
var _ track.Session = (*testSession)(nil)
