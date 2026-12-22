package kvtx_block_pagetree

import (
	"bytes"
	"context"
	"slices"

	"github.com/s4wave/spacewave/db/block"
)

// edit is one change to the sorted entries of a level: a key to remove, or an
// entry to insert or put in place of the entry with its key.
type edit struct {
	entry
	// del removes the key instead of storing the entry.
	del bool
}

// merge applies sorted edits of distinct keys to the tree and returns the
// root of the result, which is the tree a bulk load of the resulting entries
// builds. It works from the leaves up: each level rewrites the pages its
// edits reach, and passes the first keys and references that changed to the
// level above as that level's edits. It reads each rewritten page once and
// writes each new page once.
func (t *Tx) merge(ctx context.Context, edits []edit) (*Root, error) {
	// An empty tree has no page to merge into: load the puts in bulk.
	if t.reader == nil {
		return t.build(ctx, edits)
	}

	// Rewrite each stored level in turn. A level that changes no page leaves
	// every level above it as it is.
	height := t.root.GetHeight()
	size := t.root.GetSize()
	for level := range height {
		var err error
		if edits, size, err = t.mergeLevel(ctx, uint8(level), edits, size); err != nil {
			return nil, err
		}
		if len(edits) == 0 {
			return t.newRoot(t.root.GetPageRef().Clone(), size, height), nil
		}
	}

	// The edits left over change the list of pages of the top level, which
	// held the one top page.
	top := treeCursor{top: *t.reader, level: uint8(height - 1)} //nolint:gosec // Root.Validate bounds the height by MaxHeight
	if err := top.first(ctx); err != nil {
		return nil, err
	}
	pages := editTopPage(top.pageRef(appendRef(nil, t.root.GetPageRef())), edits)
	return t.settleTop(ctx, pages, height, size)
}

// build loads the puts among sorted edits into a new tree.
func (t *Tx) build(ctx context.Context, edits []edit) (*Root, error) {
	// Feed every put to a builder of the leaf level.
	tb := newTreeBuilder(t, 0)
	var size uint64
	for i := range edits {
		e := &edits[i]
		if e.del {
			continue
		}
		if err := tb.add(ctx, e.key, e.kind, e.payload); err != nil {
			return nil, err
		}
		size++
	}

	// End the levels at the first one that fits in a page.
	top, height, err := tb.finish(ctx)
	if err != nil || height == 0 {
		return t.newRoot(nil, 0, 0), err
	}
	return t.newRoot(decodeRef(top.ref), size, height), nil
}

// settleTop returns the root of a tree whose level height-1 consists of
// pages, the list a merge of the old top level left.
func (t *Tx) settleTop(ctx context.Context, pages []pageRef, height uint32, size uint64) (*Root, error) {
	// No page is the empty tree.
	if len(pages) == 0 {
		return t.newRoot(nil, 0, 0), nil
	}

	// Several pages need levels above them, up to one that fits in a page.
	if len(pages) > 1 {
		tb := newTreeBuilder(t, uint8(height)) //nolint:gosec // Root.Validate bounds the height by MaxHeight
		for _, page := range pages {
			if err := tb.add(ctx, page.key, kindChild, page.ref); err != nil {
				return nil, err
			}
		}
		top, height, err := tb.finish(ctx)
		if err != nil {
			return nil, err
		}
		return t.newRoot(decodeRef(top.ref), size, height), nil
	}

	// One page is the top unless it has a single child: then the level below
	// it fits in a page too, and the top is the lowest such level.
	ref := decodeRef(pages[0].ref)
	for {
		reader := t.openReader(ctx, ref)
		page, err := loadPage(ctx, *reader)
		if err != nil {
			return nil, err
		}
		if page.level == 0 || page.Len() > 1 {
			return t.newRoot(ref, size, uint32(page.level)+1), nil
		}
		ref = decodeRef(page.payload(0))
	}
}

// editTopPage returns the sorted pages of a level that held the one page top,
// after the sorted edits a merge of the level left. No edit names a page the
// merge wrote again unchanged, so top stays in the list unless an edit has its
// first key: a page that ends by rule keeps its bytes when a write adds pages
// before or after it.
func editTopPage(top pageRef, edits []edit) []pageRef {
	// Place top before the first edit at or past its key.
	at, named := slices.BinarySearchFunc(edits, top.key, func(e edit, key []byte) int {
		return bytes.Compare(e.key, key)
	})
	pages := make([]pageRef, 0, len(edits)+1)
	for i := range edits {
		if i == at && !named {
			pages = append(pages, top)
		}
		if !edits[i].del {
			pages = append(pages, pageRef{key: edits[i].key, ref: edits[i].payload})
		}
	}

	// Every edit sorts before a top page that no edit has reached.
	if at == len(edits) {
		pages = append(pages, top)
	}
	return pages
}

