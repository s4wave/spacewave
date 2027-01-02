package cstate

import (
	"context"
	"strconv"
	"testing"
	"time"
)

func TestWakeTrueNotDroppedByPendingWakeFalse(t *testing.T) {
	t.Parallel()

	// Queue Wake(false) followed by Wake(true) before Execute drains c.wake.
	cs := NewCState(0)
	notified := make(chan struct{}, 1)
	rel, err := cs.AddWatcher(t.Context(), false, func(_ context.Context, _ int) {
		select {
		case notified <- struct{}{}:
		default:
		}
	})
	if err != nil {
		t.Fatalf("AddWatcher: %v", err)
	}
	defer rel()

	cs.Wake(false)
	cs.Wake(true)

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- cs.Execute(ctx, nil) }()

	// Confirm the watcher receives the Wake(true) notification.
	select {
	case <-notified:
	case <-time.After(time.Second):
		cancel()
		<-done
		t.Fatal("Wake(true) was dropped after pending Wake(false)")
	}
	cancel()
	<-done
}

func BenchmarkCStateWatcherRemoveScale(b *testing.B) {
	for _, n := range []int{200, 2000} {
		b.Run("n="+strconv.Itoa(n), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				cs := NewCState(0)
				rels := make([]func(), n)
				for i := range n {
					rel, err := cs.AddWatcher(b.Context(), false, func(context.Context, int) {})
					if err != nil {
						b.Fatal(err)
					}
					rels[i] = rel
				}
				for _, rel := range rels {
					rel()
				}
			}
		})
	}
}
