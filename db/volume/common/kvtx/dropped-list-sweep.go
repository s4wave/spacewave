package kvtx

import (
	"bytes"
	"context"
	"sync"
	"sync/atomic"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	block_gc "github.com/s4wave/spacewave/db/block/gc"
)

// droppedListSweep is the background deletion of the child lists and the
// records derived from them on a Volume that dropped its lists, which its
// owner turns on and off while the Volume runs. Nothing records it on disk:
// an open starts with it off at the first kind. Its cursor resumes a sweep
// turned off and on again after the last key it deleted, so it never scans
// the keys it deleted, which a store that keeps deletes as tombstones would
// cross one by one. Once it finishes, turning it on does nothing: a dropped
// Volume lands listless and writes none of the kinds again.
type droppedListSweep struct {
	// mtx guards the fields below against SetDroppedListSweep and Close.
	mtx sync.Mutex
	// cancel stops the running sweep, nil when none runs.
	cancel context.CancelFunc
	// done closes when the running sweep has stopped.
	done chan struct{}
	// closed records that Close stopped the sweep for good.
	closed bool
	// kind is the index in block_gc.DroppedListKinds of the kind the sweep
	// deletes next. The running sweep owns it and after.
	kind int
	// after is the last key the sweep deleted in that kind, nil at its start.
	after []byte
	// deleted counts the records deleted since the Volume opened.
	deleted atomic.Uint64
	// finished records that the sweep reached the end of every kind.
	finished atomic.Bool
}

// errListsKept stops the dropped list sweep on a Volume whose state no longer
// records ListsDropped.
var errListsKept = errors.New("dropped list sweep: the volume keeps its child lists again")

