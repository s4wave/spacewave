package s4wave_flowgraph

import (
	"context"
	"sync"
	"testing"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/s4wave/spacewave/media/track"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/net/protocol"
	"github.com/s4wave/spacewave/net/stream"
	s4wave_device "github.com/s4wave/spacewave/sdk/device"
)

// newTestDeviceAvailability constructs a DeviceAvailability for nodeTrackWatch tests.
func newTestDeviceAvailability(
	state s4wave_device.DeviceAvailabilityState,
	peerID string,
	capabilityID string,
) *s4wave_device.DeviceAvailability {
	// Include the selectable capability only when capabilityID is non-empty.
	var caps []*s4wave_device.DeviceCapability
	if capabilityID != "" {
		caps = append(caps, &s4wave_device.DeviceCapability{
			Id:    capabilityID,
			State: s4wave_device.DeviceCapabilityState_DEVICE_CAPABILITY_STATE_ACTIVE,
			Policy: &s4wave_device.DeviceCapabilityPolicy{
				LocalState: s4wave_device.DeviceCapabilityLocalState_DEVICE_CAPABILITY_LOCAL_STATE_ENABLED,
				GrantState: s4wave_device.DeviceCapabilityGrantState_DEVICE_CAPABILITY_GRANT_STATE_ALLOWED,
			},
		})
	}
	return &s4wave_device.DeviceAvailability{
		State: state,
		Device: &s4wave_device.Device{
			PeerId:       peerID,
			Capabilities: caps,
		},
	}
}

// TestNodeTrackWatchSingleEndedOnConcurrentRemoval verifies that when a track
// subscription finishes on its own concurrently with the Device dropping the
// node capability, WatchNodeTrack emits exactly one Ended event (never two).
func TestNodeTrackWatchSingleEndedOnConcurrentRemoval(t *testing.T) {
	// Use a deterministic peer ID and block subscribe until follow is about to stop it.
	const capID = "flowgraph-node/flowgraph/g/cam"
	const peerB58 = "12D3KooWCCZZ2eAG9waF5XWJu4rN7RsxQ3vHNcAPTc86zjV7qAvQ"
	// Test both a live subscription interrupted by removal and one that already self-ended.
	for _, selfEnded := range []bool{false, true} {
		started := make(chan struct{})
		releaseEnd := make(chan struct{})
		subReturned := make(chan struct{})
		var (
			mu     sync.Mutex
			events []*NodeTrackEvent
		)
		w := &nodeTrackWatch{
			ctx:          t.Context(),
			capabilityID: capID,
			send: func(ev *NodeTrackEvent) error {
				mu.Lock()
				events = append(events, ev)
				mu.Unlock()
				return nil
			},
			subscribeFn: func(
				ctx context.Context,
				_ bus.Bus,
				_, _ peer.ID,
				_ protocol.ID,
				_ int,
				_ func(stream.Stream) error,
				_ func(*track.Packet) error,
			) error {
				close(started)
				select {
				case <-releaseEnd:
					close(subReturned)
					return nil
				case <-ctx.Done():
					close(subReturned)
					return ctx.Err()
				}
			},
		}

		// Start the subscription while the Device is online and serving the node.
		if err := w.follow(newTestDeviceAvailability(
			s4wave_device.DeviceAvailabilityState_DEVICE_AVAILABILITY_STATE_ONLINE,
			peerB58,
			capID,
		)); err != nil {
			t.Fatalf("selfEnded=%v follow(online): %v", selfEnded, err)
		}
		<-started

		// Optionally let subscribe exit on its own right before capability removal.
		if selfEnded {
			close(releaseEnd)
			<-subReturned
		}
		if err := w.follow(newTestDeviceAvailability(
			s4wave_device.DeviceAvailabilityState_DEVICE_AVAILABILITY_STATE_ONLINE,
			peerB58,
			"",
		)); err != nil {
			t.Fatalf("selfEnded=%v follow(capability removed): %v", selfEnded, err)
		}
		w.stop()

		// Require exactly one Ended event in both cases.
		mu.Lock()
		endedCount := 0
		for _, ev := range events {
			if _, ok := ev.GetState().(*NodeTrackEvent_Ended); ok {
				endedCount++
			}
		}
		mu.Unlock()
		if endedCount != 1 {
			t.Fatalf("selfEnded=%v emitted %d Ended events, want 1", selfEnded, endedCount)
		}
	}
}

