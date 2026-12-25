package s4db

import (
	"context"
	"sync"
	"time"
)

// quietMark is how long a file stays quiet, with pending chunks waiting,
// before the scheduler flushes and appends a mark record so they can be
// freed.
const quietMark = time.Second

// memtableStall is the multiple of the budget at which background-marked
// commits wait for a flush.
const memtableStall = 2

// memtableCeiling is the multiple of the budget at which every commit waits
// for a flush.
const memtableCeiling = 8

// scheduler runs this handle's background jobs and owns their state: it
// watches the published state for the flush trigger, runs the flush, merge
// and clean steps, releases what the jobs made pending, and marks a quiet file
// so its pending chunks can be freed. The jobs reach the idle thread, the
// cleaner and the release step through the scheduler, never through the DB.
//
// Its lifecycle is running from startScheduler until stop cancels it, then
// stopped once done closes. A read-only handle has none.
//
// Invariants:
//   - Only the loop runs the flush, merge and clean steps, one at a time, in
//     the order run gives. The release step, which they and the loop call, is
//     serialized by mtx and alone touches the release pass state.
//   - Every reservation a step takes is recorded or freed before the step
//     returns (abandon). Past its build a step finishes its records even when
//     stop cancelled it, so no reservation outlives a clean close.
//   - Each step runs at most one writer slice at a time, so a foreground
//     commit waits behind one slice at most: a release step or a move batch.
//   - Nothing a clean step publishes refers into the cleaner's buffer.
type scheduler struct {
	// releaseCursor resumes bounded free batches without rescanning their prefix.
	// mtx guards it with the other release state.
	releaseCursor int
	// marked is the published seq after the last mark step. A quiet file
	// marks again only once a record follows it. The loop alone uses it.
	marked uint64
	// releaseRemaining counts the entries left in a bounded release pass.
	// mtx guards releaseRemaining. A positive count schedules the next
	// batch immediately.
	releaseRemaining int
	// db is the database.
	db *DB
	// idle runs background reads and writes at background priority.
	idle *idleThread
	// fg tracks foreground commits for the quiet gate.
	fg quiet
	// cleaner evacuates value chunks.
	cleaner *cleaner
	// ctx and cancel end the jobs and their context, respectively.
	ctx    context.Context
	cancel context.CancelFunc
	// done is closed when the loop has stopped.
	done chan struct{}
	// mtx serializes the release step, which several jobs call.
	mtx sync.Mutex
}

// startScheduler starts db's background loop and returns its scheduler.
func startScheduler(db *DB) *scheduler {
	// Start the loop with its own context, cancelled by stop.
	ctx, cancel := context.WithCancel(context.Background())
	s := &scheduler{db: db, idle: newIdleThread(ctx), cleaner: &cleaner{}, ctx: ctx, cancel: cancel, done: make(chan struct{})}
	go s.run()
	return s
}

// stop ends the jobs and waits for the loop. A running flush finishes its
// current step first.
func (s *scheduler) stop() {
	s.cancel()
	<-s.done
}

