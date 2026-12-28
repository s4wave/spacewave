// Package kvtx_block_pagetree implements the page tree: an ordered key/value
// tree of content-addressed pages whose shape depends on its keys alone.
//
// # Tree
//
// A tree is a stack of levels. Level 0 holds every key with its value, in key
// order, cut into leaf pages. Level h+1 holds one entry per page of level h:
// the first key of that page and the page's BlockRef, cut into internal pages
// by the same rule. The first level that fits in one page is the top, and the
// Root names that page directly with the key count and the height. No page
// sits above a level of one page, so the Root never points at a page with a
// single child. An empty tree stores no page. The Root also records the value
// size the tree's leaves are cut for, which is set when the tree is created.
//
// # Invariants
//
// Determinism. The Root is a function of the set of keys and values, of the
// tree's value size and of the store's hash type and transform. It does not
// depend on the order of the writes, on how they were batched into commits,
// or on whether the tree was loaded in bulk. Every write path runs the one
// chunker below over sorted entries, and a page has exactly one encoding.
//
// Shape from keys (A1). Whether a page ends after an entry is a function of
// the level, of the tree's value size and of the keys the page holds so far.
// Values, value sizes, value representations and child references never enter
// it. A value update, a change of a value's size and a move between an inline
// and an external value therefore change no boundary: the update rewrites the
// one leaf that holds the key and the one page above it on each level.
//
// Bounded pages (A2). Every page below the top is at least 512 bytes and at
// most 8 KiB in a tree of value size 0. See "Page boundaries" for the formula
// and its two exceptions.
//
// One hash per page (A4). A page stores no hash of itself or of its entries.
// Its BlockRef is its only hash, and two pages with equal references hold
// equal entries. A comparison of two trees skips a subtree whose reference
// both sides share.
//
// # Page encoding
//
// A page is one block with its own binary encoding:
//
//	page     = format level entry* restart* count
//	format   = 0x01                     one byte
//	level    = one byte                 0 for a leaf page
//	entry    = shared unshared tag suffix payload
//	shared   = uvarint                  bytes shared with the previous key
//	unshared = uvarint                  length of suffix
//	tag      = uvarint                  len(payload)<<3 | kind
//	restart  = uint32 little endian     offset of every 16th entry
//	count    = uint32 little endian     number of entries
//
// Keys are strictly ascending and nonempty. An entry's key is the first
// shared bytes of the previous entry's key followed by suffix (A5). shared is
// always the full length of the common prefix, except at a restart: entries
// 0, 16, 32 and so on store shared 0 and their whole key, and their offsets
// form the restart array. A lookup searches the restart keys in place, then
// scans at most 15 entries without building a key. A decoder rejects any
// other encoding of the same entries, so a page has one encoding.
//
// The payload of a leaf entry is its value, by kind:
//
//	0 inline   the value's bytes
//	1 blob     ref of a blob.Blob holding the value's bytes
//	2 block    ref of a block the caller stored with SetCursorAtKey
//	3 spilled  uvarint value length, then ref of a raw blob.Blob
//
// The payload of an internal entry is kind 4, the ref of the child page whose
// first key is the entry's key. A ref is the uvarint hash type followed by the
// digest, which is a BlockRef without its message framing.
//
// A ref to a block encoded under another transform conf than its page carries
// that conf's id, as BlockRef.transform_id does:
//
//	ref      = [marker id] hashtype digest
//	marker   = 0x00                     no hash type is zero
//	id       = uvarint                  nonzero id of an earlier conf
//
// A ref without a marker is encoded as before, and its block reads under the
// conf of the page that holds it. A page decoded under an earlier conf marks
// each of its unmarked refs with that conf's id before any reader holds it,
// so an entry a split or a merge moves into a page of the current conf keeps
// naming the conf of its subtree. A page written under the current conf
// drops the markers that name it. The marker is no part of a block's
// identity: comparisons, ChildID and the refs a put records use the hash
// alone. A marker of a conf below 128 costs 2 bytes, which the page bounds
// below do not count, so a page full of marked refs may pass 8 KiB by 2 bytes
// an entry until its entries are written again.
//
// # Values
//
// A byte value of at most 1 KiB (InlineValueLimit) is stored inline in its
// leaf (A6), whether it was written as bytes or as a cursor at a raw Blob. A
// longer byte value is a Blob block. A value set as a cursor at any other
// block is stored by reference. The page records each referenced block, so a
// put of the page carries every value and child reference to the collector.
//
// Inline values may overfill a leaf, since boundaries ignore them. A leaf
// whose encoding would exceed 8 KiB spills: it moves its longest inline
// values of more than 46 bytes to raw Blob blocks, longest first and lowest
// key first among equals, until it fits. The choice depends only on the
// page's own entries, so the page stays a function of them, and a spilled
// value reads back as the same bytes. A comparison of two trees treats an
// inline value and a spilled one as equal when their bytes are.
//
// # Page boundaries
//
// The chunker keeps two sums over the entries of the open page, both computed
// from keys alone. keyCost is the exact encoded size of an entry's shared,
// unshared and suffix fields, plus 4 bytes when the entry is a restart.
//
//	low     = 6 + sum(keyCost + valueMin)     least size of the page
//	nominal = 6 + sum(keyCost + valueBudget)  size with every value at budget
//
// In a tree of value size 0 a leaf has valueMin 1 (an empty inline value) and
// valueBudget 48. See "Value size" for the other trees. A value of at most 46
// bytes costs its true size, which is under the budget, and a longer one may
// be spilled to a reference, which costs at most 37 bytes. An internal page
// has valueMin 22 and valueBudget 36, the bounds of a child reference. After
// each entry the page ends when:
//
//	low >= 512, and
//	the page is a leaf or holds at least two entries, and
//	nominal >= 7168, or keyHash(level, key) < threshold
//
// The second condition makes every level at most half as long as the one
// below it, so the levels end in one page however long the keys are.
//
// threshold is one hash in twelve, wherever the key falls in its page, and
// keyHash is a 32-bit hash of the level and the entry's key. A page of keys
// that share little reaches the least size at a nominal size near 1 KiB and
// then runs twelve entries on average, which puts its mean nominal size at
// the 2 KiB target. The threshold does not rise with the page's size: a key
// then ended a page from one start and not from another, and keys that share
// long prefixes, which reach the least size at more than half the forced
// size, ended every page next to the least size, so one inserted key moved
// every boundary after it.
//
// The last page of a level ends where the keys end, so the rule may leave it
// with low under 512. Such a page joins the page before it when the joined
// page's nominal size is within 8192. The join reads the keys of the two
// pages alone, like the rule.
//
// Zero flips. Every term above is a function of the level and the keys of the
// open page, the entry count included. A value never enters keyCost, low,
// nominal or keyHash, so two trees with the same keys have the same
// boundaries on every level whatever their values hold. On an internal level
// the entries are the first keys of the pages below, which by induction
// depend on keys alone.
//
// Bounds. A page that ends by rule has low >= 512, and no encoding is smaller
// than low. An entry adds at least 4 to low and at most 12.75 times as much to
// nominal, so nominal reaches 7168 only after low passes 512, and the page
// then ends. Before its last entry a page has nominal below 7168, and an entry
// whose key costs at most 976 bytes adds at most 1024, so nominal stays within
// 8192. After spilling, every value costs at most its budget or the page
// already fits, so the encoding is at most 8192 bytes.
//
// Exceptions. The top page has no least size. A level's last page stays under
// 512 bytes when it cannot join: when the joined page's nominal size would
// pass 8192, which takes a page before it that ran close to the forced size.
// A page holding a key of more than 976 bytes may exceed 8 KiB. A leaf whose
// values are all references or at most 46 bytes cannot shrink by spilling,
// which the nominal bound already covers.
//
// Real sizes. A leaf's size lies between low and its nominal size plus its
// inline values. Over 12,000 World keys (graph quads with empty values and
// object records of 60 to 120 bytes) the leaves measure 513 bytes to 6.8 KiB
// with a median of 1.1 KiB and a mean of 1.5 KiB, and the internal pages 647
// bytes to 4.0 KiB with a mean of 1.6 KiB. Keys with empty values alone give leaves of about 1 KiB,
// since the budget reserves 48 bytes a value. Inline values of hundreds of
// bytes fill the same pages toward 8 KiB, where they spill: the boundaries
// cannot move to make room, because they follow the keys alone.
//
// # Value size
//
// A tree of rows has short keys and values of a hundred bytes or more. Numbered
// keys cost so little that the rule above gathers at least 81 of them in a leaf,
// which overflows and spills most of its rows to blocks of their own. The owner
// of such a tree creates it with NewSizedRoot, which records the typical length
// of its values. A leaf then has valueMin equal to the encoded size of a value of
// that length, and valueBudget the greater of that and 48. The rule is otherwise
// the same, so the shape is still a function of the keys, and a tree of value
// size 0 is cut exactly as before.
//
// Twelve entries of more than 128 bytes would carry a page past the target size,
// so above that the threshold rises in proportion to the value size, up to one
// hash in three at 512 bytes, the greatest size. Leaves of 20,000 numbered rows
// average 1.3 KiB for values of 60 bytes and 1.8 to 2.0 KiB for values of 110 to
// 450 bytes, and spill none.
//
// The size is a hint. Values shorter than it make smaller leaves, which may be
// under 512 bytes. Longer values make larger leaves, which spill past 8 KiB. An
// entry costs at most 1024 when its key costs at most 1024 less valueBudget.
//
// # Writes
//
// A transaction holds its writes in a sorted buffer (A7). A later write to a
// key replaces the earlier one, reads answer from the buffer before the tree,
// and iterators merge both. Commit applies the buffer in one pass from the
// leaves up: it loads each affected leaf once, runs the chunker from that
// leaf's first key until a new page ends where a stored page ended, writes
// each new page once, and repeats on the level above with the changed first
// keys. ApplyWriteBatch fills the same buffer, and a Loader runs the same
// chunker over a sorted stream.
//
// Cost. A commit that changes the value of one key reads one page per level
// and writes one page per level, and the block that holds the Root. A commit
// that inserts or removes a key may also rewrite the pages after it up to
// the next stored boundary the new pages meet, and reads the level's last
// page or the one before it when the edit is next to a short last page. The
// new pages meet a stored boundary sooner the more entries a page may hold
// past its least size. Among keys that share little an insert rewrites 1.1
// leaves on average. Among numbered keys under one prefix, where a page
// needs 81 entries to reach the least size and is forced to end at 137, it
// rewrites 2 on average, and a run of tens of leaves about once in a
// hundred inserts. A lookup reads one page per
// level. A comparison of two trees reads the pages on the paths to the keys
// that differ, on both sides. No operation reads or writes in proportion to
// the size of the tree, and the tree holds no lock of its own: a transaction
// stages its pages in its block transaction, which publishes them.
package kvtx_block_pagetree

