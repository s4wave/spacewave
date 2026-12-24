package provider_local

import (
	"context"
	"testing"
	"time"
)

// TestWatchKeepLinkedCopiesFollowsWrites checks that the keep-full-copy
// watch reports the stored setting, follows each change another caller
// writes at the revision that write returned, and stays quiet when a write
// leaves the setting unchanged.
func TestWatchKeepLinkedCopiesFollowsWrites(t *testing.T) {
	// Open a real account on a testbed volume.
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	_, _, a, _, release := setupProviderAndSessionInternal(ctx, t)
	defer release()

	// Watch the setting, collecting each emitted value and its revision.
	type emitted struct {
		keep     bool
		revision uint64
	}
	wctx, wcancel := context.WithCancel(ctx)
	defer wcancel()
	seen := make(chan emitted, 8)
	done := make(chan error, 1)
	go func() {
		done <- a.WatchKeepLinkedCopies(wctx, func(keep bool, revision uint64) error {
			seen <- emitted{keep, revision}
			return nil
		})
	}()

	// Read the watch up to the given revision, which must hold want. An earlier
	// revision may already show a write that had not yet counted.
	next := func(want bool, atLeast uint64) {
		t.Helper()
		for {
			select {
			case got := <-seen:
				if got.revision < atLeast {
					continue
				}
				if got.keep != want {
					t.Fatalf("watch emitted %+v, want keep=%v", got, want)
				}
				return
			case <-ctx.Done():
				t.Fatalf("watch did not reach revision %d", atLeast)
			}
		}
	}

	// Store a setting through the account, returning its revision.
	set := func(keep bool) uint64 {
		t.Helper()
		revision, err := a.SetKeepLinkedCopies(ctx, keep)
		if err != nil {
			t.Fatal(err)
		}
		return revision
	}

	// A fresh account reads off.
	next(false, 0)

	// Turning the setting on and off again reaches the watch in order.
	on := set(true)
	next(true, on)
	if keep, err := a.KeepLinkedCopies(ctx); err != nil || !keep {
		t.Fatalf("stored setting %v, %v; want true", keep, err)
	}
	off := set(false)
	if off <= on {
		t.Fatalf("revision %d after %d, want it to grow", off, on)
	}
	next(false, off)

	// Writing the same value reports its revision, which the writer waits for.
	next(false, set(false))

	// Cancelling the watch ends it.
	wcancel()
	if err := <-done; err == nil {
		t.Fatal("watch ended without the cancellation error")
	}
}