// run waits for a trigger, runs the job it asks for, and sleeps until the
// state changes or the quiet timer fires.
func (s *scheduler) run() {
	defer close(s.done)
	quietAt := time.Now()
	for s.ctx.Err() == nil {
		// Read the state and the wait channel together.
		var st *state
		var wait <-chan struct{}
		s.db.bcast.HoldLock(func(_ func(), getWaitCh func() <-chan struct{}) {
			st = s.db.cur.Load()
			wait = getWaitCh()
		})

		// Finish a known release pass before starting work that needs its space.
		// Every batch reacquires writer admission, so foreground requests still win.
		if s.releaseQueued() {
			if err := s.releaseStep(s.ctx); err == nil {
				quietAt = time.Now()
				continue
			}
		}

		// Flush when the memtable or the log since the last flush passed the
		// budget, or either passed replayBound, which caps what an open
		// replays. The writer-owner lock excludes another process's scheduler.
		if st.flushDue(s.db.budget) && s.flushStep(s.ctx) == nil {
			quietAt = time.Now()
			continue
		}

		// Shrink a file whose tail is already free before choosing the next
		// tail chunk to evacuate, a release step at a time in a quiet spell.
		if _, shrinks := st.shrinkEnd(1); shrinks && s.fg.wait() <= 0 {
			if s.releaseStep(s.ctx) == nil {
				quietAt = time.Now()
				continue
			}
		}

		// Once a full batch of tail value chunks is sealed and pending, flush
		// and mark them in one shot so releaseStep can truncate them together.
		if s.fg.wait() <= 0 {
			if seq, n := st.tailPendingValue(); n >= cleanTailBatch && seq > s.marked {
				if s.markStep(s.ctx) == nil {
					s.marked = s.db.cur.Load().seq
					quietAt = time.Now()
					continue
				}
			}
		}

		// Merge when a level is over its target, in a quiet spell, or
		// at once when level 0 passed its stall. The gate goes first,
		// since the pick compares runs.
		if s.fg.wait() <= 0 || st.stalled() {
			if _, ok := pickMerge(st.m, s.db.opts.FoldLevel0); ok && s.mergeStep(s.ctx) == nil {
				quietAt = time.Now()
				continue
			}
		}

		// Clean when the slack passed its bound, in a quiet spell unless
		// urgent.
		if urgent, ok := s.cleaner.due(st.m); ok && (urgent || s.fg.wait() <= 0) {
			if ran, err := s.cleanStep(s.ctx); ran && err == nil {
				quietAt = time.Now()
				continue
			}
		}

		// Move a manifest or log chunk off the file's tail in a quiet spell
		// when free space sits below it, so shrinkEnd and topRun/topVictim can
		// reclaim the space underneath. Retiring a historical tail log chunk
		// by flushing an under-budget memtable waits for quietMark so active
		// write streams do not spam tiny L0 runs.
		allowEarlyFlush := time.Since(quietAt) >= quietMark
		if s.fg.wait() <= 0 && st.tailRelocatable(allowEarlyFlush) {
			if moved, err := s.relocateTailStep(s.ctx, allowEarlyFlush); moved && err == nil {
				quietAt = time.Now()
				continue
			}
		}

		// Mark and release a partial batch of trailing pending value chunks
		// immediately in a quiet spell without waiting quietMark, bounded by
		// seq > s.marked so a pinned reader never causes a busy-spin.
		if s.fg.wait() <= 0 {
			if seq, n := st.tailPendingValue(); n > 0 && seq > s.marked {
				if s.markStep(s.ctx) == nil {
					s.marked = s.db.cur.Load().seq
					quietAt = time.Now()
					continue
				}
			}
		}

		// Mark a quiet file whose pending chunks wait. A mark helps only the
		// chunks recorded since the last one, so with no record since, the
		// release step alone frees those whose pins have ended, without a
		// mark record and its two flushes every quiet second.
		if time.Since(quietAt) >= quietMark && st.hasPending() {
			if st.seq > s.marked {
				_ = s.markStep(s.ctx)
				s.marked = s.db.cur.Load().seq
			} else {
				_ = s.releaseStep(s.ctx)
			}
			quietAt = time.Now()
			continue
		}

		// Sleep until the state changes, the quiet spell opens, or the quiet
		// timer fires.
		wake := quietMark
		if w := s.fg.wait(); w > 0 && w < wake {
			wake = w
		}
		t := time.NewTimer(wake)
		select {
		case <-s.ctx.Done():
			t.Stop()
			return
		case <-wait:
			t.Stop()
			quietAt = time.Now()
		case <-t.C:
		}
	}
}

// markStep flushes, appends a mark record carrying the mark that flush
// raised, and flushes again so the mark record is itself durable, then runs
// the release step.
func (s *scheduler) markStep(ctx context.Context) error {
	// Flush, so the mark covers every commit.
	db := s.db
	if err := db.flush.syncThrough(ctx, db.cur.Load().seq); err != nil {
		return err
	}

	// Append the mark record and make it durable.
	err := db.w.locked(ctx, func() error {
		return db.w.mark(ctx)
	})
	if err != nil {
		return err
	}
	if err := db.flush.syncThrough(ctx, db.cur.Load().seq); err != nil {
		return err
	}
	return s.releaseStep(ctx)
}

// waitMemtable blocks a commit while the memtable is past its ceiling, or
// past the stall point for a background-marked commit, until a flush brings
// it back.
func (db *DB) waitMemtable(ctx context.Context, background bool) error {
	// Wait for the state to come back within the limit.
	limit := memtableCeiling * db.budget
	if background {
		limit = memtableStall * db.budget
	}
	start := time.Now()
	err := db.bcast.Wait(ctx, func(_ func(), _ func() <-chan struct{}) (bool, error) {
		// Fail once the handle closes or a flush fails, then wait until
		// the memtable fits.
		if db.closed.Load() {
			return false, ErrClosed
		}
		if err := db.failure(); err != nil {
			return false, err
		}
		st := db.cur.Load()
		if background && st.stalled() {
			return false, nil
		}
		return st.mem.bytes <= limit, nil
	})
	if d := time.Since(start); d > time.Millisecond {
		db.recordWait(d)
	}
	return err
}
