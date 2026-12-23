package kvtx_block

import (
	"bytes"
	"context"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/block/blob"
	pagetree "github.com/s4wave/spacewave/db/kvtx/block/pagetree"
)

// ChangedValue locates a value in the leaf page a comparison loaded, so reading
// it descends no tree. The zero ChangedValue is the value of a key the tree
// lacks. It stays readable while the compared cursor's transaction does.
type ChangedValue struct {
	// reader read the leaf page.
	reader block.ReadCursor
	// page is the leaf page, or nil when the tree lacks the key.
	page *pagetree.Page
	// index is the value's entry in the page.
	index int
}

// Exists reports whether the tree holds the key.
func (v ChangedValue) Exists() bool {
	return v.page != nil
}

// IsBlock reports whether the value is a block the caller stored by cursor,
// which Cursor locates, rather than bytes.
func (v ChangedValue) IsBlock() bool {
	// An absent or inline value has no block.
	if v.page == nil {
		return false
	}
	if _, inline := v.page.InlineValue(v.index); inline {
		return false
	}

	// A Blob holds the bytes of a value the tree stored itself.
	_, isBlob := v.page.TreeValueRef(uint32(v.index) + 1) //nolint:gosec // an entry index is below the page size
	return !isBlob
}

// Bytes returns the value's bytes. Those of an inline value alias the shared
// leaf page, so the caller never writes them. A value stored by reference costs
// the reads of its own blocks, and block.ErrNotFound reports a missing one.
func (v ChangedValue) Bytes(ctx context.Context) ([]byte, error) {
	// Borrow an inline value from its page.
	if v.page == nil {
		return nil, nil
	}
	if data, inline := v.page.InlineValue(v.index); inline {
		return data, nil
	}

	// Read a value the tree stored as a Blob.
	if !v.IsBlock() {
		return blob.FetchToBytes(ctx, v.Cursor())
	}

	// Read the stored bytes of a value block.
	reader, ok := v.page.FollowEntry(v.reader, v.index)
	if !ok {
		return nil, nil
	}
	data, found, err := reader.FetchLeaf(ctx)
	if err == nil && !found {
		err = block.NotFoundError(reader.Cursor().GetRef())
	}
	return data, err
}

// Cursor returns a cursor at the block the value is stored in, or nil for an
// inline value, an empty reference and a key the tree lacks.
func (v ChangedValue) Cursor() *block.Cursor {
	// Follow the value's reference when it has one.
	if v.page == nil {
		return nil
	}
	reader, ok := v.page.FollowEntry(v.reader, v.index)
	if !ok {
		return nil
	}
	return reader.Cursor()
}

// equal reports whether two present values are the same. It reads a block only
// to compare an inline value with a spilled one of its length.
func (v ChangedValue) equal(ctx context.Context, other ChangedValue) (bool, error) {
	// Compare two inline values in their pages.
	data, inline := v.page.InlineValue(v.index)
	otherData, otherInline := other.page.InlineValue(other.index)
	if inline && otherInline {
		return bytes.Equal(data, otherData), nil
	}

	// Compare the references of two stored values, and locate the pages only
	// when one value may have to be read.
	a := pagetree.LeafValue{Page: v.page, Index: v.index}
	b := pagetree.LeafValue{Page: other.page, Index: other.index}
	if inline != otherInline {
		a.Cursor, b.Cursor = v.reader.Cursor(), other.reader.Cursor()
	}
	return pagetree.EqualValues(ctx, a, b)
}