// mergeLevel applies sorted edits to the pages of one level and returns the
// edits they make to the level above, with the tree's key count, which edits
// of the leaf level change.
//
// It handles the edits in runs. A run starts at the page that covers the next
// edit and feeds a builder that page's entries merged with the edits it
// covers, then the following pages the same way, until the builder ends a
// page exactly where a stored page ended. From there on the stored pages are
// the ones the builder would write, because the chunker's state depends on
// the open page's keys alone, so the run stops and the next begins at the
// page of the next edit. A run that begins at the page after the last one
// continues it, so the builder still holds the page before it.
//
// The level's last page needs care, since a short last page joins the page
// before it. A run that stops just before a short last page takes it in, and
// a run that leaves a short last page with no page of its own before it
// takes in the stored page before the run. Both apply only to a run that
// inserted or removed a key: a run that only replaced payloads leaves every
// page its keys, so the stored pages already join as their keys require, and
// it reads no page beyond the ones its edits name.
func (t *Tx) mergeLevel(ctx context.Context, level uint8, edits []edit, size uint64) ([]edit, uint64, error) {
	// Collect the pages each run reads and writes.
	var out []edit
	var removed, added []pageRef
	builder := newLevelBuilder(t, level, func(_ context.Context, page pageRef) error {
		added = append(added, page)
		return nil
	})
	defer builder.free()
	cursor := treeCursor{top: *t.reader, level: level}
	topRef := appendRef(nil, t.root.GetPageRef())

	// bound is the first key of the page after the last one a run read, and
	// reshaped tells whether the runs since the last release changed a key.
	var bound []byte
	var bounded, reshaped bool
	for len(edits) != 0 {
		// Start at the page that covers the next edit. Unless it follows
		// the last run's pages, that run is over: write its held page and
		// pass its changes to the level above.
		if err := cursor.seek(ctx, edits[0].key); err != nil {
			return nil, 0, err
		}
		if !bounded || !bytes.Equal(cursor.page().restartKey(0), bound) {
			if err := builder.release(ctx); err != nil {
				return nil, 0, err
			}
			out = appendPageEdits(out, removed, added)
			removed, added, reshaped = removed[:0], added[:0], false
		}

		for {
			// Rewrite the page with the edits it covers.
			removed = append(removed, cursor.pageRef(topRef))
			bound, bounded = cursor.upperBound()
			n := 0
			for n < len(edits) && (!bounded || bytes.Compare(edits[n].key, bound) < 0) {
				n++
			}
			delta, moved, err := mergePage(ctx, builder, cursor.page(), edits[:n])
			if err != nil {
				return nil, 0, err
			}
			edits, reshaped = edits[n:], reshaped || moved
			if level == 0 {
				size = uint64(int64(size) + delta) //nolint:gosec // a merge deletes only keys the tree holds
			}

			// The level's last page ends the level.
			if !bounded {
				if removed, err = t.endLevel(ctx, builder, level, removed, topRef, reshaped); err != nil {
					return nil, 0, err
				}
				break
			}

			// Go on while the builder has an open page, and into a short
			// last page, which may join a page the run gave other keys.
			more := builder.open()
			if !more && reshaped && len(edits) == 0 && cursor.nextMayBeLast() {
				if _, err := cursor.next(ctx); err != nil {
					return nil, 0, err
				}
				if cursor.atEnd() && cursor.page().low(builder.chunk.valueMin) < PageMinSize {
					continue
				}
			}
			if !more {
				break
			}
			if _, err := cursor.next(ctx); err != nil {
				return nil, 0, err
			}
		}
	}

	// End the last run.
	if err := builder.release(ctx); err != nil {
		return nil, 0, err
	}
	return appendPageEdits(out, removed, added), size, nil
}

