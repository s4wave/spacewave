package kvtx_block_okra

import (
	"bytes"
	"context"
	"slices"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/block/blob"
)

// okraNodeKey identifies one entry position: the anchor or a key.
type okraNodeKey struct {
	// anchor indicates the anchor entry, which has no key.
	anchor bool
	// key is the entry key, nil for the anchor.
	key []byte
}

// okraLevelNode is one entry of a level being rebuilt, with the cursor of the
// child page it references, if any.
type okraLevelNode struct {
	// entry is the node's key entry.
	entry *Entry
	// child is the child page cursor, nil for leaf entries.
	child *block.Cursor
}

// okraBuiltPage is a newly built page with the detached cursor holding it.
type okraBuiltPage struct {
	// page is the built page.
	page *Page
	// cursor is the detached cursor holding the page and its child refs.
	cursor *block.Cursor
}

// newLevelValueNode snapshots the public builder input at the ownership boundary.
func newLevelValueNode(next BuildEntry) (okraLevelNode, error) {
	// Hash the leaf entry the builder input describes.
	leafHash, err := hashBuildEntry(next)
	if err != nil {
		return okraLevelNode{}, err
	}

	// Keep an inline value in its oneof field when the entry carries one.
	var valueBlobPresence isEntry_ValueBlobPresence
	if next.ValueBlob != nil {
		valueBlobPresence = &Entry_ValueBlob{ValueBlob: next.ValueBlob.CloneVT()}
	}

	// Build the level node around the hashed entry.
	return okraLevelNode{
		entry: &Entry{
			Key:               slices.Clone(next.Key),
			Hash:              leafHash,
			Size:              1,
			ValueRef:          next.ValueRef.Clone(),
			ValueIsBlob:       next.ValueIsBlob,
			ValueBlobPresence: valueBlobPresence,
		},
	}, nil
}

// setEntry replaces one leaf entry, rebuilding only the affected page window
// and propagating the parent change upward.
func (t *Tx) setEntry(ctx context.Context, next BuildEntry) error {
	// Snapshot the replacement value and hash its leaf entry.
	nextNode, err := newLevelValueNode(next)
	if err != nil {
		return err
	}
	key, leafHash := nextNode.entry.Key, nextNode.entry.Hash

	// Build the initial anchored tree when the root is empty.
	if t.root.GetSize() == 0 {
		return t.setRootFromLevelNodes(ctx, 0, []okraLevelNode{
			{entry: &Entry{Anchor: true, Hash: mustAnchorHash()}},
			nextNode,
		})
	}

	// Find the existing leaf entry before replacing it.
	page, _, idx, err := t.findEntry(ctx, key)
	if err != nil {
		return err
	}

	// Skip an unchanged value and identify the leaf entry being replaced.
	var oldKeys []okraNodeKey
	if page != nil {
		old := page.GetEntries()[idx]
		if bytes.Equal(old.GetHash(), leafHash) {
			return ctx.Err()
		}
		oldKeys = append(oldKeys, entryKey(old))
	}
	return t.replaceLevelEntries(ctx, 0, oldKeys, []okraLevelNode{nextNode})
}

// deleteEntry removes one leaf entry, reporting whether the key was present.
func (t *Tx) deleteEntry(ctx context.Context, key []byte) (bool, error) {
	// Find the leaf entry to remove.
	page, _, idx, err := t.findEntry(ctx, key)
	if err != nil || page == nil {
		return false, err
	}

	// Replace a single-key tree with empty root metadata.
	if t.root.GetSize() == 1 {
		return true, t.setEmptyRoot(ctx)
	}

	// Rebuild the affected leaf window without the removed entry.
	old := page.GetEntries()[idx]
	return true, t.replaceLevelEntries(ctx, 0, []okraNodeKey{entryKey(old)}, nil)
}

