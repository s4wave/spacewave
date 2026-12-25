package block_test

import (
	"bytes"
	"context"
	"errors"
	"testing"

	"github.com/s4wave/spacewave/db/block"
	block_mock "github.com/s4wave/spacewave/db/block/mock"
)

// TestFetchShared checks which bytes FetchShared answers from the decoded-block
// cache: those a durable store served, until the block is invalidated. A staged
// block never leaves its transaction, and a block its store asks to keep stays
// out of the cache until a reader decodes it.
func TestFetchShared(t *testing.T) {
	// Share one decoded cache between transactions on one store.
	ctx := context.Background()
	store := block_mock.NewMockStore(0)
	decodedBlocks, err := block.NewDecodedBlockCacheWithOptions(block.DefaultDecodedBlockCacheOptions())
	if err != nil {
		t.Fatal(err)
	}
	defer decodedBlocks.Close()
	open := func(store block.StoreOps, ref *block.BlockRef) *block.Cursor {
		tx, cursor := block.NewTransaction(store, nil, ref, nil)
		tx.SetDecodedBlockCache(decodedBlocks)
		return cursor
	}
	fetch := func(cursor *block.Cursor) ([]byte, uint64) {
		t.Helper()
		readCtx, counter := block.WithReadCounter(ctx)
		data, _, found, err := cursor.FetchShared(readCtx)
		if err != nil || !found {
			t.Fatalf("FetchShared: found=%v err=%v", found, err)
		}
		return data, counter.Snapshot().BlockReadCount
	}

	// Read a stored block once, then from the cache, and again after an
	// invalidation. An append by one reader leaves the shared bytes alone.
	msg := &block_mock.Example{Msg: "durable"}
	ref, _, err := block.PutBlock(ctx, store, msg)
	if err != nil {
		t.Fatal(err)
	}
	want, err := msg.MarshalVT()
	if err != nil {
		t.Fatal(err)
	}
	for i, wantReads := range []uint64{1, 0, 0} {
		data, reads := fetch(open(store, ref))
		if !bytes.Equal(data, want) || reads != wantReads {
			t.Fatalf("read %d: %q with %d store reads, want %q with %d", i, data, reads, want, wantReads)
		}
		_ = append(data, 'x')
	}
	decodedBlocks.InvalidateRef(ctx, ref)
	if _, reads := fetch(open(store, ref)); reads != 1 {
		t.Fatalf("read after invalidation: %d store reads, want 1", reads)
	}

	// The cached bytes never answer a decode, which has its own entry.
	blk, err := open(store, ref).Unmarshal(ctx, block_mock.NewExampleBlock)
	if err != nil {
		t.Fatal(err)
	}
	if got := blk.(*block_mock.Example).GetMsg(); got != msg.GetMsg() {
		t.Fatalf("decoded %q, want %q", got, msg.GetMsg())
	}

	// A staged block read back by its transaction stays out of the cache.
	staging, cursor := block.NewTransaction(store, nil, nil, nil)
	staging.SetDecodedBlockCache(decodedBlocks)
	stagedRef, _, err := block.PutBlock(ctx, staging.StageWrites(ctx, store), &block_mock.Example{Msg: "staged"})
	if err != nil {
		t.Fatal(err)
	}
	cursor.SetRefAtCursor(stagedRef, true)
	fetch(cursor)
	staging.DiscardStagedWrites()
	if _, _, _, err := open(store, stagedRef).FetchShared(ctx); !errors.Is(err, block.ErrNotFound) {
		t.Fatalf("read of a discarded block: %v, want ErrNotFound", err)
	}

	// Every reader of a block served without its refs receives keep.
	peer := &refsUnknownStore{StoreOps: store}
	peerRef, _, err := block.PutBlock(ctx, store, &block_mock.Example{Msg: "peer"})
	if err != nil {
		t.Fatal(err)
	}
	for i := range 2 {
		_, keep, found, err := open(peer, peerRef).FetchShared(ctx)
		if err != nil || !found || keep == nil {
			t.Fatalf("peer read %d: found=%v keep=%v err=%v", i, found, keep != nil, err)
		}
	}
	if peer.kept != 0 {
		t.Fatalf("FetchShared kept a block it did not decode %d times", peer.kept)
	}
}
