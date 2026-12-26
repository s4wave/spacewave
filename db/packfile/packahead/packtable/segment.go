package packtable

// segmentSlots is how many entries a segment has room for in 64 KiB.
const segmentSlots = 65536 / 24

// maxFilled is how many slots of a segment may be in use or dropped before it
// is replaced. The rest stay empty, which keeps the walks short and ends them.
const maxFilled = segmentSlots * 3 / 4

// compactLive is how many live entries a full segment may hold and still be
// compacted instead of split. A table that keeps replacing entries at a constant
// size then keeps its segments, where splitting them would double its memory. A
// compaction copies at most seven entries for each one it makes room for.
const compactLive = maxFilled * 7 / 8

// segment is one part of a partition, small enough to copy under a lock.
type segment struct {
	// segmentMemory holds the entries. The slots stay outside the segment, so
	// the garbage collector never scans them.
	segmentMemory
	// depth is how many hash bits after the partition's its keys share.
	depth uint
	// filled counts the slots that hold an entry or a dropped one.
	filled int
	// live counts the slots that hold an entry.
	live int
}

// newSegment returns an empty segment whose keys share depth hash bits, in the
// table's file if it has one.
func (t *Table) newSegment(depth uint) *segment {
	if t.file != nil {
		return &segment{segmentMemory: t.file.take(), depth: depth}
	}
	return &segment{segmentMemory: segmentMemory{slots: new([segmentSlots]slot)}, depth: depth}
}

// home returns the slot where the walk for hash starts. It reads the low hash
// bits, which never choose a segment.
func home(hash uint64) int {
	return int(uint64(uint32(hash)) * segmentSlots >> 32) //nolint:gosec // the low 32 bits, scaled below segmentSlots.
}

// find walks from w's home and returns the slot holding w's entry. Without one,
// it returns the slot a new entry goes into: the first dropped one of the walk,
// or else the empty one that ended it.
func (s *segment) find(w words) (int, bool) {
	free := -1
	for i := home(w.hash); ; i = after(i) {
		e := &s.slots[i]
		switch {
		case e.isEmpty():
			if free >= 0 {
				return free, false
			}
			return i, false
		case e.isDropped():
			if free < 0 {
				free = i
			}
		case e.holds(w):
			return i, true
		}
	}
}

// set stores loc under w in slot i, which find returned.
func (s *segment) set(i int, w words, loc Location) {
	// Count the slot when it held no entry.
	e := &s.slots[i]
	if e.isEmpty() {
		s.filled++
	}
	if e.isEmpty() || e.isDropped() {
		s.live++
	}
	e.set(w, loc)
}

// drop forgets the entry in slot i. The slot stays passable for the walks that
// cross it, unless the next one is empty and ends them anyway. Then it and the
// dropped slots before it become empty.
func (s *segment) drop(i int) {
	// Keep a mark while a walk may continue past the slot.
	s.live--
	s.slots[i] = droppedSlot
	if !s.slots[after(i)].isEmpty() {
		return
	}

	// Empty the dropped slots no walk needs to cross.
	for s.slots[i].isDropped() {
		s.slots[i] = slot{}
		s.filled--
		if i--; i < 0 {
			i = segmentSlots - 1
		}
	}
}

// copyLive copies every entry into the segment dst returns for its hash. Each
// one has room and holds no entry with the same key.
func (s *segment) copyLive(t *Table, dst func(hash uint64) *segment) {
	for i := range s.slots {
		// Skip a slot without an entry.
		e := &s.slots[i]
		if e.isEmpty() || e.isDropped() {
			continue
		}

		// Copy the entry into the first empty slot of its walk.
		hash := t.hash(e.a, e.b&^0xffff)
		to := dst(hash)
		j := home(hash)
		for !to.slots[j].isEmpty() {
			j = after(j)
		}
		to.slots[j] = *e
		to.filled++
		to.live++
	}
}

// after returns the slot after i in a walk, which wraps around.
func after(i int) int {
	if i++; i == segmentSlots {
		return 0
	}
	return i
}
