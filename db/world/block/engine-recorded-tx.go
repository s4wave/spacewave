package world_block

import (
	"context"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
	world_block_tx "github.com/s4wave/spacewave/db/world/block/tx"
)

// recordedTx is a write transaction of an engine that records operations: it
// applies every World operation through a world_block_tx recorder over the
// engine transaction, and its commit proposes the recorded batch as the
// Candidate's Operation.
type recordedTx struct {
	// WorldState records each operation and applies it to etx.
	*world_block_tx.WorldState
	// etx is the engine transaction the operations apply to.
	etx *EngineTx
}

// newRecordedTx wraps etx in a recorder.
func newRecordedTx(ctx context.Context, etx *EngineTx) (*recordedTx, error) {
	rec, err := world_block_tx.NewWorldState(ctx, etx, true)
	if err != nil {
		etx.Discard()
		return nil, err
	}
	return &recordedTx{WorldState: rec, etx: etx}, nil
}

// Commit closes the recorder, encodes its batch with the engine's bucket ID
// cleared from its object roots, so a replaying member resolves the roots in
// its own bucket, and commits the engine transaction with the batch as the
// Operation and with every root the batch references as a payload. The commit
// stores every payload with the batch.
func (t *recordedTx) Commit(ctx context.Context) error {
	// Close the recorder.
	if err := t.WorldState.Commit(ctx); err != nil {
		t.etx.Discard()
		return err
	}

	// Encode the batch the transaction applied.
	if batch := t.GetTxBatch(); len(batch.GetTxs()) != 0 {
		if err := t.etx.setOperation(batch, t.PayloadRoots()); err != nil {
			t.etx.Discard()
			return err
		}
	}
	return t.etx.Commit(ctx)
}

// setOperation makes the commit propose batch as its Operation, with roots as
// the payloads batch references. It clears the engine's bucket ID from batch.
func (e *EngineTx) setOperation(batch *world_block_tx.TxBatch, roots []*block.BlockRef) error {
	// Encode the batch without this engine's bucket.
	batch.ClearBucketID(e.baseHeadRef.GetBucketId())
	op, err := world_block_tx.NewTxBatch(batch)
	if err != nil {
		return err
	}

	// Keep the encoded batch and its payloads for the commit.
	e.operation, err = op.MarshalVT()
	e.recordedRoots = roots
	return err
}

// Discard drops the recorded operations and the engine transaction.
func (t *recordedTx) Discard() {
	t.WorldState.Discard()
	t.etx.Discard()
}

// _ is a type assertion
var _ world.Tx = (*recordedTx)(nil)
