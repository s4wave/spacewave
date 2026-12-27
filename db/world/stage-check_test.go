package world

import (
	"context"
	"errors"
	"testing"

	"github.com/s4wave/spacewave/db/block"
	block_mock "github.com/s4wave/spacewave/db/block/mock"
	"github.com/s4wave/spacewave/db/bucket"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	"github.com/sirupsen/logrus"
)

// TestCheckedStageRefusesEveryWrite retires a checked stage while a cursor of
// it is open. The cursor and the stores it hands out take no more blocks, still
// read, and tell a stored block from a kept one. The stage builds no cursor.
func TestCheckedStageRefusesEveryWrite(t *testing.T) {
	// Stage over a store that keeps blocks in memory.
	ctx := t.Context()
	pages := block.NewPendingStore(block_mock.NewMockStore(0), 1<<20)
	base := bucket_lookup.NewCursor(ctx, nil, logrus.NewEntry(logrus.New()), nil, pages, nil, nil, &bucket.BucketOpArgs{BucketId: "b"}, nil)
	var retired error
	stage := NewCheckedStage(NewStorageStage(NewWorldStorageFromCursor(base)), func(context.Context) error { return retired })
	defer stage.Release()
	cursor, err := stage.BuildStorageCursor(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer cursor.Release()

	// Keep a block while the stage takes writes.
	data := []byte("kept")
	ref, err := block.BuildBlockRef(data, nil)
	if err != nil {
		t.Fatal(err)
	}
	entry := &block.PutBatchEntry{Ref: ref, Data: data, RefsKnown: true}
	if _, err := pages.PutBlockBatch(ctx, []*block.PutBatchEntry{entry}); err != nil {
		t.Fatal(err)
	}
	if gone, err := StageRetired(ctx, stage); err != nil || gone {
		t.Fatalf("an open stage reports retired: %v, %v", gone, err)
	}

	// Retire it. Nothing the cursor hands out writes.
	retired = ErrStageRetired
	store := cursor.GetBlockStore()
	scope, endScope, err := store.BeginReadOperation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer endScope()
	views := map[string]block.StoreOps{
		"cursor":      store,
		"read scope":  scope,
		"stored view": block.StoredStore(store),
		"copy source": store.(block.CopySource).GetCopySource(),
	}
	for name, view := range views {
		if _, _, err := view.PutBlock(ctx, []byte("later"), nil); !errors.Is(err, ErrStageRetired) {
			t.Errorf("%s: PutBlock: %v", name, err)
		}
		if _, err := view.PutBlockBatch(ctx, []*block.PutBatchEntry{entry}); !errors.Is(err, ErrStageRetired) {
			t.Errorf("%s: PutBlockBatch: %v", name, err)
		}
		if err := view.RmBlock(ctx, ref); !errors.Is(err, ErrStageRetired) {
			t.Errorf("%s: RmBlock: %v", name, err)
		}
	}
	if err := stage.AccessWorldState(ctx, nil, func(*bucket_lookup.Cursor) error { return nil }); !errors.Is(err, ErrStageRetired) {
		t.Errorf("AccessWorldState: %v", err)
	}
	if gone, err := StageRetired(ctx, stage); err != nil || !gone {
		t.Fatalf("a retired stage reports open: %v, %v", gone, err)
	}

	// It still reads the kept block, which its stored view lacks.
	if _, found, err := store.GetBlock(ctx, ref); err != nil || !found {
		t.Fatalf("the retired cursor lost a kept block: %v, %v", found, err)
	}
	if found, err := block.StoredStore(store).GetBlockExists(ctx, ref); err != nil || found {
		t.Fatalf("a kept block reads as stored: %v, %v", found, err)
	}
}
