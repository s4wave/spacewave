package kvtx_block_pagetree

import (
	"bytes"
	"context"
	"iter"

	"github.com/s4wave/spacewave/db/kvtx"
)

// ReplaceAll replaces every key with the tree of the given pairs, whose keys
// must be strictly ascending. It runs the builder every write uses over the
// stream, holding one open page per level, so the tree is the one the same
// pairs give when set one at a time. Buffered writes are dropped. Existing
// iterators keep their snapshot. Discard the transaction on error.
func (t *Tx) ReplaceAll(ctx context.Context, values iter.Seq2[[]byte, []byte]) error {
	// Require a live write transaction, and drop the writes the load
	// replaces.
	if !t.write {
		return kvtx.ErrNotWrite
	}
	if t.commitOnce.Load() {
		return kvtx.ErrDiscarded
	}
	if t.flushErr != nil {
		return t.flushErr
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	t.buf.reset()

	// Feed the pairs to a builder of the leaf level.
	tb := newTreeBuilder(t, 0)
	var size uint64
	var prev []byte
	for key, value := range values {
		if len(key) == 0 {
			return kvtx.ErrEmptyKey
		}
		if size != 0 && bytes.Compare(prev, key) >= 0 {
			return ErrUnsortedKeys
		}
		kind, payload, err := t.newValue(ctx, value)
		if err != nil {
			return err
		}
		if err := tb.add(ctx, key, kind, payload); err != nil {
			return err
		}
		prev = append(prev[:0], key...)
		size++
	}

	// End the levels at the first one that fits in a page.
	top, height, err := tb.finish(ctx)
	if err != nil {
		return err
	}

	// Replace the tree only while the caller still wants it.
	if err := ctx.Err(); err != nil {
		return err
	}
	root := &Root{}
	if height != 0 {
		root = &Root{PageRef: decodeRef(top.ref), Size: size, Height: height}
	}
	t.replaceRoot(ctx, root)
	return nil
}