import (
	"bytes"
	"context"
	"sync/atomic"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/kvtx"
	trace "github.com/s4wave/spacewave/db/traceutil"
)

// Tx is a page tree k/v transaction.
//
// A write transaction holds its writes in a sorted buffer and applies them to
// the tree in one pass, on Commit or when a caller takes the tree's root
// cursor. Reads see the buffer over the stored tree. A read costs one page
// per level, and a write costs nothing until it is applied.
type Tx struct {
	// write is whether the transaction accepts writes.
	write bool
	// bcs is the cursor at the tree's Root.
	bcs *block.Cursor
	// tx is the block transaction Commit writes, or nil when the tree's
	// owner writes the transaction that holds bcs.
	tx *block.Transaction
	// rootChangedCb is called with bcs after the transaction replaces the
	// Root block.
	rootChangedCb func(*block.Cursor)
	// commitOnce is set by the first Commit or Discard.
	commitOnce atomic.Bool

	// root is the stored tree the buffered writes apply to.
	root *Root
	// reader reads root's top page, or is nil for an empty tree.
	reader *block.ReadCursor
	// readSource lends readers the staging store once bcs is dirty.
	readSource *block.Cursor
	// buf holds the writes not yet applied to root.
	buf writeBuffer
	// flushErr is the error of a failed Flush, or of a Commit whose write to
	// storage failed, after which the block transaction no longer holds
	// what it did not write. Flush returns it from then
	// on, so no later read or Commit builds on a tree that was not applied.
	flushErr error
}

