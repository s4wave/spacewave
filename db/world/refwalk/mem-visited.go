package refwalk

import (
	"context"
	"encoding/binary"
	"math"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
)

// visitedSlot packs one 32-byte block digest and its non-zero 16-bit type mask
// into 34 bytes with zero padding and no pointers so Go's GC skips scanning the
// backing slice. mask == 0 denotes an empty slot.
type visitedSlot struct {
	digest [32]byte
	mask   uint16
}

// visitedTable is a compact exact open-addressed linear-probing table for
// 32-byte digests sharing a single hashType. Above 65,536 slots it grows by
// 1.5x at 85% load to avoid 2x doubling spikes during multi-million-block walks.
type visitedTable struct {
	slots []visitedSlot
	count int
}

const (
	visitedInitialSlots = 64
	visitedDoubleCutoff = 65536
)

// visitedSlotIndex maps a uniformly distributed 32-byte cryptographic digest
// into [0, n) using Lemire fast-range reduction without division.
func visitedSlotIndex(digest *[32]byte, n int) int {
	if n <= 0 {
		return 0
	}
	h := binary.LittleEndian.Uint32(digest[:4])
	return int((uint64(h) * uint64(n)) >> 32)
}

// get returns the recorded 16-bit type mask for digest, or 0 if absent.
func (t *visitedTable) get(digest *[32]byte) uint16 {
	n := len(t.slots)
	if n == 0 {
		return 0
	}
	idx := visitedSlotIndex(digest, n)
	for {
		slot := &t.slots[idx]
		if slot.mask == 0 {
			return 0
		}
		if slot.digest == *digest {
			return slot.mask
		}
		idx++
		if idx == n {
			idx = 0
		}
	}
}

// addBit records bit (must be non-zero) for digest, growing the table before
// load exceeds 85%.
func (t *visitedTable) addBit(digest *[32]byte, bit uint16) {
	// Grow before inserting if load would exceed 85% (leaving at least one empty slot).
	if len(t.slots) == 0 || (t.count+1)*100 > len(t.slots)*85 || t.count+1 >= len(t.slots) {
		t.grow()
	}

	// Probe linearly until matching digest or an empty slot is found.
	n := len(t.slots)
	idx := visitedSlotIndex(digest, n)
	for {
		slot := &t.slots[idx]
		if slot.mask == 0 {
			slot.digest = *digest
			slot.mask = bit
			t.count++
			return
		}
		if slot.digest == *digest {
			slot.mask |= bit
			return
		}
		idx++
		if idx == n {
			idx = 0
		}
	}
}

// grow allocates a larger slot slice (2x up to visitedDoubleCutoff, then 1.5x)
// and rehashes every occupied slot into it.
func (t *visitedTable) grow() {
	// Choose the next capacity, keeping 1.5x growth for large tables.
	nextCap := visitedInitialSlots
	if cur := len(t.slots); cur > 0 {
		if cur < visitedDoubleCutoff {
			nextCap = cur * 2
		} else {
			nextCap = cur + cur/2
		}
	}

	// Reinsert all occupied entries into the new slice.
	next := make([]visitedSlot, nextCap)
	for i := range t.slots {
		src := &t.slots[i]
		if src.mask == 0 {
			continue
		}
		idx := visitedSlotIndex(&src.digest, nextCap)
		for next[idx].mask != 0 {
			idx++
			if idx == nextCap {
				idx = 0
			}
		}
		next[idx] = *src
	}
	t.slots = next
}

// memVisitedKey identifies a 32-byte block reference in the rare wide-mask
// overflow map when a walk registers more than 16 distinct type names.
type memVisitedKey struct {
	hashType int32
	digest   [32]byte
}

// memVisitedFastKey extracts the hash type and 32-byte digest for a standard
// BlockRef. Nil references or non-32-byte digests return ok=false so callers
// fall back to the marshaled key map.
func memVisitedFastKey(ref *block.BlockRef) (hashType int32, digest [32]byte, ok bool) {
	// Require a 32-byte hash digest to pack into the inline key.
	h := ref.GetHash()
	if h == nil || len(h.GetHash()) != 32 {
		return 0, [32]byte{}, false
	}

	// Copy the hash type and 32-byte digest onto the stack.
	copy(digest[:], h.GetHash())
	return int32(h.GetHashType()), digest, true
}

