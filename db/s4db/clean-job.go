package s4db

import "context"

// cleanStep evacuates one value chunk whose live fraction fell, as the
// design's Clean path describes: it scans the cleaner's victim on a snapshot
// off the lock, commits its live entries into the cold chunk in move batches
// under the lock, and seals it once empty. It reports whether it found a
// victim: slack in free chunks below a top chunk the cleaner cannot move waits
// for a release step, and a loop that counted the empty step as work would
// spin without reaching its quiet mark. Only the scheduler's loop runs it.
func (s *scheduler) cleanStep(ctx context.Context) (bool, error) {
	// Choose the victim on a snapshot.
	db := s.db
	st, stripe := db.acquire()
	victim, ok := s.cleaner.choose(st.m, st.seq)
	if !ok {
		db.release(st, stripe)
		return false, nil
	}
	e := st.chunk(victim)

	// A chunk with no live entry is sealed without a scan.
	if e.live == 0 {
		db.release(st, stripe)
		return true, s.seal(ctx, victim)
	}

	// Read and parse the victim off the lock, on the idle thread. A context
	// that ends before the thread takes the read fails the step.
	var entries []valueEntry
	var readErr error
	if err := s.idle.do(ctx, func() {
		entries, readErr = s.cleaner.scan(db.s, victim)
	}); err != nil {
		readErr = err
	}
	if readErr != nil {
		db.release(st, stripe)
		return true, readErr
	}

	// Find the entries the snapshot still points at.
	snapSeq := st.seq
	live, known, err := s.liveEntries(st, entries)

	// A chunk with live bytes but no live entry may hold part of a value
	// longer than a chunk, which moves whole.
	var handled bool
	if err == nil && len(live) == 0 && db.opts.MoveLongValues {
		handled, err = s.moveLongValue(ctx, st, victim)
	}
	db.release(st, stripe)
	if err != nil || handled {
		return true, err
	}
	if len(live) == 0 && e.live != 0 {
		// The chunk holds part of a long value the cleaner does not move,
		// is damaged, or is still being written. Pass over the chunk
		// until a commit writes it again.
		s.cleaner.remember(victim, e.seq)
		return true, nil
	}

	// Move the live entries in batches under the lock. A move applies only
	// while the key still holds the reference read, which the commit checks
	// on the state the lock made current.
	for len(live) != 0 {
		batch, rest := s.cleaner.batch(live)
		live = rest
		if err := db.w.locked(ctx, func() error {
			base := db.cur.Load()
			return db.w.commit(ctx, base, batch, true, cleanKnownAt(base, snapSeq, batch, known))
		}); err != nil {
			return true, err
		}
		if db.WritersWaiting() {
			return true, nil
		}
	}

	// Seal the victim when its live count reached zero.
	if db.cur.Load().chunk(victim).live == 0 {
		return true, s.seal(ctx, victim)
	}
	return true, nil
}

// cleanKnownAt returns the subset of snapshot-resolved values for batch that
// remain provably unchanged between snapSeq and base, avoiding redundant disk
// lookups inside the writer lock.
func cleanKnownAt(base *state, snapSeq uint64, batch []tentry, known map[string]knownValue) map[string]knownValue {
	// Keep only snapshot values still unchanged at base.
	if len(known) == 0 || base.keptFrom > snapSeq {
		return nil
	}
	if base.seq == snapSeq {
		return known
	}
	valid := make(map[string]knownValue, len(batch))
	for _, c := range batch {
		if !base.changedAt(c.key, snapSeq) {
			if kv, ok := known[string(c.key)]; ok {
				valid[string(c.key)] = kv
			}
		}
	}
	if len(valid) == 0 {
		return nil
	}
	return valid
}

// liveEntries returns, as move changes, the entries of a victim whose keys
// still point at them in st, together with their snapshot metadata for reuse
// under the writer lock.
func (s *scheduler) liveEntries(st *state, entries []valueEntry) ([]tentry, map[string]knownValue, error) {
	// Check each entry's key against the snapshot around the block cache,
	// with up to lookupInFlight reads in flight.
	keys := make([][]byte, len(entries))
	for i := range entries {
		keys[i] = entries[i].key
	}
	live := make([]bool, len(entries))
	vals := make([]value, len(entries))
	err := s.db.lookupEach(st, keys, nil, false, func(i int, v value, found bool) error {
		if found && v.isRef() && v.ref.off == entries[i].off {
			live[i] = true
			vals[i] = stripInline(v)
		}
		return nil
	})
	if err != nil {
		return nil, nil, err
	}

	// Keep the live entries, in the victim's order.
	var out []tentry
	var known map[string]knownValue
	for i, e := range entries {
		if live[i] {
			out = append(out, tentry{key: e.key, data: e.data, expect: e.off})
			if known == nil {
				known = make(map[string]knownValue)
			}
			known[string(e.key)] = knownValue{val: vals[i], found: true}
		}
	}
	return out, known, nil
}

// seal appends the sealed record for an emptied chunk, then runs the release
// step.
func (s *scheduler) seal(ctx context.Context, victim uint64) error {
	db := s.db
	err := db.w.locked(ctx, func() error {
		if e := db.cur.Load().chunk(victim); e.kind != chunkValue || e.live != 0 {
			return nil
		}
		_, err := db.w.appendRecord(ctx, &record{kind: kindSealed, chunks: []uint64{victim}})
		return err
	})
	if err != nil {
		return err
	}
	return s.releaseStep(ctx)
}
