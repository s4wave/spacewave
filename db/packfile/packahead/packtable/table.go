// Package packtable locates values in numbered packs through a flat hash table
// that grows one small segment at a time.
//
// An entry takes 24 bytes and holds no pointer, so the garbage collector never
// scans the entries. A hash of the key chooses a segment through a directory
// and a slot in the segment, and a lookup walks forward from that slot to the
// first one never used. A segment that fills is compacted or splits in two, so
// making room copies at most one segment and, when a partition's directory
// doubles, one pointer for each of its segments.
//
// # Exactness
//
// An entry keeps 112 of a key's 128 bits and folds the other 16 into them under
// a secret seed. Two keys that share an entry's bits would be taken for one
// another. For keys that are digests, the chance that any two of 15 million do
// is below 1 in 10^19.
package packtable

import (
	"crypto/rand"
	"encoding/binary"
	"math/bits"
	"slices"
	"sync"
)

// maxPartitionBits bounds the partitions of a table, which are the most Load
// calls that can store at once.
const maxPartitionBits = 6

// maxPooledLoadScratchEntries caps the slice capacity returned to
// loadScratches so one unusually large pack does not pin oversized scratch
// buffers across subsequent Load calls.
const maxPooledLoadScratchEntries = 1 << 14

// Table locates values by key. One goroutine uses it at a time, except that
// several may call Load at once while none calls anything else.
type Table struct {
	// seed keys the hash and the folded key bits, so nobody who chooses keys
	// can choose where they land.
	seed [2]uint64
	// bits is how many leading hash bits choose the partition.
	bits uint
	// parts hold the entries, split by the leading hash bits.
	parts []partition
	// file holds the segments, or is nil while they are on the heap.
	file *file
}

// partition holds the entries whose hashes share their leading bits.
type partition struct {
	// mtx serializes the Load calls that store into the partition.
	mtx sync.Mutex
	// live counts the entries.
	live int
	// depth is how many hash bits after the partition's index the directory.
	depth uint
	// dir maps those bits to segments. A segment that shares fewer bits fills
	// a run of neighboring places. It is empty until the first entry.
	dir []*segment
}

// New constructs an empty Table for at least entries values. More entries only
// cost the splits that make room for them. It allocates segments as values
// arrive.
func New(entries int) *Table {
	// Draw the seed. Its second word is odd, which folding needs.
	var seed [16]byte
	_, _ = rand.Read(seed[:]) // It never fails.
	t := &Table{seed: [2]uint64{binary.BigEndian.Uint64(seed[:8]), binary.BigEndian.Uint64(seed[8:]) | 1}}

	// Widen it until each partition starts with about one full segment.
	for t.bits < maxPartitionBits && entries>>t.bits > maxFilled {
		t.bits++
	}
	t.parts = make([]partition, 1<<t.bits)
	return t
}

// Len returns how many values the table locates.
func (t *Table) Len() int {
	n := 0
	for i := range t.parts {
		n += t.parts[i].live
	}
	return n
}

// Get returns the location of k's value, and whether the table has one.
func (t *Table) Get(k Key) (Location, bool) {
	// Find the segment that would hold k.
	w := t.words(k)
	p := t.partition(w.hash)
	if len(p.dir) == 0 {
		return Location{}, false
	}

	// Find the entry in it.
	s := p.segment(w.hash << t.bits)
	i, found := s.find(w)
	if !found {
		return Location{}, false
	}
	return s.slots[i].location(), true
}

// Put locates k's value at loc, replacing any earlier location.
func (t *Table) Put(k Key, loc Location) {
	w := t.words(k)
	t.partition(w.hash).put(t, w, loc, false)
}

// Delete forgets k's value and reports whether the table located it.
func (t *Table) Delete(k Key) bool {
	// Find the entry.
	w := t.words(k)
	p := t.partition(w.hash)
	if len(p.dir) == 0 {
		return false
	}
	s := p.segment(w.hash << t.bits)
	i, found := s.find(w)
	if !found {
		return false
	}

	// Drop it.
	s.drop(i)
	p.live--
	return true
}

// Load locates every entry of one or more packs. When the table already locates
// a key, the entry with the higher pack number stays, and of two in the same
// pack the later one, so the order of concurrent Load calls does not matter.
func (t *Table) Load(entries []Entry) {
	// Take the scratch of a finished call.
	scratch, _ := loadScratches.Get().(*loadScratch)
	if scratch == nil {
		scratch = new(loadScratch)
	}
	defer putLoadScratch(scratch)
	scratch.words = slices.Grow(scratch.words[:0], len(entries))[:len(entries)]
	scratch.order = slices.Grow(scratch.order[:0], len(entries))[:len(entries)]
	ws, order := scratch.words, scratch.order

	// Count the entries of each partition, after one leading zero.
	var starts [1<<maxPartitionBits + 1]int
	for i := range entries {
		ws[i] = t.words(entries[i].Key)
		starts[ws[i].hash>>1>>(63-t.bits)+1]++
	}

	// Order the entries by partition, keeping their order within one.
	for i := range t.parts {
		starts[i+1] += starts[i]
	}
	next := starts
	for i := range entries {
		part := ws[i].hash >> 1 >> (63 - t.bits)
		order[next[part]] = i
		next[part]++
	}

	// Store each partition's entries under one hold of its lock.
	for i := range t.parts {
		if starts[i] == starts[i+1] {
			continue
		}
		p := &t.parts[i]
		p.mtx.Lock()
		for _, j := range order[starts[i]:starts[i+1]] {
			p.put(t, ws[j], entries[j].Location, true)
		}
		p.mtx.Unlock()
	}
}

