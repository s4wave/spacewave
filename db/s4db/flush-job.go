package s4db

import (
	"context"

	"github.com/pkg/errors"
)

// flushStep writes the memtable through the published state's seq as one
// level 0 run, as the design's Flush path describes: reserve, build off the
// lock, the flush record under it, the manifest and superblock off it, then
// release. Only the scheduler's loop runs it.
func (s *scheduler) flushStep(ctx context.Context) error {
	_, err := s.flushStepBelow(ctx, 0)
	return err
}

// flushStepBelow runs flushStep; when maxChunk is non-zero (tail log
// relocation), it reserves strictly below maxChunk with log headroom and
// returns ok=false without extending the file if space no longer fits.
func (s *scheduler) flushStepBelow(ctx context.Context, maxChunk uint64) (bool, error) {
	// Take the snapshot: the memtable through its seq is the input, and its
	// log point is where the superblock replays the memtable from.
	db := s.db
	st, stripe := db.acquire()
	defer db.release(st, stripe)
	if !st.hasUnflushed() {
		return false, nil
	}

	// Reserve the run's chunks (scattered) and the manifest's (contiguous).
	need := chunksFor(uint64(st.mem.bytes)) + 1 // #nosec G115 -- bytes are not negative.
	mneed := st.manifestNeed()
	var reserved []uint64
	var err error
	if maxChunk != 0 {
		var ok bool
		reserved, ok, err = db.w.reserveRunAndManifestBelow(ctx, need, mneed, maxChunk, tailLogHeadroom, chunkLog)
		if err != nil || !ok {
			return false, err
		}
	} else {
		reserved, err = db.w.reserveRunAndManifest(ctx, need, mneed)
		if err != nil {
			return false, err
		}
	}
	runChunks, mchunks := reserved[:need], reserved[need:]

	// Build and finish the run off the lock, on the idle thread, reserving
	// more chunks when it outgrows the estimate.
	rb := newRunBuilder(db.s, runChunks, func() (uint64, error) {
		c, err := db.w.reserve(ctx, 1)
		if err != nil {
			return 0, err
		}
		reserved = append(reserved, c[0])
		return c[0], nil
	}, !db.opts.WritePartialPages)
	var meta runMeta
	var buildErr error
	if err := s.idle.do(ctx, func() {
		var steps int
		st.eachUnflushed(func(e *mentry) bool {
			if steps&63 == 0 {
				if err := ctx.Err(); err != nil {
					buildErr = err
					return false
				}
			}
			steps++
			buildErr = rb.add(e.key, e.val)
			return buildErr == nil
		})
		if buildErr == nil {
			if err := ctx.Err(); err != nil {
				buildErr = err
			} else {
				meta, buildErr = rb.finish()
			}
		}
	}); err != nil {
		buildErr = err
	}

	// From here the job finishes its records even when Close cancelled it,
	// so no reservation outlives a clean close.
	ctx = context.WithoutCancel(ctx)
	if buildErr != nil {
		return true, s.abandon(ctx, reserved, buildErr)
	}
	db.written.Add(rb.written)
	if err := db.flushRuns(); err != nil {
		return true, s.abandon(ctx, reserved, err)
	}

	// Append the flush record under the lock and keep the derived state.
	var next *state
	err = db.w.locked(ctx, func() error {
		// Assign the run ID from its record and append the record.
		meta.id = (db.cur.Load().seq + 1) * 16
		meta.level = 0
		r := &record{kind: kindFlush, through: st.seq, replay: st.point(), runs: []runMeta{meta}, mchunks: mchunks}
		var err error
		next, err = db.w.appendRecord(ctx, r)
		return err
	})
	if err != nil {
		return true, s.abandon(ctx, reserved, err)
	}

	// Write the manifest and the superblock off the lock, then release what
	// the flush made pending.
	if err := db.publishManifest(next, mchunks); err != nil {
		return true, err
	}
	if err := db.w.free(ctx, rb.unused()); err != nil {
		return true, err
	}
	return true, s.releaseStep(ctx)
}

// flushRuns makes the runs a job just wrote durable. The job calls it after
// its last run write and before it appends the record naming the runs.
//
// Invariant: a kindFlush or kindMerge record reaches the log only after a
// flush that began once its runs were written. Recovery replays either record
// without reading the runs, dropping the memtable or the inputs they replace,
// so a record that outlived its runs would lose stored keys. The flusher's
// durable mark cannot prove this: it counts published commits, and a run's
// chunks raise no commit, so syncThrough may return without a flush.
//
// Cost: one durable flush for each flush or merge job, off the writer lock.
func (db *DB) flushRuns() error {
	covered := db.cur.Load()
	if err := db.s.flushDurable(); err != nil {
		return err
	}
	db.flush.setDurable(covered)
	return nil
}

// abandon frees a failed job's reservation and returns its error.
func (s *scheduler) abandon(ctx context.Context, reserved []uint64, cause error) error {
	_ = s.db.w.free(ctx, reserved)
	return cause
}

// publishManifest writes next's manifest into mchunks and flushes it, then
// writes the superblock describing next pointing at it, and marks the states
// the flush covered durable.
func (db *DB) publishManifest(next *state, mchunks []uint64) error {
	// The manifest must fit its reserved chunks, which are consecutive.
	mb := next.encodeManifest()
	if uint64(len(mb)) > uint64(len(mchunks))*chunkSize {
		return errors.New("manifest exceeds its reserved chunks")
	}

	// Write the manifest and flush it. The flush covers the state published
	// before it, whose records were all written by then. A commit published
	// after the flush began flushes itself.
	covered := db.cur.Load()
	off := chunkStart(mchunks[0])
	wb := mb
	if !db.opts.WritePartialPages {
		wb = padPage(mb)
	}
	if _, err := db.s.WriteAt(wb, fileOff(off)); err != nil {
		return err
	}
	db.written.Add(int64(len(mb)))
	if err := db.s.flushDurable(); err != nil {
		return err
	}

	// Write the superblock after the manifest is durable.
	sb := next.superblock()
	sb.manifest = ref{off: off, n: uint32(len(mb)), crc: checksum(mb)} // #nosec G115 -- a manifest is far below 4 GiB.
	if err := db.writeSuper(sb); err != nil {
		return err
	}
	db.flush.setDurable(covered)
	return nil
}
