package kvtx_block_pagetree

import (
	"bytes"
	"encoding/binary"
	"math"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/block/blob"
)

// pageFormat is the first byte of every page.
const pageFormat = 1

// pageHeaderSize is the encoded size of a page's format and level.
const pageHeaderSize = 2

// maxPageBytes is the greatest encoded size decodePage accepts. It keeps
// every offset, length and tag of a page within 31 bits, so the entry index
// holds them in uint32 fields on every platform.
const maxPageBytes = math.MaxInt32>>kindBits - 1

// minEntrySize is the least encoded size of an entry: one byte each for its
// shared length, suffix length and tag, and a key suffix of one byte.
const minEntrySize = 4

// pageHeapSize is the heap size of a Page without its buffers.
const pageHeapSize = 64

// Page is one page of the tree: a block holding sorted, prefix-compressed
// entries. A leaf page holds keys with their values, and an internal page
// holds the first key and the reference of each child page. The package
// comment states the encoding.
//
// A decoded page keeps its encoded bytes and an index of its entries, and
// reads keys and values in place. It is never written after it is decoded or
// built, so transactions share one decoded page.
type Page struct {
	// data is the encoded page.
	data []byte
	// level is the page's level: 0 for a leaf.
	level uint8
	// index locates each entry in data.
	index []pageEntry
}

// pageEntry locates one entry in a page's data.
type pageEntry struct {
	// suffix is the offset of the entry's key suffix.
	suffix uint32
	// shared is the number of key bytes shared with the previous entry.
	shared uint32
	// unshared is the length of the key suffix. The payload follows it.
	unshared uint32
	// tag is the payload's length and kind.
	tag uint32
}

// NewPageBlock constructs an empty page block.
func NewPageBlock() block.Block {
	return &Page{}
}

// Len returns the number of entries in the page.
func (p *Page) Len() int {
	return len(p.index)
}

// Level returns the page's level, which is 0 for a leaf page.
func (p *Page) Level() int {
	return int(p.level)
}

// EncodedSize returns the size of the page's encoding.
func (p *Page) EncodedSize() int {
	return max(len(p.data), pageFixedSize)
}

// Key returns a copy of the key of entry i.
func (p *Page) Key(i int) []byte {
	return p.appendKey(nil, i)
}

// appendKey sets dst to the key of entry i, reusing its capacity, and returns
// it. It rebuilds the key from the entry's restart point.
func (p *Page) appendKey(dst []byte, i int) []byte {
	dst = dst[:0]
	for j := i - i%restartInterval; j <= i; j++ {
		dst = p.nextKey(dst, j)
	}
	return dst
}

// nextKey turns prev, the key of entry i-1, into the key of entry i and
// returns it. A restart entry ignores prev's contents.
func (p *Page) nextKey(prev []byte, i int) []byte {
	e := &p.index[i]
	return append(prev[:e.shared], p.data[e.suffix:e.suffix+e.unshared]...)
}

// kind returns how entry i stores its value.
func (p *Page) kind(i int) valueKind {
	return valueKind(p.index[i].tag & (1<<kindBits - 1))
}

// payload returns the encoded value of entry i. It aliases the page.
func (p *Page) payload(i int) []byte {
	e := &p.index[i]
	start := e.suffix + e.unshared
	return p.data[start : start+e.tag>>kindBits : start+e.tag>>kindBits]
}

// restartKey returns the whole key of restart run r, which the run's first
// entry stores unshared. It aliases the page.
func (p *Page) restartKey(r int) []byte {
	e := &p.index[r*restartInterval]
	return p.data[e.suffix : e.suffix+e.unshared]
}

// low returns the least encoded size of a page with this page's keys: its
// size with each value at valueMin bytes, as the chunker counts it.
func (p *Page) low(valueMin int) int {
	size := max(len(p.data), pageFixedSize)
	for i := range p.index {
		size += valueMin - valueSize(int(p.index[i].tag>>kindBits))
	}
	return size
}

