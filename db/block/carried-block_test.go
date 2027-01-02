package block_test

import (
	"testing"

	"github.com/aperturerobotics/controllerbus/config"
	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/s4wave/spacewave/db/block"
	block_mock "github.com/s4wave/spacewave/db/block/mock"
	block_transform "github.com/s4wave/spacewave/db/block/transform"
	transform_gzip "github.com/s4wave/spacewave/db/block/transform/gzip"
)

// finishedBlock is a block that nothing changes once it is built, so
// transactions share its decoded form.
type finishedBlock struct {
	block_mock.Example
}

// newFinishedBlock returns an empty finished block to decode into.
func newFinishedBlock() block.Block { return &finishedBlock{} }

// SharesDecodedBlock marks the block as shared without a clone.
func (*finishedBlock) SharesDecodedBlock() {}

// DecodedBlockCacheTypeKey identifies the decoding.
func (*finishedBlock) DecodedBlockCacheTypeKey() string { return "block_test.finishedBlock" }

// _ is a type assertion.
var (
	_ block.DecodedBlockShareable = (*finishedBlock)(nil)
	_ block.DecodedBlockCacheable = (*finishedBlock)(nil)
)

// TestCarriedBlockRead stages a finished block and reads it from the write
// buffer and from a store that keeps it in memory. Neither read may decode it.
// Only the second may admit it to the decoded-block cache, since a discarded
// buffer leaves no store that holds it. A read of bytes that no writer left a
// form beside decodes them.
func TestCarriedBlockRead(t *testing.T) {
	// Encode through a transformer, and share one decoded-block cache.
	ctx := t.Context()
	conf, err := block_transform.NewConfig([]config.Config{&transform_gzip.Config{}})
	if err != nil {
		t.Fatal(err)
	}
	steps := block_transform.NewStepFactorySet()
	steps.AddStepFactory(transform_gzip.NewStepFactory())
	gzip, err := block_transform.NewTransformer(controller.ConstructOpts{}, steps, conf)
	if err != nil {
		t.Fatal(err)
	}
	decodedBlocks, err := block.NewDecodedBlockCacheWithOptions(block.DefaultDecodedBlockCacheOptions())
	if err != nil {
		t.Fatal(err)
	}
	defer decodedBlocks.Close()

	// Read the block at cursor and return how often the read decoded it.
	read := func(tx *block.Transaction, cursor *block.Cursor, cache *block.DecodedBlockCache) (int, error) {
		tx.SetDecodedBlockCache(cache)
		readCtx, counter := block.WithReadCounter(ctx)
		blk, err := cursor.Unmarshal(readCtx, newFinishedBlock)
		if err != nil {
			return 0, err
		}
		if got := blk.(*finishedBlock).GetMsg(); got != "finished" {
			t.Fatalf("read message %q", got)
		}
		return int(counter.Snapshot().DecodedBlockUnmarshalCount), nil
	}

	// Stage the block and read it back from the write buffer.
	durable := block_mock.NewMockStore(0)
	store := block.NewPendingStore(durable, 1<<20)
	blk := &finishedBlock{}
	blk.Msg = "finished"
	staging, cursor := block.NewTransaction(store, gzip, nil, nil)
	ref, err := staging.StageBlock(ctx, store, blk)
	if err != nil {
		t.Fatal(err)
	}
	cursor.SetRefAtCursor(ref, true)
	if n, err := read(staging, cursor, decodedBlocks); err != nil || n != 0 {
		t.Fatalf("read of the staged block decoded it %d times: %v", n, err)
	}

	// That read must not admit the block for another transaction.
	other, otherCursor := block.NewTransaction(store, gzip, ref, nil)
	if _, err := read(other, otherCursor, decodedBlocks); err == nil {
		t.Fatal("a transaction read a block that no store holds")
	}

	// Publish it into the store that keeps blocks in memory, and read it there.
	if _, _, err := staging.Write(ctx, false); err != nil {
		t.Fatal(err)
	}
	if found, err := durable.GetBlockExists(ctx, ref); err != nil || found {
		t.Fatalf("the inner store holds the kept block: found=%v err=%v", found, err)
	}
	kept, keptCursor := block.NewTransaction(store, gzip, ref, nil)
	if n, err := read(kept, keptCursor, decodedBlocks); err != nil || n != 0 {
		t.Fatalf("read of the kept block decoded it %d times: %v", n, err)
	}

	// The store's read admitted it, so the next read asks no store.
	cached, cachedCursor := block.NewTransaction(durable, gzip, ref, nil)
	if n, err := read(cached, cachedCursor, decodedBlocks); err != nil || n != 0 {
		t.Fatalf("read of the cached block decoded it %d times: %v", n, err)
	}

	// Bytes put without a form are decoded.
	data, found, err := store.GetBlock(ctx, ref)
	if err != nil || !found {
		t.Fatalf("read the kept bytes: found=%v err=%v", found, err)
	}
	if _, _, err := durable.PutBlock(ctx, data, &block.PutOpts{ForceBlockRef: ref}); err != nil {
		t.Fatal(err)
	}
	plain, plainCursor := block.NewTransaction(durable, gzip, ref, nil)
	if n, err := read(plain, plainCursor, nil); err != nil || n != 1 {
		t.Fatalf("read of stored bytes decoded them %d times: %v", n, err)
	}
}
