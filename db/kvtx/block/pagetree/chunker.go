package kvtx_block_pagetree

import "encoding/binary"

const (
	// PageMinSize is the least encoded size of a page that ends by rule.
	PageMinSize = 512
	// PageTargetSize is the mean nominal size of a page whose keys share
	// little, which the boundary threshold sets.
	PageTargetSize = 2048
	// PageMaxSize is the greatest encoded size of a page whose keys each cost
	// at most pageMaxEntryNominal less the level's value budget.
	PageMaxSize = 8192
	// InlineValueLimit is the longest byte value stored inline in a leaf.
	InlineValueLimit = 1024

	// restartInterval is the number of entries between two restart points.
	restartInterval = 16
	// restartSize is the encoded size of one restart offset.
	restartSize = 4
	// pageFixedSize is the encoded size of a page's format, level and count.
	pageFixedSize = 6

	// MaxValueSize is the greatest value size a tree's leaves are cut for.
	MaxValueSize = 512

	// leafValueBudget is the least nominal encoded size of a leaf value. A
	// value of at most spillFloor bytes and every reference cost no more.
	leafValueBudget = 48
	// spillFloor is the longest inline value a full leaf never spills. With
	// its two-byte tag it costs exactly leafValueBudget.
	spillFloor = leafValueBudget - 2
	// childValueMin is the least encoded size of a child reference: a tag, a
	// hash type and a 20-byte digest.
	childValueMin = 22
	// childValueBudget is the greatest encoded size of a child reference with
	// a digest of at most 32 bytes.
	childValueBudget = 36

	// pageMaxEntryNominal is the greatest nominal size of one entry that
	// keeps a page within PageMaxSize.
	pageMaxEntryNominal = 1024
	// pageForceNominal is the nominal size at which a page ends whatever its
	// last key hashes to.
	pageForceNominal = PageMaxSize - pageMaxEntryNominal
)

// boundaryThreshold is the exclusive upper bound of the key hashes that end
// a page which has reached its least size: one key in twelve. It is the same
// wherever the key falls in its page, so whether a key ends a page depends
// on the page's start only through the least size and the forced size, and
// the pages after an insert fall back onto the stored boundaries.
const boundaryThreshold uint32 = 357913941

// boundaryValueSize is the greatest value size cut at boundaryThreshold. Twelve
// larger values would carry a page past the target size, so larger sizes raise
// the threshold in proportion and end a page after about as many bytes.
const boundaryValueSize = 128

// keyHash returns the boundary hash of a key on a level: FNV-1a over the key,
// seeded with the level and finished with the 32-bit Murmur3 mixer. It uses
// 32-bit arithmetic alone, so it gives the same boundaries on every runtime.
func keyHash(level uint8, key []byte) uint32 {
	// Seed the FNV-1a state with the level, so a key that ends a page on one
	// level does not end one on the next.
	h := uint32(2166136261) ^ uint32(level)
	h *= 16777619
	for _, b := range key {
		h ^= uint32(b)
		h *= 16777619
	}

	// Spread the state's low-order bias over all bits.
	h ^= h >> 16
	h *= 0x85ebca6b
	h ^= h >> 13
	h *= 0xc2b2ae35
	h ^= h >> 16
	return h
}

// chunker decides where the pages of one level end. Its state covers the open
// page alone and is a function of that page's keys, so the pages of a level
// are a function of the level's keys. See the package comment for the rule.
type chunker struct {
	// level is the level whose pages the chunker cuts.
	level uint8
	// valueMin and valueBudget are the least and the nominal encoded size of
	// an entry's value on this level.
	valueMin, valueBudget int
	// threshold is the exclusive upper bound of the key hashes that end a page.
	threshold uint32
	// count is the number of entries in the open page.
	count int
	// keySize is the encoded size of the key fields and restart offsets of
	// the open page's entries.
	keySize int
}

// newChunker returns a chunker with no open page for the pages of a level, in a
// tree whose leaves are cut for values of size bytes.
func newChunker(level uint8, size uint32) chunker {
	// Internal pages hold child references whatever the values are.
	if level != 0 {
		return chunker{level: level, valueMin: childValueMin, valueBudget: childValueBudget, threshold: boundaryThreshold}
	}

	// Count each leaf value at the tree's value size. At size zero that is the
	// tag of an empty inline value.
	c := chunker{valueMin: valueSize(int(size)), threshold: boundaryThreshold}
	c.valueBudget = max(leafValueBudget, c.valueMin)
	if size > boundaryValueSize {
		c.threshold = boundaryThreshold / boundaryValueSize * size
	}
	return c
}

// reset starts a new open page.
func (c *chunker) reset() {
	c.count, c.keySize = 0, 0
}

// low returns the encoded size of the open page with every value at valueMin.
func (c *chunker) low() int {
	return pageFixedSize + c.keySize + c.count*c.valueMin
}

// nominal returns the nominal encoded size of the open page.
func (c *chunker) nominal() int {
	return pageFixedSize + c.keySize + c.count*c.valueBudget
}

// add appends key to the open page and reports whether the page ends after
// it. The caller resets the chunker once it has closed the page.
func (c *chunker) add(key, prev []byte) bool {
	// Account the entry's exact key cost.
	c.account(key, prev)

	// A page never ends below the least size, and an internal page never
	// with one child, so every level is at most half the one below it.
	if c.low() < PageMinSize || c.level != 0 && c.count < 2 {
		return false
	}

	// End the page at the forced size or on a key under the threshold.
	return c.nominal() >= pageForceNominal || keyHash(c.level, key) < c.threshold
}

// account appends key to the open page without asking whether the page
// ends. A restart entry shares nothing with prev, the key before it.
func (c *chunker) account(key, prev []byte) {
	// Add the exact cost of the entry's key fields.
	shared := 0
	if c.count%restartInterval != 0 {
		shared = commonPrefix(prev, key)
	}
	c.keySize += keyCost(c.count, len(key), shared)
	c.count++
}

// measure returns the chunker of the same level and tree whose open page holds
// exactly entries.
func (c chunker) measure(entries []entry) chunker {
	c.reset()
	var prev []byte
	for i := range entries {
		c.account(entries[i].key, prev)
		prev = entries[i].key
	}
	return c
}

// keyCost returns the encoded size of the key fields of the entry at index in
// its page: the shared and unshared lengths and the suffix, and the restart
// offset of an entry that starts a restart run, which shares nothing.
func keyCost(index, keyLen, shared int) int {
	if index%restartInterval == 0 {
		return 1 + uvarintLen(uint64(keyLen)) + keyLen + restartSize //nolint:gosec // a length is not negative
	}
	return uvarintLen(uint64(shared)) + uvarintLen(uint64(keyLen-shared)) + keyLen - shared //nolint:gosec // shared is within the key length
}

// uvarintLen returns the encoded size of v as a uvarint.
func uvarintLen(v uint64) int {
	var buf [binary.MaxVarintLen64]byte
	return binary.PutUvarint(buf[:], v)
}

// commonPrefix returns the length of the longest common prefix of a and b.
func commonPrefix(a, b []byte) int {
	n := min(len(a), len(b))
	for i := range n {
		if a[i] != b[i] {
			return i
		}
	}
	return n
}
