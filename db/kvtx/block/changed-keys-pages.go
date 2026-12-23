package kvtx_block

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/s4wave/spacewave/db/block"
	pagetree "github.com/s4wave/spacewave/db/kvtx/block/pagetree"
	"golang.org/x/sync/errgroup"
)

// errUnwrittenPages is returned for a comparison of a page tree whose top page
// position holds changes that are not written.
var errUnwrittenPages = errors.New("page tree comparison needs written pages")

// pageDiff compares two page trees in one ordered pass. Each side holds only
// the path of decoded pages down to its position, and entries are compared in
// their pages, so a child page both trees share costs a digest comparison and
// no allocation.
//
// The side at the lesser key moves first. A key one side has passed is in no
// page still ahead of it, so the lesser side's entry is not in the other tree.
// At equal keys the taller side opens its page, since the page below it may be
// the one the other side stands at.
type pageDiff struct {
	// before is the position in the older tree.
	before pageSide
	// after is the position in the newer tree.
	after pageSide
	// ranges are the sorted, disjoint ranges to compare, or nil for every key.
	ranges []KeyRange
	// loads lists the pages the next load reads.
	loads []*pageAhead
	// key is scratch for the key of an entry ahead of a position.
	key []byte
	// otherKey is scratch for the key of an entry ahead on the other side.
	otherKey []byte
	// end is scratch for the key that ends an entry's span.
	end []byte
}

// pageSide is a position in one page tree: an entry of the last page on its
// path, or the whole tree before its top page is opened.
type pageSide struct {
	// top reads the top page.
	top pageAhead
	// topID is the top page's digest.
	topID []byte
	// topHeight is the number of page levels.
	topHeight int
	// unopened is set while the position is the whole tree.
	unopened bool
	// path runs from the top page to the position's page. It is empty before
	// the top page is opened and after the last entry.
	path []pageFrame
}

// pageFrame is one page on a side's path.
type pageFrame struct {
	// reader read the page.
	reader block.ReadCursor
	// page is the decoded page.
	page *pagetree.Page
	// index is the entry the path follows.
	index int
	// key is the key of that entry, in a buffer the frame reuses.
	key []byte
	// ahead holds child pages loaded before the path reached them, in order.
	ahead []pageAhead
}

// pageAhead is one page to load or loaded ahead of a side's position.
type pageAhead struct {
	// reader reads the page.
	reader block.ReadCursor
	// page is the decoded page once loaded.
	page *pagetree.Page
	// index is the page's entry in its parent.
	index int
}

// newPageSide stands before the tree of the KeyValueStore root at cursor,
// without reading a page.
func newPageSide(ctx context.Context, cursor *block.Cursor, root *KeyValueStore) (pageSide, error) {
	// An empty tree has no position.
	tree := root.GetPageTreeRoot()
	if tree.GetSize() == 0 {
		return pageSide{}, nil
	}

	// Read the top page through its own position, which stays clean when the
	// store root has unwritten changes. No reader lends a dirty position, whose
	// pages are not all stored.
	ref := tree.GetPageRef()
	if ref.GetEmpty() {
		return pageSide{}, fmt.Errorf("%w: no top page", pagetree.ErrMalformedRoot)
	}
	reader := block.NewReadCursor(ctx, cursor.FollowSubBlock(4).FollowRef(1, ref), ref)
	if reader == nil {
		return pageSide{}, errUnwrittenPages
	}
	return pageSide{
		top:       pageAhead{reader: *reader},
		topID:     ref.GetHash().GetHash(),
		topHeight: int(tree.GetHeight()),
		unopened:  true,
	}, nil
}

