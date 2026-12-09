package provider_local

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	account_settings "github.com/s4wave/spacewave/core/account/settings"
	"github.com/s4wave/spacewave/db/block"
	block_store_inmem "github.com/s4wave/spacewave/db/block/store/inmem"
	block_store_s3 "github.com/s4wave/spacewave/db/block/store/s3"
	store_kvkey "github.com/s4wave/spacewave/db/store/kvkey"
	store_kvtx_inmem "github.com/s4wave/spacewave/db/store/kvtx/inmem"
)

// openedBackend is an in-memory backend store.
type openedBackend struct {
	// StoreOps serves reads through the real in-memory store.
	block.StoreOps
	// close observes backend disposal when set.
	close func()
}

// Reclaim drops nothing.
func (openedBackend) Reclaim(context.Context, func(context.Context) error, func(context.Context, []*block.BlockRef) ([]bool, error)) (time.Time, error) {
	return time.Time{}, nil
}

// Close reports backend disposal when the test observes it.
func (b openedBackend) Close() {
	if b.close != nil {
		b.close()
	}
}

// cleanedBackend is a backend store with a cleaner that counts its fenced
// Reclaim passes.
type cleanedBackend struct {
	openedBackend
	// passes counts the Reclaim calls.
	passes *int
}

// Reclaim counts the pass and drops nothing.
func (b cleanedBackend) Reclaim(context.Context, func(context.Context) error, func(context.Context, []*block.BlockRef) ([]bool, error)) (time.Time, error) {
	*b.passes++
	return time.Time{}, nil
}

// ObserveRemoved ignores the removals.
func (cleanedBackend) ObserveRemoved([]*block.BlockRef) {}

// RunCleaner waits for ctx to end.
func (cleanedBackend) RunCleaner(ctx context.Context, _ func(context.Context, []*block.BlockRef) ([]bool, error)) error {
	<-ctx.Done()
	return ctx.Err()
}

// TestReclaimStorageDefaultFenced checks that a store whose backend has a
// cleaner still runs the fenced Reclaim when no reclaim mode was set, and
// skips it only once the mode is set to off.
func TestReclaimStorageDefaultFenced(t *testing.T) {
	ctx := t.Context()
	passes := 0
	tkr := &bstoreTracker{}
	tkr.remote.Store(&openBackend{store: cleanedBackend{passes: &passes}})
	b := &BlockStore{placement: &placementState{remote: &tkr.remote, remoteBcast: &tkr.remoteBcast}}
	fence := func(context.Context, bool) ([]*block.BlockRef, uint64, error) { return nil, 0, nil }

	// No mode set: the process default must reclaim as before the cleaner.
	if mode := block_store_s3.GetReclaimMode(); mode != block_store_s3.ReclaimFenced {
		t.Fatalf("default reclaim mode is %v, want fenced", mode)
	}
	if _, err := b.ReclaimStorage(ctx, fence); err != nil {
		t.Fatal(err)
	}
	if passes != 1 {
		t.Fatalf("default mode ran %d fenced passes, want 1", passes)
	}

	// Off skips the pass.
	block_store_s3.SetReclaimMode(block_store_s3.ReclaimOff)
	t.Cleanup(func() { block_store_s3.SetReclaimMode(block_store_s3.ReclaimFenced) })
	if _, err := b.ReclaimStorage(ctx, fence); err != nil {
		t.Fatal(err)
	}
	if passes != 1 {
		t.Fatalf("off mode ran a fenced pass")
	}
}

