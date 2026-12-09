package s4db

import (
	"context"
)

// truncateMax bounds the chunks one release step truncates. The call runs
// under the writer lock, and the extents it frees go into the journal a
// commit's flush waits on: on forge's SATA drive under ext4, 32 MiB took 1 ms
// and 344 MiB from 12 to 138 ms, stalling a flush of the same file for up to
// 124 ms.
const truncateMax = 32

// releaseScan bounds metadata examined during one writer callback, including
// passes where every pending chunk is still pinned.
const releaseScan = 4 * freeBatch

// releaseStep frees what may be reused: pending chunks that no slot pins and
// recovery can no longer read, and reserved chunks whose owner is gone. It
// appends one free record for them and truncates up to truncateMax of the
// file's trailing free chunks, all under the writer lock. Replayers apply the
// records without repeating the slot reads and marks that justified them.
func (s *scheduler) releaseStep(ctx context.Context) error {
	// Advance a serialized pass under writer admission. IO failure clears
	// the pass's queue.
	s.mtx.Lock()
	defer s.mtx.Unlock()
	db := s.db
	err := db.w.locked(ctx, func() error {
		// Read every live reader pin. Unreadable slots still prevent
		// reclamation.
		st := db.cur.Load()
		pins, readable, err := db.liveSlots()
		if err != nil {
			return err
		}
		p := db.localPin()
		for _, sp := range pins {
			p = p.lower(sp)
		}

		// Read the marks: the logged mark and the durable superblock.
		_, logged := db.flush.marks()
		db.superMtx.Lock()
		superSeq := db.super.seq
		db.superMtx.Unlock()

		// Collect the chunks both conditions allow. A table whose tally
		// counts no pending or reserved chunk has none, so its pass ends
		// without a scan.
		n := int(st.tableEnd()) // #nosec G115 -- a chunk count.
		if s.releaseRemaining == 0 || s.releaseRemaining > n {
			s.releaseRemaining = n
		}
		if !st.hasPending() {
			s.releaseRemaining = 0
		}
		var free []uint64
		table := st.m.table
		for scanned := 0; s.releaseRemaining > 0 && len(free) < freeBatch && scanned < releaseScan; {
			c := s.releaseCursor % n
			next, ok := table.nextReleasable(uint64(c)) // #nosec G115 -- a table index.
			if !ok {
				// Nothing releasable remains from c to n; wrap to 0 if chunks
				// remain before the starting cursor.
				skip := n - c
				s.releaseRemaining -= min(skip, s.releaseRemaining)
				s.releaseCursor = 0
				continue
			}
			skip := int(next) - c // #nosec G115 -- next < n.
			if skip >= s.releaseRemaining {
				s.releaseCursor = (c + s.releaseRemaining) % n
				s.releaseRemaining = 0
				break
			}
			s.releaseRemaining -= skip + 1
			s.releaseCursor = (int(next) + 1) % n // #nosec G115 -- next < n.
			scanned++
			e := st.chunk(next)
			switch e.kind {
			case chunkPending:
				durable := logged
				if e.owner != chunkValue {
					durable = superSeq
				}
				if p.seq >= e.seq && durable >= e.seq {
					free = append(free, next)
				}
			case chunkReserved:
				// Only this writable handle can own a live reservation.
				// Older owners cannot write while its lifetime lock is held.
				if readable && e.owner != db.id {
					free = append(free, next)
				}
			}
		}
		if len(free) != 0 {
			if st, err = db.w.appendRecord(ctx, &record{kind: kindFree, chunks: free}); err != nil {
				return err
			}
		}

		// Truncate the file toward its last chunk in use, in this lock span,
		// since the lock keeps a writer from allocating past the new end
		// while the call runs.
		end, shrinks := st.shrinkEnd(truncateMax)
		if !shrinks {
			return nil
		}
		st, err = db.w.appendRecord(ctx, &record{kind: kindTruncate, next: end})
		if err != nil {
			return err
		}

		// Unwritten reservations may put the table beyond the physical file.
		// Releasing them must never grow the file toward that logical end.
		size, err := db.s.size()
		if err != nil {
			return err
		}
		endBytes := fileOff(chunkStart(st.tableEnd()))
		if endBytes >= size {
			return nil
		}
		return db.s.truncate(endBytes)
	})
	if err != nil {
		s.releaseRemaining = 0
	}
	return err
}

// releaseQueued reports an unfinished bounded pass, without holding the writer
// lock.
func (s *scheduler) releaseQueued() bool {
	s.mtx.Lock()
	defer s.mtx.Unlock()
	return s.releaseRemaining != 0
}

// liveSlots returns the pins of the other live slots and whether every one of
// them read whole. A slot being rewritten pins everything and blocks reclaiming
// until it reads again.
func (db *DB) liveSlots() ([]pin, bool, error) {
	// Read the slots.
	b := make([]byte, pageSize)
	if _, err := db.s.ReadAt(b, slotPage*pageSize); err != nil {
		return nil, false, err
	}

	// Keep each slot whose process holds its lock.
	var pins []pin
	readable := true
	var empty [slotSize]byte
	for i := range slots {
		rec := b[i*slotSize : (i+1)*slotSize]
		if i == db.slot || [slotSize]byte(rec) == empty {
			continue
		}
		live, err := db.s.held(lockSlot + int64(i))
		if err != nil {
			return nil, false, err
		}
		if !live {
			continue
		}
		sp, ok := decodePin(rec)
		if !ok {
			readable = false
			sp = pin{}
		}
		pins = append(pins, sp)
	}
	return pins, readable, nil
}
