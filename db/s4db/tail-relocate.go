package s4db

import (
	"context"
	"slices"
)

// tailLogHeadroom is the extra free chunks required strictly below the tail
// chunk when relocating a tail manifest, run, or log chunk so that kindReserve
// and the subsequent publishing record (kindMerge or kindFlush) can replenish
// a consumed standby and roll a full log chunk without extending the file.
// Worst-case log/standby allocation across both records is 2 chunks; 3 leaves
// one chunk of margin.
const tailLogHeadroom = 3

// tailRelocatable reports whether a manifest or log chunk holds the file's
// last chunk while enough free space sits strictly below it to relocate that
// chunk and let shrinkEnd truncate the file. allowEarlyFlush permits retiring
// a historical tail log chunk by flushing an under-budget memtable.
func (st *state) tailRelocatable(allowEarlyFlush bool) bool {
	// Skip initial chunks and files with no free space to move into.
	t := st.m.table
	end := t.end()
	if end <= firstChunk+3 || t.count(chunkFree) == 0 {
		return false
	}

	// Check whether the tail chunk kind can be relocated below itself.
	top := end - 1
	switch t.get(top).kind {
	case chunkManifest:
		mneed := st.manifestNeed()
		return t.hasFreeRunBelow(mneed, top) && t.countFreeBelow(mneed+tailLogHeadroom, top) >= mneed+tailLogHeadroom
	case chunkLog:
		return st.logTailRelocatable(top, allowEarlyFlush)
	default:
		return false
	}
}

// inActiveLog reports whether chunk c belongs to the active log extent
// containing st.pos through st.end.
func (st *state) inActiveLog(c uint64) bool {
	return c >= chunkOf(st.pos) && chunkStart(c) < st.end
}

// logRetireNeeds returns the scattered run chunks and contiguous manifest
// chunks a flush or empty-log retirement requires to release historical log
// chunks.
func (st *state) logRetireNeeds() (runNeed, mneed uint64) {
	mneed = st.manifestNeed()
	if !st.hasUnflushed() {
		return 0, mneed
	}
	return chunksFor(uint64(st.mem.bytes)) + 1, mneed // #nosec G115 -- bytes are not negative.
}

// logTailRelocatable reports whether log chunk top can move off the file's
// tail and be retired using free chunks strictly below top.
func (st *state) logTailRelocatable(top uint64, allowEarlyFlush bool) bool {
	// Size the run and manifest reservations needed once top is historical.
	t := st.m.table
	runNeed, mneed := st.logRetireNeeds()

	// Check the extra chunks needed to roll active or standby pointers off top
	// before retiring it, and reject untracked log chunks.
	var rollChunks uint64
	switch {
	case top == st.spare:
		rollChunks = 2
	case st.inActiveLog(top):
		rollChunks = 2
		if st.spare != 0 && st.spare < top {
			rollChunks = 1
		}
	default:
		if !slices.Contains(st.logChunks, top) {
			return false
		}
		if st.hasUnflushed() && !allowEarlyFlush {
			return false
		}
	}
	total := rollChunks + runNeed + mneed + tailLogHeadroom
	return t.hasFreeRunBelow(rollChunks+mneed, top) && t.countFreeBelow(total, top) >= total
}

// relocateTailStep moves a manifest or log chunk off the file's tail so
// shrinkEnd (and topRun/topVictim beneath it) can reclaim free space below.
// It reports whether it made forward progress. Only the scheduler's loop runs
// it.
func (s *scheduler) relocateTailStep(ctx context.Context, allowEarlyFlush bool) (bool, error) {
	// Re-check that the file has free space below its tail chunk.
	st := s.db.cur.Load()
	end := st.tableEnd()
	if end <= firstChunk+3 || st.m.table.count(chunkFree) == 0 {
		return false, nil
	}

	// Dispatch by the tail chunk's kind.
	top := end - 1
	switch st.chunk(top).kind {
	case chunkManifest:
		return s.relocateManifestStep(ctx, top)
	case chunkLog:
		return s.relocateLogStep(ctx, top, allowEarlyFlush)
	default:
		return false, nil
	}
}