// loadScratch is what one Load call orders its entries in.
type loadScratch struct {
	// words are the entries' stored keys.
	words []words
	// order lists the entries by partition.
	order []int
}

// loadScratches keeps the scratch of finished Load calls for later ones, since
// opening a log loads thousands of packs.
var loadScratches sync.Pool

// putLoadScratch returns scratch to loadScratches unless either slice exceeds
// maxPooledLoadScratchEntries.
func putLoadScratch(scratch *loadScratch) {
	// Drop oversized scratches so one huge pack does not bloat the pool.
	if scratch == nil || cap(scratch.words) > maxPooledLoadScratchEntries || cap(scratch.order) > maxPooledLoadScratchEntries {
		return
	}

	// Reset lengths while keeping bounded backing capacity for reuse.
	scratch.words = scratch.words[:0]
	scratch.order = scratch.order[:0]
	loadScratches.Put(scratch)
}

// words is a key as an entry stores it, and its hash.
type words struct {
	// a is the key's first 8 bytes, with its last 2 folded in.
	a uint64
	// b is the next 6 bytes, above 16 zero bits.
	b uint64
	// hash chooses the partition, the segment and the slot.
	hash uint64
}

// words returns how the table stores and places k.
func (t *Table) words(k Key) words {
	// Fold the last two bytes into the first word. The odd seed keeps keys that
	// differ only there apart.
	last := binary.BigEndian.Uint64(k[8:])
	a := binary.BigEndian.Uint64(k[:8]) ^ last&0xffff*t.seed[1]
	b := last &^ 0xffff
	return words{a: a, b: b, hash: t.hash(a, b)}
}

// hash mixes the stored words of a key under the seed.
func (t *Table) hash(a, b uint64) uint64 {
	hi, lo := bits.Mul64(a^t.seed[0], b^t.seed[1])
	hi, lo = bits.Mul64(hi^lo^t.seed[1], 0x9e3779b97f4a7c15)
	return hi ^ lo
}

// partition returns the partition of the keys with hash.
func (t *Table) partition(hash uint64) *partition {
	return &t.parts[hash>>1>>(63-t.bits)]
}

// segment returns the segment for rest, a hash shifted past the partition's
// bits. The directory is not empty.
func (p *partition) segment(rest uint64) *segment {
	return p.dir[rest>>1>>(63-p.depth)]
}

// span returns how many places of the directory s fills.
func (p *partition) span(s *segment) int {
	return 1 << (p.depth - s.depth)
}

// put stores loc under w, splitting or compacting full segments until it fits.
// With newest set, an entry of a higher pack stays.
func (p *partition) put(t *Table, w words, loc Location, newest bool) {
	// Allocate the partition's first segment.
	if len(p.dir) == 0 {
		p.dir = []*segment{t.newSegment(0)}
	}
	rest := w.hash << t.bits
	for {
		// Replace the key's entry, or fill a slot while the segment has room.
		s := p.segment(rest)
		i, found := s.find(w)
		switch {
		case found && newest && s.slots[i].location().Pack > loc.Pack:
			return
		case found || s.slots[i].isDropped() || s.filled < maxFilled:
			if !found {
				p.live++
			}
			s.set(i, w, loc)
			return
		}

		// Make room, then look again.
		p.makeRoom(t, s, rest)
	}
}

// makeRoom replaces the full segment s, which holds the keys whose shifted hash
// is near rest. When its live entries leave enough room, one new segment takes
// them. Otherwise two do, split by the next hash bit.
func (p *partition) makeRoom(t *Table, s *segment, rest uint64) {
	// Give s's memory back once the directory no longer names it.
	if t.file != nil {
		defer func() { t.file.put(s.segmentMemory) }()
	}

	// Leave the dropped entries behind while that makes enough room.
	first := int(rest>>1>>(63-p.depth)) &^ (p.span(s) - 1) //nolint:gosec // below the directory's length.
	if s.live <= compactLive {
		next := t.newSegment(s.depth)
		s.copyLive(t, func(uint64) *segment { return next })
		for i := range p.span(s) {
			p.dir[first+i] = next
		}
		return
	}

	// Double the directory when s already has a place of its own.
	if s.depth == p.depth {
		dir := make([]*segment, 2*len(p.dir))
		for i, seg := range p.dir {
			dir[2*i], dir[2*i+1] = seg, seg
		}
		p.dir, p.depth, first = dir, p.depth+1, 2*first
	}

	// Split s by the next hash bit into the two halves of its run.
	pair := [2]*segment{t.newSegment(s.depth + 1), t.newSegment(s.depth + 1)}
	s.copyLive(t, func(hash uint64) *segment {
		return pair[hash<<t.bits<<s.depth>>63]
	})
	half := p.span(s) / 2
	for i := range half {
		p.dir[first+i], p.dir[first+half+i] = pair[0], pair[1]
	}
}