// search returns the index of the first entry whose key is not less than key,
// which is Len when every key is less, and whether that entry's key equals
// key. It compares in place and allocates nothing.
func (p *Page) search(key []byte) (int, bool) {
	// Find the last restart run whose first key is not greater than key.
	lo, hi := 0, (len(p.index)+restartInterval-1)/restartInterval
	for lo < hi {
		mid := int(uint(lo+hi) >> 1)
		if bytes.Compare(p.restartKey(mid), key) <= 0 {
			lo = mid + 1
		} else {
			hi = mid
		}
	}
	if lo == 0 {
		return 0, false
	}

	// Compare the run's first key, which the run's other keys build on.
	i := (lo - 1) * restartInterval
	first := p.restartKey(lo - 1)
	matched := commonPrefix(first, key)
	if matched == len(first) && matched == len(key) {
		return i, true
	}

	// Scan the rest of the run. Every key passed is less than key and shares
	// its first matched bytes with it.
	end := min(i+restartInterval, len(p.index))
	for i++; i < end; i++ {
		e := &p.index[i]
		shared := int(e.shared)
		if shared > matched {
			continue
		}
		if shared < matched {
			return i, false
		}

		// The entry agrees with key up to matched: compare its suffix.
		suffix := p.data[e.suffix : e.suffix+e.unshared]
		rest := key[matched:]
		n := commonPrefix(suffix, rest)
		switch {
		case n == len(rest):
			return i, n == len(suffix)
		case n < len(suffix) && suffix[n] > rest[n]:
			return i, false
		}
		matched += n
	}
	return end, false
}

// childIndex returns the index of the child page that covers key: the last
// entry whose key is not greater than key, or the first child for a key
// before every entry.
func (p *Page) childIndex(key []byte) int {
	i, found := p.search(key)
	if found || i == 0 {
		return i
	}
	return i - 1
}

// decodePage indexes and checks the encoded page in data, which the page
// takes ownership of.
func decodePage(data []byte) (*Page, error) {
	// Read the fixed fields. A page holds at least one entry, and no more
	// than its bytes have room for, so the count fits an int on every
	// platform before it sizes the index.
	if len(data) < pageFixedSize || len(data) > maxPageBytes || data[0] != pageFormat {
		return nil, errors.Wrap(ErrMalformedPage, "header")
	}
	rawCount := binary.LittleEndian.Uint32(data[len(data)-4:])
	if rawCount == 0 || uint64(rawCount) > uint64(len(data)/minEntrySize) {
		return nil, errors.Wrap(ErrMalformedPage, "entry count")
	}

	// Locate the restart array, which leaves room for every entry.
	count := int(rawCount) //nolint:gosec // rawCount is at most len(data)
	restarts := (count + restartInterval - 1) / restartInterval
	end := len(data) - 4 - restarts*restartSize
	if end-pageHeaderSize < count*minEntrySize {
		return nil, errors.Wrap(ErrMalformedPage, "entry count")
	}

	// Index every entry, checking that its key follows the previous one and
	// that it is encoded the one way the format allows.
	p := &Page{data: data, level: data[1], index: make([]pageEntry, count)}
	var prev []byte
	off := pageHeaderSize
	for i := range p.index {
		// A restart entry sits at the offset its restart slot records.
		restart := i%restartInterval == 0
		if restart && binary.LittleEndian.Uint32(data[end+i/restartInterval*restartSize:]) != uint32(off) {
			return nil, errors.Wrapf(ErrMalformedPage, "entry %d restart offset", i)
		}

		// Read the entry's shared length, suffix length and tag. Each length
		// is bounded by the page's size before it becomes an int, the tag's
		// with its kind bits set aside.
		var fields [3]uint64
		for f := range fields {
			v, n := binary.Uvarint(data[off:end])
			length := v
			if f == 2 {
				length = v >> kindBits
			}
			if n <= 0 || n != uvarintLen(v) || length > uint64(len(data)) {
				return nil, errors.Wrapf(ErrMalformedPage, "entry %d lengths", i)
			}
			fields[f], off = v, off+n
		}

		// Bound the suffix and the payload one at a time, so their sum is
		// never formed.
		shared, unshared, payloadLen := int(fields[0]), int(fields[1]), int(fields[2]>>kindBits) //nolint:gosec // each length is at most len(data)
		if unshared > end-off || payloadLen > end-off-unshared {
			return nil, errors.Wrapf(ErrMalformedPage, "entry %d overruns page", i)
		}
		e := pageEntry{suffix: uint32(off), shared: uint32(shared), unshared: uint32(unshared), tag: uint32(fields[2])} //nolint:gosec // each field is below maxPageBytes<<kindBits
		suffix := data[off : off+unshared]
		off += unshared + payloadLen

		// The key is nonempty, greater than the previous key, and shares
		// with it exactly the prefix the entry records.
		if !validKeyStep(prev, shared, suffix, restart) {
			return nil, errors.Wrapf(ErrMalformedPage, "entry %d key", i)
		}
		p.index[i] = e
		prev = append(prev[:shared], suffix...)

		// The value is of a kind its level holds and is well formed.
		if !validValue(p.level, p.kind(i), p.payload(i)) {
			return nil, errors.Wrapf(ErrMalformedPage, "entry %d value", i)
		}
	}

	// The entries end exactly where the restart array begins.
	if off != end {
		return nil, errors.Wrap(ErrMalformedPage, "trailing bytes")
	}
	return p, nil
}

