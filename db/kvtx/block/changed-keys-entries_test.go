package kvtx_block

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"sync"
	"testing"

	"github.com/s4wave/spacewave/db/block"
	pagetree "github.com/s4wave/spacewave/db/kvtx/block/pagetree"
)

// readNamesStore records the blocks read from a store and hides a chosen one.
type readNamesStore struct {
	block.StoreOps
	// mtx guards reads, because a comparison loads pages concurrently.
	mtx sync.Mutex
	// reads counts the reads of each block by its reference.
	reads map[string]int
	// hidden names a block the store claims not to hold.
	hidden string
}

// GetBlock records the read and serves the block unless it is hidden.
func (s *readNamesStore) GetBlock(ctx context.Context, ref *block.BlockRef) ([]byte, bool, error) {
	// Count the read.
	name := ref.MarshalString()
	s.mtx.Lock()
	s.reads[name]++
	s.mtx.Unlock()

	// Serve the block.
	if name == s.hidden {
		return nil, false, nil
	}
	return s.StoreOps.GetBlock(ctx, ref)
}

// pageNames returns the references of the pages of the tree at root and its
// number of levels.
func pageNames(t *testing.T, store block.StoreOps, root *block.BlockRef) (map[string]bool, uint32) {
	// Read the root.
	t.Helper()
	_, cursor := block.NewTransaction(store, nil, root, nil)
	kvs, err := LoadKeyValueStore(t.Context(), cursor)
	if err != nil {
		t.Fatal(err)
	}

	// Visit every page level by level.
	names := make(map[string]bool)
	level := []*block.BlockRef{kvs.GetPageTreeRoot().GetPageRef()}
	for len(level) != 0 {
		var next []*block.BlockRef
		for _, ref := range level {
			// Name the page and queue its children.
			names[ref.MarshalString()] = true
			data, found, err := store.GetBlock(t.Context(), ref)
			if err != nil || !found {
				t.Fatalf("page found=%v: %v", found, err)
			}
			page := &pagetree.Page{}
			if err := page.UnmarshalVT(data); err != nil {
				t.Fatal(err)
			}
			if page.Level() == 0 {
				continue
			}
			refs, err := page.GetBlockRefs()
			if err != nil {
				t.Fatal(err)
			}
			for _, child := range refs {
				next = append(next, child)
			}
		}
		level = next
	}
	return names, kvs.GetPageTreeRoot().GetHeight()
}

// describeChange formats one changed key with its values, where a nil value is
// an absent key.
func describeChange(key string, before, after []byte) string {
	return fmt.Sprintf("%s: %x to %x (%t to %t)", key, before, after, before != nil, after != nil)
}

// walkChangeStrings returns the entries that differ between two roots within
// ranges, in the order the walk gives them.
func walkChangeStrings(t *testing.T, store block.StoreOps, before, after *block.BlockRef, ranges []KeyRange) ([]string, error) {
	// Describe each entry with the values its leaves hold.
	t.Helper()
	_, a := block.NewTransaction(store, nil, before, nil)
	_, b := block.NewTransaction(store, nil, after, nil)
	var out []string
	err := WalkChangedEntriesIn(t.Context(), a, b, ranges, func(entry ChangedEntry) error {
		// Read both values, keeping an empty one apart from an absent one.
		var values [2][]byte
		for i, value := range []ChangedValue{entry.Before, entry.After} {
			if !value.Exists() {
				continue
			}
			data, err := value.Bytes(t.Context())
			if err != nil {
				return err
			}
			values[i] = append([]byte{}, data...)
		}
		out = append(out, describeChange(string(entry.Key), values[0], values[1]))
		return nil
	})
	return out, err
}

// compareContents lists the entries that differ between two maps whose keys
// keep accepts, as walkChangeStrings does.
func compareContents(before, after map[string][]byte, keep func(key string) bool) []string {
	// Collect the keys of both maps that differ.
	keys := make(map[string]bool)
	for key, value := range before {
		if other, ok := after[key]; !ok || !bytes.Equal(value, other) {
			keys[key] = true
		}
	}
	for key := range after {
		if _, ok := before[key]; !ok {
			keys[key] = true
		}
	}

	// Describe them in key order.
	var out []string
	for key := range keys {
		if keep(key) {
			out = append(out, key)
		}
	}
	slices.Sort(out)
	for i, key := range out {
		out[i] = describeChange(key, before[key], after[key])
	}
	return out
}