// SetDroppedListSweep turns the deletion of the Volume's child lists, counts,
// free queue and up and down logs (block_gc.DroppedListKinds) on or off while
// the Volume runs. On, a background sweep deletes obsoleteSweepKeys records per
// upkeep transaction, letting waiting writers in between, until none remain.
// Off, it stops the sweep and waits for its current transaction. Either is a
// no-op when the sweep is already in that state. It refuses a Volume that has
// not dropped its lists, that opened read-only, or that is closing.
//
// Invariant: the sweep deletes only records of block_gc.DroppedListKinds,
// and only in a transaction that reads ListsDropped set in the state.
// ListsDropped is sticky, the Volume then frees nothing and refuses adoption,
// and the local provider keeps every block of such a Volume, so no reader ends
// a block's life on a missing list, and none hides a block: Hidden reads counts
// only while Open, and a dropped Open Volume has nothing parked. Each list is
// one key, so a reader sees a block's whole list or none. It deletes no block,
// root, proof, lease or state record, and it never shrinks the file: freed
// pages hold later writes.
//
// What the sweep gives up: a block landed before the drop then reads with its
// refs unknown, as every block landed after it already does. So:
//   - A root move on the Volume itself onto such a block whose bytes were
//     evicted is refused, as for a listless block. The local provider's
//     BlockStore.SetRoots first brings the block back from the backend.
//   - A lease renewal after a lapsed lease was released loses the stage of
//     such a root.
//   - A backup, a writeback Copy or a storage move into the Volume cannot
//     walk below such a block without decoding it.
//
// Cost while on: per transaction, one state read, one prefix scan of up to
// obsoleteSweepKeys keys and that many deletes, holding the writer only for
// the warmed deletes. Off, nothing.
func (v *Volume) SetDroppedListSweep(on bool) error {
	// Reap a sweep that stopped on its own, finished or failed, and stop a
	// running one when turned off.
	s := &v.dropSweep
	s.mtx.Lock()
	defer s.mtx.Unlock()
	if !on || !s.runningLocked() {
		s.stopLocked()
	}
	if !on {
		return nil
	}

	// Start the sweep on a dropped, writable, open Volume, unless it runs or
	// finished.
	switch {
	case s.closed:
		return errors.New("dropped list sweep: volume closed")
	case v.readOnly:
		return errors.New("dropped list sweep: volume is read-only")
	case !v.listsDropped:
		return errors.New("dropped list sweep: volume keeps its child lists")
	case s.cancel != nil || s.finished.Load():
		return nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.cancel, s.done = cancel, make(chan struct{})
	go v.runDroppedListSweep(ctx, s.done)
	return nil
}

// DroppedListSweepStatus reports whether the dropped list sweep is running,
// how many records it deleted since the Volume opened, and whether it reached
// the end of every kind.
func (v *Volume) DroppedListSweepStatus() (running bool, deleted uint64, finished bool) {
	// Read the running state under the lock and the counters without it.
	s := &v.dropSweep
	s.mtx.Lock()
	running = s.runningLocked()
	s.mtx.Unlock()
	return running, s.deleted.Load(), s.finished.Load()
}

// runningLocked reports whether a started sweep has not stopped. Holds mtx.
func (s *droppedListSweep) runningLocked() bool {
	if s.done == nil {
		return false
	}
	select {
	case <-s.done:
		return false
	default:
		return true
	}
}

// stopLocked stops the started sweep, if any, and waits for it. Holds mtx.
func (s *droppedListSweep) stopLocked() {
	if s.cancel == nil {
		return
	}
	s.cancel()
	<-s.done
	s.cancel, s.done = nil, nil
}

// closeDroppedListSweep stops the sweep for good, before Close closes the
// store.
func (v *Volume) closeDroppedListSweep() {
	// Refuse later starts, then stop the sweep.
	s := &v.dropSweep
	s.mtx.Lock()
	defer s.mtx.Unlock()
	s.closed = true
	s.stopLocked()
}

// runDroppedListSweep deletes every record of block_gc.DroppedListKinds as
// background work, kind by kind from the cursor, obsoleteSweepKeys per upkeep
// transaction run as withDirectUpkeep describes, and closes done when it
// stops. A rerun of a batch starts from the key the last committed batch
// reached, so it skips no key. A failure stops the sweep and leaves the rest
// for the next time it is turned on.
func (v *Volume) runDroppedListSweep(ctx context.Context, done chan struct{}) {
	// Run as background work until the kinds end or the sweep stops.
	defer close(done)
	s := &v.dropSweep
	ctx = block.WithBackground(ctx)
	for s.kind < len(block_gc.DroppedListKinds) {
		// Delete the next batch of the kind, after the cursor.
		prefix := append(bytes.Clone(livenessPrefix), block_gc.DroppedListKinds[s.kind])
		var n int
		var last []byte
		err := v.withDirectUpkeep(ctx, func(p *physicalTx) error {
			// Delete through a view of the transaction that records its
			// writes, so the transaction commits them.
			vtx, err := p.store.NewTransaction(ctx, true)
			if err != nil {
				return err
			}

			// Delete only while the state records the drop, so a recount
			// that rebuilds the lists and clears it stops the sweep.
			state, err := p.rec.GetState(ctx)
			if err != nil {
				return err
			}
			if !state.GetListsDropped() {
				return errListsKept
			}
			n, last, err = deletePrefixBatch(ctx, vtx, prefix, s.after, obsoleteSweepKeys)
			return err
		})
		if err != nil {
			if ctx.Err() == nil && v.le != nil {
				v.le.WithError(err).Warn("deleting dropped child lists failed; turning the sweep on again resumes")
			}
			return
		}

		// Advance the cursor past the committed batch, or to the next kind,
		// then stop if the sweep was turned off.
		s.deleted.Add(uint64(n)) // #nosec G115 -- counts are not negative.
		if n < obsoleteSweepKeys {
			s.kind, s.after = s.kind+1, nil
		} else {
			s.after = last
		}
		if ctx.Err() != nil {
			return
		}
	}

	// Record and log the finish.
	s.finished.Store(true)
	if v.le != nil {
		v.le.WithField("deleted", s.deleted.Load()).Info("deleted the dropped child lists")
	}
}
