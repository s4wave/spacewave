package kvtx_block

import (
	"bytes"
	"context"
	fmt "fmt"
	"slices"
	"sort"

	"github.com/s4wave/spacewave/db/block"
	iavl "github.com/s4wave/spacewave/db/kvtx/block/iavl"
	okra "github.com/s4wave/spacewave/db/kvtx/block/okra"
	pagetree "github.com/s4wave/spacewave/db/kvtx/block/pagetree"
	"golang.org/x/sync/errgroup"
)

// changedKeysMaxVisits bounds the tree nodes an unrestricted comparison visits.
const changedKeysMaxVisits = 100000

// changedKeysLoadConcurrency bounds the tree nodes a comparison loads at once.
const changedKeysLoadConcurrency = 16

// KeyRange is the half-open key range from Start up to End. A nil End is
// unbounded.
type KeyRange struct {
	// Start is the first key in the range.
	Start []byte
	// End is the first key after the range, or nil for no end.
	End []byte
}

// ExactKeyRange returns the range holding only key.
func ExactKeyRange(key []byte) KeyRange {
	return KeyRange{Start: key, End: append(bytes.Clone(key), 0)}
}

// PrefixKeyRange returns the range of the keys starting with prefix.
func PrefixKeyRange(prefix []byte) KeyRange {
	// Increment the last byte below 0xff after dropping the trailing 0xff
	// bytes. A prefix of only 0xff bytes has no end.
	end := bytes.Clone(prefix)
	for len(end) != 0 && end[len(end)-1] == 0xff {
		end = end[:len(end)-1]
	}
	if len(end) == 0 {
		return KeyRange{Start: prefix}
	}
	end[len(end)-1]++
	return KeyRange{Start: prefix, End: end}
}

// ChangedKeys compares immutable KV roots, skipping equal subtree references.
// It reads tree metadata and inline values, never external value blocks,
// except a page tree value one tree holds inline and the other spilled.
// Complete is false after maxKeys changes or 100,000 visited tree nodes,
// so callers then reread.
func ChangedKeys(ctx context.Context, before, after *block.Cursor, maxKeys int) (keys [][]byte, complete bool, err error) {
	complete, err = changedKeys(ctx, before, after, nil, maxKeys, func(key []byte) error {
		keys = append(keys, bytes.Clone(key))
		return nil
	})
	if !complete || err != nil {
		return nil, complete, err
	}
	return keys, true, nil
}

// ChangedKeysIn lists the keys within ranges that differ between two immutable
// KV roots. It skips every subtree that shares its reference or holds no key in
// ranges, so its cost follows the number of keys in ranges rather than the size
// of the change. ranges may be in any order and may overlap.
func ChangedKeysIn(ctx context.Context, before, after *block.Cursor, ranges []KeyRange) ([][]byte, error) {
	if len(ranges) == 0 {
		return nil, nil
	}
	var keys [][]byte
	err := WalkChangedKeysIn(ctx, before, after, ranges, func(key []byte) error {
		keys = append(keys, bytes.Clone(key))
		return nil
	})
	return keys, err
}

// WalkChangedKeysIn calls fn with each key within ranges that differs between
// two immutable KV roots, in ascending order, as ChangedKeysIn lists them. It
// holds only the comparison frontier, so its memory follows the trees' depth,
// not the number of changed keys. fn must not keep key, and its error stops
// the walk.
func WalkChangedKeysIn(ctx context.Context, before, after *block.Cursor, ranges []KeyRange, fn func(key []byte) error) error {
	if len(ranges) == 0 {
		return nil
	}
	_, err := changedKeys(ctx, before, after, normalizeKeyRanges(ranges), 0, fn)
	return err
}