// validKeyStep reports whether an entry may follow the key prev with the
// given shared length and suffix. A restart entry stores its whole key, and
// any other entry shares the longest common prefix.
func validKeyStep(prev []byte, shared int, suffix []byte, restart bool) bool {
	switch {
	case len(suffix) == 0 || shared > len(prev):
		return false
	case restart:
		return shared == 0 && (prev == nil || bytes.Compare(prev, suffix) < 0)
	case shared == len(prev):
		return true
	default:
		return suffix[0] > prev[shared]
	}
}

// validValue reports whether a page of the given level may hold a value of
// the given kind and payload.
func validValue(level uint8, kind valueKind, payload []byte) bool {
	// An internal page holds child references alone, and a leaf none.
	if (level != 0) != (kind == kindChild) {
		return false
	}

	// Check the reference each kind carries.
	switch kind {
	case kindInline:
		return len(payload) <= InlineValueLimit
	case kindBlock:
		if len(payload) == 0 {
			return true
		}
	case kindSpilled:
		_, ref, ok := parseSpilled(payload)
		if !ok {
			return false
		}
		payload = ref
	case kindBlob, kindChild:
	default:
		return false
	}
	_, _, ok := parseRef(payload)
	return ok
}

// MarshalVT returns the page's encoding.
func (p *Page) MarshalVT() ([]byte, error) {
	if len(p.data) == 0 {
		return nil, errors.Wrap(ErrMalformedPage, "no entry")
	}
	return bytes.Clone(p.data), nil
}

// UnmarshalVT decodes the page from a copy of data.
func (p *Page) UnmarshalVT(data []byte) error {
	next, err := decodePage(bytes.Clone(data))
	if err == nil {
		*p = *next
	}
	return err
}

// UnmarshalDecodedBlock decodes the page from a copy of data.
func (p *Page) UnmarshalDecodedBlock(data []byte) error {
	return p.UnmarshalVT(data)
}

// CloneBlock returns a copy of the page. The copy shares the page's buffers,
// which no page writes in place.
func (p *Page) CloneBlock() (block.Block, error) {
	next := *p
	return &next, nil
}

// DecodedBlockCacheTypeKey returns the decoded-block cache type key.
func (p *Page) DecodedBlockCacheTypeKey() string {
	return "db/kvtx/block/pagetree.Page"
}

// SharesDecodedBlock marks pages as shareable between transactions: a page is
// never written in place.
func (p *Page) SharesDecodedBlock() {}

// DecodedHeapSize returns the heap bytes the page retains.
func (p *Page) DecodedHeapSize() int {
	if p == nil {
		return 0
	}
	return pageHeapSize + cap(p.data) + cap(p.index)*16
}

// refIndex returns the entry a reference id names. Entry i holds the
// reference with id i+1.
func (p *Page) refIndex(id uint32) (int, bool) {
	i := int(id) - 1
	return i, i >= 0 && i < len(p.index)
}

// refID returns the reference id of entry i.
func refID(i int) uint32 {
	return uint32(i) + 1 //nolint:gosec // an entry index is below maxPageBytes
}

