package s4db

import (
	"bytes"
	"context"
	"time"

	"github.com/s4wave/spacewave/db/block"
)

// writer appends commits and background records for one handle. Its fields
// belong to the holder of the writer lock.
type writer struct {
	// db is the database.
	db *DB
	// admission grants one transaction or scheduler slice at a time.
	admission writerAdmission
	// backgroundSince starts this grant's background hold. Zero is foreground.
	backgroundSince time.Time
	// edges keeps the partial pages of the latest writes, so appends write
	// whole pages. Nil when Options.WritePartialPages is set.
	edges *edgePages
	// values is where a commit joins its adjacent values.
	values reusedBuffer
}

// lock admits a transaction according to its background context marker.
func (w *writer) lock(ctx context.Context) error {
	return w.take(ctx, block.IsBackground(ctx))
}

// take waits for this file's admission grant before taking its commit byte.
func (w *writer) take(ctx context.Context, background bool) error {
	// Wait for the shared grant before acquiring native writer exclusion.
	if err := w.admission.lock(ctx, background); err != nil {
		return err
	}

	// Return the grant if the native lock fails, so its successor can progress.
	if _, err := w.db.s.lock(lockWriter, true); err != nil {
		w.admission.unlock()
		return err
	}

	// Attribute the hold to this grant after native exclusion succeeds.
	w.backgroundSince = time.Time{}
	if background {
		w.backgroundSince = time.Now()
	}
	return nil
}

// tryLock admits a closing mark only while both request queues are empty.
func (w *writer) tryLock(_ context.Context) (bool, error) {
	// Optional close work never queues ahead of a real transaction.
	if !w.admission.tryLock() {
		return false, nil
	}

	// An unavailable or failed native lock also returns the optional grant.
	ok, err := w.db.s.lock(lockWriter, false)
	if err != nil || !ok {
		w.admission.unlock()
		return false, err
	}

	// Count optional marks as background holds for waiting foreground writers.
	w.backgroundSince = time.Now()
	return true, nil
}

// unlock releases the native commit byte before granting the next request.
func (w *writer) unlock() {
	// Account for every background hold, including marked transactions.
	if !w.backgroundSince.IsZero() && w.admission.waiting.Load() != 0 {
		w.db.recordWait(time.Since(w.backgroundSince))
	}

	// Native exclusion ends before the next queue grant can begin.
	_ = w.db.s.unlock(lockWriter)
	w.db.watch.notify()
	w.admission.unlock()
}

// create writes an empty database into an empty file: the header, zero
// slots, an empty manifest in chunk 1, a log chunk at chunk 2 and the first
// superblock. The caller holds the file's writer lock.
func (w *writer) create() error {
	// Leave an existing file alone, and recreate only a file of zeros. A
	// crash during creation can leave any subset of creation's writes, and
	// none of them proves that s4db wrote the file, so a file holding other
	// bytes without the header is refused: another program wrote it, such
	// as a bolt Volume file with a lost first page, or creation stopped and
	// a person must remove it.
	s := w.db.s
	size, err := s.size()
	if err != nil {
		return err
	}
	if size != 0 {
		hdr := make([]byte, pageSize)
		if _, err := s.ReadAt(hdr, headerPage*pageSize); err != nil {
			return err
		}
		if [8]byte(hdr[:8]) == magic || size > fileOff(chunkStart(4)) {
			return nil
		}
		zero, err := zeroFile(s, size)
		if err != nil {
			return err
		}
		if !zero {
			return ErrNotDatabase
		}
	}

	// Write an empty slot table. The header goes last, so a crash during
	// creation leaves a file without one.
	if _, err := s.WriteAt(make([]byte, pageSize), slotPage*pageSize); err != nil {
		return err
	}

	// Write the manifest of an empty file: its own chunk and the log chunk.
	m := newManifest()
	m.table.set(1, chunkEntry{kind: chunkManifest, owner: m.version})
	m.mchunks = []uint64{1}
	m.table.set(2, chunkEntry{kind: chunkLog})
	m.table.set(3, chunkEntry{kind: chunkLog})
	if err := backLog(s, 2, 2); err != nil {
		return err
	}
	mb := m.encode()
	if _, err := s.WriteAt(mb, fileOff(chunkStart(1))); err != nil {
		return err
	}

	// Point the first superblock at the manifest and the empty log, size
	// the file to its chunks, and flush.
	sb := superblock{
		gen:      1,
		version:  m.version,
		manifest: ref{off: chunkStart(1), n: uint32(len(mb)), crc: checksum(mb)}, // #nosec G115 -- an empty manifest is small.
		logPos:   chunkStart(2),
		logEnd:   chunkStart(3),
		memPos:   chunkStart(2),
		memEnd:   chunkStart(3), memSpare: 3,
	}
	if err := s.truncate(fileOff(chunkStart(4))); err != nil {
		return err
	}
	if _, err := s.WriteAt(sb.encode(), sb.page()*pageSize); err != nil {
		return err
	}
	if _, err := s.WriteAt(newHeader(w.db.opts.memtable).encode(), headerPage*pageSize); err != nil {
		return err
	}
	return s.flushDurable()
}

