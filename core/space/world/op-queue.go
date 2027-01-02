package space_world

import (
	"context"
	"slices"

	"github.com/aperturerobotics/util/broadcast"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/db/world"
)

// opQueue queues the admitted operations on the SharedObject one at a time,
// in admission order, so each operation enters the author's chain after the
// one whose World it was built on.
type opQueue struct {
	// so is the SharedObject.
	so sobject.SharedObject
	// groups is so when the queue writes waiting operations together, or nil.
	groups sobject.GroupOperationQueuer

	// bcast guards waiting and wakes the queue goroutine.
	bcast broadcast.Broadcast
	// waiting are the admissions not yet passed to QueueOperation, in
	// admission order. Guarded by bcast.
	waiting []*spaceAdmission
	// stopped is why the queue passes nothing more to QueueOperation, or
	// nil. Guarded by bcast.
	stopped error
}

// stop ends each admission the queue takes from now on with err, without
// passing it to QueueOperation. The first error stays.
func (q *opQueue) stop(err error) {
	q.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		if q.stopped == nil {
			q.stopped = err
			broadcast()
		}
	})
}

// push appends adm to the queue.
func (q *opQueue) push(adm *spaceAdmission) {
	q.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		q.waiting = append(q.waiting, adm)
		broadcast()
	})
}

// drain takes every waiting admission out of the queue and returns them.
func (q *opQueue) drain() []*spaceAdmission {
	var waiting []*spaceAdmission
	q.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		waiting, q.waiting = q.waiting, nil
	})
	return waiting
}

// remove takes adm out of the queue when QueueOperation has not taken it, and
// reports whether it did.
func (q *opQueue) remove(adm *spaceAdmission) bool {
	var removed bool
	q.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		if i := slices.Index(q.waiting, adm); i >= 0 {
			q.waiting = slices.Delete(q.waiting, i, i+1)
			removed = true
		}
	})
	return removed
}

// execute passes each waiting admission's operation to QueueOperation until
// ctx ends, then calls queued with the admission, the operation's position,
// and the error. The driver decides the admission of an operation with data
// once the driver applies the operation. With groups set it writes them
// together, as executeGroups describes.
func (q *opQueue) execute(ctx context.Context, queued func(*spaceAdmission, *sobject.SOOperationPosition, error)) error {
	if q.groups != nil {
		return q.executeGroups(ctx, queued)
	}
	for {
		// Take the oldest waiting admission, waiting for one.
		var adm *spaceAdmission
		var stopped error
		err := q.bcast.Wait(ctx, func(_ func(), _ func() <-chan struct{}) (bool, error) {
			// Dequeue the oldest waiting admission and clear its slot for GC.
			if len(q.waiting) == 0 {
				return false, nil
			}
			adm, stopped = q.waiting[0], q.stopped
			q.waiting[0] = nil
			q.waiting = q.waiting[1:]
			if len(q.waiting) == 0 {
				q.waiting = nil
			}
			return true, nil
		})
		if err != nil {
			return context.Canceled
		}

		// End it unsent once the queue stopped.
		if stopped != nil {
			queued(adm, nil, stopped)
			continue
		}

		// Land its queued root moves, then queue it with a receipt, except in
		// legacy mode or for an acknowledgment.
		if err := adm.a.landQueued(ctx, adm); err != nil {
			if ctx.Err() != nil {
				return context.Canceled
			}
			queued(adm, nil, err)
			continue
		}
		pos, err := q.queueOperation(ctx, adm)
		if err != nil && ctx.Err() != nil {
			return context.Canceled
		}
		queued(adm, pos, err)
	}
}

// queueOperation requires a signer that publishes identity before a WorldOp
// enters replay. An acknowledgment has no WorldOp for replay to attribute.
func (q *opQueue) queueOperation(ctx context.Context, adm *spaceAdmission) (*sobject.SOOperationPosition, error) {
	// Keep the original queue path for acknowledgments (which carry no WorldOp).
	if adm.op == nil {
		_, pos, err := q.so.QueueOperation(ctx, adm.op)
		return pos, err
	}

	// Reject before queueing if the provider cannot publish early identity.
	so, ok := q.so.(sobject.SignedOperationQueuer)
	if !ok {
		return nil, errors.New("shared object does not publish signed operation receipts")
	}
	op, err := adm.a.encodeQueued(adm)
	if err != nil {
		return nil, err
	}
	if !adm.a.registerSent(adm) {
		return nil, world.ErrEngineRetired
	}
	_, pos, err := so.QueueOperationWithReceipt(ctx, op, &adm.receipt)
	adm.a.sentReturned(adm, err)
	return pos, err
}

