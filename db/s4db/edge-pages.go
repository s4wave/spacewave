package s4db

import (
	"errors"
	"io"
)

// edgeSlots is how many partial pages edgePages keeps: the log's tail in
// slot 0, which only a log write replaces, and in the rest, by turns, the
// open hot and cold value chunks' tails and one spare for a value that
// starts its own chunks. Value tails never evict the log's, so the next
// record append never reads its page from the file.
const edgeSlots = 4

// edgePages keeps copies of the partial pages the writer's latest writes
// ended in, so the writer sends whole pages and the filesystem never reads a
// page to complete a write. A write that covers only part of a page the
// kernel no longer caches makes the filesystem read that page first, inside
// the write call, so the writer lock is held while the read waits behind
// every other read on the drive.
//
// Every write through edgePages appends at the frontier of a region whose
// bytes after the write are free: the log after its last record (a backed
// log extent holds zeros there), an open value chunk after its used bytes, or
// a chunk just allocated. So a write extends to whole pages with the cached
// bytes before it and zeros after it.
//
// The copies match the file because this handle's writes are the only
// writes to their pages: a writable handle holds the file's writer ownership
// (lockWriterOwner) for its lifetime, the writer's other writes go to whole
// chunks that backLog drops from the copies or that are not log or value
// chunks, and a failed write clears every copy. Fields belong to the holder
// of the writer lock.
type edgePages struct {
	// off is each slot's page offset plus one. Zero marks an empty slot.
	off [edgeSlots]uint64
	// data is each slot's page.
	data [edgeSlots][pageSize]byte
	// next counts value slots from slot 1: the one the next kept value
	// page replaces.
	next int
	// buf is where a write is extended to whole pages.
	buf reusedBuffer
}

// loadLog keeps the log's tail page, the partial page holding pos, read
// from s, so the first record append after open reads nothing under the
// writer lock. Open calls it before any writer runs.
func (e *edgePages) loadLog(s storage, pos uint64) error {
	// A log ending on a page boundary has no partial page.
	lo := pos &^ (pageSize - 1)
	if lo == pos {
		return nil
	}

	// Read the page and keep it in the log's slot.
	page := make([]byte, pageSize)
	if _, err := s.ReadAt(page, fileOff(lo)); err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	e.keep(lo, page, true)
	return nil
}

// writeAt writes p at off through s, a frontier write as edgePages
// describes, of the log when log is set or else of a value chunk. The head
// page comes from a kept copy, or from s when no copy holds it, and the
// write's last partial page is kept for the next write.
func (e *edgePages) writeAt(s storage, p []byte, off uint64, log bool) error {
	// Find the page span of the write.
	lo := off &^ (pageSize - 1)
	end := off + uint64(len(p))
	hi := (end + pageSize - 1) &^ (pageSize - 1)
	buf := e.buf.take(int(hi - lo)) // #nosec G115 -- a write fits in memory.

	// Fill the head page's bytes before off from the kept copy, or read them
	// once when the copy is missing, as after open.
	if lo != off {
		head := buf[:off-lo]
		clear(head)
		if i := e.find(lo); i >= 0 {
			copy(head, e.data[i][:])
		} else if _, err := s.ReadAt(head, fileOff(lo)); err != nil && !errors.Is(err, io.EOF) {
			return err
		}
	}
	copy(buf[off-lo:], p)
	clear(buf[end-lo:])

	// Write the whole pages, then keep the last one when the write ended
	// inside it.
	e.drop(lo, hi)
	if _, err := s.WriteAt(buf, fileOff(lo)); err != nil {
		e.clear()
		return err
	}
	if hi != end {
		e.keep(hi-pageSize, buf[len(buf)-pageSize:], log)
	}
	return nil
}

// find returns the slot holding the page at off, or -1.
func (e *edgePages) find(off uint64) int {
	for i, o := range e.off {
		if o == off+1 {
			return i
		}
	}
	return -1
}

// keep stores a copy of the page at off: the log's in slot 0, a value
// chunk's in the oldest value slot.
func (e *edgePages) keep(off uint64, page []byte, log bool) {
	i := 0
	if !log {
		i = 1 + e.next
		e.next = (e.next + 1) % (edgeSlots - 1)
	}
	e.off[i] = off + 1
	copy(e.data[i][:], page)
}

// drop forgets the kept pages in [lo, hi).
func (e *edgePages) drop(lo, hi uint64) {
	for i, o := range e.off {
		if o != 0 && o-1 >= lo && o-1 < hi {
			e.off[i] = 0
		}
	}
}

// clear forgets every kept page.
func (e *edgePages) clear() {
	e.off = [edgeSlots]uint64{}
}