// WalkChangedEntriesIn calls fn with each entry WalkChangedKeysIn lists between
// two page trees, with the values from the leaf pages the comparison loaded, so
// a caller that needs them looks up no key. It returns an error for a root of
// another tree. fn must not keep the entry's key, and its error stops the walk.
func WalkChangedEntriesIn(ctx context.Context, before, after *block.Cursor, ranges []KeyRange, fn func(ChangedEntry) error) error {
	// Require two page trees, whose leaves hold comparable values.
	left, err := LoadKeyValueStore(ctx, before)
	if err != nil {
		return err
	}
	right, err := LoadKeyValueStore(ctx, after)
	if err != nil {
		return err
	}
	for _, root := range []*KeyValueStore{left, right} {
		if root.GetImplType().layout() != KVImplType_KV_IMPL_TYPE_PAGE_TREE {
			return fmt.Errorf("changed entries need page trees: %w", NewErrUnknownImpl(root.GetImplType()))
		}
	}

	// Compare the pages within the ranges.
	if len(ranges) == 0 {
		return nil
	}
	_, err = changedPageEntries(ctx, before, after, left, right, normalizeKeyRanges(ranges), 0, fn)
	return err
}

// changedPageEntries compares two page trees as changedKeys does, given the
// decoded roots at the cursors.
func changedPageEntries(
	ctx context.Context,
	before, after *block.Cursor,
	beforeRoot, afterRoot *KeyValueStore,
	ranges []KeyRange,
	maxKeys int,
	emit func(ChangedEntry) error,
) (complete bool, err error) {
	// Stand before both trees.
	diff := &pageDiff{ranges: ranges}
	if diff.before, err = newPageSide(ctx, before, beforeRoot); err != nil {
		return false, err
	}
	if diff.after, err = newPageSide(ctx, after, afterRoot); err != nil {
		return false, err
	}
	return diff.walk(ctx, maxKeys, emit)
}

