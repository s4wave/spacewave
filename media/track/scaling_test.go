package track

import (
	"context"
	"testing"
)

// TestSenderHotPathScaling verifies that Sender.Send + drainGroup keep
// per-frame allocations flat between n and 10n delta frames within one group.
func TestSenderHotPathScaling(t *testing.T) {
	// Measure steady-state delta frame delivery at n=100 and 10n=1000.
	measure := func(count int) float64 {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		frameDone := make(chan struct{}, 1)
		write := func(_ context.Context, _ *GroupHeader, drain func(func(*Frame) error) error) error {
			return drain(func(*Frame) error {
				frameDone <- struct{}{}
				return nil
			})
		}
		sender, err := NewSender(ctx, "viewer", 4, write, nil)
		if err != nil {
			t.Fatalf("NewSender: %v", err)
		}
		defer func() { _ = sender.Close() }()

		// Open one group with a keyframe before benchmarking steady delta sends.
		hdr := &GroupHeader{Format: []byte{1, 2, 3}}
		key := &Frame{Keyframe: true, Data: []byte{1, 2, 3, 4}}
		delta := &Frame{Keyframe: false, Data: []byte{5, 6, 7, 8}}
		if !sender.Send(hdr, key) {
			t.Fatal("initial keyframe rejected")
		}
		<-frameDone

		// Deliver count deltas one by one so GOMAXPROCS(1) inside AllocsPerRun
		// never overflows the sender window.
		return testing.AllocsPerRun(5, func() {
			for range count {
				if !sender.Send(nil, delta) {
					t.Fatal("delta frame rejected")
				}
				<-frameDone
			}
		}) / float64(count)
	}

	// Assert per-frame allocations stay constant from n=100 to 10n=1000.
	allocsN := measure(100)
	allocs10N := measure(1000)
	if allocs10N > allocsN+1 {
		t.Fatalf("Sender delta allocs/frame grew from %.2f (n=100) to %.2f (10n=1000)", allocsN, allocs10N)
	}
}
