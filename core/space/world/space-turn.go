package space_world

import (
	"context"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/world"
	world_block_tx "github.com/s4wave/spacewave/db/world/block/tx"
)

// spaceTurn is one local writer's turn on a Space World. It holds the
// adapter's turn mutex from Begin to Release, and its base is the writer head
// when it began.
type spaceTurn struct {
	// a is the adapter.
	a *Adapter
	// base is the writer head the turn builds on.
	base world.Head
	// after is the pending admission whose candidate base is, or nil when
	// base is the installed head.
	after *spaceAdmission
	// afterHead is this device's LastWrite in the installed head when the
	// turn began, the write base was built after when after is nil.
	afterHead []byte
	// release clears the adapter's turn base and unlocks its turn mutex
	// once.
	release func()
}

// Base returns the writer head when the turn began.
func (t *spaceTurn) Base() world.Head {
	return t.base
}

// Admit registers the candidate, keeps its blocks in the adapter's
// PendingStore, holds its payloads, makes its root the writer head and
// appends its operation to the queue. It returns before the operation is
// queued, with an Admission that waits for the driver to apply it. While
// replay opens it waits for replay until ctx ends, and while replay waits it
// admits nothing and returns replay's wait.
func (t *spaceTurn) Admit(ctx context.Context, candidate world.Candidate) (world.Admission, error) {
	// Refuse a candidate whose blocks are under an earlier key epoch's block
	// key. Its writer runs again on a turn that waits for the new key.
	a := t.a
	if err := a.readKeyEpoch(ctx); err != nil {
		return nil, err
	}
	var due bool
	a.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		due = a.blockKeyDueLocked() || a.worldGen != a.engineGen
	})
	if due {
		return nil, errors.Wrap(world.ErrSuperseded, "the Space replaced its block key")
	}

	// Wrap the transaction batch in the Space operation.
	if len(candidate.Operation) == 0 {
		return nil, errors.New("space world candidate carries no operation")
	}
	tx := &world_block_tx.Tx{}
	if err := tx.UnmarshalVT(candidate.Operation); err != nil {
		return nil, err
	}
	op, err := (&WorldOp{Body: &WorldOp_ApplyTxOp{ApplyTxOp: &ApplyTxOp{Tx: tx}}}).MarshalVT()
	if err != nil {
		return nil, err
	}

	// Read the transaction's payload roots and the handlers that identify
	// them.
	payloads, err := tx.PayloadRefs(ctx, a.lookupOp)
	if err != nil {
		return nil, err
	}
	handlers, err := a.payloadHandlers(ctx, tx)
	if err != nil {
		return nil, err
	}

	// Admit it before keeping its blocks, so a sweep on the driver goroutine
	// finds its root among the pending candidates once the blocks are kept.
	adm := a.newAdmission(candidate, op, payloads, handlers)
	adm.after, adm.afterHead = t.after, t.afterHead
	if err := a.admitWrite(ctx, adm); err != nil {
		return nil, err
	}

	// Keep its blocks and hold what the queued operation needs durably
	// before queueing it: its payloads, which include every object root its
	// apply set (Tx.PayloadRefs). The hold stores each kept page a root
	// reaches, nested refs included, in one transaction with the root's
	// move, so an appended operation never references a block the store may
	// drop. A crash after the hold and before the append leaves only the
	// hold, which the next resetPayloads drops.
	if err := a.keepAdmitted(ctx, adm); err != nil {
		a.fail(adm, err)
		return nil, err
	}
	a.queue.push(adm)
	return adm, nil
}

// Release unlocks the turn, so the next writer begins on this turn's
// candidate.
func (t *spaceTurn) Release() {
	t.release()
}

// WaitBase waits until replay decides the pending admission the base is the
// candidate of. It returns Accepted at once when the base is the installed
// head, and otherwise only when that candidate itself became a head.
func (t *spaceTurn) WaitBase(ctx context.Context) (world.Decision, error) {
	if t.after == nil {
		return world.Accepted, nil
	}
	return t.after.WaitBase(ctx)
}

// _ is a type assertion
var _ world.Turn = (*spaceTurn)(nil)