// TestWalkChangedEntriesMatchesFullComparison compares every pair of roots of a
// random history of a page tree of several levels against a comparison of all
// their entries, over every key and within ranges.
func TestWalkChangedEntriesMatchesFullComparison(t *testing.T) {
	// Give values of every stored form: empty, inline, long enough to spill
	// from a full leaf, and a Blob.
	store := newSelectorOkraStore()
	rng := rand.New(rand.NewPCG(11, 5))
	keyAt := func(i int) string { return fmt.Sprintf("key/%05d", i) }
	valueOf := func() []byte {
		size := []int{0, 8, 60, 400, 900, 3000}[rng.IntN(6)]
		return pageTreeTestValue(size, rng.Uint64())
	}

	// Fill the first tree, and keep the empty one before it.
	contents := []map[string][]byte{{}, {}}
	for i := range 6000 {
		contents[1][keyAt(i*2)] = valueOf()
	}

	// Follow it with single edits, scattered edits and edits of long runs.
	mutations := []func(map[string][]byte){
		func(m map[string][]byte) { m[keyAt(5001)] = valueOf() },
		func(m map[string][]byte) { m[keyAt(7000)] = []byte("changed") },
		func(m map[string][]byte) { delete(m, keyAt(4000)) },
		func(m map[string][]byte) { delete(m, keyAt(0)) },
		func(m map[string][]byte) { m[keyAt(99999)] = valueOf() },
		func(m map[string][]byte) {
			for range 200 {
				m[keyAt(rng.IntN(12000))] = valueOf()
			}
		},
		func(m map[string][]byte) {
			for i := range 5000 {
				delete(m, keyAt(3000+i))
			}
		},
		func(m map[string][]byte) {
			for i := range 1500 {
				m[keyAt(1000+i)] = valueOf()
			}
		},
		func(m map[string][]byte) {
			for i := range 11900 {
				delete(m, keyAt(i))
			}
		},
	}
	for _, mutate := range mutations {
		next := make(map[string][]byte)
		for key, value := range contents[len(contents)-1] {
			next[key] = value
		}
		mutate(next)
		contents = append(contents, next)
	}

	// Store every version.
	btx, cursor := block.NewTransaction(store, nil, nil, nil)
	cursor.SetBlock(NewKeyValueStore(KVImplType_KV_IMPL_TYPE_PAGE_TREE), true)
	empty, _, err := btx.Write(t.Context(), true)
	if err != nil {
		t.Fatal(err)
	}
	trees := []*pageTreeFixture{{ref: empty}}
	for _, pairs := range contents[1:] {
		trees = append(trees, buildPageTree(t, store, pairs))
	}
	if trees[1].height < 3 {
		t.Fatalf("the tree has %d levels, want at least 3", trees[1].height)
	}

	// Compare every pair of versions, whole and within ranges.
	ranges := []KeyRange{
		PrefixKeyRange([]byte("key/04")), ExactKeyRange([]byte(keyAt(7000))),
		ExactKeyRange([]byte(keyAt(0))), {Start: []byte("key/119")},
	}
	inRanges := func(key string) bool {
		return key == keyAt(7000) || key == keyAt(0) || key >= "key/119" || key >= "key/04" && key < "key/05"
	}
	for i, before := range trees {
		for j, after := range trees {
			got, err := walkChangeStrings(t, store, before.ref, after.ref, []KeyRange{{}})
			if err != nil {
				t.Fatal(err)
			}
			if want := compareContents(contents[i], contents[j], func(string) bool { return true }); !slices.Equal(got, want) {
				t.Fatalf("version %d to %d: %d changes, want %d", i, j, len(got), len(want))
			}
			got, err = walkChangeStrings(t, store, before.ref, after.ref, ranges)
			if err != nil {
				t.Fatal(err)
			}
			if want := compareContents(contents[i], contents[j], inRanges); !slices.Equal(got, want) {
				t.Fatalf("version %d to %d in ranges: %d changes, want %d", i, j, len(got), len(want))
			}
		}
	}
}