// valueWrite is a value awaiting its write at off: its key and bytes, which stay
// the commit's until then, and the bytes' checksum.
type valueWrite struct {
	off       uint64
	key, data []byte
	crc       uint32
}

// size returns the length of the entry, its header included.
func (v *valueWrite) size() int {
	return valueEntryHeaderLen(len(v.key), len(v.data)) + len(v.data)
}

// commit appends a commit record for changes on base, writes its values,
// and publishes the new state. moves reports that the changes are the
// cleaner's moves, which the flows do not count. known, when non-nil, supplies
// snapshot metadata already validated at base so commit skips re-reading those
// keys under the writer lock. The caller holds the writer lock, and base is
// the published state.
func (w *writer) commit(ctx context.Context, base *state, changes []tentry, moves bool, known map[string]knownValue) error {
	// Start the record on a copy of the state. Placement takes chunks from
	// the copy's table, which the record's replay reproduces.
	db := w.db
	next := base.derive()
	r := newCommit(next.m)
	var writes []valueWrite

	// A move out of an open chunk closes it, so no later value lands in the
	// chunk the cleaner is emptying.
	if moves {
		for _, c := range changes {
			r.close(chunkOf(c.expect))
		}
	}
	var flows []Flow
	if !moves {
		flows = make([]Flow, len(db.flows))
	}

	// Reuse pre-resolved old values validated at base, and look up only the
	// remaining changes in base, with up to lookupInFlight reads in flight.
	olds := make([]value, len(changes))
	founds := make([]bool, len(changes))
	var missing []int
	if known != nil {
		missing = make([]int, 0, len(changes))
		for i, c := range changes {
			if kv, ok := known[string(c.key)]; ok {
				olds[i], founds[i] = kv.val, kv.found
			} else {
				missing = append(missing, i)
			}
		}
	}
	if known == nil || len(missing) > 0 {
		keys := make([][]byte, len(changes))
		for i := range changes {
			keys[i] = changes[i].key
		}
		err := db.lookupEach(base, keys, missing, !moves && !block.IsBackground(ctx), func(i int, v value, found bool) error {
			v.inline = nil
			olds[i], founds[i] = v, found
			return nil
		})
		if err != nil {
			return err
		}
	}

	// Resolve each change against its old value: frees, count, value
	// placement, and the flow of its family.
	var userBytes int64
	for i, c := range changes {
		old, found := olds[i], founds[i]
		if c.del && !found {
			continue
		}
		if moves && (!found || !old.isRef() || old.ref.off != c.expect) {
			continue
		}
		userBytes += int64(len(c.key) + len(c.data))
		if found && old.isRef() {
			r.free(c.key, old.ref)
			if flows != nil {
				flows[db.family(c.key)].Freed += int64(old.ref.n)
			}
		}
		if c.del {
			r.remove(c.key)
			continue
		}
		// A move always places its value, so a moved value is a reference and
		// never carries an inline payload. Values in a chunk exceed inlineMax.
		v := value{kind: valueInline, inline: c.data}
		if len(c.data) > inlineMax || moves {
			v, writes = r.place(next.m, c.key, c.data, writes, moves)
			if flows != nil {
				flows[db.family(c.key)].Written += int64(len(c.data))
			}
		}
		if moves {
			v.kind = valueMoved
		}
		r.set(c.key, v, !found)
	}
	if len(r.ops) == 0 {
		return nil
	}

	// Invariant: the memtable owns every key it holds. A transaction's changes
	// are its own copies (Tx.Set) and replay owns its records, but a cleaner's
	// move keys point into the chunk it read, which a kept slice would pin
	// whole until a flush, and which the cleaner reads the next victim into.
	// A move carries no inline value, so own copies only its keys.
	if moves {
		r.own()
	}

	// Write the values and the record, and publish the new state.
	if err := w.append(ctx, base, next, r, writes); err != nil {
		return err
	}
	db.userBytes.Add(userBytes)
	db.addFlows(flows)
	return nil
}

