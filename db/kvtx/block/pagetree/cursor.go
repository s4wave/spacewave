package kvtx_block_pagetree

import (
	"context"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
)

// loadPage returns the shared decoded page at reader.
func loadPage(ctx context.Context, reader block.ReadCursor) (*Page, error) {
	page, err := block.UnmarshalReadBlock[Page](ctx, reader)
	if err == nil && page == nil {
		err = errors.Wrap(block.ErrNotFound, "pagetree: page")
	}
	return page, err
}

// childReader returns a reader at the block entry i of page references, where
// reader read page. A reference the reader memoized costs no allocation.
func childReader(reader block.ReadCursor, page *Page, i int) block.ReadCursor {
	id, hashType, digest, _ := parseMarkedRef(entryRef(page.kind(i), page.payload(i)))
	return reader.FollowDigest(refID(i), hashType, digest, id)
}

// loadChild returns the reader and the page of child i of an internal page.
func loadChild(ctx context.Context, reader block.ReadCursor, page *Page, i int) (block.ReadCursor, *Page, error) {
	reader = childReader(reader, page, i)
	child, err := loadPage(ctx, reader)
	if err == nil && child.level+1 != page.level {
		err = errors.Wrap(ErrMalformedPage, "child level")
	}
	return reader, child, err
}

// frame is one page on a tree cursor's path.
type frame struct {
	// reader read the page.
	reader block.ReadCursor
	// page is the decoded page.
	page *Page
	// index is the entry the path follows, in a page above the cursor's
	// level. The cursor's owner keeps its own position in the last frame.
	index int
}

// treeCursor visits the pages of one level of a stored tree in key order. It
// holds the path from the top page to its current page, and steps to the
// neighbouring page through the lowest ancestor that has one.
type treeCursor struct {
	// top reads the tree's top page.
	top block.ReadCursor
	// level is the level of the pages the cursor visits.
	level uint8
	// path runs from the top page to the current page. It is empty before
	// the first seek and once the cursor steps off either end of the level.
	path []frame
}

// page returns the current page, or nil when the cursor stands on none.
func (c *treeCursor) page() *Page {
	if len(c.path) == 0 {
		return nil
	}
	return c.path[len(c.path)-1].page
}

// reader returns the reader of the current page.
func (c *treeCursor) reader() block.ReadCursor {
	return c.path[len(c.path)-1].reader
}

// edge is how a descent picks the child of each page it passes.
type edge int8

const (
	// edgeFirst picks the first child.
	edgeFirst edge = iota
	// edgeLast picks the last child.
	edgeLast
	// edgeKey picks the child that covers a key.
	edgeKey
)

// pick returns the child of page a descent toward e follows.
func (e edge) pick(page *Page, key []byte) int {
	switch e {
	case edgeLast:
		return page.Len() - 1
	case edgeKey:
		return page.childIndex(key)
	default:
		return 0
	}
}

// seek moves to the page that covers key: the last page whose first key is
// not greater than key, or the level's first page.
func (c *treeCursor) seek(ctx context.Context, key []byte) error {
	return c.start(ctx, edgeKey, key)
}

// first moves to the level's first page.
func (c *treeCursor) first(ctx context.Context) error {
	return c.start(ctx, edgeFirst, nil)
}

// last moves to the level's last page.
func (c *treeCursor) last(ctx context.Context) error {
	return c.start(ctx, edgeLast, nil)
}

// start moves to the page of the cursor's level that a descent from the top
// page toward e reaches.
func (c *treeCursor) start(ctx context.Context, e edge, key []byte) error {
	// Load the top page, which every path begins with.
	c.path = c.path[:0]
	page, err := loadPage(ctx, c.top)
	if err != nil {
		return err
	}

	// Pick the top page's child and descend from it.
	c.path = append(c.path, frame{reader: c.top, page: page})
	if page.level > c.level {
		c.path[0].index = e.pick(page, key)
	}
	return c.extend(ctx, e, key)
}

// extend loads the child the last frame's index names and descends from it
// toward e, until the path ends at a page of the cursor's level. A failed
// descent leaves the cursor on no page.
func (c *treeCursor) extend(ctx context.Context, e edge, key []byte) error {
	for {
		// Stop at a page of the cursor's level.
		f := &c.path[len(c.path)-1]
		if f.page.level <= c.level {
			return nil
		}

		// Load the chosen child and pick its child in turn.
		reader, child, err := loadChild(ctx, f.reader, f.page, f.index)
		if err != nil {
			c.path = c.path[:0]
			return err
		}
		next := frame{reader: reader, page: child}
		if child.level > c.level {
			next.index = e.pick(child, key)
		}
		c.path = append(c.path, next)
	}
}

// next moves to the following page of the level and reports whether there is
// one. Past the last page the cursor stands on no page.
func (c *treeCursor) next(ctx context.Context) (bool, error) {
	for depth := len(c.path) - 2; depth >= 0; depth-- {
		if f := &c.path[depth]; f.index+1 < f.page.Len() {
			f.index++
			c.path = c.path[:depth+1]
			return true, c.extend(ctx, edgeFirst, nil)
		}
	}
	c.path = c.path[:0]
	return false, nil
}

// prev moves to the preceding page of the level and reports whether there is
// one. Before the first page the cursor stands on no page.
func (c *treeCursor) prev(ctx context.Context) (bool, error) {
	for depth := len(c.path) - 2; depth >= 0; depth-- {
		if f := &c.path[depth]; f.index > 0 {
			f.index--
			c.path = c.path[:depth+1]
			return true, c.extend(ctx, edgeLast, nil)
		}
	}
	c.path = c.path[:0]
	return false, nil
}

// atEnd reports whether the current page is the level's last.
func (c *treeCursor) atEnd() bool {
	for depth := len(c.path) - 2; depth >= 0; depth-- {
		if f := &c.path[depth]; f.index+1 < f.page.Len() {
			return false
		}
	}
	return true
}

// nextMayBeLast reports whether the page after the current one may be the
// level's last, without reading it. It is exact when both pages share their
// parent, and otherwise true whenever the following page begins the level's
// last subtree.
func (c *treeCursor) nextMayBeLast() bool {
	for depth := len(c.path) - 2; depth >= 0; depth-- {
		f := &c.path[depth]
		switch {
		case f.index+2 < f.page.Len():
			return false
		case f.index+2 == f.page.Len():
			// The next page begins this page's last child: it may be last
			// when every page above is on its last child too.
			above := treeCursor{path: c.path[:depth+1]}
			return above.atEnd()
		}
	}
	return false
}

// upperBound returns the first key of the level's following page, which
// bounds the keys the current page covers, and false on the last page. An
// internal entry's key is the first key of every page on its left edge, so
// the bound is read from the lowest ancestor without loading a page.
func (c *treeCursor) upperBound() ([]byte, bool) {
	for depth := len(c.path) - 2; depth >= 0; depth-- {
		f := &c.path[depth]
		if f.index+1 < f.page.Len() {
			return f.page.Key(f.index + 1), true
		}
	}
	return nil, false
}

// pageRef returns the current page's first key and encoded reference, where
// topRef is the encoded reference of the top page.
func (c *treeCursor) pageRef(topRef []byte) pageRef {
	ref := topRef
	if n := len(c.path); n > 1 {
		parent := &c.path[n-2]
		ref = parent.page.payload(parent.index)
	}
	return pageRef{key: c.page().Key(0), ref: ref}
}
