package s4db

import (
	"github.com/cespare/xxhash/v2"
)

// A run's filter is a blocked Bloom filter: 512-bit blocks, each key setting
// filterProbes bits in one block chosen by its hash, so a lookup touches one
// cache line. The hash is xxhash64 of the key, split into the block index and
// the bit positions, which every process computes alike.

// filterBlockBits is the bits in one filter block.
const filterBlockBits = 512

// filterProbes is the bits a key sets.
const filterProbes = 7

// filterShiftV2 selects the top 9 bits of the LCG state for S4R2 filters so
// every probe depends on carries from the full 64-bit hash rather than only
// the low 9 bits (which collapse to a ~22.3% false-positive rate).
const filterShiftV2 = 55

// filterMult is the odd 64-bit LCG multiplier used to step between probes.
const filterMult = 0x9e3779b97f4a7c15

// runFilter is a filter over the keys of one filter partition, held as its
// encoded bytes: filterBlockBits/8 bytes per block, bit i of a block in byte
// i/8 at bit i%8, the layout of little-endian 64-bit words. A lookup probes a
// cached partition in place, without decoding or copying it.
type runFilter struct {
	// b holds the bits.
	b []byte
}

// newRunFilter returns an empty filter sized for n keys at filterBitsPerKey.
func newRunFilter(n int) runFilter {
	blocks := max(1, (n*filterBitsPerKey+filterBlockBits-1)/filterBlockBits)
	return runFilter{b: make([]byte, blocks*filterBlockBits/8)}
}

// decodeRunFilter returns the filter encoded in b, read in place.
// b must not change while the filter is in use.
func decodeRunFilter(b []byte) runFilter {
	return runFilter{b: b}
}

// keyHash returns the hash the filters use for key.
func keyHash(key []byte) uint64 {
	return xxhash.Sum64(key)
}

// probe returns the first byte of the block for hash h and the hash itself,
// from which the bit positions follow.
func (f runFilter) probe(h uint64) (uint64, uint64) {
	blocks := uint64(len(f.b)) / (filterBlockBits / 8)
	return (h >> 32) % blocks * (filterBlockBits / 8), h
}

// addHash records a key using the legacy S4RN low-9-bit probe sequence.
func (f runFilter) addHash(h uint64) {
	base, h := f.probe(h)
	for range filterProbes {
		bit := h % filterBlockBits
		f.b[base+bit/8] |= 1 << (bit % 8)
		h = h*filterMult + 1
	}
}

// hasHash reports whether a key with hash h may have been added to a legacy
// S4RN filter.
func (f runFilter) hasHash(h uint64) bool {
	// Select the 512-bit block once so each probe avoids repeated bounds checks.
	const blockBytes = filterBlockBits / 8
	base, h := f.probe(h)
	blk := f.b[base : base+blockBytes : base+blockBytes]
	for range filterProbes {
		bit := h & (filterBlockBits - 1)
		if blk[bit>>3]&(1<<(bit&7)) == 0 {
			return false
		}
		h = h*filterMult + 1
	}
	return true
}

// addHashV2 records a key using the S4R2 top-9-bit probe sequence.
func (f runFilter) addHashV2(h uint64) {
	base, h := f.probe(h)
	for range filterProbes {
		bit := (h >> filterShiftV2) & (filterBlockBits - 1)
		f.b[base+bit/8] |= 1 << (bit % 8)
		h = h*filterMult + 1
	}
}

// hasHashV2 reports whether a key with hash h may have been added to an S4R2
// filter.
func (f runFilter) hasHashV2(h uint64) bool {
	// Select the 512-bit block once so each probe avoids repeated bounds checks.
	const blockBytes = filterBlockBits / 8
	base, h := f.probe(h)
	blk := f.b[base : base+blockBytes : base+blockBytes]
	for range filterProbes {
		bit := (h >> filterShiftV2) & (filterBlockBits - 1)
		if blk[bit>>3]&(1<<(bit&7)) == 0 {
			return false
		}
		h = h*filterMult + 1
	}
	return true
}

// encode returns the filter's bytes.
func (f runFilter) encode() []byte {
	return f.b
}