// walk calls emit with each entry that differs, in ascending key order. A nil
// ranges stops after maxKeys entries or changedKeysMaxVisits positions with
// complete unset when entries remain.
func (d *pageDiff) walk(ctx context.Context, maxKeys int, emit func(ChangedEntry) error) (complete bool, err error) {
	var emitted int
	for visited := 0; !d.before.done() || !d.after.done(); visited++ {
		// Bound the comparison by cancellation, positions and changed keys.
		if err := ctx.Err(); err != nil {
			return false, err
		}
		if d.ranges == nil && (visited >= changedKeysMaxVisits || emitted >= maxKeys) {
			return false, nil
		}

		// Step over an entry that holds no key in the ranges.
		if d.ranges != nil {
			if !d.mayHoldKey(&d.before) {
				d.before.step()
				continue
			}
			if !d.mayHoldKey(&d.after) {
				d.after.step()
				continue
			}
		}

		// Step over a subtree both trees hold.
		order := comparePageSides(&d.before, &d.after)
		beforeHeight, afterHeight := d.before.height(), d.after.height()
		if order == 0 && beforeHeight != 0 && beforeHeight == afterHeight && bytes.Equal(d.before.id(), d.after.id()) {
			d.before.step()
			d.after.step()
			continue
		}

		// Open the pages in the way of the next comparable entry.
		openBefore := order <= 0 && beforeHeight != 0 && (order < 0 || beforeHeight >= afterHeight)
		openAfter := order >= 0 && afterHeight != 0 && (order > 0 || afterHeight >= beforeHeight)
		if openBefore || openAfter {
			if err := d.open(ctx, openBefore, openAfter); err != nil {
				return false, err
			}
			continue
		}

		// Take the values of the lesser key, or of the key both trees hold.
		var entry ChangedEntry
		if order <= 0 {
			entry.Key, entry.Before = d.before.key(), d.before.value()
		}
		if order >= 0 {
			entry.Key, entry.After = d.after.key(), d.after.value()
		}

		// Emit the entry unless both trees hold the same value.
		var equal bool
		if order == 0 {
			if equal, err = entry.Before.equal(ctx, entry.After); err != nil {
				return false, err
			}
		}
		if !equal {
			emitted++
			if err := emit(entry); err != nil {
				return false, err
			}
		}

		// Move past the key.
		if order <= 0 {
			d.before.step()
		}
		if order >= 0 {
			d.after.step()
		}
	}
	return true, nil
}

// comparePageSides orders two positions by key, with a finished side last. A
// tree whose top page is unopened has no known key and may start with the other
// side's page, so it compares equal.
func comparePageSides(a, b *pageSide) int {
	switch {
	case a.done():
		return 1
	case b.done():
		return -1
	case a.unopened || b.unopened:
		return 0
	default:
		return bytes.Compare(a.key(), b.key())
	}
}

// mayHoldKey reports whether the side's position may hold a key in the ranges.
// A finished side reports true, since it has nothing to step over.
func (d *pageDiff) mayHoldKey(s *pageSide) bool {
	// A tree of unknown keys may hold any, and a leaf entry holds one, which
	// ends before the same key with a zero byte added.
	if s.unopened || s.done() {
		return true
	}
	if s.height() == 0 {
		d.end = append(append(d.end[:0], s.key()...), 0)
		return spanHoldsKeyIn(s.key(), d.end, d.ranges)
	}

	// A child page spans the keys up to the following entry.
	var bounded bool
	d.end, bounded = s.appendEnd(d.end[:0], len(s.path)-1)
	if !bounded {
		return spanHoldsKeyIn(s.key(), nil, d.ranges)
	}
	return spanHoldsKeyIn(s.key(), d.end, d.ranges)
}

// open loads the page at each chosen side's position, together with the pages
// after it that the walk is certain to open, and moves the side to the page's
// first entry.
func (d *pageDiff) open(ctx context.Context, before, after bool) error {
	// Plan both sides before either moves, since each plan reads the other.
	d.loads = d.loads[:0]
	if before {
		d.plan(&d.before, &d.after)
	}
	if after {
		d.plan(&d.after, &d.before)
	}
	if err := loadPagesAhead(ctx, d.loads); err != nil {
		return err
	}

	// Enter the loaded pages.
	if before {
		if err := d.before.enter(); err != nil {
			return err
		}
	}
	if after {
		return d.after.enter()
	}
	return nil
}