// NewTx constructs a page tree transaction on the Root at bcs. Commit writes
// btx when it is not nil, and otherwise the part of bcs's transaction under
// bcs. rootChangedCb is called with bcs whenever the transaction replaces
// the Root block.
func NewTx(
	ctx context.Context,
	bcs *block.Cursor,
	btx *block.Transaction,
	write bool,
	rootChangedCb func(*block.Cursor),
) (*Tx, error) {
	// Trace construction of the page tree transaction.
	ctx, task := trace.NewTask(ctx, "hydra/kvtx-block-pagetree/new-tx")
	defer task.End()

	// Decode and check the Root at the cursor. A cursor at no block is the
	// empty tree.
	root, err := block.UnmarshalBlock[Root](ctx, bcs)
	if err != nil {
		return nil, err
	}
	if root == nil {
		root = &Root{}
	}
	if err := root.Validate(); err != nil {
		return nil, err
	}

	// Bind the tree to its cursor and open a reader at its top page.
	t := &Tx{write: write, bcs: bcs, tx: btx, rootChangedCb: rootChangedCb, root: root}
	t.reader = t.openReader(ctx, root.GetPageRef())
	return t, nil
}

// GetCursor returns the cursor at the tree's Root, after applying the
// buffered writes to it. When that fails, the Root stays as it was, and
// Flush and Commit return the error.
func (t *Tx) GetCursor() *block.Cursor {
	_ = t.Flush(context.Background())
	return t.bcs
}

