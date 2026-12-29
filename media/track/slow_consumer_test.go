package track

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

// TestSlowPreviewConsumerCannotBlockProducer verifies that a stalled preview
// consumer never blocks frame production or slows a concurrent fast consumer.
func TestSlowPreviewConsumerCannotBlockProducer(t *testing.T) {
	// Create a blocked slow consumer and a non-blocking fast consumer.
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	unblockSlow := make(chan struct{})
	defer close(unblockSlow)

	slowSender, err := NewSender(ctx, "slow-preview", 1, func(gctx context.Context, _ *GroupHeader, drain func(func(*Frame) error) error) error {
		return drain(func(_ *Frame) error {
			select {
			case <-unblockSlow:
				return nil
			case <-gctx.Done():
				return gctx.Err()
			}
		})
	}, nil)
	if err != nil {
		t.Fatal(err)
	}

	var fastReceived atomic.Int64
	fastSender, err := NewSender(ctx, "fast-preview", 1, func(_ context.Context, _ *GroupHeader, drain func(func(*Frame) error) error) error {
		return drain(func(_ *Frame) error {
			fastReceived.Add(1)
			return nil
		})
	}, nil)
	if err != nil {
		t.Fatal(err)
	}

	// Burst 200 keyframes from the camera producer while the slow consumer is blocked.
	start := time.Now()
	hdr := &GroupHeader{Format: []byte("jpeg")}
	for i := range 200 {
		frame := &Frame{Keyframe: true, Data: []byte{byte(i)}}
		slowSender.Send(hdr, frame)
		fastSender.Send(hdr, frame)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("producer blocked for %v while slow preview stalled", elapsed)
	}

	// Wait briefly for the fast consumer to observe frames while the slow consumer stays blocked.
	deadline := time.Now().Add(2 * time.Second)
	for fastReceived.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if fastReceived.Load() == 0 {
		t.Fatal("fast preview consumer received zero frames")
	}
}