// plan adds the page at the position of s to the pages to load, unless an
// earlier plan loaded it. It adds up to changedKeysLoadConcurrency pages in all
// with those that follow it under the same parent and that the other side is
// known not to share, so the walk reads no page it would have skipped. It scans
// at most the two pages at the level of s and reads none.
func (d *pageDiff) plan(s, other *pageSide) {
	// Load the top page alone.
	if s.unopened {
		d.loads = append(d.loads, &s.top)
		return
	}

	// Drop the pages behind the position, and stop at one already loaded.
	f := &s.path[len(s.path)-1]
	for len(f.ahead) != 0 && f.ahead[0].index < f.index {
		f.ahead[0] = pageAhead{}
		f.ahead = f.ahead[1:]
	}
	if len(f.ahead) != 0 {
		// Load a page an earlier plan took for shared by itself.
		if f.ahead[0].index != f.index {
			f.ahead = slices.Insert(f.ahead, 0, f.childAhead(f.index))
			d.loads = append(d.loads, &f.ahead[0])
		}
		return
	}

	// Find the other side's page at this level, whose entries the children
	// may share.
	level := f.page.Level()
	var peer *pageFrame
	peerDepth := -1
	if len(other.path) != 0 {
		peerDepth = other.path[0].page.Level() - level
		if peerDepth >= 0 && peerDepth < len(other.path) {
			peer = &other.path[peerDepth]
		}
	}
	var peerIndex int
	if peer != nil {
		peerIndex = peer.index
		d.otherKey = append(d.otherKey[:0], peer.key...)
	}

	// Add the position's page, then each following child in turn.
	f.ahead = append(f.ahead[:0], f.childAhead(f.index))
	d.key = append(d.key[:0], f.key...)
scan:
	for i := f.index + 1; i < f.page.Len() && len(f.ahead) < changedKeysLoadConcurrency; i++ {
		// Leave out a child without a key in the ranges.
		d.key = f.page.NextKey(d.key, i)
		if d.ranges != nil && !d.childInRanges(s, f, i) {
			continue
		}

		// Decide whether the other side can hold the same child.
		switch {
		case other.done():
			// Nothing is left to share.
		case other.unopened:
			// Only the other tree's top page may be the child.
			if other.topHeight > level || bytes.Equal(f.page.ChildID(i), other.topID) {
				break scan
			}
		case peer != nil:
			// Look for the child among the peer's remaining entries. A child
			// past them may be in the page after the peer.
			for peerIndex < peer.page.Len() && bytes.Compare(d.otherKey, d.key) < 0 {
				peerIndex++
				if peerIndex < peer.page.Len() {
					d.otherKey = peer.page.NextKey(d.otherKey, peerIndex)
				}
			}
			if peerIndex == peer.page.Len() {
				if !other.lastPage(peerDepth) {
					break scan
				}
			} else if bytes.Equal(f.page.ChildID(i), peer.page.ChildID(peerIndex)) {
				continue
			}
		case peerDepth >= 0 && bytes.Compare(d.key, other.key()) >= 0:
			// The other side has not opened its page at this level.
			break scan
		}
		f.ahead = append(f.ahead, f.childAhead(i))
	}

	// Queue the planned pages, whose places no longer move.
	for i := range f.ahead {
		d.loads = append(d.loads, &f.ahead[i])
	}
}

// childInRanges reports whether child i of the last page f on the path of s,
// whose key is in d.key, may hold a key in the ranges.
func (d *pageDiff) childInRanges(s *pageSide, f *pageFrame, i int) bool {
	// End the child at the following entry of its page.
	if i+1 < f.page.Len() {
		d.end = f.page.NextKey(append(d.end[:0], d.key...), i+1)
		return spanHoldsKeyIn(d.key, d.end, d.ranges)
	}

	// End the last child where the page ends.
	var bounded bool
	d.end, bounded = s.appendEnd(d.end[:0], len(s.path)-2)
	if !bounded {
		return spanHoldsKeyIn(d.key, nil, d.ranges)
	}
	return spanHoldsKeyIn(d.key, d.end, d.ranges)
}

// loadPagesAhead loads pages, at most changedKeysLoadConcurrency at once, and
// returns the first failure. A single page loads on the caller's goroutine.
func loadPagesAhead(ctx context.Context, pages []*pageAhead) error {
	// Load one page, the common case of a small change, without a goroutine.
	if len(pages) <= 1 {
		for _, page := range pages {
			return page.load(ctx)
		}
		return nil
	}

	// Load several at once. Each load writes only its own page.
	eg, ctx := errgroup.WithContext(ctx)
	eg.SetLimit(changedKeysLoadConcurrency)
	for _, page := range pages {
		eg.Go(func() error { return page.load(ctx) })
	}
	return eg.Wait()
}

