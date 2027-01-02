package cacheseedbuffer

import (
	"strconv"
	"testing"
	"time"

	"github.com/s4wave/spacewave/core/provider/spacewave/seedreason"
)

// TestBufferRingWrapAndSubscribe verifies oldest-first ordering and live
// subscriber delivery across multiple full ring wrap-arounds under -race.
func TestBufferRingWrapAndSubscribe(t *testing.T) {
	// Fill and wrap the buffer twice before subscribing.
	buf := New(4)
	for i := range 10 {
		buf.Record(seedreason.ColdSeed, "/pre-"+strconv.Itoa(i))
	}
	snap, updates, release := buf.Subscribe()
	defer release()

	// Verify the initial snapshot holds the last 4 entries in oldest-first order.
	wantSnap := []string{"/pre-6", "/pre-7", "/pre-8", "/pre-9"}
	if len(snap) != len(wantSnap) {
		t.Fatalf("snapshot len = %d, want %d", len(snap), len(wantSnap))
	}
	for i, want := range wantSnap {
		if snap[i].Path != want {
			t.Fatalf("snap[%d].Path = %q, want %q", i, snap[i].Path, want)
		}
	}

	// Record 6 more entries in two batches of 3 so the ring wraps twice
	// without outrunning the async subscriber goroutine (cap=4).
	for batch := range 2 {
		base := batch * 3
		for i := range 3 {
			buf.Record(seedreason.Mutation, "/post-"+strconv.Itoa(base+i))
		}
		for i := range 3 {
			select {
			case got := <-updates:
				want := "/post-" + strconv.Itoa(base+i)
				if got.Path != want {
					t.Fatalf("update[%d].Path = %q, want %q", base+i, got.Path, want)
				}
			case <-time.After(2 * time.Second):
				t.Fatalf("timed out waiting for update %d", base+i)
			}
		}
	}
}

// BenchmarkBufferRecordFull compares full-ring Record latency at n=1024 and 10n=10240.
func BenchmarkBufferRecordFull(b *testing.B) {
	for _, capSize := range []int{1024, 10240} {
		b.Run("cap="+strconv.Itoa(capSize), func(b *testing.B) {
			// Pre-fill the buffer to capacity so every Record evicts the oldest entry.
			buf := New(capSize)
			for i := range capSize {
				buf.Record(seedreason.ColdSeed, "/init-"+strconv.Itoa(i))
			}

			// Measure steady-state Record performance at full capacity.
			b.ResetTimer()
			for b.Loop() {
				buf.Record(seedreason.Mutation, "/entry")
			}
		})
	}
}

// BenchmarkBufferSubscribeDelivery compares wake-and-deliver latency with a
// full ring at n=1024 and 10n=10240.
func BenchmarkBufferSubscribeDelivery(b *testing.B) {
	for _, capSize := range []int{1024, 10240} {
		b.Run("cap="+strconv.Itoa(capSize), func(b *testing.B) {
			// Pre-fill the buffer to capacity and attach one live subscriber.
			buf := New(capSize)
			for i := range capSize {
				buf.Record(seedreason.ColdSeed, "/init-"+strconv.Itoa(i))
			}
			_, updates, release := buf.Subscribe()
			defer release()

			// Measure one Record -> watchUpdates -> channel receive round-trip.
			b.ResetTimer()
			for b.Loop() {
				buf.Record(seedreason.Mutation, "/entry")
				<-updates
			}
		})
	}
}
