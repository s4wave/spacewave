package kvtx_block_pagetree

import (
	"bytes"
	"context"
	"iter"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/block/blob"
)

// LeafValue names the value of one entry of a stored leaf page, for a
// comparison of two trees that reads their pages itself.
type LeafValue struct {
	// Cursor is the cursor the leaf page was read from.
	Cursor *block.Cursor
	// Page is the leaf page.
	Page *Page
	// Index is the entry's index in the page.
	Index int
}

// Keys returns the page's entries in order as index and key. The key is
// valid until the next entry, so a caller that keeps it copies it.
func (p *Page) Keys() iter.Seq2[int, []byte] {
	return func(yield func(int, []byte) bool) {
		var key []byte
		for i := range p.index {
			key = p.nextKey(key, i)
			if !yield(i, key) {
				return
			}
		}
	}
}

// ChildID returns the digest of the child page entry i of an internal page
// references. Two children with the same digest hold the same subtree. It
// aliases the page.
func (p *Page) ChildID(i int) []byte {
	_, digest, _ := parseRef(p.payload(i))
	return digest
}

// FollowChild returns a cursor at the child page entry i of an internal page
// references, given the cursor the page was read from.
func (p *Page) FollowChild(cursor *block.Cursor, i int) *block.Cursor {
	return cursor.FollowRef(refID(i), decodeRef(p.payload(i)))
}

// equalPayloads reports whether two payloads of one kind hold the same value:
// the same bytes before the reference, and a reference to the same block.
func equalPayloads(kind valueKind, a, b []byte) bool {
	refA, refB := entryRef(kind, a), entryRef(kind, b)
	return bytes.Equal(a[:len(a)-len(refA)], b[:len(b)-len(refB)]) && bytes.Equal(refIdentity(refA), refIdentity(refB))
}

// EqualValues reports whether two leaf entries hold the same value. Two
// values of one kind are equal exactly when their payloads are: the bytes of
// an inline value, or the reference of an external one. An inline value and a
// spilled one hold the same bytes in two forms, since a leaf spills by how
// full it is, so those two are compared by length and then by reading the
// spilled Blob, which is the one block this reads.
func EqualValues(ctx context.Context, a, b LeafValue) (bool, error) {
	// Compare two values of one kind by their payloads. A reference names
	// its block by hash alone, so its transform id is left out.
	if kind := a.Page.kind(a.Index); kind == b.Page.kind(b.Index) {
		return equalPayloads(kind, a.Page.payload(a.Index), b.Page.payload(b.Index)), nil
	}

	// Only an inline value and a spilled one of its length can be equal
	// across kinds. Order them as inline, then spilled.
	if a.Page.kind(a.Index) == kindSpilled {
		a, b = b, a
	}
	inline, spilled := a.Page.payload(a.Index), b.Page.payload(b.Index)
	if a.Page.kind(a.Index) != kindInline || b.Page.kind(b.Index) != kindSpilled {
		return false, nil
	}
	if n, _, _ := parseSpilled(spilled); n != len(inline) {
		return false, nil
	}

	// Read the spilled Blob and compare its bytes.
	ref := decodeRef(entryRef(kindSpilled, spilled))
	data, err := blob.FetchToBytes(ctx, b.Cursor.FollowRef(refID(b.Index), ref))
	if err != nil {
		return false, err
	}
	return bytes.Equal(data, inline), nil
}