// append places r after base in next, writes values, the link when r does
// not fit its chunk, and r, and publishes next with r applied. The caller
// holds the writer lock, base is the published state and next derives from
// it, and r's kind and body are set. Placement fills its header.
func (w *writer) append(ctx context.Context, base, next *state, r *record, writes []valueWrite) error {
	// Reserve the log and its standby before writing values or publishing.
	db := w.db
	durable, _ := db.flush.marks()
	pos, link, err := w.placeLog(base, next, r, durable)
	if err != nil {
		return err
	}
	linkPos, prev := base.pos, base.crc
	if link != nil {
		prev = next.crc
	}
	r.keepLog(next.end)

	// Write the values, then the record. A tail of this handle that began
	// before the writer lock and reads the record first publishes the same
	// state.
	if err := w.writeValues(writes); err != nil {
		return err
	}
	rec := r.encode(prev)
	if link != nil {
		if err := w.writeAt(link, linkPos, true); err != nil {
			return err
		}
	}
	if err := w.writeAt(rec, pos, true); err != nil {
		return err
	}
	db.written.Add(int64(len(link) + len(rec)))

	// Publish the new state and drop cached external values from any sealed,
	// freed, or truncated chunks.
	next.apply(r, db.budget)
	db.forgetRecordChunks(r)
	return db.publish(ctx, next)
}

// writeAt writes p at off, a write at the frontier of the log when log is
// set or else of a value chunk, through the edge pages unless the handle
// writes partial pages.
func (w *writer) writeAt(p []byte, off uint64, log bool) error {
	if w.edges == nil {
		_, err := w.db.s.WriteAt(p, fileOff(off))
		return err
	}
	return w.edges.writeAt(w.db.s, p, off, log)
}

// place assigns data, stored under key, a position in the commit's open hot
// value chunk, or the cold chunk for a cleaner's move, taking a new chunk
// from m when it does not fit and a run of chunks when it exceeds one
// chunk. It records the write and returns the reference.
func (r *record) place(m *manifest, key, data []byte, writes []valueWrite, cold bool) (value, []valueWrite) {
	// Describe the entry.
	hdr := valueEntryHeaderLen(len(key), len(data))
	entry := valueWrite{key: key, data: data, crc: checksum(data)}
	n := uint64(entry.size()) // #nosec G115 -- a size is not negative.

	// Choose where the entry goes: its own chunks when longer than one chunk,
	// else the open chunk, replaced when the entry does not fit.
	var off uint64
	open := &r.hot
	if cold {
		open = &r.cold
	}
	switch {
	case n > chunkSize:
		off = chunkStart(m.table.alloc(chunksFor(n), chunkValue, 0))
	default:
		if *open == 0 || uint64(m.table.get(*open).used)+n > chunkSize {
			*open = m.table.alloc(1, chunkValue, 0)
		}
		off = m.table.appendValue(*open, uint32(n)) // #nosec G115 -- n fits a chunk.
	}

	// Record the write and the reference past the header.
	entry.off = off
	writes = append(writes, entry)
	v := value{kind: valueRef, ref: ref{off: off + uint64(hdr), n: uint32(len(data)), crc: entry.crc}} // #nosec G115 -- Set bounds values by MaxValueSize.
	return v, writes
}

// writeValues writes placed values, joining adjacent ones into one write.
func (w *writer) writeValues(writes []valueWrite) error {
	for len(writes) != 0 {
		// Measure the run of adjacent entries at the front.
		at, size, n := writes[0].off, 0, 0
		for n < len(writes) && writes[n].off == at+uint64(size) { // #nosec G115 -- a size is not negative.
			size += writes[n].size()
			n++
		}

		// Write it in one call.
		buf := w.values.take(size)[:0]
		for _, wr := range writes[:n] {
			buf = append(appendValueEntryHeader(buf, wr.key, len(wr.data), wr.crc), wr.data...)
		}
		if err := w.writeAt(buf, at, false); err != nil {
			return err
		}
		w.db.written.Add(int64(size))
		writes = writes[n:]
	}
	return nil
}

// maxReusedBuffer is the largest buffer a writer keeps for its next write.
const maxReusedBuffer = 1 << 20

// reusedBuffer is a buffer that one write fills and the next takes again. It
// belongs to the holder of the writer lock.
type reusedBuffer struct {
	buf []byte
}

// take returns n bytes of any content, valid until the next take.
func (b *reusedBuffer) take(n int) []byte {
	if n > maxReusedBuffer {
		return make([]byte, n)
	}
	if n > cap(b.buf) {
		b.buf = make([]byte, n, min(max(n, 2*cap(b.buf)), maxReusedBuffer))
	}
	return b.buf[:n]
}

// zeroFile reports whether the first size bytes of s are all zero, reading a
// page at a time.
func zeroFile(s storage, size int64) (bool, error) {
	page := make([]byte, pageSize)
	for off := int64(0); off < size; off += pageSize {
		n := min(size-off, pageSize)
		if _, err := s.ReadAt(page[:n], off); err != nil {
			return false, err
		}
		if !bytes.Equal(page[:n], make([]byte, n)) {
			return false, nil
		}
	}
	return true, nil
}
