package s4wave_kv_world_test

import (
	"bytes"
	"context"
	"sync/atomic"
	"testing"

	"github.com/s4wave/spacewave/db/block"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	"github.com/s4wave/spacewave/db/world"
	"github.com/s4wave/spacewave/testbed"
)

// retiringWorld records retirement and release of the first stage only.
type retiringWorld struct {
	world.WorldState
	// first is the stage that the next writer replaces.
	first *observedStage
}

// observedStage counts releases and disables the shared block cache.
type observedStage struct {
	world.WorldStage
	// retired fences new writes.
	retired atomic.Bool
	// released counts calls to Release.
	released atomic.Int32
}

// StageWorldState makes the original stage retire on demand.
func (w *retiringWorld) StageWorldState(ctx context.Context) (world.WorldStage, error) {
	stage, err := w.WorldState.StageWorldState(ctx)
	if err != nil || w.first != nil {
		return stage, err
	}
	w.first = &observedStage{WorldStage: stage}
	return world.NewCheckedStage(w.first, func(context.Context) error {
		if w.first.retired.Load() {
			return world.ErrStageRetired
		}
		return nil
	}), nil
}

// Release records when the old storage becomes unusable.
func (s *observedStage) Release() { s.released.Add(1); s.WorldStage.Release() }

// BuildStorageCursor disables shared caching so a late lookup needs the stage.
func (s *observedStage) BuildStorageCursor(ctx context.Context) (*bucket_lookup.Cursor, error) {
	// Keep the real storage path for cold reads.
	cursor, err := s.WorldStage.BuildStorageCursor(ctx)
	if err != nil {
		return nil, err
	}
	cursor.SetDecodedBlockCache(nil)
	return cursor, nil
}

// TestReaderAcrossRestage reads a cold value through an older snapshot after a
// concurrent writer has moved the root and then replaced the whole stage.
func TestReaderAcrossRestage(t *testing.T) {
	// Open the store without a shared decoded cache.
	ctx := t.Context()
	tb, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Release()
	const key = "kv/restage"
	createEmptyKvStoreObject(t, ctx, tb.WorldState, key)
	ws := &retiringWorld{WorldState: tb.WorldState}
	store, closeStore := openWorldBackedStore(t, ctx, ws, key)
	defer closeStore()

	// With two keys IAVL stores each leaf below the decoded root.
	commitSetThroughRPC(t, ctx, store, "another", "value")
	value := []byte("cold")
	commitSetThroughRPC(t, ctx, store, "key", string(value))

	// Leave a reader on each of two roots backed by the same stage.
	old, err := store.NewTransaction(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	defer old.Discard()
	commitSetThroughRPC(t, ctx, store, "key", "changed")
	recent, err := store.NewTransaction(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	defer recent.Discard()

	// A writer can restage without waiting for either reader.
	stage := ws.first
	stage.retired.Store(true)
	done := make(chan error, 1)
	go func() {
		writer, err := store.NewTransaction(ctx, true)
		if err == nil {
			writer.Discard()
		}
		done <- err
	}()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	recent.Discard()
	if n := stage.released.Load(); n != 0 {
		t.Fatalf("released stage %d times with an open reader", n)
	}

	// The old cursor still fetches its own value from the backend.
	readCtx, counter := block.WithReadCounter(ctx)
	got, found, err := old.Get(readCtx, []byte("key"))
	if err != nil || !found || !bytes.Equal(got, value) || counter.Snapshot().BlockReadCount == 0 {
		t.Fatalf("cold read: %d bytes, found %v, reads %d: %v", len(got), found, counter.Snapshot().BlockReadCount, err)
	}
	old.Discard()
	if n := stage.released.Load(); n != 1 {
		t.Fatalf("released stage %d times, want one", n)
	}
}