// TestRemoteReadsWaitForOpen checks that a read of a placed store waits for
// its backend to open instead of failing over to peers.
func TestRemoteReadsWaitForOpen(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Place a mounted store on a backend that has not opened.
		mount, unmount := context.WithCancel(t.Context())
		defer unmount()
		ctx := t.Context()
		tkr := &bstoreTracker{}
		p := &placementState{done: mount.Done(), remote: &tkr.remote, remoteBcast: &tkr.remoteBcast}
		if p.remoteReads() != nil {
			t.Fatal("unplaced store reads a backend")
		}

		// Select a backend before its handle opens.
		backend := &account_settings.StorageBackend{Id: "first"}
		p.setBackend(backend)
		reads := p.remoteReads()
		if reads == nil {
			t.Fatal("placed store has no pending backend")
		}

		// Arm several readers, including one with an acquired read scope.
		store := block_store_inmem.NewInmemBlock(store_kvkey.NewDefaultKVKey(), store_kvtx_inmem.NewStore(), 0)
		ref, _, err := store.PutBlock(ctx, []byte("evicted"), nil)
		if err != nil {
			t.Fatal(err)
		}
		results := make(chan error, 3)
		for i := range 3 {
			go func() {
				// Read through a scope for one reader and the direct store for others.
				reader := reads
				if i == 0 {
					scoped, release, err := reader.BeginReadOperation(ctx)
					if err != nil {
						results <- err
						return
					}
					defer release()
					reader = scoped
				}
				data, found, err := reader.GetBlock(ctx, ref)
				if err == nil && (!found || string(data) != "evicted") {
					err = errors.New("opened backend did not serve the evicted block")
				}
				results <- err
			}()
		}
		synctest.Wait()
		if len(results) != 0 {
			t.Fatal("reader passed an unopened backend")
		}

		// Publishing the handle wakes every waiter without a polling tick.
		closed := false
		tkr.swapRemote(&openBackend{backend: backend, store: openedBackend{StoreOps: store, close: func() {
			// Re-enter notification capture to establish that Close runs unlocked.
			_, _ = p.readBackend()
			closed = true
		}}})
		synctest.Wait()
		for range 3 {
			if err := <-results; err != nil {
				t.Fatal(err)
			}
		}

		// A changed placement waits for its own backend, not the old handle.
		next := &account_settings.StorageBackend{Id: "second"}
		p.setBackend(next)
		pending := p.remoteReads()
		go func() {
			_, _, err := pending.GetBlock(ctx, ref)
			results <- err
		}()
		synctest.Wait()
		if len(results) != 0 {
			t.Fatal("replacement read used the previous backend")
		}

		// Opening the replacement releases the old handle and the pending read.
		tkr.swapRemote(&openBackend{backend: next, store: openedBackend{StoreOps: store}})
		if !closed {
			t.Fatal("previous backend was not closed")
		}
		synctest.Wait()
		if err := <-results; err != nil {
			t.Fatal(err)
		}

		// A retry retains cancellation and removal wakes a pending reader.
		tkr.swapRemote(nil)
		pending = p.remoteReads()
		cancelled, cancel := context.WithCancel(ctx)
		cancel()
		if _, _, err := pending.GetBlock(cancelled, ref); !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled read = %v", err)
		}

		// Removing the placement wakes a reader still waiting on its retry.
		go func() {
			_, _, err := pending.GetBlock(ctx, ref)
			results <- err
		}()
		synctest.Wait()
		p.setBackend(nil)
		synctest.Wait()
		if err := <-results; !errors.Is(err, block.ErrUnavailable) {
			t.Fatalf("removed placement = %v", err)
		}

		// Ending a mount wakes readers whose caller context remains alive.
		p.setBackend(next)
		pending = p.remoteReads()
		go func() {
			_, _, err := pending.GetBlock(ctx, ref)
			results <- err
		}()
		synctest.Wait()
		unmount()
		synctest.Wait()
		if err := <-results; !errors.Is(err, block.ErrUnavailable) {
			t.Fatalf("unmounted backend = %v", err)
		}

		// The original deadline still bounds a backend that never opens.
		p = &placementState{remote: &tkr.remote, remoteBcast: &tkr.remoteBcast}
		p.setBackend(next)
		if _, _, err := p.remoteReads().GetBlock(ctx, ref); !errors.Is(err, block.ErrUnavailable) {
			t.Fatalf("unopened backend deadline = %v", err)
		}
	})
}

// recordingCleanedBackend records every batch passed to ObserveRemoved.
type recordingCleanedBackend struct {
	cleanedBackend
	observed chan []*block.BlockRef
}

// ObserveRemoved forwards refs to the test channel.
func (b recordingCleanedBackend) ObserveRemoved(refs []*block.BlockRef) {
	b.observed <- refs
}

// fakeRemovedWatcher implements removedWatcher for testing the provider's
// WatchRemoved -> ObserveRemoved wiring.
type fakeRemovedWatcher struct {
	fn func([]*block.BlockRef)
}

func (w *fakeRemovedWatcher) WatchRemoved(fn func([]*block.BlockRef)) func() {
	w.fn = fn
	return func() { w.fn = nil }
}

// TestVolumeWatchRemovedFeedsObserveRemoved verifies the local provider's
// WatchRemoved -> ObserveRemoved wiring delivers removed block refs and
// unsubscribes when the cleaner stops.
func TestVolumeWatchRemovedFeedsObserveRemoved(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	w := &fakeRemovedWatcher{}
	obs := make(chan []*block.BlockRef, 1)
	cleaned := recordingCleanedBackend{observed: obs}

	// Register the watch and run the cleaner, mirroring bstoreTracker.runRemote.
	done := make(chan error, 1)
	ready := make(chan struct{})
	go func() {
		defer w.WatchRemoved(cleaned.ObserveRemoved)()
		close(ready)
		done <- cleaned.RunCleaner(ctx, nil)
	}()
	<-ready

	// Emit a removed ref and verify ObserveRemoved receives it.
	store := block_store_inmem.NewInmemBlock(store_kvkey.NewDefaultKVKey(), store_kvtx_inmem.NewStore(), 0)
	ref, _, err := store.PutBlock(ctx, []byte("removed-block"), nil)
	if err != nil {
		t.Fatal(err)
	}
	w.fn([]*block.BlockRef{ref})
	got := <-obs
	if len(got) != 1 || got[0].MarshalString() != ref.MarshalString() {
		t.Fatalf("observed refs = %v, want [%s]", got, ref.MarshalString())
	}

	// Cancelling the cleaner context must unsubscribe the watcher.
	cancel()
	<-done
	if w.fn != nil {
		t.Fatal("watcher was not unsubscribed after cleaner stopped")
	}
}
