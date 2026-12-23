package kvtx_block_pagetree

import (
	"github.com/s4wave/spacewave/db/block"
)

// InlineValue returns the bytes of the value entry i of a leaf page holds in
// the page, and false for a value stored by reference or a child page. The
// bytes alias the page, which transactions share, so the caller never writes
// them.
func (p *Page) InlineValue(i int) ([]byte, bool) {
	if p.kind(i) != kindInline {
		return nil, false
	}
	return p.payload(i), true
}

// NextKey turns prev, the key of entry i-1, into the key of entry i and returns
// it, reusing prev's capacity. Entry 0 ignores prev's contents. It lets a caller
// step through a page it reads in place without an allocation for each key.
func (p *Page) NextKey(prev []byte, i int) []byte {
	return p.nextKey(prev, i)
}

// FollowEntry returns a reader at the block entry i references, a child page or
// a value stored by reference, given the reader the page was read from. It
// returns false for an entry that references no block.
func (p *Page) FollowEntry(reader block.ReadCursor, i int) (block.ReadCursor, bool) {
	id, hashType, digest, ok := parseMarkedRef(entryRef(p.kind(i), p.payload(i)))
	if !ok {
		return block.ReadCursor{}, false
	}
	return reader.FollowDigest(refID(i), hashType, digest, id), true
}