// changedKeys compares two KV roots and calls emit with each changed key in
// ascending order. A nil ranges compares every key, bounded by maxKeys and
// changedKeysMaxVisits. Otherwise only keys in the sorted, disjoint ranges
// are compared, without a bound. emit must not keep key.
func changedKeys(
	ctx context.Context,
	before, after *block.Cursor,
	ranges []KeyRange,
	maxKeys int,
	emit func(key []byte) error,
) (complete bool, err error) {
	// Open the before and after KV roots.
	beforeRoot, err := LoadKeyValueStore(ctx, before)
	if err != nil {
		return false, err
	}
	afterRoot, err := LoadKeyValueStore(ctx, after)
	if err != nil {
		return false, err
	}

	// Compare two page trees in their pages.
	if beforeRoot.GetImplType().layout() == KVImplType_KV_IMPL_TYPE_PAGE_TREE &&
		afterRoot.GetImplType().layout() == KVImplType_KV_IMPL_TYPE_PAGE_TREE {
		return changedPageEntries(ctx, before, after, beforeRoot, afterRoot, ranges, maxKeys, func(entry ChangedEntry) error {
			return emit(entry.Key)
		})
	}

	// Open the trees as lazy comparison frontiers.
	left, err := newDiffTree(before, beforeRoot)
	if err != nil {
		return false, err
	}
	right, err := newDiffTree(after, afterRoot)
	if err != nil {
		return false, err
	}

	// Compare the KV frontiers while skipping unchanged subtrees.
	var emitted int
	for visited := 0; len(left) != 0 || len(right) != 0; visited++ {
		// Bound the KV comparison by cancellation, node visits, and changed keys.
		if err := ctx.Err(); err != nil {
			return false, err
		}
		if ranges == nil && (visited >= changedKeysMaxVisits || emitted >= maxKeys) {
			return false, nil
		}

		// Drop the frontier nodes that cannot hold a key in ranges.
		if ranges != nil && !mayHoldKeyIn(left, ranges) {
			left = left[:len(left)-1]
			continue
		}
		if ranges != nil && !mayHoldKeyIn(right, ranges) {
			right = right[:len(right)-1]
			continue
		}

		// Locate the next nodes on the before and after frontiers.
		var a, b *diffTreeNode
		if len(left) != 0 {
			a = left[len(left)-1]
		}
		if len(right) != 0 {
			b = right[len(right)-1]
		}

		// Skip KV subtrees with identical references and representations.
		if a != nil && b != nil && a.cursor != nil && b.cursor != nil {
			if a.id != "" && a.id == b.id && a.kind == b.kind {
				left, right = left[:len(left)-1], right[:len(right)-1]
				continue
			}
		}

		// Load the frontier nodes needed for the next comparison.
		if err := loadDiffTreeNodes(ctx, []*diffTreeNode{a, b}); err != nil {
			return false, err
		}

		// Check the ranges again once loading reveals a leaf's key.
		if ranges != nil && (!mayHoldKeyIn(left, ranges) || !mayHoldKeyIn(right, ranges)) {
			continue
		}

		// Collect a leaf that sorts before the other side's subtree, since
		// that subtree and every node after it start after the leaf.
		if a != nil && a.leaf && b != nil && !b.leaf && bytes.Compare(a.key, b.lower) < 0 {
			emitted++
			if err := emit(a.key); err != nil {
				return false, err
			}
			left = left[:len(left)-1]
			continue
		}
		if b != nil && b.leaf && a != nil && !a.leaf && bytes.Compare(b.key, a.lower) < 0 {
			emitted++
			if err := emit(b.key); err != nil {
				return false, err
			}
			right = right[:len(right)-1]
			continue
		}

		// Expand the taller frontier until both sides expose comparable
		// leaves, loading ahead the children the walk will visit.
		if a != nil && !a.leaf && (b == nil || b.leaf || a.height >= b.height) {
			if err := loadDiffTreeNodes(ctx, childrenToVisit(left, right, ranges)); err != nil {
				return false, err
			}
			left = append(left[:len(left)-1], a.children...)
			continue
		}
		if b != nil && !b.leaf {
			if err := loadDiffTreeNodes(ctx, childrenToVisit(right, left, ranges)); err != nil {
				return false, err
			}
			right = append(right[:len(right)-1], b.children...)
			continue
		}

		// Emit changed leaf keys and advance the ordered frontiers.
		var changed []byte
		var differs bool
		if a == nil || b != nil && bytes.Compare(b.key, a.key) < 0 {
			changed, differs = b.key, true
			right = right[:len(right)-1]
		} else if b == nil || bytes.Compare(a.key, b.key) < 0 {
			changed, differs = a.key, true
			left = left[:len(left)-1]
		} else {
			changed, differs = a.key, !bytes.Equal(a.value, b.value)
			left, right = left[:len(left)-1], right[:len(right)-1]
		}
		if !differs {
			continue
		}
		emitted++
		if err := emit(changed); err != nil {
			return false, err
		}
	}
	return true, nil
}

// normalizeKeyRanges sorts ranges by start and merges overlapping ones.
func normalizeKeyRanges(ranges []KeyRange) []KeyRange {
	// Sort the ranges by their start key.
	sorted := slices.Clone(ranges)
	slices.SortFunc(sorted, func(a, b KeyRange) int {
		return bytes.Compare(a.Start, b.Start)
	})

	// Merge each range into the previous one when they overlap.
	out := sorted[:1]
	for _, r := range sorted[1:] {
		last := &out[len(out)-1]
		if last.End != nil && bytes.Compare(r.Start, last.End) > 0 {
			out = append(out, r)
			continue
		}
		if last.End != nil && (r.End == nil || bytes.Compare(r.End, last.End) > 0) {
			last.End = r.End
		}
	}
	return out
}

// mayHoldKeyIn reports whether the top node of the frontier may hold a key in
// the sorted, disjoint ranges. A node spans from its lower bound up to the
// lower bound of the node below it on the frontier, which follows it in key
// order.
func mayHoldKeyIn(frontier []*diffTreeNode, ranges []KeyRange) bool {
	// Treat an exhausted frontier as holding nothing.
	if len(frontier) == 0 {
		return true
	}

	// Find the first range ending after the node's lower bound.
	n := frontier[len(frontier)-1]
	i := sort.Search(len(ranges), func(i int) bool {
		return ranges[i].End == nil || bytes.Compare(ranges[i].End, n.lower) > 0
	})
	if i == len(ranges) {
		return false
	}

	// Check that the range starts before the node ends.
	if n.leaf {
		return bytes.Compare(ranges[i].Start, n.key) <= 0
	}
	if len(frontier) == 1 {
		return true
	}
	return bytes.Compare(ranges[i].Start, frontier[len(frontier)-2].lower) < 0
}