// Buffered returns the number of keys with a write not yet applied.
func (t *Tx) Buffered() int {
	return t.buf.len()
}

// Flush applies the buffered writes to the tree in one pass from the leaves
// up, and replaces the Root. A caller that reads the Root cursor, or the
// block that holds it, flushes first. Commit flushes. A failed pass leaves
// the Root as it was and its error sticks: this Flush and every later one
// return it, and the caller discards the transaction.
func (t *Tx) Flush(ctx context.Context) error {
	// A failed pass ends the transaction's writes.
	if t.flushErr != nil {
		return t.flushErr
	}

	// A tree with no buffered write is current.
	if t.buf.len() == 0 {
		return nil
	}

	// Merge the writes into the stored tree and stage the new pages.
	ctx, task := trace.NewTask(ctx, "hydra/kvtx-block-pagetree/flush")
	defer task.End()
	root, err := t.merge(ctx, t.buf.edits())
	if err != nil {
		t.flushErr = err
		return err
	}

	// Read from the new tree and drop the applied writes.
	t.replaceRoot(ctx, root)
	t.buf.reset()
	return nil
}

// Warm reads the stored pages that a Flush of the buffered writes would
// rewrite, and changes nothing. A caller that will apply the same writes later,
// under a lock, warms them first, so that Flush finds its pages in memory. It
// reads one path for each leaf the writes reach. Flush may read a few pages
// more, the neighbours of a page that no longer fits its rule.
func (t *Tx) Warm(ctx context.Context) error {
	// An empty tree and an empty buffer read nothing.
	if t.flushErr != nil || t.reader == nil || t.buf.len() == 0 {
		return t.flushErr
	}

	// Visit the leaf of each write.
	cursor := treeCursor{top: *t.reader}
	var bound []byte
	var err error
	visited, bounded := false, false
	t.buf.writes.Scan(func(p *pending) bool {
		// Skip a write the last leaf covers, and stop after the last leaf.
		if visited && (!bounded || bytes.Compare(p.key, bound) < 0) {
			return bounded
		}

		// Read the path to its leaf.
		if err = cursor.seek(ctx, p.key); err != nil {
			return false
		}
		visited = true
		bound, bounded = cursor.upperBound()
		return true
	})
	return err
}

// newRoot returns the Root of a tree with the given top page, key count and
// height, cut for the same value size as the stored tree.
func (t *Tx) newRoot(ref *block.BlockRef, size uint64, height uint32) *Root {
	return &Root{PageRef: ref, Size: size, Height: height, ValueSize: t.root.GetValueSize()}
}

