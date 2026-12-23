package space_world

import (
	"context"
	"os"
	"slices"

	"github.com/aperturerobotics/util/broadcast"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/sobject"
)

// opQueue queues the admitted operations on the SharedObject one at a time,
// in admission order, so each operation enters the author's chain after the
// one whose World it was built on.
type opQueue struct {
	// so is the SharedObject.
	so sobject.SharedObject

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

// GroupCommitEnv set to "on" writes the operations that wait while a state
// write runs with one state write, on a SharedObject that can. Any other value
// writes each with its own.
const GroupCommitEnv = "SPACEWAVE_WORLD_GROUP_COMMIT"

// maxOperationGroup bounds the operations of one state write, so one write's
// size and its waiters' latency stay bounded.
const maxOperationGroup = 64

// executeGroups is execute writing every waiting admission, up to
// maxOperationGroup, with one state write of so. A lone admission is written at
// once: a group forms only from what arrives during the write before it.
func (q *opQueue) executeGroups(ctx context.Context, so sobject.GroupOperationQueuer, queued func(*spaceAdmission, *sobject.SOOperationPosition, error)) error {
	for {
		// Take the oldest waiting admissions, waiting for one.
		var group []*spaceAdmission
		var stopped error
		err := q.bcast.Wait(ctx, func(_ func(), _ func() <-chan struct{}) (bool, error) {
			// Leave the queue alone until an admission waits.
			if len(q.waiting) == 0 {
				return false, nil
			}

			// Take at most one group.
			n := min(len(q.waiting), maxOperationGroup)
			group, stopped = slices.Clone(q.waiting[:n]), q.stopped
			q.waiting = q.waiting[n:]
			return true, nil
		})
		if err != nil {
			return context.Canceled
		}

		// Land each admission's root moves. The first lands its own and
		// leaves the rest, so start from the newest, whose landing covers all.
		newest := group[len(group)-1]
		if stopped == nil {
			_ = newest.a.landQueued(ctx, newest)
		}
		sent := make([]*spaceAdmission, 0, len(group))
		ops := make([]*sobject.GroupedOperation, 0, len(group))
		for _, adm := range group {
			err := stopped
			if err == nil {
				err = adm.a.landQueued(ctx, adm)
			}
			if ctx.Err() != nil {
				return context.Canceled
			}
			if err != nil {
				queued(adm, nil, err)
				continue
			}
			op := &sobject.GroupedOperation{Encode: func() ([]byte, error) { return nil, nil }}
			if adm.op != nil {
				op.Encode = func() ([]byte, error) {
					data, err := adm.a.expectWrite(adm)
					if err == nil {
						adm.a.registerSent(adm)
					}
					return data, err
				}
				op.Receipt = &adm.receipt
			}
			sent, ops = append(sent, adm), append(ops, op)
		}
		if len(ops) == 0 {
			continue
		}

		// Write the group and report each result in admission order.
		so.QueueOperations(ctx, ops)
		for i, adm := range sent {
			if adm.op != nil {
				adm.a.sentReturned(adm, ops[i].Err)
			}
		}
		if ctx.Err() != nil && slices.ContainsFunc(ops, func(op *sobject.GroupedOperation) bool { return op.Err != nil }) {
			return context.Canceled
		}
		for i, adm := range sent {
			queued(adm, ops[i].Position, ops[i].Err)
		}
	}
}

// execute passes each waiting admission's operation to QueueOperation until
// ctx ends, then calls queued with the admission, the operation's position,
// and the error. The driver decides the admission of an operation with data
// once the driver applies the operation.
func (q *opQueue) execute(ctx context.Context, queued func(*spaceAdmission, *sobject.SOOperationPosition, error)) error {
	if so, ok := q.so.(sobject.GroupOperationQueuer); ok && os.Getenv(GroupCommitEnv) == "on" {
		return q.executeGroups(ctx, so, queued)
	}
	for {
		// Take the oldest waiting admission, waiting for one.
		var adm *spaceAdmission
		var stopped error
		err := q.bcast.Wait(ctx, func(_ func(), _ func() <-chan struct{}) (bool, error) {
			if len(q.waiting) == 0 {
				return false, nil
			}
			adm, q.waiting, stopped = q.waiting[0], q.waiting[1:], q.stopped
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
	op, err := adm.a.expectWrite(adm)
	if err != nil {
		return nil, err
	}
	adm.a.registerSent(adm)
	_, pos, err := so.QueueOperationWithReceipt(ctx, op, &adm.receipt)
	adm.a.sentReturned(adm, err)
	return pos, err
}
