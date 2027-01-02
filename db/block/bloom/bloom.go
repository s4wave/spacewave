package bloom

import (
	"math"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/block/bitset"
)

// maxHashes bounds the hash functions of a filter. A filter of k functions has
// a false-positive rate near 2^-k, so no useful filter has more, and each
// lookup runs them all. A stored filter names its own count, up to 2^32.
const maxHashes = 64

// Filter is the runtime bloom filter used by block metadata.
type Filter struct {
	words []uint64
	m     uint
	k     uint
}

// NewFilter creates a bloom filter sized for n entries and p false-positive
// rate. A stored filter holds its size as a uint32, so a filter that would need
// more bits gets the largest size and a higher false-positive rate. Its size
// must survive encoding: a lookup at another size misses keys the filter holds.
func NewFilter(n uint, p float64) *Filter {
	// Normalize the entry count and false-positive rate for filter sizing.
	if n == 0 {
		n = 1
	}
	if p <= 0 || p >= 1 {
		p = 0.1
	}

	// Calculate the bloom filter bit count and number of hash functions.
	bits := math.Ceil(-float64(n) * math.Log(p) / (math.Ln2 * math.Ln2))
	m := uint(min(max(bits, 1), math.MaxUint32))
	k := uint(min(max(math.Ceil(float64(m)/float64(n)*math.Ln2), 1), maxHashes))
	return &Filter{
		words: make([]uint64, (m+63)/64),
		m:     m,
		k:     k,
	}
}

// From constructs a runtime bloom filter from serialized words. It returns nil
// for an empty filter, and ErrInconsistentBloom if the words hold fewer than m
// bits, because a lookup would index past the words. It returns
// ErrTooManyHashes for more than maxHashes hash functions.
func From(words []uint64, m, k uint) (*Filter, error) {
	// An empty filter is none, and one whose words are short of m is refused.
	if len(words) == 0 || m == 0 || k == 0 {
		return nil, nil
	}
	if uint64(m) > uint64(len(words))*64 {
		return nil, ErrInconsistentBloom
	}
	if k > maxHashes {
		return nil, ErrTooManyHashes
	}

	// Copy the words so the filter owns them.
	cp := make([]uint64, len(words))
	copy(cp, words)
	return &Filter{words: cp, m: m, k: k}, nil
}

// NewBloom constructs a new bloom object from an existing bloom.
// If input is nil, returns nil.
func NewBloom(bl *Filter) *BloomFilter {
	if bl == nil {
		return nil
	}
	return &BloomFilter{
		K:      uint32(bl.K()),                                 //nolint:gosec
		M:      uint32(bl.Cap()),                               //nolint:gosec
		BitSet: bitset.NewBitset(bl.Words(), uint32(bl.Cap())), //nolint:gosec
	}
}

// NewBloomBlock constructs a new Bloom block.
func NewBloomBlock() block.Block {
	return &BloomFilter{}
}

// IsNil checks if the object is nil.
func (b *BloomFilter) IsNil() bool {
	return b == nil
}

// IsEmpty checks if the bloom filter is empty.
func (b *BloomFilter) IsEmpty() bool {
	m := b.GetM()
	k := b.GetK()
	return b == nil || k == 0 || m == 0 || len(b.GetBitSet().GetSet()) == 0
}

// Clone clones the bloom filter block.
func (b *BloomFilter) Clone() *BloomFilter {
	if b == nil {
		return nil
	}
	return &BloomFilter{
		K:      b.K,
		M:      b.M,
		BitSet: b.GetBitSet().Clone(),
	}
}

// ToBloomFilter converts the bloom block into a BloomFilter.
// Returns nil, which callers read as a pack without a filter, if the block is
// empty or ParseFilter refuses it.
func (b *BloomFilter) ToBloomFilter() *Filter {
	f, _ := b.ParseFilter()
	return f
}

// ParseFilter converts the bloom block into a BloomFilter. It returns nil if
// empty, and the error of From if it is not a usable filter.
func (b *BloomFilter) ParseFilter() (*Filter, error) {
	// An empty block holds no filter.
	if b.IsEmpty() {
		return nil, nil
	}

	// Build the filter from the block's words and shape.
	m := uint(b.GetM())
	k := uint(b.GetK())
	return From(b.GetBitSet().GetSet(), m, k)
}

// K returns the number of hash functions.
func (f *Filter) K() uint {
	return f.k
}

// Cap returns the number of bits in the filter.
func (f *Filter) Cap() uint {
	return f.m
}

// Words returns the underlying bitset words.
func (f *Filter) Words() []uint64 {
	return f.words
}

// Add inserts a key.
func (f *Filter) Add(key []byte) {
	f.AddKey(NewKey(key))
}

// AddKey inserts a hashed key.
func (f *Filter) AddKey(key Key) {
	for i := uint(0); i < f.k; i++ {
		f.setBit((key.h1 + uint64(i)*key.h2) % uint64(f.m))
	}
}

// AddString inserts a key string.
func (f *Filter) AddString(key string) {
	f.Add([]byte(key))
}

// Test checks if a key may be present.
func (f *Filter) Test(key []byte) bool {
	return f.TestKey(NewKey(key))
}

// TestKey checks if a hashed key may be present.
func (f *Filter) TestKey(key Key) bool {
	for i := uint(0); i < f.k; i++ {
		if !f.hasBit((key.h1 + uint64(i)*key.h2) % uint64(f.m)) {
			return false
		}
	}
	return true
}

// TestString checks if a key string may be present.
func (f *Filter) TestString(key string) bool {
	return f.Test([]byte(key))
}

// Copy returns a deep copy of the filter.
func (f *Filter) Copy() *Filter {
	cp, _ := From(f.words, f.m, f.k)
	return cp
}

// Merge ORs another filter into this filter.
func (f *Filter) Merge(other *Filter) error {
	if f == nil || other == nil || f.m != other.m || f.k != other.k || len(f.words) != len(other.words) {
		return ErrIncompatibleBloom
	}
	for i := range f.words {
		f.words[i] |= other.words[i]
	}
	return nil
}

// EstimateFalsePositiveRate estimates the false-positive rate for the filter shape.
func EstimateFalsePositiveRate(m, k, n uint) float64 {
	if m == 0 || k == 0 {
		return 1
	}
	return math.Pow(1-math.Exp(-float64(k)*float64(n)/float64(m)), float64(k))
}

func (f *Filter) setBit(idx uint64) {
	f.words[idx/64] |= uint64(1) << (idx % 64)
}

func (f *Filter) hasBit(idx uint64) bool {
	return f.words[idx/64]&(uint64(1)<<(idx%64)) != 0
}

var _ block.Block = (*BloomFilter)(nil)
