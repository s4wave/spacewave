package refwalk

import (
	"context"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
)

// memVisitedKey stores a standard 32-byte block reference inline without heap
// pointers so Go's GC skips scanning the visited map and lookups allocate none.
type memVisitedKey struct {
	// hashType is the hash algorithm identifier from Hash.HashType.
	hashType int32
	// digest is the 32-byte hash digest.
	digest [32]byte
}

// memVisitedFastKey extracts a pointer-free key for a standard 32-byte
// BlockRef. Nil references or non-32-byte digests return ok=false so callers
// fall back to the marshaled key map.
func memVisitedFastKey(ref *block.BlockRef) (memVisitedKey, bool) {
	// Require a 32-byte hash digest to pack into the inline key.
	h := ref.GetHash()
	if h == nil || len(h.GetHash()) != 32 {
		return memVisitedKey{}, false
	}

	// Copy the hash type and 32-byte digest into the value key.
	k := memVisitedKey{hashType: int32(h.GetHashType())}
	copy(k.digest[:], h.GetHash())
	return k, true
}

// MemVisited is a Visited in memory, the Walker's default. It holds one entry
// per finished block, which grows with the graph walked: a walk of a graph too
// large for memory passes a Visited that stores its keys.
type MemVisited struct {
	// fast holds, by inline 32-byte ref key, a bit per type the block was read
	// as, indexed by bits. Storing keys by value avoids per-block heap strings
	// and keeps the map pointer-free for the garbage collector.
	fast map[memVisitedKey]uint64
	// slow holds non-32-byte or empty refs keyed by BlockRef.MapKey.
	slow map[string]uint64
	// bits holds the bit of each type name, the bit of "", a scan, first.
	bits map[string]uint64
}

// NewMemVisited constructs an empty MemVisited.
func NewMemVisited() *MemVisited {
	return &MemVisited{
		fast: make(map[memVisitedKey]uint64),
		bits: map[string]uint64{"": 1},
	}
}

// lookup returns the recorded type bitmask for ref.
func (m *MemVisited) lookup(ref *block.BlockRef) uint64 {
	if k, ok := memVisitedFastKey(ref); ok {
		return m.fast[k]
	}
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

	// Record the bit in the pointer-free map for standard 32-byte refs.
	if k, ok := memVisitedFastKey(key.Ref); ok {
		m.fast[k] |= bit
		return nil
	}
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
	var n uint64
	for _, types := range m.fast {
		if types == 1 {
			n++
		}
	}
	for _, types := range m.slow {
		if types == 1 {
			n++
		}
	}
	return n
}