// endLevel ends a level whose last stored page a run has read, and returns
// the pages the run removed. When a run that changed keys leaves a short last
// page and no page of its own before it, the stored page before the run is
// read and offered to the builder for a join. That page is rewritten either
// way, and keeps its reference when the two do not join.
func (t *Tx) endLevel(ctx context.Context, builder *levelBuilder, level uint8, removed []pageRef, topRef []byte, reshaped bool) ([]pageRef, error) {
	// Offer the stored page before the run to a short last page.
	if reshaped && builder.short() && !builder.holding() {
		before := treeCursor{top: *t.reader, level: level}
		if err := before.seek(ctx, removed[0].key); err != nil {
			return nil, err
		}
		found, err := before.prev(ctx)
		if err != nil {
			return nil, err
		}
		if found {
			removed = slices.Insert(removed, 0, before.pageRef(topRef))
			builder.hold(before.page())
		}
	}

	// Write the level's last pages.
	return removed, builder.flush(ctx)
}

// mergePage feeds builder the entries of page merged with the sorted edits
// the page covers. It returns the change in the number of entries, and
// whether an edit inserted or removed a key.
func mergePage(ctx context.Context, builder *levelBuilder, page *Page, edits []edit) (int64, bool, error) {
	// Stand on the page's first entry.
	var key []byte
	var delta int64
	var moved bool
	i, n := 0, page.Len()
	if n != 0 {
		key = page.nextKey(key, 0)
	}

	// Take the lesser of the page's next entry and the next edit until both
	// run out.
	for i < n || len(edits) != 0 {
		// Order the page's next entry against the next edit.
		order := 1
		if i < n {
			order = -1
			if len(edits) != 0 {
				order = bytes.Compare(key, edits[0].key)
			}
		}

		// Keep an entry no edit names. An edit of its key replaces or
		// removes it, and an edit of a key the page lacks inserts it.
		var err error
		switch {
		case order < 0:
			err = builder.add(ctx, key, page.kind(i), page.payload(i))
		case edits[0].del && order == 0:
			delta, moved = delta-1, true
		case edits[0].del:
		default:
			if order > 0 {
				delta, moved = delta+1, true
			}
			err = builder.add(ctx, edits[0].key, edits[0].kind, edits[0].payload)
		}
		if err != nil {
			return 0, false, err
		}

		// Step past what was consumed.
		if order >= 0 {
			edits = edits[1:]
		}
		if order > 0 {
			continue
		}
		if i++; i < n {
			key = page.nextKey(key, i)
		}
	}
	return delta, moved, nil
}

// appendPageEdits appends to out the edits that turn the sorted pages removed
// from a level into the sorted pages added to it: a removal for each first
// key that is gone, and a put for each page that is new or has a new
// reference. A page written again unchanged yields no edit.
func appendPageEdits(out []edit, removed, added []pageRef) []edit {
	for len(removed) != 0 || len(added) != 0 {
		// Order the next removed page against the next added one.
		order := 1
		if len(removed) != 0 {
			order = -1
			if len(added) != 0 {
				order = bytes.Compare(removed[0].key, added[0].key)
			}
		}

		// Emit the removal or the put, unless the page is unchanged.
		switch {
		case order < 0:
			out = append(out, edit{entry: entry{key: removed[0].key}, del: true})
		case order > 0 || !bytes.Equal(removed[0].ref, added[0].ref):
			out = append(out, edit{entry: entry{key: added[0].key, kind: kindChild, payload: added[0].ref}})
		}

		// Step past what was consumed.
		if order <= 0 {
			removed = removed[1:]
		}
		if order >= 0 {
			added = added[1:]
		}
	}
	return out
}

// openReader returns a reader at the stored page ref names, or nil for the
// empty reference. It borrows the tree's cursor while that is clean. Once
// the tree has replaced its root the cursor is dirty, and the reader borrows
// a private read-only view of the staging store instead. A write of the
// block transaction drains that store and the next page starts a new one,
// so the view is reopened whenever the staging store is no longer its own.
func (t *Tx) openReader(ctx context.Context, ref *block.BlockRef) *block.ReadCursor {
	// An empty tree has no page to read.
	if ref.GetEmpty() {
		return nil
	}

	// Borrow the tree's own cursor while it lends stored references.
	if reader := block.NewReadCursor(ctx, t.bcs, ref); reader != nil {
		return reader
	}

	// Read staged pages through a private view of the current staging
	// store. Readers opened on an earlier view keep it, and still reach the
	// pages it held, which its store published.
	if t.readSource == nil || t.readSource.GetTransaction().GetStoreOps() != stagedStore(ctx, t.bcs) {
		t.readSource = stagedReadSource(ctx, t.bcs)
	}
	return block.NewReadCursor(ctx, t.readSource, ref)
}