// MemVisited is a Visited in memory, the Walker's default. It holds one entry
// per finished block, which grows with the graph walked: a walk of a graph too
// large for memory passes a Visited that stores its keys.
type MemVisited struct {
	// fast holds, per hashType, a compact exact table mapping 32-byte digests
	// to their lower 16 type bits without heap pointers.
	fast map[int32]*visitedTable
	// wide holds upper type bits (>= 1<<16) for 32-byte refs if a walk ever
	// registers more than 16 distinct type names.
	wide map[memVisitedKey]uint64
	// slow holds non-32-byte or empty refs keyed by BlockRef.MapKey.
	slow map[string]uint64
	// bits holds the bit of each type name, the bit of "", a scan, first.
	bits map[string]uint64
}

// NewMemVisited constructs an empty MemVisited.
func NewMemVisited() *MemVisited {
	return &MemVisited{
		fast: make(map[int32]*visitedTable, 2),
		bits: map[string]uint64{"": 1},
	}
}

// lookup returns the recorded type bitmask for ref.
func (m *MemVisited) lookup(ref *block.BlockRef) uint64 {
	// Fast path for standard 32-byte digests.
	if ht, digest, ok := memVisitedFastKey(ref); ok {
		var mask uint64
		if tbl := m.fast[ht]; tbl != nil {
			mask = uint64(tbl.get(&digest))
		}
		if m.wide != nil {
			mask |= m.wide[memVisitedKey{hashType: ht, digest: digest}]
		}
		return mask
	}

	// Slow path for non-32-byte or empty refs.
	if m.slow == nil {
		return 0
	}
	return m.slow[ref.MapKey()]
}

// Finished reports, for each key, whether a walk finished it.
func (m *MemVisited) Finished(_ context.Context, keys []VisitKey) ([]bool, error) {
	out := make([]bool, len(keys))
	for i, key := range keys {
		bit := m.bits[key.Type]
		out[i] = bit != 0 && m.lookup(key.Ref)&bit != 0
	}
	return out, nil
}

// Finish records that a walk finished key. It holds up to 64 type names,
// which no schema approaches.
func (m *MemVisited) Finish(_ context.Context, key VisitKey) error {
	// Assign a stable bit for each type name up to 64 distinct types.
	bit, ok := m.bits[key.Type]
	if !ok {
		if len(m.bits) == 64 {
			return errors.Errorf("more than 64 block types, at %s", key.Type)
		}
		bit = 1 << len(m.bits)
		m.bits[key.Type] = bit
	}

	// Record the bit in the compact table for standard 32-byte refs.
	if ht, digest, ok := memVisitedFastKey(key.Ref); ok {
		if bit <= math.MaxUint16 {
			tbl := m.fast[ht]
			if tbl == nil {
				tbl = &visitedTable{}
				m.fast[ht] = tbl
			}
			tbl.addBit(&digest, uint16(bit))
			return nil
		}
		if m.wide == nil {
			m.wide = make(map[memVisitedKey]uint64)
		}
		m.wide[memVisitedKey{hashType: ht, digest: digest}] |= bit
		return nil
	}

	// Fall back to the string-keyed map for non-32-byte refs.
	if m.slow == nil {
		m.slow = make(map[string]uint64)
	}
	m.slow[key.Ref.MapKey()] |= bit
	return nil
}

// Reached reports whether a walk finished ref under a type, and whether one
// finished it by scanning.
func (m *MemVisited) Reached(_ context.Context, ref *block.BlockRef) (typed, scanned bool, err error) {
	typed, scanned = m.Seen(ref)
	return typed, scanned, nil
}

// Seen is Reached without a context, which memory does not need.
func (m *MemVisited) Seen(ref *block.BlockRef) (typed, scanned bool) {
	types := m.lookup(ref)
	return types&^1 != 0, types&1 != 0
}

// ScannedOnly returns how many blocks walks finished by scanning alone and
// under no type.
func (m *MemVisited) ScannedOnly() uint64 {
	// Count entries in the compact tables whose only recorded bit is scan (1).
	var n uint64
	for ht, tbl := range m.fast {
		for i := range tbl.slots {
			slot := &tbl.slots[i]
			if slot.mask != 1 {
				continue
			}
			if m.wide != nil && m.wide[memVisitedKey{hashType: ht, digest: slot.digest}] != 0 {
				continue
			}
			n++
		}
	}

	// Include non-32-byte entries recorded only as scanned.
	for _, types := range m.slow {
		if types == 1 {
			n++
		}
	}
	return n
}
