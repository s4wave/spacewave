package kvtx_block_pagetree

import (
	"context"

	"github.com/s4wave/spacewave/db/block"
)

// stagedStore returns the staging store of the tree cursor's transaction. The
// block transaction publishes staged blocks before it encodes the blocks that
// reference them.
func stagedStore(ctx context.Context, tree *block.Cursor) *block.BufferedStore {
	store, _ := tree.GetBlockStore()
	return tree.GetTransaction().StageWrites(ctx, store)
}

// stagedCursor returns a cursor in a private transaction that writes into the
// staging store of the tree cursor's transaction.
func stagedCursor(ctx context.Context, tree *block.Cursor) *block.Cursor {
	// Open a private transaction over the tree's staging store.
	btx := tree.GetTransaction()
	staged := stagedStore(ctx, tree)
	stagedTx, cursor := block.NewTransaction(staged, btx.GetTransformer(), nil, btx.GetPutOpts())
	stagedTx.SetWriteBuffer(staged)
	return cursor
}

// writeStagedBlock writes a finished page or value block into the staging
// store of the tree cursor's transaction and returns its reference.
func writeStagedBlock(ctx context.Context, tree *block.Cursor, blk block.Block) (*block.BlockRef, error) {
	cursor := stagedCursor(ctx, tree)
	cursor.SetBlock(blk, true)
	ref, _, err := cursor.GetTransaction().WriteAtRoot(ctx, false, nil)
	return ref, err
}

// privateCursor returns an empty cursor in a private transaction of the tree,
// for a value handed to the caller. A tree in a writable block transaction
// reads and writes it through that transaction's staging store, so a block
// the caller writes at it stays unpublished until the tree commits. A tree in
// a read-only block transaction reads it from the tree's store.
func privateCursor(ctx context.Context, tree *block.Cursor) *block.Cursor {
	// A writable tree stages what the caller writes at the cursor.
	btx := tree.GetTransaction()
	if !btx.IsReadOnly() {
		return stagedCursor(ctx, tree)
	}

	// A read-only tree reads from its own store.
	store, _ := tree.GetBlockStore()
	_, cursor := block.NewTransaction(store, btx.GetTransformer(), nil, btx.GetPutOpts())
	return cursor
}

// stagedReadSource returns a cursor in a private read-only transaction over
// the staging store of the tree cursor's transaction. A ReadCursor borrows it
// to read pages the tree staged, which the tree's own cursor, dirty since
// the tree replaced its root, cannot lend.
func stagedReadSource(ctx context.Context, tree *block.Cursor) *block.Cursor {
	btx := tree.GetTransaction()
	readTx, cursor := block.NewTransaction(stagedStore(ctx, tree), btx.GetTransformer(), nil, btx.GetPutOpts())
	readTx.SetReadOnly()
	return cursor
}