// GetBlockRefs returns the references the page holds: the child pages of an
// internal page, and the external values of a leaf.
func (p *Page) GetBlockRefs() (map[uint32]*block.BlockRef, error) {
	// Size one arena for every reference, so a page of n references costs
	// the allocations of one.
	var count, digestBytes int
	for i := range p.index {
		if _, digest, ok := parseRef(entryRef(p.kind(i), p.payload(i))); ok {
			count, digestBytes = count+1, digestBytes+len(digest)
		}
	}
	if count == 0 {
		return nil, nil
	}

	// Copy each reference out of the page under its id.
	arena := block.NewRefArena(count, digestBytes)
	refs := make(map[uint32]*block.BlockRef, count)
	for i := range p.index {
		if hashType, digest, ok := parseRef(entryRef(p.kind(i), p.payload(i))); ok {
			refs[refID(i)] = arena.Ref(hashType, digest)
		}
	}
	return refs, nil
}

// PageRefs reads data as an encoded page and returns the references it
// holds in entry order, each with its reference id, for a reader that has the
// bytes of a block without its type. It checks data as a decode does and
// returns ErrMalformedPage for bytes that are not exactly one page. The
// references own their digests, and data is neither kept nor changed.
func PageRefs(data []byte) (ids []uint32, refs []*block.BlockRef, err error) {
	// Check the page in place.
	p, err := decodePage(data)
	if err != nil {
		return nil, nil, err
	}

	// Copy each reference out under its id.
	for i := range p.index {
		if ref := decodeRef(entryRef(p.kind(i), p.payload(i))); ref != nil {
			ids, refs = append(ids, refID(i)), append(refs, ref)
		}
	}
	return ids, refs, nil
}

// GetBlockRefCtor returns the constructor of the block the reference id
// names: a page for a child, a Blob for a value stored as one, and nil for a
// value block, whose type the tree does not know.
func (p *Page) GetBlockRefCtor(id uint32) block.Ctor {
	i, ok := p.refIndex(id)
	if !ok {
		return nil
	}
	switch p.kind(i) {
	case kindChild:
		return NewPageBlock
	case kindBlob, kindSpilled:
		return blob.NewBlobBlock
	default:
		return nil
	}
}

// TreeValueRef reports whether the reference id names one of the tree's
// values, and whether that value is stored as a Blob.
func (p *Page) TreeValueRef(id uint32) (value, isBlob bool) {
	i, ok := p.refIndex(id)
	if !ok {
		return false, false
	}
	switch p.kind(i) {
	case kindBlob, kindSpilled:
		return true, true
	case kindBlock:
		return true, false
	default:
		return false, false
	}
}

// ApplyBlockRef replaces the reference id names and encodes the page again.
// The tree never writes a page through a child cursor, so this serves a
// caller that rewrites a value block in place under its page.
func (p *Page) ApplyBlockRef(id uint32, ptr *block.BlockRef) error {
	// Ignore an id that names no reference of this page.
	i, ok := p.refIndex(id)
	if !ok || entryRef(p.kind(i), p.payload(i)) == nil && p.kind(i) != kindBlock {
		return nil
	}

	// Encode the page again with the entry's reference replaced.
	w := newPageWriter(p.level, len(p.data)+8, len(p.index))
	var key []byte
	for j := range p.index {
		key = p.nextKey(key, j)
		payload := p.payload(j)
		if j == i {
			payload = replaceRef(p.kind(j), payload, ptr)
		}
		w.add(key, p.kind(j), payload)
	}
	*p = *w.finish()
	return nil
}

// replaceRef returns the payload of an entry of the given kind with its
// reference replaced by ref.
func replaceRef(kind valueKind, payload []byte, ref *block.BlockRef) []byte {
	if kind != kindSpilled {
		return appendRef(nil, ref)
	}
	valueLen, _, _ := parseSpilled(payload)
	return appendSpilled(nil, valueLen, ref)
}

// _ is a type assertion
var (
	_ block.Block                   = (*Page)(nil)
	_ block.BlockWithRefs           = (*Page)(nil)
	_ block.BlockWithClone          = (*Page)(nil)
	_ block.DecodedBlockCacheable   = (*Page)(nil)
	_ block.DecodedBlockShareable   = (*Page)(nil)
	_ block.DecodedBlockHeapSizer   = (*Page)(nil)
	_ block.DecodedBlockUnmarshaler = (*Page)(nil)
)
