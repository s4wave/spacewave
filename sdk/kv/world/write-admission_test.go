package s4wave_kv_world_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/kvtx"
	"github.com/s4wave/spacewave/testbed"
)

// TestWorldBackedStoreWaitersEndWithTheirContext checks that a writer and a
// prefix watch waiting for another client's open write transaction return when
// their own context ends, and leave the store usable.
func TestWorldBackedStoreWaitersEndWithTheirContext(t *testing.T) {
	// Open a store on a World object.
	ctx := t.Context()
	tb, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Release()
	objectKey := "kv/write-admission"
	createKvStoreObject(t, ctx, tb.WorldState, objectKey, true)
	store, cleanup := openBoundedWorldBackedStore(t, ctx, tb.WorldState, objectKey)
	defer cleanup()

	// Hold the write transaction as an idle client does.
	held, err := store.NewTransaction(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Discard()

	// Queue many writers and watches behind the held transaction.
	const waiters = 16
	waitCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	results := make(chan error, 2*waiters)
	for range waiters {
		go func() {
			tx, err := store.NewTransaction(waitCtx, true)
			if err == nil {
				tx.Discard()
			}
			results <- err
		}()
		go func() {
			results <- store.WatchPrefix(waitCtx, []byte("a"), func([]kvtx.WatchEntry) error { return nil })
		}()
	}

	// End their context and require every one to return while the writer stays.
	cancel()
	timeout := time.After(10 * time.Second)
	for i := range 2 * waiters {
		select {
		case err := <-results:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("waiter error = %v, want context.Canceled", err)
			}
		case <-timeout:
			t.Fatalf("%d of %d canceled waiters still blocked on the open write transaction", 2*waiters-i, 2*waiters)
		}
	}

	// Require the held transaction to commit and admit the next writer.
	if err := held.Set(ctx, []byte("a"), []byte("1")); err != nil {
		t.Fatal(err)
	}
	if err := held.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	commitKvSet(t, ctx, store, "b", "2")
}