// replaceLevelEntries rebuilds the affected windows at one level, then carries
// all their parent changes upward together. Windows stay separate across
// untouched pages. Removing a boundary includes its predecessor. Overlapping
// windows merge before any page is built, so a shared ancestor is not rebuilt
// once per affected leaf. The old tree remains intact until the new root is
// set.
func (t *Tx) replaceLevelEntries(
	ctx context.Context,
	level uint32,
	oldKeys []okraNodeKey,
	replacements []okraLevelNode,
) error {
	// Leave the tree untouched when there are no entry changes.
	if len(oldKeys) == 0 && len(replacements) == 0 {
		return ctx.Err()
	}

	// Order the changed keys to locate affected page windows.
	slices.SortFunc(oldKeys, compareNodeKeys)
	slices.SortFunc(replacements, compareLevelNodes)
	locateKeys := make([]okraNodeKey, 0, len(oldKeys)+len(replacements))
	locateKeys = append(locateKeys, oldKeys...)
	for _, node := range replacements {
		locateKeys = append(locateKeys, entryKey(node.entry))
	}
	slices.SortFunc(locateKeys, compareNodeKeys)

	// Each window is an ordered list of paths into the unchanged source tree.
	// A changed page may pull in its predecessor when its boundary disappears.
	var windows [][]cursorPath
	for _, key := range locateKeys {
		// Reuse the previous window when it already contains the changed key.
		if len(windows) != 0 {
			last := windows[len(windows)-1]
			if pageContainsKey(last[len(last)-1].leaf().page, key) {
				continue
			}
		}

		// Locate the changed page and include a predecessor whose boundary disappears.
		path, err := findPagePath(ctx, cursorPages{t}, t.root, level, key)
		if err != nil {
			return err
		}
		page := path.leaf().page
		window := []cursorPath{path}
		if containsSortedNodeKey(oldKeys, pageStartKey(page)) && !page.GetStartsAtAnchor() {
			previous, ok, err := previousPagePath(ctx, cursorPages{t}, path, level, nil)
			if err != nil {
				return err
			}
			if ok {
				window = []cursorPath{previous, path}
			}
		}

		// Merge overlapping page windows and retain disjoint windows.
		if len(windows) != 0 {
			last := windows[len(windows)-1]
			if compareNodeKeys(pageStartKey(last[len(last)-1].leaf().page), pageStartKey(window[0].leaf().page)) == 0 {
				windows[len(windows)-1] = append(last, window[1:]...)
				continue
			}
		}
		windows = append(windows, window)
	}

	// Rebuild each affected window and collect its parent changes.
	var oldParentKeys []okraNodeKey
	var parentNodes []okraLevelNode
	nextReplacement := 0
	for _, paths := range windows {
		// Stop rebuilding page windows if the context was canceled.
		if err := ctx.Err(); err != nil {
			return err
		}

		// Retain unchanged entries and their child cursors from the source window.
		var windowNodes []okraLevelNode
		for _, path := range paths {
			frame := path.leaf()
			oldParentKeys = append(oldParentKeys, pageStartKey(frame.page))
			for idx, ent := range frame.page.GetEntries() {
				if containsSortedNodeKey(oldKeys, entryKey(ent)) {
					continue
				}
				var child *block.Cursor
				if level > 0 {
					child = frame.page.FollowChild(frame.cursor, idx)
				}
				windowNodes = append(windowNodes, okraLevelNode{entry: ent, child: child})
			}
		}

		// Merge replacement entries that fall below the window upper bound.
		upper := paths[len(paths)-1].leaf().page.GetUpperBound()
		for nextReplacement < len(replacements) {
			node := replacements[nextReplacement]
			if len(upper) != 0 && !node.entry.GetAnchor() && bytes.Compare(node.entry.GetKey(), upper) >= 0 {
				break
			}
			windowNodes = append(windowNodes, node)
			nextReplacement++
		}

		// Validate the combined entries before rebuilding the window.
		slices.SortFunc(windowNodes, compareLevelNodes)
		if err := validateLevelNodes(windowNodes); err != nil {
			return err
		}

		// Install the new root directly when rebuilding the root window.
		if level == t.root.GetHeight() {
			// There is one source root page, hence exactly one window at this level.
			return t.setRootFromLevelNodes(ctx, level, windowNodes)
		}

		// Build replacement pages and carry their entries into the parent level.
		pages, err := t.buildPagesFromLevelNodes(ctx, level, windowNodes, upper)
		if err != nil {
			return err
		}
		parents, err := parentNodesForPages(pages)
		if err != nil {
			return err
		}
		parentNodes = append(parentNodes, parents...)
	}
	return t.replaceLevelEntries(ctx, level+1, oldParentKeys, parentNodes)
}