// replaceRoot makes root the stored tree and writes it to the Root block. The
// Root holds its top page's reference, and the page itself is in the staging
// store, so the cursor keeps no child.
func (t *Tx) replaceRoot(ctx context.Context, root *Root) {
	// Skip a Root that did not change, so its cursor stays clean.
	if root.EqualVT(t.root) {
		return
	}

	// Replace the Root block and tell the tree's owner.
	t.root = root
	t.bcs.ClearAllRefs()
	t.bcs.SetBlock(root, true)
	if t.rootChangedCb != nil {
		t.rootChangedCb(t.bcs)
	}

	// Read the new tree. The cursor is dirty now, so the reader borrows the
	// staging store.
	t.reader = t.openReader(ctx, root.GetPageRef())
}

// Commit applies the buffered writes and writes the tree to storage. Only a
// write that succeeds commits the transaction. A block transaction does not
// write again what a failed write left behind, so the error of a failed
// write sticks as a failed Flush's does: this Commit and every later one
// return it, and the caller discards the transaction.
func (t *Tx) Commit(ctx context.Context) error {
	// A transaction that was committed or discarded has nothing to write.
	if t.commitOnce.Load() {
		return nil
	}

	// Apply the buffered writes. A read transaction ends here.
	if err := t.Flush(ctx); err != nil {
		return err
	}
	if !t.write {
		t.commitOnce.Store(true)
		return nil
	}

	// Write the block transaction the tree owns, or the tree's part of one
	// it borrows.
	ref, err := t.writeRoot(ctx)
	if err != nil {
		t.flushErr = err
		return err
	}

	// End the transaction and point an owned Root cursor at the result.
	if !t.commitOnce.CompareAndSwap(false, true) {
		return nil
	}
	if t.tx != nil && t.rootChangedCb != nil {
		t.bcs.SetRefAtCursor(ref, true)
		t.rootChangedCb(t.bcs)
	}
	return nil
}

// writeRoot writes the tree to storage and returns the reference of its Root
// block: through the block transaction the tree owns, or else as the tree's
// part of the block transaction its cursor borrows.
func (t *Tx) writeRoot(ctx context.Context) (*block.BlockRef, error) {
	// Write the whole of a block transaction the tree owns.
	if t.tx != nil {
		ref, _, err := t.tx.Write(ctx, true)
		return ref, err
	}

	// Write the tree's part of a block transaction it borrows.
	btx := t.bcs.GetTransaction()
	if btx == nil {
		return nil, nil
	}
	ref, _, err := btx.WriteAtRoot(ctx, false, t.bcs)
	return ref, err
}

// Discard cancels the transaction and drops its buffered writes.
//
// Staged blocks belong to the block transaction. A tree that borrows its
// cursor's transaction leaves them to that transaction's owner, which may
// still publish blocks staged by other trees.
func (t *Tx) Discard() {
	t.buf.reset()
	if t.commitOnce.CompareAndSwap(false, true) {
		t.tx.DiscardStagedWrites()
	}
}

// writable returns an error unless the transaction accepts a write to key.
func (t *Tx) writable(ctx context.Context, key []byte) error {
	switch {
	case len(key) == 0:
		return kvtx.ErrEmptyKey
	case !t.write:
		return kvtx.ErrNotWrite
	case t.commitOnce.Load():
		return kvtx.ErrDiscarded
	default:
		return ctx.Err()
	}
}

// readable returns an error unless the transaction can read key.
func readable(ctx context.Context, key []byte) error {
	if len(key) == 0 {
		return kvtx.ErrEmptyKey
	}
	return ctx.Err()
}

// find returns the stored leaf that covers key with its reader, the index of
// the first entry not less than key, and whether that entry is key. It reads
// one page per level and allocates nothing when the pages are cached. The
// page is nil for an empty tree.
func (t *Tx) find(ctx context.Context, key []byte) (block.ReadCursor, *Page, int, bool, error) {
	// An empty tree holds no key.
	if t.reader == nil {
		return block.ReadCursor{}, nil, 0, false, nil
	}

	// Follow the child that covers the key down to a leaf.
	reader := *t.reader
	page, err := loadPage(ctx, reader)
	for err == nil && page.level != 0 {
		reader, page, err = loadChild(ctx, reader, page, page.childIndex(key))
	}
	if err != nil {
		return block.ReadCursor{}, nil, 0, false, err
	}

	// Search the leaf in place.
	i, found := page.search(key)
	return reader, page, i, found, nil
}

