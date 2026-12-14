package packahead

import "github.com/s4wave/spacewave/db/block"

// keyTail is the table key of a block.
type keyTail [block.BlockDigestTailLen]byte

// tailOf returns the table key of key, which has at least block.BlockDigestTailLen bytes.
func tailOf(key []byte) keyTail {
	var t keyTail
	copy(t[:], key[len(key)-block.BlockDigestTailLen:])
	return t
}

// locationReadBit marks a location that GetDurable or MarkRead touched.
// MaxPackBytes is 63 MiB (and at most < 2 GiB), leaving bit 31 free.
const locationReadBit uint32 = 1 << 31

// location identifies a value's position in a local pack without holding a Go
// pointer, so Log.table map buckets stay noscan for the garbage collector.
type location struct {
	// packSlot indexes Log.packSlots for the pack holding the value.
	packSlot uint32
	// off is the value's offset in the pack.
	off uint32
	// sizeRead stores the value length in bits [0..30] and the read flag in
	// bit 31.
	sizeRead uint32
}

// makeLocation constructs a compact location for pack p.
func makeLocation(p *pack, off, size uint32) location {
	return location{packSlot: p.slot, off: off, sizeRead: size &^ locationReadBit}
}

// size returns the value's length in bytes.
func (l location) size() uint32 {
	return l.sizeRead &^ locationReadBit
}

// read reports whether GetDurable or MarkRead has touched this location.
func (l location) read() bool {
	return l.sizeRead&locationReadBit != 0
}

// withRead returns l with its read bit set.
func (l location) withRead() location {
	l.sizeRead |= locationReadBit
	return l
}

// end returns the offset just past the value.
func (l location) end() int64 {
	return int64(l.off) + int64(l.size())
}

// synced implements I1: admit only locations synced at lookup. A failed
// pack must verify its batches before its bytes are eligible again.
// The caller holds the log lock.
func (l location) synced(p *pack) bool {
	return p.state == packFinal || (p.err == nil && l.end() <= p.synced)
}