// TestWalkChangedEntriesReadsNoSharedPage checks that comparing two versions
// of a tree reads exactly the pages one of them lacks, that a comparison of one
// key reads one path of each, and that losing any page read is reported.
func TestWalkChangedEntriesReadsNoSharedPage(t *testing.T) {
	// Store two versions that differ in scattered keys and one run, with
	// values too short to spill, so every block but the roots is a page.
	store := &readNamesStore{StoreOps: newSelectorOkraStore(), reads: make(map[string]int)}
	keyAt := func(i int) string { return fmt.Sprintf("key/%06d", i) }
	pairs := make(map[string][]byte)
	for i := range 20000 {
		pairs[keyAt(i)] = pageTreeTestValue(40, uint64(i))
	}
	before := buildPageTree(t, store, pairs)
	for i := range 40 {
		pairs[keyAt(i*487)] = []byte("changed")
	}
	for i := range 600 {
		pairs[keyAt(9000+i)] = []byte("replaced")
	}
	after := buildPageTree(t, store, pairs)

	// Expect the pages that only one version holds.
	oldPages, oldHeight := pageNames(t, store, before.ref)
	newPages, newHeight := pageNames(t, store, after.ref)
	if oldHeight != newHeight || oldHeight < 3 {
		t.Fatalf("the versions have %d and %d levels, want the same 3 or more", oldHeight, newHeight)
	}
	want := map[string]bool{before.ref.MarshalString(): true, after.ref.MarshalString(): true}
	for name := range oldPages {
		if !newPages[name] {
			want[name] = true
		}
	}
	for name := range newPages {
		if !oldPages[name] {
			want[name] = true
		}
	}

	// Compare the versions and check the reads.
	clear(store.reads)
	everyKey := []KeyRange{{}}
	if _, err := walkChangeStrings(t, store, before.ref, after.ref, everyKey); err != nil {
		t.Fatal(err)
	}
	for name := range store.reads {
		if !want[name] {
			t.Errorf("read the shared block %s", name)
		}
	}
	if len(store.reads) != len(want) {
		t.Errorf("read %d blocks, want %d", len(store.reads), len(want))
	}

	// Compare one key of two trees that share nothing.
	for key := range pairs {
		pairs[key] = []byte("other " + key)
	}
	other := buildPageTree(t, store, pairs)
	clear(store.reads)
	changes, err := walkChangeStrings(t, store, before.ref, other.ref, []KeyRange{ExactKeyRange([]byte(keyAt(12345)))})
	if err != nil || len(changes) != 1 {
		t.Fatalf("one key: %d changes and error %v, want one", len(changes), err)
	}
	if limit := int(before.height + other.height + 2); len(store.reads) > limit {
		t.Errorf("one key read %d blocks, want at most %d", len(store.reads), limit)
	}

	// Lose each compared block in turn.
	for name := range want {
		store.hidden = name
		if _, err := walkChangeStrings(t, store, before.ref, after.ref, everyKey); !errors.Is(err, block.ErrNotFound) {
			t.Fatalf("without block %s: error %v, want %v", name, err, block.ErrNotFound)
		}
	}
}

// TestChangedEntriesRejectUnusableRoots checks that a root whose height
// disagrees with its top page, and a top page position with unwritten changes,
// are errors of their own rather than a missing block, which a caller rereads.
func TestChangedEntriesRejectUnusableRoots(t *testing.T) {
	// Open a stored tree of two levels or more.
	store := newSelectorOkraStore()
	tree := buildBenchKVTreeWithOps(t, KVImplType_KV_IMPL_TYPE_PAGE_TREE, makeBenchKeys(2000, benchKeySequential), newBenchBlockStore(), store, false, false, nil)
	_, cursor := block.NewTransaction(store, nil, tree.rootRef, nil)
	root, err := LoadKeyValueStore(t.Context(), cursor)
	if err != nil {
		t.Fatal(err)
	}

	// Compare it with nothing under a wrong height.
	wrong := root.CloneVT()
	wrong.PageTreeRoot.Height++
	empty := NewKeyValueStore(KVImplType_KV_IMPL_TYPE_PAGE_TREE)
	ignore := func(ChangedEntry) error { return nil }
	_, err = changedPageEntries(t.Context(), cursor, cursor, wrong, empty, []KeyRange{{}}, 0, ignore)
	if !errors.Is(err, pagetree.ErrMalformedRoot) {
		t.Fatalf("wrong height: error %v, want %v", err, pagetree.ErrMalformedRoot)
	}

	// Compare it with nothing while its top page is marked for writing.
	cursor.FollowSubBlock(4).FollowRef(1, root.GetPageTreeRoot().GetPageRef()).MarkDirty()
	_, err = changedPageEntries(t.Context(), cursor, cursor, root, empty, []KeyRange{{}}, 0, ignore)
	if !errors.Is(err, errUnwrittenPages) {
		t.Fatalf("unwritten pages: error %v, want %v", err, errUnwrittenPages)
	}
}

// TestChangedKeysAcrossTreeKinds compares a page tree with a tree of another
// kind, whose values are not comparable: every key of either is reported, and
// only the comparison that emits values refuses.
func TestChangedKeysAcrossTreeKinds(t *testing.T) {
	// Store a page tree and an IAVL tree that share some keys.
	pages := buildBenchKVTree(t, KVImplType_KV_IMPL_TYPE_PAGE_TREE, makeBenchKeys(600, benchKeySequential), false, false)
	nodes := buildBenchKVTreeWithOps(t, KVImplType_KV_IMPL_TYPE_IAVL, makeBenchKeys(700, benchKeySequential), pages.store, pages.store, false, false, nil)
	var want []string
	for _, key := range nodes.keys {
		want = append(want, string(key))
	}
	slices.Sort(want)

	// Compare them in both directions.
	for _, pair := range [][2]*block.BlockRef{{pages.rootRef, nodes.rootRef}, {nodes.rootRef, pages.rootRef}} {
		if got := changedKeyStrings(t, pages.store, pair[0], pair[1]); !slices.Equal(got, want) {
			t.Fatalf("%d keys changed, want %d", len(got), len(want))
		}
		if _, err := walkChangeStrings(t, pages.store, pair[0], pair[1], []KeyRange{{}}); err == nil {
			t.Fatal("compared the values of two kinds of tree")
		}
	}
}
