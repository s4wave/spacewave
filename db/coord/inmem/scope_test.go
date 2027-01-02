package inmem

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"testing"
	"testing/synctest"

	"github.com/s4wave/spacewave/db/bucket"
	"github.com/s4wave/spacewave/db/coord"
)

// scopeCount returns the number of scopes the coordinator holds.
func scopeCount(c *Coordinator) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.scopes)
}

// objectScope returns the unkeyed scope of participant.
func objectScope(participant string) coord.Scope {
	return coord.Scope{VolumeID: "volume", ObjectStoreID: "objects", ParticipantID: participant}
}

// TestCoordinatorForgetsIdleScopes checks that reads add no scope, and that a
// lease, a wait and a watch leave none behind, so a lock per key costs no
// memory once released.
func TestCoordinatorForgetsIdleScopes(t *testing.T) {
	// Read many scopes nobody uses.
	ctx := t.Context()
	c := NewCoordinator()
	for i := range 100 {
		scope := coord.Scope{VolumeID: "volume", Key: "key-" + strconv.Itoa(i)}
		if _, err := c.Capability(ctx, scope); err != nil {
			t.Fatal(err)
		}
		scope = coord.Scope{VolumeID: "volume", ObjectStoreID: strconv.Itoa(i)}
		snapshot, err := c.Snapshot(ctx, scope)
		if err != nil || snapshot.Generation != 0 || snapshot.ObjectStoreID != scope.ObjectStoreID {
			t.Fatalf("snapshot = %v, %v", snapshot, err)
		}
	}
	if n := scopeCount(c); n != 0 {
		t.Fatalf("reads left %d scopes", n)
	}

	// Lock and release many keys, and watch many stores.
	for i := range 100 {
		lease, err := c.WaitAcquireWriteLease(ctx, coord.Scope{VolumeID: "volume", Key: "key-" + strconv.Itoa(i)})
		if err != nil {
			t.Fatal(err)
		}
		if err := lease.Release(ctx); err != nil {
			t.Fatal(err)
		}
		watch, err := c.Watch(ctx, coord.Scope{VolumeID: "volume", ObjectStoreID: strconv.Itoa(i)}, 0)
		if err != nil {
			t.Fatal(err)
		}
		if err := watch.Close(); err != nil {
			t.Fatal(err)
		}
	}
	if n := scopeCount(c); n != 0 {
		t.Fatalf("leases and watches left %d scopes", n)
	}
}

// TestCoordinatorKeepsPublishedScope checks that a scope with a published
// generation stays, since forgetting it would send the generation back to zero.
func TestCoordinatorKeepsPublishedScope(t *testing.T) {
	// Publish without a root, then release.
	ctx := t.Context()
	c := NewCoordinator()
	for want := uint64(1); want <= 2; want++ {
		lease, ok, err := c.TryAcquireWriteLease(ctx, objectScope("a"))
		if err != nil || !ok {
			t.Fatalf("acquire = %v, %v", ok, err)
		}
		snapshot, err := lease.Publish(ctx, coord.Event{})
		if err != nil || snapshot.Generation != want {
			t.Fatalf("publish = %v, %v; want generation %d", snapshot, err, want)
		}
		if err := lease.Release(ctx); err != nil {
			t.Fatal(err)
		}
	}

	// A released lease cannot touch the scope another holder has.
	stale, _, err := c.TryAcquireWriteLease(ctx, objectScope("a"))
	if err != nil {
		t.Fatal(err)
	}
	if err := stale.Release(ctx); err != nil {
		t.Fatal(err)
	}
	held, ok, err := c.TryAcquireWriteLease(ctx, objectScope("b"))
	if err != nil || !ok {
		t.Fatalf("acquire = %v, %v", ok, err)
	}
	if err := stale.Release(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := stale.Publish(ctx, coord.Event{}); !errors.Is(err, coord.ErrLeaseReleased) {
		t.Fatalf("stale publish = %v, want ErrLeaseReleased", err)
	}
	if _, ok, _ := c.TryAcquireWriteLease(ctx, objectScope("c")); ok {
		t.Fatal("a stale release unlocked another holder's scope")
	}
	if snapshot, err := held.Refresh(ctx); err != nil || snapshot.Generation != 2 {
		t.Fatalf("refresh = %v, %v; want generation 2", snapshot, err)
	}
}

// TestCoordinatorReleaseWakesOnlyItsScope checks that a release of one key does
// not wake the waiters of another, and that a waiter asks each holder once.
func TestCoordinatorReleaseWakesOnlyItsScope(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Hold the object scope, watch it, and wait for it.
		ctx := t.Context()
		c := NewCoordinator()
		holder, ok, err := c.TryAcquireWriteLease(ctx, objectScope("holder"))
		if err != nil || !ok {
			t.Fatalf("acquire = %v, %v", ok, err)
		}
		watch, err := c.Watch(ctx, objectScope("holder"), 0)
		if err != nil {
			t.Fatal(err)
		}
		defer watch.Close()
		next := make(chan coord.WriteLease, 1)
		go func() {
			lease, err := c.WaitAcquireWriteLease(ctx, objectScope("waiter"))
			if err != nil {
				t.Error(err)
			}
			next <- lease
		}()
		synctest.Wait()

		// Take and release unrelated keys.
		for i := range 10 {
			lease, err := c.WaitAcquireWriteLease(ctx, coord.Scope{VolumeID: "volume", Key: strconv.Itoa(i)})
			if err != nil {
				t.Fatal(err)
			}
			if err := lease.Release(ctx); err != nil {
				t.Fatal(err)
			}
			synctest.Wait()
		}

		// The holder was asked once.
		if event := <-watch.Events(); !event.WantLock || event.ProcessID != "waiter" {
			t.Fatalf("event = %+v, want the waiter's request", event)
		}
		if n := len(watch.Events()); n != 0 {
			t.Fatalf("%d events after unrelated releases, want 0", n)
		}

		// Releasing the scope hands it to the waiter.
		if err := holder.Release(ctx); err != nil {
			t.Fatal(err)
		}
		if err := (<-next).Release(ctx); err != nil {
			t.Fatal(err)
		}
	})
}

