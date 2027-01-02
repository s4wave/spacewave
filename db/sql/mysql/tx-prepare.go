package mysql

import (
	"context"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/tx"
)

// ErrPreparedTooLarge is returned by Prepare for a commit with more blocks than
// a write buffer holds.
var ErrPreparedTooLarge = errors.New("the prepared commit does not fit in memory")

// PreparedCommit is the finished commit of a write transaction that no store
// holds yet. It lives in memory alone, and dropping it leaves nothing behind.
// CommitPrepared may commit it more than once, as when a caller tries again.
type PreparedCommit struct {
	// base is the root the transaction began at, and next the root of its rows.
	// Either is empty for an empty store.
	base, next *block.BlockRef
	// blocks are the blocks the commit stores, children first.
	blocks []*block.PutBatchEntry
}

// Prepare does the work of Commit, except that it stores no block and moves no
// root, and ends the transaction. A caller that rehearses a write keeps the
// result and commits it with CommitPrepared if the store is still at the same
// root when the write takes its turn, so the turn costs one batch write in place
// of the statements. Prepare costs the encoding and hashing that Commit does,
// which are lost when the root has moved.
func (t *Tx) Prepare(ctx context.Context) (*PreparedCommit, error) {
	// End the transaction once.
	if !t.write {
		return nil, tx.ErrNotWrite
	}
	if !t.commitOnce.CompareAndSwap(false, true) {
		return nil, tx.ErrDiscarded
	}
	defer t.unlock()

	// Write the tables, the catalog and their root into the staging store, which
	// keeps what it takes until it is full.
	base := t.bcs.GetRef().Clone()
	staged := t.tx.StageWrites(ctx, t.tx.GetStoreOps())
	t.tx.SetWriteBuffer(staged)
	res, err := t.writeRoot(ctx)
	if err != nil {
		return nil, err
	}

	// Take the blocks out of it.
	batch, err := staged.TakePending(ctx)
	if err != nil {
		return nil, err
	}
	if batch.Drained {
		return nil, ErrPreparedTooLarge
	}
	return &PreparedCommit{base: base, next: res, blocks: batch.Entries}, nil
}

// CommitPrepared commits p and reports true if the store is at the root that p
// was prepared from, with the result that its transaction's Commit would have
// had. Otherwise it changes nothing and reports false, and the caller runs its
// statements again. It puts p's blocks in one batch and reads none.
func (t *Mysql) CommitPrepared(ctx context.Context, p *PreparedCommit) (bool, error) {
	// Hold the store as a write transaction does, and compare its root.
	release, err := t.root.lock(ctx, true)
	if err != nil {
		return false, err
	}
	defer release()
	btx, bcs := t.root.cursor.BuildTransaction(nil)
	if base := bcs.GetRef(); !base.EqualsRef(p.base) {
		return false, nil
	}

	// Store the blocks, then move the root.
	if len(p.blocks) != 0 {
		if _, err := btx.GetStoreOps().PutBlockBatch(ctx, p.blocks); err != nil {
			return false, err
		}
	}
	return true, t.root.commit(p.next)
}