// lookup returns the value of key as the transaction sees it: the buffered
// write if there is one, and the stored tree's entry otherwise.
func (t *Tx) lookup(ctx context.Context, key []byte) (valueAt, bool, error) {
	// A buffered write hides the stored tree.
	if p := t.buf.get(key); p != nil {
		return valueAt{kind: p.kind, payload: p.payload}, !p.del, nil
	}

	// Read the stored tree.
	reader, page, i, found, err := t.find(ctx, key)
	if err != nil || !found {
		return valueAt{}, false, err
	}
	return pageValue(reader, page, i), true, nil
}

// Size returns the number of keys in the tree. It looks up each buffered key
// once to learn whether its write adds or removes a key, and applies no
// write. A call that fails keeps what it learned, and the next call resumes
// at the first key it did not look up.
func (t *Tx) Size(ctx context.Context) (uint64, error) {
	// Learn whether the stored tree holds each key written since the last
	// call. Readers that share the transaction count one at a time, and
	// each later one finds the keys resolved.
	t.buf.mtx.Lock()
	defer t.buf.mtx.Unlock()
	for _, p := range t.buf.unresolved {
		// Skip a replaced write, and one a call that failed part way
		// already counted.
		if p.stale || p.base != baseUnknown {
			continue
		}

		// Look the key up in the stored tree and count its write.
		_, _, _, found, err := t.find(ctx, p.key)
		if err != nil {
			return 0, err
		}
		p.base = baseAbsent
		if found {
			p.base = basePresent
		}
		t.buf.delta += p.sizeDelta()
	}
	t.buf.unresolved = t.buf.unresolved[:0]

	// Add the buffered change to the stored count.
	return uint64(int64(t.root.GetSize()) + t.buf.delta), ctx.Err() //nolint:gosec // the buffer deletes only keys the tree holds
}

// Exists returns whether or not a key exists.
func (t *Tx) Exists(ctx context.Context, key []byte) (bool, error) {
	if err := readable(ctx, key); err != nil {
		return false, err
	}
	_, found, err := t.lookup(ctx, key)
	return found, err
}

// Get returns the value of the specified key if it exists.
func (t *Tx) Get(ctx context.Context, key []byte) ([]byte, bool, error) {
	// Find the key in the buffer or the stored tree.
	if err := readable(ctx, key); err != nil {
		return nil, false, err
	}
	v, found, err := t.lookup(ctx, key)
	if err != nil || !found {
		return nil, false, err
	}

	// Read the value's bytes.
	value, err := t.readValue(ctx, v)
	return value, err == nil, err
}

// GetBatch returns values for multiple keys. Each key costs one lookup, and
// the keys share the pages their paths have in common through the decoded
// page cache.
func (t *Tx) GetBatch(ctx context.Context, keys [][]byte) ([][]byte, []bool, error) {
	values := make([][]byte, len(keys))
	found := make([]bool, len(keys))
	for i, key := range keys {
		var err error
		if values[i], found[i], err = t.Get(ctx, key); err != nil {
			return nil, nil, err
		}
	}
	return values, found, nil
}

// GetCursorAtKey returns the cursor at the specified key, if it exists.
func (t *Tx) GetCursorAtKey(ctx context.Context, key []byte) (*block.Cursor, error) {
	if err := readable(ctx, key); err != nil {
		return nil, err
	}
	v, found, err := t.lookup(ctx, key)
	if err != nil || !found {
		return nil, err
	}
	return t.valueCursor(ctx, v), nil
}

// Set sets a key to a value. The write is buffered. A value longer than
// InlineValueLimit is built as a Blob in the staging store now.
func (t *Tx) Set(ctx context.Context, key, value []byte) error {
	// Refuse a write the transaction cannot take.
	if err := t.writable(ctx, key); err != nil {
		return err
	}

	// Encode the value, building its Blob if it is long, and buffer it.
	kind, payload, err := t.newValue(ctx, value)
	if err != nil {
		return err
	}
	t.put(key, kind, payload)
	return nil
}

