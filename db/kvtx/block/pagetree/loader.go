package kvtx_block_pagetree

import (
	"bytes"
	"context"
	"iter"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/kvtx"
)

// Loader builds a tree from a stream of pairs in strictly ascending key order.
// It runs the builder every write uses, holding one open page per level, so the
// tree is the one the same pairs give when set one at a time, and each page is
// written once. The transaction reads its previous tree until Finish. Discard
// the transaction when any call returns an error.
type Loader struct {
	// t receives the finished tree.
	t *Tx
	// builder cuts the pairs into pages.
	builder *treeBuilder
	// size is the number of pairs added.
	size uint64
	// prev is the last key added.
	prev []byte
}

// NewLoader starts a build that replaces the whole tree when it finishes.
func (t *Tx) NewLoader(ctx context.Context) (*Loader, error) {
	// Require a live write transaction.
	switch {
	case !t.write:
		return nil, kvtx.ErrNotWrite
	case t.commitOnce.Load():
		return nil, kvtx.ErrDiscarded
	case t.flushErr != nil:
		return nil, t.flushErr
	}
	return &Loader{t: t, builder: newTreeBuilder(t, 0)}, ctx.Err()
}

// Add appends a pair as Set stores it. The caller may reuse key and value.
func (l *Loader) Add(ctx context.Context, key, value []byte) error {
	if err := l.advance(key); err != nil {
		return err
	}
	kind, payload, err := l.t.newValue(ctx, value)
	if err != nil {
		return err
	}
	return l.builder.add(ctx, key, kind, payload)
}

// AddCursor appends a key with the block at bcs, as SetCursorAtKey stores it.
func (l *Loader) AddCursor(ctx context.Context, key []byte, bcs *block.Cursor, isBlob bool) error {
	if err := l.advance(key); err != nil {
		return err
	}
	kind, payload, err := l.t.cursorValue(ctx, bcs, isBlob)
	if err != nil {
		return err
	}
	return l.builder.add(ctx, key, kind, payload)
}

// advance accepts key as the next one in order.
func (l *Loader) advance(key []byte) error {
	// Require a key after the previous one.
	if len(key) == 0 {
		return kvtx.ErrEmptyKey
	}
	if l.size != 0 && bytes.Compare(l.prev, key) >= 0 {
		return ErrUnsortedKeys
	}

	// Keep a copy, because the caller may reuse key.
	l.prev = append(l.prev[:0], key...)
	l.size++
	return nil
}

// Finish replaces the transaction's tree, and every write buffered in it, with
// the tree of the added pairs. Existing iterators keep their snapshot.
func (l *Loader) Finish(ctx context.Context) error {
	// End the levels at the first one that fits in a page.
	top, height, err := l.builder.finish(ctx)
	if err != nil {
		return err
	}

	// Replace the tree only while the caller still wants it.
	if err := ctx.Err(); err != nil {
		return err
	}
	root := l.t.newRoot(nil, 0, 0)
	if height != 0 {
		root = l.t.newRoot(decodeRef(top.ref), l.size, height)
	}
	l.t.buf.reset()
	l.t.replaceRoot(ctx, root)
	return nil
}

// ReplaceAll replaces every key with the tree of the given pairs, whose keys
// must be strictly ascending, as a Loader does. Discard the transaction on
// error.
func (t *Tx) ReplaceAll(ctx context.Context, values iter.Seq2[[]byte, []byte]) error {
	loader, err := t.NewLoader(ctx)
	if err != nil {
		return err
	}
	for key, value := range values {
		if err := loader.Add(ctx, key, value); err != nil {
			return err
		}
	}
	return loader.Finish(ctx)
}
