package kvtx_block_pagetree

import (
	"bytes"
	"context"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/block/blob"
)

// valueAt is one value of the tree: an entry of a stored leaf, or a buffered
// write.
type valueAt struct {
	// kind is how payload stores the value.
	kind valueKind
	// payload is the encoded value.
	payload []byte
	// parent read the leaf that holds the value, when id is not zero.
	parent block.ReadCursor
	// id is the value's reference id in its leaf, or zero for a value that
	// is in no stored leaf.
	id uint32
}

// pageValue returns the value of entry i of a leaf read by reader.
func pageValue(reader block.ReadCursor, page *Page, i int) valueAt {
	return valueAt{kind: page.kind(i), payload: page.payload(i), parent: reader, id: refID(i)}
}

// readValue returns the bytes of a value, in a slice the caller owns. An
// inline value is copied, a Blob is read whole, and a value block is returned
// as its stored bytes.
func (t *Tx) readValue(ctx context.Context, v valueAt) ([]byte, error) {
	switch v.kind {
	case kindInline:
		return bytes.Clone(v.payload), nil
	case kindBlock:
		data, _, err := t.valueCursor(ctx, v).FetchLeaf(ctx)
		return data, err
	default:
		return blob.FetchToBytes(ctx, t.valueCursor(ctx, v))
	}
}

// valueCursor returns a cursor at a value's block. An inline value has no
// block of its own, so its cursor holds a raw Blob of the value's bytes that
// is not stored: a caller that reads it as a Blob sees the value, and one
// that sets it at a key of a tree stores it there.
func (t *Tx) valueCursor(ctx context.Context, v valueAt) *block.Cursor {
	// Hold an inline value in an unstored Blob.
	if v.kind == kindInline {
		cursor := privateCursor(ctx, t.bcs)
		cursor.SetBlock(blob.NewRawBlob(bytes.Clone(v.payload)), true)
		return cursor
	}

	// Follow a stored leaf's reference through its reader, which shares the
	// reference the reader memoized. A write transaction that has replaced
	// its root reads through a read-only view of the staging store, and a
	// cursor in that view could not be written, so it takes a private one.
	ref := entryRef(v.kind, v.payload)
	if id, hashType, digest, ok := parseMarkedRef(ref); ok && v.id != 0 {
		cursor := v.parent.FollowDigest(v.id, hashType, digest, id).Cursor()
		if !t.write || !cursor.GetTransaction().IsReadOnly() {
			return cursor
		}
	}

	// Point a private cursor at the value's block, or at the empty
	// reference.
	cursor := privateCursor(ctx, t.bcs)
	cursor.SetRefAtCursor(decodeRef(ref), true)
	return cursor
}

// newValue returns the encoded value of bytes a caller sets: the bytes
// themselves up to InlineValueLimit, and the reference of a Blob built in the
// staging store beyond it.
func (t *Tx) newValue(ctx context.Context, value []byte) (valueKind, []byte, error) {
	// Keep a short value in its leaf.
	if len(value) <= InlineValueLimit {
		return kindInline, bytes.Clone(value), ctx.Err()
	}

	// Build a longer value as a Blob and store its reference.
	cursor := stagedCursor(ctx, t.bcs)
	if _, err := blob.BuildBlob(ctx, int64(len(value)), bytes.NewReader(value), cursor, nil); err != nil {
		return 0, nil, err
	}
	ref, err := t.materialize(ctx, cursor)
	return kindBlob, appendRef(nil, ref), err
}

// cursorValue returns the encoded value of a block a caller sets by cursor.
// A raw Blob of at most InlineValueLimit bytes becomes the inline value Set
// stores for the same bytes, so a value has one form however it was written.
// Any other block is written if it is dirty and stored by reference. A Blob
// cursor at no block is the empty byte value, as Set stores it, since a page
// holds no Blob without a reference.
func (t *Tx) cursorValue(ctx context.Context, cursor *block.Cursor, isBlob bool) (valueKind, []byte, error) {
	// A nil cursor sets the empty value of its kind.
	if cursor == nil {
		if isBlob {
			return kindInline, nil, ctx.Err()
		}
		return kindBlock, nil, ctx.Err()
	}

	// Store a short raw Blob's bytes inline.
	if isBlob {
		value, err := blob.UnmarshalBlob(ctx, cursor)
		if err != nil {
			return 0, nil, err
		}
		if data, ok := value.InlineData(); value != nil && ok && len(data) <= InlineValueLimit {
			return kindInline, bytes.Clone(data), nil
		}
	}

	// Store any other block by reference, and a Blob cursor at no block as
	// the empty byte value.
	ref, err := t.materialize(ctx, cursor)
	switch {
	case err != nil:
		return 0, nil, err
	case !isBlob:
		return kindBlock, appendRef(nil, ref), nil
	case ref.GetEmpty():
		return kindInline, nil, nil
	default:
		return kindBlob, appendRef(nil, ref), nil
	}
}

// materialize writes the block at a value cursor if it is not stored and
// returns its reference. A block that belongs to the tree's transaction or
// to a read-only one, or is a sub-block of another, is copied into a private
// writable transaction and written to the tree's staging store, so the
// tree's commit publishes it.
func (t *Tx) materialize(ctx context.Context, cursor *block.Cursor) (*block.BlockRef, error) {
	// A stored block needs no write.
	btx := cursor.GetTransaction()
	if btx == nil || !cursor.IsDirty() && !cursor.GetRef().GetEmpty() {
		return cursor.GetRef().Clone(), ctx.Err()
	}

	// Adopt a block the tree's own transaction would otherwise write, and
	// one whose transaction cannot write. The copy clones the blocks, so its
	// transaction is writable whatever the source's was.
	if cursor.IsSubBlock() || btx == t.bcs.GetTransaction() || btx.IsReadOnly() {
		staged := stagedStore(ctx, t.bcs)
		cursor = cursor.DetachRecursive(true, true, true)
		cursor.MarkDirty()
		btx = cursor.GetTransaction()
		btx.SetStoreOps(staged)
		btx.SetWriteBuffer(staged)
	}

	// Write the block and everything dirty beneath it.
	ref, _, err := btx.WriteAtRoot(ctx, false, cursor)
	if err != nil {
		return nil, err
	}
	return ref.Clone(), nil
}

// writeBlock stores a finished page or spilled value in the staging store
// and returns its reference.
func (t *Tx) writeBlock(ctx context.Context, blk block.Block) (*block.BlockRef, error) {
	return writeStagedBlock(ctx, t.bcs, blk)
}