// childrenToVisit returns the unloaded children of the loaded inner node on top
// of frontier that the walk will load: those that may hold a key in ranges and
// whose subtree is not a node, or a loaded node's child, on other, the other
// frontier. The walk skips such a shared subtree unread. A child shared deeper
// than that loads unneeded. One sharing only a deeper subtree loads as the walk
// needs it anyway. The scan of other stops at the first node starting after
// the node ends, so it covers only the nodes overlapping the node's keys.
func childrenToVisit(frontier, other []*diffTreeNode, ranges []KeyRange) []*diffTreeNode {
	// Find where the node ends: at the lower bound of the node below it.
	n := frontier[len(frontier)-1]
	var end []byte
	if len(frontier) > 1 {
		end = frontier[len(frontier)-2].lower
	}

	// Record the subtrees of the other frontier that overlap the node.
	shared := make(map[string]struct{})
	addShared := func(node *diffTreeNode) {
		if node.cursor != nil && node.kind == n.kind && node.id != "" {
			shared[node.id] = struct{}{}
		}
	}
	for _, node := range slices.Backward(other) {
		if end != nil && bytes.Compare(node.lower, end) >= 0 {
			break
		}
		addShared(node)
		for _, child := range node.children {
			addShared(child)
		}
	}

	// Select the children the walk reaches. Children are in stack order, so
	// each one ends where the one before it starts, and the first ends where
	// the node does.
	var visit []*diffTreeNode
	for _, child := range n.children {
		childEnd := end
		end = child.lower
		if child.loaded {
			continue
		}
		if _, ok := shared[child.id]; ok && child.id != "" {
			continue
		}
		if ranges != nil && !spanHoldsKeyIn(child.lower, childEnd, ranges) {
			continue
		}
		visit = append(visit, child)
	}
	return visit
}

// spanHoldsKeyIn reports whether the span from lower up to end, unbounded for
// a nil end, overlaps the sorted, disjoint ranges.
func spanHoldsKeyIn(lower, end []byte, ranges []KeyRange) bool {
	i := sort.Search(len(ranges), func(i int) bool {
		return ranges[i].End == nil || bytes.Compare(ranges[i].End, lower) > 0
	})
	return i != len(ranges) && (end == nil || bytes.Compare(ranges[i].Start, end) < 0)
}

// loadDiffTreeNodes loads nodes, at most changedKeysLoadConcurrency at once.
// Each load writes only its own node. Returns the first failure.
func loadDiffTreeNodes(ctx context.Context, nodes []*diffTreeNode) error {
	// Load the nodes still unloaded. A single node loads on the caller's
	// goroutine.
	nodes = slices.DeleteFunc(nodes, func(n *diffTreeNode) bool { return n == nil || n.loaded })
	if len(nodes) <= 1 {
		for _, n := range nodes {
			return n.load(ctx)
		}
		return nil
	}
	eg, ctx := errgroup.WithContext(ctx)
	eg.SetLimit(changedKeysLoadConcurrency)
	for _, n := range nodes {
		eg.Go(func() error { return n.load(ctx) })
	}
	return eg.Wait()
}