// setRootFromLevelNodes builds pages from the nodes and collapses upward until
// a single-entry page above level becomes the new root.
func (t *Tx) setRootFromLevelNodes(ctx context.Context, level uint32, nodes []okraLevelNode) error {
	pages, err := t.buildPagesFromLevelNodes(ctx, level, nodes, nil)
	if err != nil {
		return err
	}
	for {
		if len(pages) == 1 && len(pages[0].page.GetEntries()) == 1 && pages[0].page.GetLevel() > 0 {
			return t.setRootPage(ctx, pages[0])
		}
		parentNodes, err := parentNodesForPages(pages)
		if err != nil {
			return err
		}
		level++
		pages, err = t.buildPagesFromLevelNodes(ctx, level, parentNodes, nil)
		if err != nil {
			return err
		}
	}
}

// setRootPage installs page's tree as the new root, descending through
// single-entry pages so the root references the deepest single page.
func (t *Tx) setRootPage(ctx context.Context, page okraBuiltPage) error {
	// Collapse single-entry internal pages before installing the root.
	builtRoot := page.cursor
	for page.page.GetLevel() > 1 && len(page.page.GetEntries()) == 1 {
		childCursor := page.page.FollowChild(page.cursor, 0)
		if childCursor == nil {
			return ErrUnexpectedPageMetadata
		}
		childPage, err := loadPage(ctx, childCursor)
		if err != nil {
			return err
		}
		if len(childPage.GetEntries()) != 1 {
			break
		}
		page = okraBuiltPage{page: childPage, cursor: childCursor}
	}

	// Discard the built pages when their root contains no keys.
	if page.page.GetSize() == 0 {
		err := t.setEmptyRoot(ctx)
		discardPages(builtRoot)
		return err
	}

	// Install the root metadata and release the detached build cursor.
	rootEntry := page.page.GetEntries()[0]
	t.replaceRoot(&Root{
		Size:           page.page.GetSize(),
		Height:         page.page.GetLevel(),
		RootHash:       slices.Clone(rootEntry.GetHash()),
		RootPageRef:    page.cursor.GetRef().Clone(),
		HashSize:       HashSize,
		FanoutDegree:   FanoutDegree,
		LevelsPerBlock: t.levelsPerBlock,
	}, page.cursor)
	discardPages(builtRoot)
	return ctx.Err()
}

// setEmptyRoot replaces the root with the empty root metadata.
func (t *Tx) setEmptyRoot(ctx context.Context) error {
	t.replaceRoot(&Root{}, nil)
	return ctx.Err()
}

// replaceRoot releases obsolete pages after attaching their replacement.
// Shared descendants remain attached to the new root or an active iterator.
func (t *Tx) replaceRoot(root *Root, page *block.Cursor) {
	// Retain the previous root page for release after replacement.
	var previous *block.Cursor
	if t.root.GetSize() != 0 {
		previous = t.bcs.FollowRef(rootPageRefID, t.root.GetRootPageRef())
	}

	// Attach the replacement root and release obsolete internal pages.
	t.root = root
	t.bcs.ClearAllRefs()
	t.bcs.SetBlock(t.root, true)
	if page != nil {
		t.bcs.SetRef(rootPageRefID, page)
	}
	discardPages(previous)

	// Notify the transaction caller after replacing the root.
	if t.rootChangedCb != nil {
		t.rootChangedCb(t.bcs)
	}
}

// discardPages releases only internal pages, stored as their own blocks or
// embedded. Value cursors may outlive their key.
func discardPages(cursor *block.Cursor) {
	for id, child := range cursor.DiscardDetached() {
		_, isRef := entryIndexFromChildRefID(id)
		_, isPage := entryIndexFromChildPageID(id)
		if isRef || isPage {
			discardPages(child)
		}
	}
}