// load reads the shared decoded page.
func (p *pageAhead) load(ctx context.Context) error {
	// Read the page, and report a block the store lacks by its reference.
	page, err := block.UnmarshalReadBlock[pagetree.Page](ctx, p.reader)
	if err == nil && page == nil {
		err = block.NotFoundError(p.reader.Cursor().GetRef())
	}
	if err != nil {
		return fmt.Errorf("page tree page: %w", err)
	}

	// Keep the page for the side that enters it.
	p.page = page
	return nil
}

// childAhead returns the unloaded child i of the frame's page.
func (f *pageFrame) childAhead(i int) pageAhead {
	reader, _ := f.page.FollowEntry(f.reader, i)
	return pageAhead{reader: reader, index: i}
}

// done reports whether the side has passed its last entry.
func (s *pageSide) done() bool {
	return !s.unopened && len(s.path) == 0
}

// height returns the number of page levels under the position, zero for a leaf
// entry and for a finished side.
func (s *pageSide) height() int {
	if s.unopened {
		return s.topHeight
	}
	if len(s.path) == 0 {
		return 0
	}
	return s.path[len(s.path)-1].page.Level()
}

// id returns the digest of the page at the position, which is not a leaf entry.
func (s *pageSide) id() []byte {
	if s.unopened {
		return s.topID
	}
	f := &s.path[len(s.path)-1]
	return f.page.ChildID(f.index)
}

// key returns the key at the position, valid until the side moves.
func (s *pageSide) key() []byte {
	return s.path[len(s.path)-1].key
}

// value returns the value of the leaf entry at the position.
func (s *pageSide) value() ChangedValue {
	f := &s.path[len(s.path)-1]
	return ChangedValue{reader: f.reader, page: f.page, index: f.index}
}

// appendEnd appends to dst the first key after the page or entry the path
// follows at depth, and returns false when nothing follows it.
func (s *pageSide) appendEnd(dst []byte, depth int) ([]byte, bool) {
	for ; depth >= 0; depth-- {
		if f := &s.path[depth]; f.index+1 < f.page.Len() {
			return f.page.NextKey(append(dst, f.key...), f.index+1), true
		}
	}
	return dst, false
}

// lastPage reports whether the page at depth is the last of its level.
func (s *pageSide) lastPage(depth int) bool {
	for i := range depth {
		if f := &s.path[i]; f.index+1 < f.page.Len() {
			return false
		}
	}
	return true
}

// step moves past the position and everything under it.
func (s *pageSide) step() {
	// Pass the whole tree.
	if s.unopened {
		s.unopened = false
		return
	}

	// Move to the next entry of the lowest page that has one.
	for len(s.path) != 0 {
		f := &s.path[len(s.path)-1]
		if f.index++; f.index < f.page.Len() {
			f.key = f.page.NextKey(f.key, f.index)
			return
		}

		// Leave the page, keeping only the frame's buffers for the next one.
		clear(f.ahead)
		*f = pageFrame{key: f.key[:0], ahead: f.ahead[:0]}
		s.path = s.path[:len(s.path)-1]
	}
}

// enter moves from the page at the position, which is loaded, to its first
// entry.
func (s *pageSide) enter() error {
	// Take the loaded page from where it waits, and require the level its
	// parent or the root records.
	var next pageAhead
	if s.unopened {
		next, s.top = s.top, pageAhead{}
		if next.page.Level()+1 != s.topHeight {
			return fmt.Errorf("%w: top page level", pagetree.ErrMalformedRoot)
		}
	} else {
		f := &s.path[len(s.path)-1]
		next, f.ahead[0] = f.ahead[0], pageAhead{}
		f.ahead = f.ahead[1:]
		if next.page.Level()+1 != f.page.Level() {
			return fmt.Errorf("%w: child level", pagetree.ErrMalformedPage)
		}
	}
	if next.page.Len() == 0 {
		return fmt.Errorf("%w: no entry", pagetree.ErrMalformedPage)
	}
	s.unopened = false

	// Extend the path, reusing the buffers of the page last at this depth.
	depth := len(s.path)
	if depth < cap(s.path) {
		s.path = s.path[:depth+1]
	} else {
		s.path = append(s.path, pageFrame{})
	}
	f := &s.path[depth]
	f.reader, f.page, f.index, f.ahead = next.reader, next.page, 0, f.ahead[:0]
	f.key = next.page.NextKey(f.key[:0], 0)
	return nil
}