// diffTreeNode is a lazy ordered frontier. Children are stored right-to-left
// for a stack.
type diffTreeNode struct {
	cursor *block.Cursor
	kind   KVImplType
	// id names the subtree's contents, empty when unknown: a root page's or
	// IAVL node's block ref digest, or an Okra child's entry hash, which
	// covers every key and value below it however the pages are packed into
	// blocks. Two nodes of one kind with the same id hold the same entries.
	id     string
	loaded bool
	leaf   bool
	// height is the number of levels at and below the node, zero for a
	// leaf. It is known once the node is loaded.
	height uint32
	// lower is a lower bound of the keys under the node, and a leaf's key
	// once loaded. Every key under a node sorts before the lower bound of the
	// node below it on the frontier.
	lower []byte
	key   []byte
	// value is what two leaves of one kind are compared by. It is empty only
	// for a page tree leaf, which is compared here only with another kind's
	// leaf and so always differs.
	value    []byte
	children []*diffTreeNode
}

// newDiffTree locates the top node of the tree of the root at cursor, without
// reading it.
func newDiffTree(cursor *block.Cursor, root *KeyValueStore) ([]*diffTreeNode, error) {
	kind := root.GetImplType().layout()
	switch kind {
	case KVImplType_KV_IMPL_TYPE_IAVL:
		if root.GetIavlRoot().GetSize() == 0 {
			return nil, nil
		}
		treeCursor := cursor.FollowSubBlock(2)
		return []*diffTreeNode{{cursor: treeCursor, kind: kind, id: refID(treeCursor.GetRef())}}, nil
	case KVImplType_KV_IMPL_TYPE_OKRA, KVImplType_KV_IMPL_TYPE_OKRA_INLINE, KVImplType_KV_IMPL_TYPE_OKRA_MULTI_LEVEL:
		if root.GetOkraRoot().GetSize() == 0 {
			return nil, nil
		}
		okraRoot := root.GetOkraRoot()
		return []*diffTreeNode{{
			cursor: cursor.FollowSubBlock(3).FollowRef(4, okraRoot.GetRootPageRef()),
			kind:   kind,
			id:     refID(okraRoot.GetRootPageRef()),
		}}, nil
	case KVImplType_KV_IMPL_TYPE_PAGE_TREE:
		treeRoot := root.GetPageTreeRoot()
		if treeRoot.GetSize() == 0 {
			return nil, nil
		}
		return []*diffTreeNode{{
			cursor: cursor.FollowSubBlock(4).FollowRef(1, treeRoot.GetPageRef()),
			kind:   kind,
		}}, nil
	default:
		return nil, NewErrUnknownImpl(root.GetImplType())
	}
}

// loadPageTree reads one page tree frontier page and exposes its leaf keys or
// its child pages in stack order, without reading the children. It serves the
// comparison with a tree of another kind, which shares no page and holds no
// comparable value. pageDiff compares two page trees.
func (n *diffTreeNode) loadPageTree(ctx context.Context) error {
	// Read the page, which decoding already validated.
	page, err := block.UnmarshalBlock[pagetree.Page](ctx, n.cursor)
	if err != nil {
		return err
	}
	if page == nil {
		return fmt.Errorf("page tree frontier page: %w", block.NotFoundError(n.cursor.GetRef()))
	}

	// Copy the page's keys into one buffer and build its children in key
	// order. A child page starts at its entry's key.
	n.height = uint32(page.Level()) + 1 //nolint:gosec // a level is one byte
	nodes := make([]diffTreeNode, page.Len())
	keys := make([]byte, 0, page.EncodedSize())
	for i, key := range page.Keys() {
		start := len(keys)
		keys = append(keys, key...)
		node := &nodes[i]
		node.kind, node.lower = n.kind, keys[start:len(keys):len(keys)]
		if page.Level() == 0 {
			node.loaded, node.leaf, node.key = true, true, node.lower
			continue
		}
		node.cursor = page.FollowChild(n.cursor, i)
	}

	// Push the children so the first key is on top of the stack.
	n.children = make([]*diffTreeNode, 0, len(nodes))
	for i := range slices.Backward(nodes) {
		n.children = append(n.children, &nodes[i])
	}
	return nil
}