// buildPagesFromLevelNodes splits the nodes at page boundaries and builds one
// page per group, using finalUpper as the last page's upper bound. Each child
// is embedded in its parent's block or referenced as its own block, as its
// level requires, whichever form it had before.
func (t *Tx) buildPagesFromLevelNodes(ctx context.Context, level uint32, nodes []okraLevelNode, finalUpper []byte) ([]okraBuiltPage, error) {
	// Require entries before building replacement pages.
	if len(nodes) == 0 {
		return nil, ErrUnexpectedPageMetadata
	}

	// Pack the level entries into pages bounded by their entry hashes.
	pages := make([]okraBuiltPage, 0, 1)
	for start := 0; start < len(nodes); {
		// Locate the next page boundary and determine its upper key bound.
		end := start + 1
		for end < len(nodes) && !entryStartsPage(nodes[end].entry) {
			end++
		}
		upper := finalUpper
		if end < len(nodes) {
			upper = nodes[end].entry.GetKey()
		}

		// Build the page with its detached cursor and child references.
		page, err := buildLevelPage(level, nodes[start:end], upper)
		if err != nil {
			return nil, err
		}
		cursor := t.bcs.Detach(false)
		cursor.ClearAllRefs()
		cursor.SetBlock(page, true)
		embed := level != 0 && embedsLevel(t.levelsPerBlock, level-1)
		for idx, node := range nodes[start:end] {
			if node.child == nil {
				continue
			}
			if !embed {
				cursor.SetRef(entryChildRefID(idx), node.child)
				continue
			}
			if _, err := loadPage(ctx, node.child); err != nil {
				return nil, err
			}
			page.Entries[idx].ChildRef = nil
			if err := node.child.SetAsSubBlock(entryChildPageID(idx), cursor); err != nil {
				return nil, err
			}
		}

		// Retain the built page and advance to the remaining entries.
		pages = append(pages, okraBuiltPage{
			page:   page,
			cursor: cursor,
		})
		start = end
	}
	return pages, nil
}

// buildLevelPage builds one page over the nodes with page-local entry storage.
func buildLevelPage(level uint32, nodes []okraLevelNode, upper []byte) (*Page, error) {
	// Copy the level entries into storage owned by the new page.
	page := &Page{
		Level:      level,
		UpperBound: slices.Clone(upper),
		Entries:    make([]*Entry, len(nodes)),
	}
	for idx, node := range nodes {
		page.Entries[idx] = node.entry
	}
	clonePageEntries(page.Entries)

	// Recompute and validate the new page metadata.
	if err := refreshPage(page); err != nil {
		return nil, err
	}
	return page, nil
}

// refreshPage recomputes the page's derived metadata and validates it.
func refreshPage(page *Page) error {
	// Derive the page anchor, lower bound and total entry size.
	page.StartsAtAnchor = page.GetEntries()[0].GetAnchor()
	page.LowerBound = nil
	page.Size = 0
	for _, ent := range page.GetEntries() {
		if !ent.GetAnchor() && len(page.GetLowerBound()) == 0 {
			page.LowerBound = slices.Clone(ent.GetKey())
		}
		page.Size += ent.GetSize()
	}

	// Hash the refreshed page metadata before validating it.
	pageHash, err := hashPage(page)
	if err != nil {
		return err
	}
	page.PageHash = pageHash
	return page.Validate()
}

// parentNodesForPages builds one parent entry per page, hashing each page's
// entry range and referencing its cursor.
func parentNodesForPages(pages []okraBuiltPage) ([]okraLevelNode, error) {
	nodes := make([]okraLevelNode, len(pages))
	for idx, page := range pages {
		first := page.page.GetEntries()[0]
		pageHash, err := hashEntryRange(page.page.GetEntries())
		if err != nil {
			return nil, err
		}
		nodes[idx] = okraLevelNode{
			entry: &Entry{
				Anchor:   first.GetAnchor(),
				Key:      slices.Clone(first.GetKey()),
				Hash:     pageHash,
				Size:     page.page.GetSize(),
				ChildRef: page.cursor.GetRef().Clone(),
			},
			child: page.cursor,
		}
	}
	return nodes, nil
}

// validateLevelNodes checks that the nodes are non-empty, non-anchor after the
// first, and strictly sorted.
func validateLevelNodes(nodes []okraLevelNode) error {
	if len(nodes) == 0 {
		return ErrUnexpectedPageMetadata
	}
	for idx := 1; idx < len(nodes); idx++ {
		if nodes[idx].entry.GetAnchor() {
			return ErrUnexpectedEntryMetadata
		}
		if compareEntries(nodes[idx-1].entry, nodes[idx].entry) >= 0 {
			return ErrUnsortedEntries
		}
	}
	return nil
}

