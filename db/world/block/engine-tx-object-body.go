package world_block

import (
	"context"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
)

// GetObjectBodiesBatchPage reads one page of object bodies and the seqno in
// one transaction.
func (e *EngineTx) GetObjectBodiesBatchPage(
	ctx context.Context,
	keys []string,
	byteBudget int,
) (bodies []*world.ObjectBody, consumed uint32, seqno uint64, err error) {
	err = e.performOp(ctx, func(tx *Tx) error {
		bodies, consumed, seqno, err = tx.GetObjectBodiesBatchPage(ctx, keys, byteBudget)
		return err
	})
	return bodies, consumed, seqno, err
}

// GetObjectBodiesBatchPageConditional reads one conditional page of object
// bodies and the seqno in one transaction.
func (e *EngineTx) GetObjectBodiesBatchPageConditional(
	ctx context.Context,
	keys []string,
	known []world.ObjectBodyVersion,
	byteBudget int,
) (bodies []*world.ObjectBody, consumed uint32, seqno uint64, err error) {
	err = e.performOp(ctx, func(tx *Tx) error {
		bodies, consumed, seqno, err = tx.GetObjectBodiesBatchPageConditional(ctx, keys, known, byteBudget)
		return err
	})
	return bodies, consumed, seqno, err
}

// DecodeObjectBodies decodes object bodies in one transaction.
func (e *EngineTx) DecodeObjectBodies(
	ctx context.Context,
	keys []string,
	ctor func() block.Block,
) (bodies []*world.ObjectBody, ok bool, err error) {
	err = e.performOp(ctx, func(tx *Tx) error {
		bodies, ok, err = tx.DecodeObjectBodies(ctx, keys, ctor)
		return err
	})
	return bodies, ok, err
}