// load reads one frontier node and exposes children without reading their blocks.
func (n *diffTreeNode) load(ctx context.Context) error {
	// Ignore absent or previously loaded frontier nodes.
	if n == nil || n.loaded {
		return nil
	}

	// Mark the frontier node loaded and select its representation.
	n.loaded = true
	if n.kind == KVImplType_KV_IMPL_TYPE_IAVL {
		// Read and validate the IAVL frontier node.
		node, err := block.UnmarshalBlock[iavl.Node](ctx, n.cursor)
		if err != nil {
			return err
		}
		if node == nil {
			return fmt.Errorf("iavl frontier node: %w", block.NotFoundError(n.cursor.GetRef()))
		}
		if err := node.Validate(); err != nil {
			return err
		}

		// Expose the IAVL leaf value or its child references. Keys below an
		// inner node's key go left, so its key bounds the right child.
		n.height = node.GetHeight()
		n.leaf = node.IsLeaf()
		if n.leaf {
			n.key, n.lower = node.GetKey(), node.GetKey()
			n.value, err = iavlLeafValue(node)
			return err
		}
		n.children = []*diffTreeNode{
			{cursor: n.cursor.FollowRef(6, node.GetRightChildRef()), kind: n.kind, id: refID(node.GetRightChildRef()), lower: node.GetKey()},
			{cursor: n.cursor.FollowRef(5, node.GetLeftChildRef()), kind: n.kind, id: refID(node.GetLeftChildRef()), lower: n.lower},
		}
		return nil
	}

	// Read a page tree frontier page.
	if n.kind == KVImplType_KV_IMPL_TYPE_PAGE_TREE {
		return n.loadPageTree(ctx)
	}

	// Read the Okra frontier page, which decoding already validated.
	page, err := block.UnmarshalBlock[okra.Page](ctx, n.cursor)
	if err != nil {
		return err
	}
	if page == nil {
		return fmt.Errorf("okra frontier page: %w", block.NotFoundError(n.cursor.GetRef()))
	}

	// Expose Okra leaf values or child references in stack order. A child
	// starts at its entry's key. The level anchor starts where the page does.
	n.height = page.GetLevel() + 1
	entries := page.GetEntries()
	if page.GetLevel() == 0 {
		leaves := make([]diffTreeNode, len(entries))
		for i, entry := range slices.Backward(entries) {
			if !entry.GetAnchor() {
				leaves[i] = diffTreeNode{
					loaded: true,
					leaf:   true,
					lower:  entry.GetKey(),
					key:    entry.GetKey(),
					value:  entry.GetHash(),
				}
				n.children = append(n.children, &leaves[i])
			}
		}
		return nil
	}
	for i, entry := range slices.Backward(entries) {
		if !page.HasChild(i) {
			continue
		}
		lower := entry.GetKey()
		if entry.GetAnchor() {
			lower = n.lower
		}
		n.children = append(n.children, &diffTreeNode{
			cursor: page.FollowChild(n.cursor, i),
			kind:   n.kind,
			id:     string(entry.GetHash()),
			lower:  lower,
		})
	}
	return nil
}

// iavlLeafValue returns the bytes two IAVL leaves of one key are compared
// by: the leaf's encoding with every ref named by its hash alone. A leaf
// decoded under an earlier transform conf carries that conf's id on its
// refs, which an equal leaf of the head's conf does not, so the ids are
// stripped from a copy before it is encoded.
func iavlLeafValue(node *iavl.Node) ([]byte, error) {
	// A leaf with an unmarked value ref and no inline Blob encodes as it is.
	if node.GetValueRef().GetTransformId() == 0 && node.GetValueBlob() == nil {
		return node.MarshalVT()
	}

	// Encode a copy whose refs carry no transform id.
	leaf := node.CloneVT()
	if err := block.StripRefTransformIDs(leaf); err != nil {
		return nil, err
	}
	return leaf.MarshalVT()
}

// refID names the block a ref points at, or returns empty for an empty ref.
func refID(ref *block.BlockRef) string {
	if ref.GetEmpty() {
		return ""
	}
	return string(ref.GetHash().GetHash())
}