// compareLevelNodes orders two level nodes by their entries.
func compareLevelNodes(a, b okraLevelNode) int {
	return compareEntries(a.entry, b.entry)
}

// compareEntries orders two entries by their node keys.
func compareEntries(a, b *Entry) int {
	return compareNodeKeys(entryKey(a), entryKey(b))
}

// compareNodeKeys orders node keys, with the anchor sorting before all keys.
func compareNodeKeys(a, b okraNodeKey) int {
	if a.anchor {
		if b.anchor {
			return 0
		}
		return -1
	}
	if b.anchor {
		return 1
	}
	return bytes.Compare(a.key, b.key)
}

// containsSortedNodeKey reports whether the sorted key slice contains key.
func containsSortedNodeKey(keys []okraNodeKey, key okraNodeKey) bool {
	_, found := slices.BinarySearchFunc(keys, key, compareNodeKeys)
	return found
}

// entryKey returns the node key identifying the entry.
func entryKey(ent *Entry) okraNodeKey {
	if ent.GetAnchor() {
		return okraNodeKey{anchor: true}
	}
	return okraNodeKey{key: ent.GetKey()}
}

// pageStartKey returns the node key of the page's first entry.
func pageStartKey(page *Page) okraNodeKey {
	return entryKey(page.GetEntries()[0])
}

// pageContainsKey reports whether key falls within the page's key range.
func pageContainsKey(page *Page, key okraNodeKey) bool {
	if key.anchor {
		return page.GetStartsAtAnchor()
	}
	if !page.GetStartsAtAnchor() && bytes.Compare(key.key, page.GetLowerBound()) < 0 {
		return false
	}
	if upper := page.GetUpperBound(); len(upper) != 0 && bytes.Compare(key.key, upper) >= 0 {
		return false
	}
	return true
}

// entryStartsPage reports whether the entry begins a new page: it is an
// anchor or its hash is a page boundary.
func entryStartsPage(ent *Entry) bool {
	return ent.GetAnchor() || isBoundary(ent.GetHash())
}

// buildBlobValue materializes val as a blob block and returns its reference.
func (t *Tx) buildBlobValue(ctx context.Context, val []byte) (*block.BlockRef, error) {
	// Prepare the staged value cursor, including the empty blob case.
	valueCursor := t.buildValueCursor(ctx)
	valueCursor.ClearAllRefs()
	if len(val) == 0 {
		valueCursor.SetBlock(blob.NewBlobBlock(), true)
		return t.materializeValueCursor(ctx, valueCursor)
	}

	// Build the blob from the supplied bytes before publishing its reference.
	if _, err := blob.BuildBlob(ctx, int64(len(val)), bytes.NewReader(val), valueCursor, nil); err != nil {
		return nil, err
	}
	return t.materializeValueCursor(ctx, valueCursor)
}

// buildValueCursor returns a cursor for building a value block against the
// tree's staging store.
func (t *Tx) buildValueCursor(ctx context.Context) *block.Cursor {
	if t.bcs == nil {
		return nil
	}
	return stagedCursor(ctx, t.bcs)
}

// materializeValueCursor writes the cursor's block if dirty and returns its
// reference, adopting staged writes into the owning tree when needed.
func (t *Tx) materializeValueCursor(ctx context.Context, cursor *block.Cursor) (*block.BlockRef, error) {
	// Return the context result when no value cursor was supplied.
	if cursor == nil {
		return nil, ctx.Err()
	}

	// Publish dirty value blocks through the tree staging store.
	if cursor.IsDirty() || cursor.GetRef().GetEmpty() {
		btx := cursor.GetTransaction()
		if btx != nil {
			if t.bcs != nil && (cursor.IsSubBlock() || btx == t.bcs.GetTransaction()) {
				// The adopting tree owns staged writes, including inline values
				// borrowed from a different read transaction.
				staged := stagedStore(ctx, t.bcs)
				cursor = cursor.DetachRecursive(true, true, true)
				cursor.MarkDirty()
				btx = cursor.GetTransaction()
				btx.SetStoreOps(staged)
				btx.SetWriteBuffer(staged)
			}
			ref, _, err := btx.WriteAtRoot(ctx, false, cursor)
			if err != nil {
				return nil, err
			}
			return ref.Clone(), nil
		}
	}
	return cursor.GetRef().Clone(), ctx.Err()
}
