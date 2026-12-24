package s4db

import "context"

// longMoveMax bounds the value the cleaner moves in one commit when its entry
// is longer than a chunk. The move holds the value in memory and writes it
// under the writer lock, as the commit that stored it did, so the bound also
// limits how long a move makes a foreground commit wait. The cleaner leaves a
// longer value where it is.
const longMoveMax = 16 << 20

// longValue locates a value whose entry is longer than a chunk. The entry
// starts at the first byte of chunk first and fills chunks whole chunks that
// hold nothing else.
type longValue struct {
	// first is the chunk that holds the entry's header.
	first uint64
	// chunks is the number of chunks the entry takes.
	chunks uint64
	// key is the value's key.
	key []byte
	// val is the key's value in the snapshot the search read, a reference.
	val value
}

// longBlock records a long value the cleaner found with no free run below it
// that is long enough to hold it.
type longBlock struct {
	// seq is the seq the scanned chunk had when the cleaner found the value.
	seq uint64
	// first and chunks are the value's first chunk and its chunk count.
	first, chunks uint64
}

// findLongValue returns the live long value of st that covers chunk victim, or
// reports none. Only the first chunk of a long value has an entry header, so
// the search reads the start of victim and of each chunk before it. Bytes in
// the middle of a value can look like a header, so a header counts only when
// its key's reference in st points at the bytes after it. The caller holds the
// snapshot st.
//
// One commit writes every chunk of a long value, and only that value's removal
// lowers their live bytes. So the search ends at a chunk that is not full and
// wholly live, or that has another seq.
func (s *scheduler) findLongValue(ctx context.Context, st *state, victim uint64) (longValue, bool, error) {
	seq := st.chunk(victim).seq
	buf := make([]byte, valueEntryHeaderLen(MaxKeySize, longMoveMax))
	for c := victim; ; c-- {
		// Read the start of the chunk on the idle thread.
		var readErr error
		var n int
		if err := s.idle.do(ctx, func() {
			n, readErr = s.db.s.ReadAt(buf, fileOff(chunkStart(c)))
		}); err != nil {
			return longValue{}, false, err
		}
		if readErr != nil && n == 0 {
			return longValue{}, false, readErr
		}

		// Accept a header of an entry that covers the victim once the
		// snapshot's reference for its key confirms it.
		d := decoder{b: buf[:n]}
		key, size := d.bytes(), d.uvarint()
		d.u32()
		if d.err == nil && len(key) != 0 && len(key) <= MaxKeySize && size <= longMoveMax {
			hdr := uint64(n - len(d.b)) // #nosec G115 -- the decoder consumed part of n bytes.
			chunks := chunksFor(hdr + size)
			if hdr+size > chunkSize && c+chunks > victim {
				v, found, err := s.lookupOne(st, key)
				if err != nil {
					return longValue{}, false, err
				}
				if found && v.isRef() && v.ref.off == chunkStart(c)+hdr && uint64(v.ref.n) == size {
					return longValue{first: c, chunks: chunks, key: append([]byte(nil), key...), val: v}, true, nil
				}
			}
		}

		// Step back while the chunk before can belong to the same value.
		if c <= firstChunk || victim-c+1 >= chunksFor(longMoveMax)+1 {
			return longValue{}, false, nil
		}
		p := st.chunk(c - 1)
		if p.kind != chunkValue || p.used != chunkSize || p.live != chunkSize || p.seq != seq {
			return longValue{}, false, nil
		}
	}
}

// lookupOne returns key's value in st without its inline bytes, reading around
// the block cache.
func (s *scheduler) lookupOne(st *state, key []byte) (value, bool, error) {
	var val value
	var ok bool
	err := s.db.lookupEach(st, [][]byte{key}, nil, false, func(_ int, v value, found bool) error {
		val, ok = stripInline(v), found
		return nil
	})
	return val, ok, err
}

// moveLongValue moves the long value that covers chunk victim into the lowest
// free run of chunks below it, and reports whether it found such a value whose
// bytes match their checksum. The emptied chunks are sealed by later steps.
// With no free run below the value it moves nothing, so a move never grows the
// file, and records the value so the cleaner waits for a run to appear. The
// caller holds the snapshot st, which it releases after the call.
func (s *scheduler) moveLongValue(ctx context.Context, st *state, victim uint64) (bool, error) {
	// Find the value, and wait when no run below it can hold it.
	db := s.db
	lv, ok, err := s.findLongValue(ctx, st, victim)
	if err != nil || !ok {
		return false, err
	}
	block := longBlock{seq: st.chunk(victim).seq, first: lv.first, chunks: lv.chunks}
	if !st.m.table.hasFreeRunBelow(lv.chunks, lv.first) {
		s.cleaner.blockLong(victim, block)
		return true, nil
	}

	// Read the value off the lock and check it, so a damaged value stays in
	// place under its own reference.
	data := make([]byte, lv.val.ref.n)
	var n int
	var readErr error
	if err := s.idle.do(ctx, func() {
		n, readErr = db.s.ReadAt(data, fileOff(lv.val.ref.off))
	}); err != nil {
		return false, err
	}
	if n != len(data) {
		return false, readErr
	}
	if checksum(data) != lv.val.ref.crc {
		return false, nil
	}

	// Move it under the lock. The commit checks that the key still holds the
	// reference read. Placement takes the lowest free run of the same table
	// this checks, so the new chunks are below the old ones.
	batch := []tentry{{key: lv.key, data: data, expect: lv.val.ref.off}}
	known := map[string]knownValue{string(lv.key): {val: lv.val, found: true}}
	return true, db.w.locked(ctx, func() error {
		base := db.cur.Load()
		if !base.m.table.hasFreeRunBelow(lv.chunks, lv.first) {
			s.cleaner.blockLong(victim, block)
			return nil
		}
		return db.w.commit(ctx, base, batch, true, cleanKnownAt(base, st.seq, batch, known))
	})
}
