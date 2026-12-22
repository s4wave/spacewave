package kvtx_block_pagetree

import (
	"bytes"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/block/blob"
	"github.com/s4wave/spacewave/db/kvtx/block/pagetree/wire"
)

// pageFormat is the first byte of every page.
const pageFormat = wire.PageFormat

// pageHeaderSize is the encoded size of a page's format and level.
const pageHeaderSize = wire.HeaderSize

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
type pageEntry = wire.Entry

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
	return append(prev[:e.Shared], p.data[e.Suffix:e.Suffix+e.Unshared]...)
}

// kind returns how entry i stores its value.
func (p *Page) kind(i int) valueKind {
	return p.index[i].Kind()
}

// payload returns the encoded value of entry i. It aliases the page.
func (p *Page) payload(i int) []byte {
	return p.index[i].Payload(p.data)
}

// restartKey returns the whole key of restart run r, which the run's first
// entry stores unshared. It aliases the page.
func (p *Page) restartKey(r int) []byte {
	e := &p.index[r*restartInterval]
	return p.data[e.Suffix : e.Suffix+e.Unshared]
}

// low returns the least encoded size of a page with this page's keys: its
// size with each value at valueMin bytes, as the chunker counts it.
func (p *Page) low(valueMin int) int {
	size := max(len(p.data), pageFixedSize)
	for i := range p.index {
		size += valueMin - valueSize(int(p.index[i].Tag>>kindBits))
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
		shared := int(e.Shared)
		if shared > matched {
			continue
		}
		if shared < matched {
			return i, false
		}

		// The entry agrees with key up to matched: compare its suffix.
		suffix := p.data[e.Suffix : e.Suffix+e.Unshared]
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
	level, index, err := wire.Decode(data)
	if err != nil {
		return nil, err
	}
	return &Page{data: data, level: level, index: index}, nil
}

// MarshalVT returns the page's encoding.
func (p *Page) MarshalVT() ([]byte, error) {
	if len(p.data) == 0 {
		return nil, errors.Wrap(ErrMalformedPage, "no entry")
	}
	return bytes.Clone(p.data), nil
}

// SharedEncoding returns the page's own encoding, which no page writes in place.
func (p *Page) SharedEncoding() ([]byte, error) {
	if len(p.data) == 0 {
		return nil, errors.Wrap(ErrMalformedPage, "no entry")
	}
	return p.data, nil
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
		if id, hashType, digest, ok := parseMarkedRef(entryRef(p.kind(i), p.payload(i))); ok {
			ref := arena.Ref(hashType, digest)
			ref.TransformId = id
			refs[refID(i)] = ref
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
	return wire.PageRefs(data)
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

// RemapRefTransformIDs gives the transform id to to every reference of the
// page whose id is from, and encodes the page again when one changed. The
// block cursor calls it on a page no other reader holds: with from zero on a
// page just decoded under the earlier conf to, before the page is shared, so
// each entry names its block's conf wherever a split or a merge moves it, and
// with to zero on a page just built, before it is encoded under the conf
// from. One pass over the entries, and one more to encode: O(page), no store
// read.
func (p *Page) RemapRefTransformIDs(from, to uint32) error {
	// Leave a page that holds no reference with the id as it is.
	var found bool
	for i := range p.index {
		ref := entryRef(p.kind(i), p.payload(i))
		if len(ref) != 0 && refTransformID(ref) == from {
			found = true
			break
		}
	}
	if !found || from == to {
		return nil
	}

	// Encode the page again with each such reference marked anew.
	w := newPageWriter(p.level, len(p.data)+6*len(p.index), len(p.index))
	var key, scratch []byte
	for i := range p.index {
		key = p.nextKey(key, i)
		kind, payload := p.kind(i), p.payload(i)
		if ref := entryRef(kind, payload); len(ref) != 0 && refTransformID(ref) == from {
			scratch = appendMarkedRef(append(scratch[:0], payload[:len(payload)-len(ref)]...), ref, to)
			payload = scratch
		}
		w.add(key, kind, payload)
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
	_ block.Block                    = (*Page)(nil)
	_ block.BlockWithRefs            = (*Page)(nil)
	_ block.BlockWithClone           = (*Page)(nil)
	_ block.DecodedBlockCacheable    = (*Page)(nil)
	_ block.DecodedBlockShareable    = (*Page)(nil)
	_ block.DecodedBlockHeapSizer    = (*Page)(nil)
	_ block.DecodedBlockUnmarshaler  = (*Page)(nil)
	_ block.BlockWithRefTransformIDs = (*Page)(nil)
	_ block.BlockWithSharedEncoding  = (*Page)(nil)
)