// TestNodeTrackWatchCancelsPriorContextOnRestart verifies that restarting a
// subscription after a previous one ended on its own cancels the prior child
// context instead of leaking it on w.ctx.
func TestNodeTrackWatchCancelsPriorContextOnRestart(t *testing.T) {
	// Capture each subscription attempt's context and let the first end immediately.
	const capID = "flowgraph-node/flowgraph/g/cam"
	const peerB58 = "12D3KooWCCZZ2eAG9waF5XWJu4rN7RsxQ3vHNcAPTc86zjV7qAvQ"
	var (
		mu       sync.Mutex
		subCtxs  []context.Context
		firstEnd = make(chan struct{})
		secondUp = make(chan struct{})
	)
	w := &nodeTrackWatch{
		ctx:          t.Context(),
		capabilityID: capID,
		send: func(ev *NodeTrackEvent) error {
			if _, ok := ev.GetState().(*NodeTrackEvent_Ended); ok {
				select {
				case <-firstEnd:
				default:
					close(firstEnd)
				}
			}
			return nil
		},
		subscribeFn: func(
			ctx context.Context,
			_ bus.Bus,
			_, _ peer.ID,
			_ protocol.ID,
			_ int,
			_ func(stream.Stream) error,
			_ func(*track.Packet) error,
		) error {
			mu.Lock()
			attempt := len(subCtxs)
			subCtxs = append(subCtxs, ctx)
			mu.Unlock()
			if attempt == 0 {
				return nil
			}
			close(secondUp)
			<-ctx.Done()
			return ctx.Err()
		},
	}
	defer w.stop()

	// Start attempt 1, wait for it to end on its own, then start attempt 2.
	online := newTestDeviceAvailability(
		s4wave_device.DeviceAvailabilityState_DEVICE_AVAILABILITY_STATE_ONLINE,
		peerB58,
		capID,
	)
	if err := w.follow(online); err != nil {
		t.Fatalf("follow(attempt 1): %v", err)
	}
	<-firstEnd
	<-w.done
	if err := w.follow(online); err != nil {
		t.Fatalf("follow(attempt 2): %v", err)
	}
	<-secondUp

	// Verify attempt 1's child context was canceled before starting attempt 2.
	mu.Lock()
	firstCtx := subCtxs[0]
	mu.Unlock()
	if firstCtx.Err() == nil {
		t.Fatal("first subscription child context remained uncanceled after restart")
	}
}

// TestNodeTrackWatchStopsBeforeOfflineEvent verifies that transitioning to
// OFFLINE stops and joins the active subscription before emitting Device(OFFLINE),
// preventing stale units or Ended events after the viewer sees OFFLINE.
func TestNodeTrackWatchStopsBeforeOfflineEvent(t *testing.T) {
	// Record event order and have subscribe emit a final Unit on cancellation unless stopped first.
	const capID = "flowgraph-node/flowgraph/g/cam"
	const peerB58 = "12D3KooWCCZZ2eAG9waF5XWJu4rN7RsxQ3vHNcAPTc86zjV7qAvQ"
	started := make(chan struct{})
	var (
		mu     sync.Mutex
		events []*NodeTrackEvent
	)
	w := &nodeTrackWatch{
		ctx:          t.Context(),
		capabilityID: capID,
		send: func(ev *NodeTrackEvent) error {
			mu.Lock()
			events = append(events, ev)
			mu.Unlock()
			return nil
		},
		subscribeFn: func(
			ctx context.Context,
			_ bus.Bus,
			_, _ peer.ID,
			_ protocol.ID,
			_ int,
			_ func(stream.Stream) error,
			recv func(*track.Packet) error,
		) error {
			close(started)
			<-ctx.Done()
			_ = recv(&track.Packet{})
			return ctx.Err()
		},
	}
	defer w.stop()

	// Start the subscription, then transition the Device to OFFLINE.
	if err := w.follow(newTestDeviceAvailability(
		s4wave_device.DeviceAvailabilityState_DEVICE_AVAILABILITY_STATE_ONLINE,
		peerB58,
		capID,
	)); err != nil {
		t.Fatalf("follow(online): %v", err)
	}
	<-started
	if err := w.follow(newTestDeviceAvailability(
		s4wave_device.DeviceAvailabilityState_DEVICE_AVAILABILITY_STATE_OFFLINE,
		peerB58,
		"",
	)); err != nil {
		t.Fatalf("follow(offline): %v", err)
	}

	// Verify the final event is Device(OFFLINE) with no trailing Unit or Ended.
	mu.Lock()
	defer mu.Unlock()
	if len(events) == 0 {
		t.Fatal("expected events")
	}
	last, ok := events[len(events)-1].GetState().(*NodeTrackEvent_Device)
	if !ok || last.Device.GetState() != s4wave_device.DeviceAvailabilityState_DEVICE_AVAILABILITY_STATE_OFFLINE {
		t.Fatalf("last event = %T (%+v), want Device(OFFLINE)", events[len(events)-1].GetState(), events[len(events)-1])
	}
}