// TestCoordinatorWaitersAllTakeTurns checks that canceled waiters never take
// the wakeup of those that stay.
func TestCoordinatorWaitersAllTakeTurns(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Queue waiters behind a holder, half of them on a context that ends.
		c := NewCoordinator()
		scope := coord.Scope{VolumeID: "volume", Key: "key"}
		holder, _, err := c.TryAcquireWriteLease(t.Context(), scope)
		if err != nil {
			t.Fatal(err)
		}
		canceled, cancel := context.WithCancel(t.Context())
		var wg sync.WaitGroup
		for i := range 20 {
			ctx := t.Context()
			if i%2 == 0 {
				ctx = canceled
			}
			wg.Go(func() {
				lease, err := c.WaitAcquireWriteLease(ctx, scope)
				if err == nil {
					err = lease.Release(ctx)
				}
				if err != nil && ctx != canceled {
					t.Error(err)
				}
			})
		}
		synctest.Wait()

		// Cancel and release together, then wait for every waiter.
		cancel()
		if err := holder.Release(t.Context()); err != nil {
			t.Fatal(err)
		}
		wg.Wait()
		if n := scopeCount(c); n != 0 {
			t.Fatalf("waiters left %d scopes", n)
		}
	})
}

// TestWatchKeepsNewestEvent checks that a watcher whose reader falls behind
// ends at the newest generation, root and key prefix.
func TestWatchKeepsNewestEvent(t *testing.T) {
	// Publish more events than the watch buffers, with no reader.
	ctx := t.Context()
	c := NewCoordinator()
	watch, err := c.Watch(ctx, objectScope("reader"), 0)
	if err != nil {
		t.Fatal(err)
	}
	defer watch.Close()
	lease, _, err := c.TryAcquireWriteLease(ctx, objectScope("writer"))
	if err != nil {
		t.Fatal(err)
	}
	const publishes = 100
	for i := range publishes {
		event := coord.Event{KeyPrefixChanged: fmt.Appendf(nil, "world/%d/", i)}
		if i < publishes/2 {
			event.RootChanged = &bucket.ObjectRef{BucketId: strconv.Itoa(i)}
		}
		if _, err := lease.Publish(ctx, event); err != nil {
			t.Fatal(err)
		}
	}

	// Read what is buffered: generations ascend to the newest.
	var last uint64
	var root *bucket.ObjectRef
	var wide bool
	for len(watch.Events()) != 0 {
		event := <-watch.Events()
		if event.Generation <= last {
			t.Fatalf("generation %d after %d", event.Generation, last)
		}
		last = event.Generation
		if event.RootChanged != nil {
			root = event.RootChanged
		}
		wide = wide || string(event.KeyPrefixChanged) == "world/"
	}
	if last != publishes {
		t.Fatalf("last generation = %d, want %d", last, publishes)
	}

	// The dropped events' newest root and prefixes are still covered.
	if want := strconv.Itoa(publishes/2 - 1); root.GetBucketId() != want {
		t.Fatalf("last root = %q, want %q", root.GetBucketId(), want)
	}
	if !wide {
		t.Fatal("no event covers the prefixes of the dropped events")
	}
}

// BenchmarkReleaseBesideWaiters measures one lease turn of a key while n
// waiters wait for n other keys.
func BenchmarkReleaseBesideWaiters(b *testing.B) {
	for _, n := range []int{100, 1000} {
		b.Run(fmt.Sprintf("n=%d", n), func(b *testing.B) {
			// Hold n keys and queue one waiter behind each.
			ctx, cancel := context.WithCancel(b.Context())
			c := NewCoordinator()
			var wg sync.WaitGroup
			for i := range n {
				scope := coord.Scope{VolumeID: "volume", Key: strconv.Itoa(i)}
				if _, _, err := c.TryAcquireWriteLease(ctx, scope); err != nil {
					b.Fatal(err)
				}
				wg.Go(func() { _, _ = c.WaitAcquireWriteLease(ctx, scope) })
			}

			// Take turns on another key.
			scope := coord.Scope{VolumeID: "volume", Key: "turn"}
			b.ReportAllocs()
			for b.Loop() {
				lease, err := c.WaitAcquireWriteLease(ctx, scope)
				if err != nil {
					b.Fatal(err)
				}
				if err := lease.Release(ctx); err != nil {
					b.Fatal(err)
				}
			}
			cancel()
			wg.Wait()
		})
	}
}