// relocateManifestStep republishes the current manifest into lower free chunks
// via an empty kindMerge record so the tail manifest chunks become pending and
// can be freed and truncated.
func (s *scheduler) relocateManifestStep(ctx context.Context, top uint64) (bool, error) {
	// Atomically verify space below top and reserve replacement manifest chunks.
	db := s.db
	st, stripe := db.acquire()
	mneed := st.manifestNeed()
	db.release(st, stripe)
	mchunks, ok, err := db.w.reserveBelow(ctx, mneed, top, tailLogHeadroom, chunkManifest)
	if err != nil || !ok {
		return false, err
	}

	// Finish publication or abandonment even if Close cancelled ctx, so no
	// reservation outlives a clean close.
	ctx = context.WithoutCancel(ctx)
	if err := db.flush.syncThrough(ctx, db.cur.Load().seq); err != nil {
		return false, s.abandon(ctx, mchunks, err)
	}

	// Append the empty merge record pointing at the lower manifest chunks.
	next, moved, err := s.appendManifestRelocate(ctx, top, mchunks)
	if err != nil {
		return false, s.abandon(ctx, mchunks, err)
	}
	if !moved {
		return false, s.abandon(ctx, mchunks, nil)
	}

	// Publish the manifest and superblock, then free and truncate the tail.
	if err := db.publishManifest(next, mchunks); err != nil {
		return true, err
	}
	return true, s.releaseStep(ctx)
}

// appendManifestRelocate appends an empty kindMerge record installing mchunks
// if top still holds chunkManifest at the file's tail.
func (s *scheduler) appendManifestRelocate(ctx context.Context, top uint64, mchunks []uint64) (*state, bool, error) {
	var next *state
	var moved bool
	err := s.db.w.locked(ctx, func() error {
		// Re-check the tail under writer exclusion before appending.
		cur := s.db.cur.Load()
		if cur.tableEnd() != top+1 || cur.chunk(top).kind != chunkManifest {
			return nil
		}
		var err error
		next, err = s.db.w.appendRecord(ctx, &record{kind: kindMerge, mchunks: mchunks})
		moved = err == nil
		return err
	})
	return next, moved, err
}

// relocateLogStep moves a log chunk off top by rolling active/standby pointers
// below top via kindLink, or flushing to retire historical log chunks.
func (s *scheduler) relocateLogStep(ctx context.Context, top uint64, allowEarlyFlush bool) (bool, error) {
	// Roll active or standby log chunks off top first.
	st := s.db.cur.Load()
	if st.tableEnd() != top+1 || st.chunk(top).kind != chunkLog {
		return false, nil
	}
	if st.inActiveLog(top) || top == st.spare {
		return s.rollLogOffTail(ctx, top)
	}

	// Historical log chunks before the active extent retire on a flush. When
	// the memtable holds changes, flush strictly below top.
	if !st.logTailRelocatable(top, allowEarlyFlush) {
		return false, nil
	}
	if st.hasUnflushed() {
		return s.flushStepBelow(ctx, top)
	}
	return s.retireEmptyLogTail(ctx, top)
}

// rollLogOffTail appends one kindLink record to move the active or standby log
// pointer off chunk top using free chunks strictly below top.
func (s *scheduler) rollLogOffTail(ctx context.Context, top uint64) (bool, error) {
	db := s.db
	var moved bool
	err := db.w.locked(ctx, func() error {
		// Re-verify the tail chunk and free-space budget under writer lock.
		base := db.cur.Load()
		if base.tableEnd() != top+1 || base.chunk(top).kind != chunkLog || !base.logTailRelocatable(top, true) {
			return nil
		}
		if !base.inActiveLog(top) && top != base.spare {
			return nil
		}

		// Choose the link target strictly below top when rolling off the
		// active extent, or consume a tail standby so the next pass moves
		// the active extent off top into a low standby.
		next := base.derive()
		first, spare, err := s.pickTailLogTarget(base, next, top)
		if err != nil {
			return err
		}

		// Encode and write the standalone kindLink record.
		durable, _ := db.flush.marks()
		l := &record{kind: kindLink, next: first, span: 1}
		l.follow(base, nil, db.id, durable, spare)
		link := l.encode(base.crc)
		if err := db.w.writeAt(link, base.pos, true); err != nil {
			return err
		}
		db.written.Add(int64(len(link)))

		// Apply and publish the new log pointer state.
		next.apply(l, db.budget)
		if err := db.publish(ctx, next); err != nil {
			return err
		}
		moved = true
		return nil
	})
	return moved, err
}