// SetCursorAtKey sets the key to the block at bcs. The write is buffered. A
// dirty block is written to the staging store now.
func (t *Tx) SetCursorAtKey(ctx context.Context, key []byte, bcs *block.Cursor, isBlob bool) error {
	// Refuse a write the transaction cannot take.
	if err := t.writable(ctx, key); err != nil {
		return err
	}

	// Encode the block's inline bytes or its reference, and buffer it.
	kind, payload, err := t.cursorValue(ctx, bcs, isBlob)
	if err != nil {
		return err
	}
	t.put(key, kind, payload)
	return nil
}

// put buffers a write of an encoded value to key, which it copies.
func (t *Tx) put(key []byte, kind valueKind, payload []byte) {
	t.buf.set(&pending{edit: edit{entry: entry{key: append([]byte(nil), key...), kind: kind, payload: payload}}})
}

// Delete removes a key from the tree. The write is buffered.
func (t *Tx) Delete(ctx context.Context, key []byte) error {
	if err := t.writable(ctx, key); err != nil {
		return err
	}
	t.buf.set(&pending{edit: edit{entry: entry{key: append([]byte(nil), key...)}, del: true}})
	return nil
}

// DeleteCursorAtKey deletes the key and returns the cursor to the value.
func (t *Tx) DeleteCursorAtKey(ctx context.Context, key []byte) (*block.Cursor, error) {
	// Take the cursor of the value the key holds.
	if err := t.writable(ctx, key); err != nil {
		return nil, err
	}
	cursor, err := t.GetCursorAtKey(ctx, key)
	if err != nil || cursor == nil {
		return nil, err
	}

	// Buffer the removal.
	return cursor, t.Delete(ctx, key)
}

// ApplyWriteBatch buffers replacements and deletions. The last entry for
// each key wins. The batch reaches the tree with the transaction's other
// writes, in the one pass of the next Flush or Commit.
func (t *Tx) ApplyWriteBatch(ctx context.Context, entries []kvtx.WriteBatchEntry) error {
	for i := range entries {
		// Buffer a deletion.
		e := &entries[i]
		if e.Delete {
			if err := t.Delete(ctx, e.Key); err != nil {
				return err
			}
			continue
		}

		// Buffer a replacement.
		if err := t.Set(ctx, e.Key, e.Value); err != nil {
			return err
		}
	}
	return ctx.Err()
}

// ScanPrefix iterates over keys with a prefix.
func (t *Tx) ScanPrefix(ctx context.Context, prefix []byte, cb func(key, val []byte) error) error {
	// Open an iterator at the first key with the prefix.
	it := NewIterator(ctx, t, prefix, false)
	defer it.Close()

	// Pass each entry to the callback.
	for it.Next() {
		value, err := it.Value()
		if err != nil {
			return err
		}
		if err := cb(it.Key(), value); err != nil {
			return err
		}
	}
	return it.Err()
}

// ScanPrefixKeys iterates over keys with a prefix.
func (t *Tx) ScanPrefixKeys(ctx context.Context, prefix []byte, cb func(key []byte) error) error {
	// Open an iterator at the first key with the prefix.
	it := NewIterator(ctx, t, prefix, false)
	defer it.Close()

	// Pass each key to the callback.
	for it.Next() {
		if err := cb(it.Key()); err != nil {
			return err
		}
	}
	return it.Err()
}

// Iterate returns an iterator with a given key prefix.
func (t *Tx) Iterate(ctx context.Context, prefix []byte, sort, reverse bool) kvtx.Iterator {
	return NewIterator(ctx, t, prefix, reverse)
}

// BlockIterate returns the block iterator.
func (t *Tx) BlockIterate(ctx context.Context, prefix []byte, sort, reverse bool) kvtx.BlockIterator {
	return NewIterator(ctx, t, prefix, reverse)
}

// _ is a type assertion
var (
	_ kvtx.BlockTx         = (*Tx)(nil)
	_ kvtx.BatchTxOps      = (*Tx)(nil)
	_ kvtx.WriteBatchTxOps = (*Tx)(nil)
)