// encodeQueued returns adm's operation as the queue signs it, with the fields
// that depend on what the queue signed before it. The queue goroutine calls it
// once.
func (a *Adapter) encodeQueued(adm *spaceAdmission) ([]byte, error) {
	op, err := a.expectWrite(adm)
	if err != nil {
		return nil, err
	}
	return a.holdBlockKeys(adm, op)
}

// maxOperationGroup bounds the operations of one state write, so one write's
// size and its waiters' latency stay bounded.
const maxOperationGroup = 64

// executeGroups is execute writing every waiting admission, up to
// maxOperationGroup, with one state write. A lone admission is written at once:
// a group forms only from what arrives during the write before it.
//
// The group's root moves land first, so the state names only held blocks. An
// admission whose moves were dropped, or whose operation cannot be signed,
// fails without the others, and one built on it then fails with
// errBaseUnsigned, as does one built on a write an earlier group failed. The
// rest share the write's result. OperationGroup.tla models it.
func (q *opQueue) executeGroups(ctx context.Context, queued func(*spaceAdmission, *sobject.SOOperationPosition, error)) error {
	for {
		// Take the oldest waiting admissions, waiting for one.
		var group []*spaceAdmission
		var stopped error
		err := q.bcast.Wait(ctx, func(_ func(), _ func() <-chan struct{}) (bool, error) {
			// Dequeue up to maxOperationGroup waiting admissions and clear slots for GC.
			n := min(len(q.waiting), maxOperationGroup)
			group, stopped = slices.Clone(q.waiting[:n]), q.stopped
			clear(q.waiting[:n])
			q.waiting = q.waiting[n:]
			if len(q.waiting) == 0 {
				q.waiting = nil
			}
			return n != 0, nil
		})
		if err != nil {
			return context.Canceled
		}

		// End it unsent once the queue stopped.
		if stopped != nil {
			for _, adm := range group {
				queued(adm, nil, stopped)
			}
			continue
		}

		// Land the group's root moves. The landing of the newest admission
		// that queued one covers the rest, which then only report whether a
		// drop failed them. An operation such as an acknowledgment queues none.
		for _, adm := range slices.Backward(group) {
			if adm.a.deferMoves && adm.a.moves.queued(&adm.moves) {
				_ = adm.a.landQueued(ctx, adm)
				break
			}
		}
		sent := group[:0]
		ops := make([]*sobject.GroupedOperation, 0, len(group))
		for _, adm := range group {
			err := adm.a.landQueued(ctx, adm)
			if err == nil {
				adm.grouped = adm.groupedOperation()
				sent, ops = append(sent, adm), append(ops, adm.grouped)
				continue
			}
			if ctx.Err() != nil {
				return context.Canceled
			}
			queued(adm, nil, err)
		}
		if len(ops) == 0 {
			continue
		}

		// Write the group, then report each result in admission order. Once
		// ctx ended, only a stored operation has a result to report.
		q.groups.QueueOperations(ctx, ops)
		var canceled bool
		for i, adm := range sent {
			adm.a.sentReturned(adm, ops[i].Err)
			if ops[i].Err != nil && ctx.Err() != nil {
				canceled = true
				continue
			}
			queued(adm, ops[i].Position, ops[i].Err)
		}
		if canceled {
			return context.Canceled
		}
	}
}

// groupedOperation returns the operation s adds to a group, as queueOperation
// queues it: with a receipt, unless it is an acknowledgment.
func (s *spaceAdmission) groupedOperation() *sobject.GroupedOperation {
	if s.op == nil {
		return &sobject.GroupedOperation{Encode: func() ([]byte, error) { return nil, nil }}
	}
	return &sobject.GroupedOperation{
		Receipt: &s.receipt,
		Encode: func() ([]byte, error) {
			op, err := s.a.encodeQueued(s)
			if err == nil && !s.a.registerSent(s) {
				err = world.ErrEngineRetired
			}
			return op, err
		},
	}
}
