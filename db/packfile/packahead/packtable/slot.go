package packtable

// slot stores one entry in three words.
type slot struct {
	// a is the key's first word.
	a uint64
	// b is the key's second word, whose low 16 bits hold the pack's low 16.
	b uint64
	// c is, from the top, the used bit, the read bit, the pack's high 10 bits,
	// 26 bits of offset and 26 bits of size. Zero is a slot never used.
	c uint64
}

// slotUsed marks a slot that holds an entry.
const slotUsed = 1 << 63

// slotRead is the entry's Read mark.
const slotRead = 1 << 62

// droppedSlot is a slot whose entry was dropped.
var droppedSlot = slot{c: 1}

// isEmpty reports whether the slot was never used, which ends a walk.
func (e *slot) isEmpty() bool {
	return e.c == 0
}

// isDropped reports whether the slot's entry was dropped, which a walk crosses.
func (e *slot) isDropped() bool {
	return e.c != 0 && e.c&slotUsed == 0
}

// holds reports whether the slot holds the entry of w.
func (e *slot) holds(w words) bool {
	return e.a == w.a && e.b&^0xffff == w.b && e.c&slotUsed != 0
}

// set stores the entry of w at loc.
func (e *slot) set(w words, loc Location) {
	pack := uint64(loc.Pack)
	e.a, e.b = w.a, w.b|pack&0xffff
	e.c = slotUsed | pack>>16<<52 | uint64(loc.Offset)<<26 | uint64(loc.Size)
	if loc.Read {
		e.c |= slotRead
	}
}

// location returns the location the slot holds.
func (e *slot) location() Location {
	return Location{
		Pack:   uint32(e.b&0xffff | e.c>>52&(1<<10-1)<<16), //nolint:gosec // 26 bits.
		Offset: uint32(e.c >> 26 & (MaxPackBytes - 1)),     //nolint:gosec // 26 bits.
		Size:   uint32(e.c & (MaxPackBytes - 1)),           //nolint:gosec // 26 bits.
		Read:   e.c&slotRead != 0,
	}
}
