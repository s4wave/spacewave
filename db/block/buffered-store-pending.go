package block

import "context"

// PendingBatch is an immutable borrow of buffered entries. Complete must be
// called exactly once after the publisher is finished, even on admission failure.
// Entries remain readable through the BufferedStore until successful completion.
// The zero PendingBatch borrows nothing.
type PendingBatch struct {
	// Entries are the borrowed batch entries.
	Entries []*PutBatchEntry
	// Drained reports that the store wrote a block to its inner store before
	// the borrow, as a capacity drain of a write too large for the buffer
	// does. Such a block is not among Entries: only the inner store holds it.
	Drained bool
	// complete resolves the borrow with the publication result.
	complete func(error)
	// completed records that Complete already ran.
	// Further calls are no-ops.
	completed bool
}

// Complete resolves the borrow exactly once with the publication result.
func (b *PendingBatch) Complete(err error) {
	if b.complete != nil {
		b.complete(err)
	}
}

// TakePending borrows all currently queued entries without writing or forgetting
// them. Further writes can prepare the next publication while this borrow is in
// flight. Both queued and borrowed content count against the existing bounds.
func (s *BufferedStore) TakePending(ctx context.Context) (*PendingBatch, error) {
	// Serialize the publication borrow with buffered drains.
	release, err := s.drainMu.Lock(ctx)
	if err != nil {
		return nil, err
	}
	defer release()

	// A publication completes without a context to pin with, so write pinned
	// roots through the drain first.
	var pinned bool
	s.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		pinned = len(s.pins) != 0
	})
	if pinned {
		if err := s.drainQueue(ctx); err != nil {
			return nil, err
		}
	}

	// Borrow all queued entries under the store state lock, and note whether
	// a drain, which drainMu has finished, wrote any block before them.
	var batch *drainBatch
	var drained bool
	s.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		if err = ctx.Err(); err != nil {
			return
		}
		if err = s.drainErr; err != nil {
			return
		}
		batch = s.takeDrainBatchLocked(0)
		drained = s.wrote
	})
	if err != nil {
		return nil, err
	}

	// Expose borrowed entries with their publication completion callback.
	out := &PendingBatch{Drained: drained}
	if batch != nil {
		out.Entries = batch.entries
		out.complete = func(err error) {
			s.bcast.HoldLock(func(broadcastFn func(), _ func() <-chan struct{}) {
				if out.completed {
					return
				}
				out.completed = true
				s.completeBatchLocked(batch, err, false)
				broadcastFn()
			})
		}
	}
	return out, nil
}

// CopyPendingTo gives dst every block the store holds unwritten and leaves
// the store as it was, so each store publishes the blocks on its own and
// dropping one takes nothing from the other. The copies share the block
// content, which is immutable once queued, and dst queues them in the order
// the store would write them. It fails with ErrBufferedStoreFull when dst
// has no room for them, as a dst with tighter bounds than the store may.
func (s *BufferedStore) CopyPendingTo(ctx context.Context, dst *BufferedStore) error {
	// Read the unwritten blocks by value under the store's state lock: the
	// borrowed ones, which a publisher took first, then the queued ones in order.
	type copied struct {
		key     string
		pending pendingBlock
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	var blocks []copied
	var err error
	s.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		// A store whose drain failed has lost track of its blocks.
		if err = s.drainErr; err != nil {
			return
		}

		// Take private copies of the borrowed blocks, then the queued ones.
		blocks = make([]copied, 0, len(s.pending))
		for key, pending := range s.pending {
			if pending.borrowed {
				p := *pending
				p.queued, p.borrowed, p.superseded = false, false, false
				blocks = append(blocks, copied{key: key, pending: p})
			}
		}
		for _, key := range s.queue {
			if pending := s.pending[key]; pending != nil && pending.queued && !pending.borrowed {
				p := *pending
				p.queued, p.borrowed, p.superseded = false, false, false
				blocks = append(blocks, copied{key: key, pending: p})
			}
		}
	})
	if err != nil {
		return err
	}

	// Queue a private record of each block in dst, which keeps a record it
	// already holds.
	dst.bcast.HoldLock(func(broadcastFn func(), _ func() <-chan struct{}) {
		if err = dst.drainErr; err != nil {
			return
		}
		for _, blk := range blocks {
			if dst.pending[blk.key] != nil {
				continue
			}
			pending := blk.pending
			if err = dst.putPendingLocked(broadcastFn, blk.key, &pending); err != nil {
				return
			}
		}
	})
	return err
}
