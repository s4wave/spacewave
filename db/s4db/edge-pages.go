package s4db

import (
	"errors"
	"io"
)

// edgeSlots is how many partial pages edgePages keeps: the log's tail, the
// open hot and cold value chunks' tails, and one spare for a link.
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
	// next is the slot the next kept page replaces.
	next int
}

// writeAt writes p at off through s, a frontier write as edgePages
// describes. The head page comes from a kept copy, or from s when no copy
// holds it, and the write's last partial page is kept for the next write.
func (e *edgePages) writeAt(s storage, p []byte, off uint64) error {
	// Find the page span of the write.
	lo := off &^ (pageSize - 1)
	end := off + uint64(len(p))
	hi := (end + pageSize - 1) &^ (pageSize - 1)
	buf := make([]byte, hi-lo)

	// Fill the head page's bytes before off from the kept copy, or read them
	// once when the copy is missing, as after open.
	if lo != off {
		head := buf[:off-lo]
		if i := e.find(lo); i >= 0 {
			copy(head, e.data[i][:])
		} else if _, err := s.ReadAt(head, fileOff(lo)); err != nil && !errors.Is(err, io.EOF) {
			return err
		}
	}
	copy(buf[off-lo:], p)

	// Write the whole pages, then keep the last one when the write ended
	// inside it.
	e.drop(lo, hi)
	if _, err := s.WriteAt(buf, fileOff(lo)); err != nil {
		e.clear()
		return err
	}
	if hi != end {
		e.keep(hi-pageSize, buf[len(buf)-pageSize:])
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

// keep stores a copy of the page at off, replacing the oldest slot.
func (e *edgePages) keep(off uint64, page []byte) {
	e.off[e.next] = off + 1
	copy(e.data[e.next][:], page)
	e.next = (e.next + 1) % edgeSlots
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