// pickTailLogTarget selects the next log chunk and standby chunk for
// rollLogOffTail, backing any newly allocated chunk before linking to it.
func (s *scheduler) pickTailLogTarget(base, next *state, top uint64) (first, spare uint64, err error) {
	// Consume a low standby when available, allocate below top when rolling
	// off an active tail extent, or consume a tail standby first.
	switch {
	case base.spare != 0 && base.spare < top:
		first, spare = base.spare, 0
	case base.inActiveLog(top):
		first, spare = next.allocLog(1), base.spare
		if err = s.db.w.backLog(first, 1); err != nil {
			return 0, 0, err
		}
	default:
		first, spare = base.spare, 0
	}

	// Replenish the standby strictly below top before writing the link.
	spare, err = s.db.w.keepSpare(next, &record{kind: kindLink}, spare)
	return first, spare, err
}

// retireEmptyLogTail advances the replay point past historical log chunk top
// when the memtable is empty by writing a runless kindFlush record and
// republishing the manifest into lower chunks.
func (s *scheduler) retireEmptyLogTail(ctx context.Context, top uint64) (bool, error) {
	// Atomically verify space below top and reserve replacement manifest chunks.
	db := s.db
	st, stripe := db.acquire()
	mneed := st.manifestNeed()
	canRetire := st.tableEnd() == top+1 && st.chunk(top).kind == chunkLog &&
		!st.hasUnflushed() && !st.inActiveLog(top) && top != st.spare &&
		slices.Contains(st.logChunks, top)
	db.release(st, stripe)
	if !canRetire {
		return false, nil
	}
	mchunks, ok, err := db.w.reserveBelow(ctx, mneed, top, tailLogHeadroom, chunkLog)
	if err != nil || !ok {
		return false, err
	}

	// Finish publication or abandonment even if Close cancelled ctx.
	ctx = context.WithoutCancel(ctx)
	if err := db.flush.syncThrough(ctx, db.cur.Load().seq); err != nil {
		return false, s.abandon(ctx, mchunks, err)
	}

	// Append the runless flush record retiring log chunks before the active one.
	next, moved, err := s.appendEmptyLogFlush(ctx, top, mchunks)
	if err != nil {
		return false, s.abandon(ctx, mchunks, err)
	}
	if !moved {
		return false, s.abandon(ctx, mchunks, nil)
	}

	// Publish the manifest and superblock, then free and truncate the tail.
	if err := db.publishManifest(next, mchunks); err != nil {
		return true, err
	}
	return true, s.releaseStep(ctx)
}

// appendEmptyLogFlush appends a runless kindFlush record advancing replay past
// historical log chunk top if top still qualifies under writer exclusion.
func (s *scheduler) appendEmptyLogFlush(ctx context.Context, top uint64, mchunks []uint64) (*state, bool, error) {
	var next *state
	var moved bool
	err := s.db.w.locked(ctx, func() error {
		// Re-check that top is still a tracked historical log chunk and no
		// foreground write dirtied the memtable.
		cur := s.db.cur.Load()
		if cur.tableEnd() != top+1 || cur.chunk(top).kind != chunkLog || cur.hasUnflushed() ||
			cur.inActiveLog(top) || top == cur.spare || !slices.Contains(cur.logChunks, top) {
			return nil
		}
		var err error
		next, err = s.db.w.appendRecord(ctx, &record{kind: kindFlush, through: cur.seq, replay: cur.point(), mchunks: mchunks})
		moved = err == nil
		return err
	})
	return next, moved, err
}
