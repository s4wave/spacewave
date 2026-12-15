package kvtx_block

import (
	"context"
	"fmt"
	"math/rand/v2"
	"slices"
	"testing"

	"github.com/s4wave/spacewave/db/block"
	pagetree "github.com/s4wave/spacewave/db/kvtx/block/pagetree"
)

// pageTreeFixture is a stored page tree and what its pages hold.
type pageTreeFixture struct {
	// ref is the tree's KeyValueStore block.
	ref *block.BlockRef
	// height is the number of page levels.
	height uint32
	// external holds the keys whose leaf stores the value by reference.
	external map[string]bool
}

// buildPageTree stores a page tree of pairs in store and reads its shape.
func buildPageTree(t *testing.T, store block.StoreOps, pairs map[string][]byte) *pageTreeFixture {
	// Open a write transaction on a new page tree.
	t.Helper()
	ctx := t.Context()
	btx, cursor := block.NewTransaction(store, nil, nil, nil)
	cursor.SetBlock(NewKeyValueStore(KVImplType_KV_IMPL_TYPE_PAGE_TREE), true)
	writer, err := BuildKvTransaction(ctx, cursor, true)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Discard()

	// Set every pair and store the tree.
	for key, value := range pairs {
		if err := writer.Set(ctx, []byte(key), value); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	ref, _, err := btx.Write(ctx, true)
	if err != nil {
		t.Fatal(err)
	}

	// Read the stored root, then every page under it.
	_, rootCursor := block.NewTransaction(store, nil, ref, nil)
	root, err := block.UnmarshalBlock[KeyValueStore](ctx, rootCursor)
	if err != nil {
		t.Fatal(err)
	}
	fx := &pageTreeFixture{ref: ref, height: root.GetPageTreeRoot().GetHeight(), external: make(map[string]bool)}
	fx.walk(ctx, t, store, root.GetPageTreeRoot().GetPageRef())
	return fx
}

// walk records the keys with a referenced value in the page at ref and in
// the pages under it.
func (fx *pageTreeFixture) walk(ctx context.Context, t *testing.T, store block.StoreOps, ref *block.BlockRef) {
	// Decode the page.
	t.Helper()
	data, found, err := store.GetBlock(ctx, ref)
	if err != nil || !found {
		t.Fatalf("page found=%v: %v", found, err)
	}
	page := &pagetree.Page{}
	if err := page.UnmarshalVT(data); err != nil {
		t.Fatal(err)
	}
	refs, err := page.GetBlockRefs()
	if err != nil {
		t.Fatal(err)
	}

	// Descend an internal page, and note a leaf's referenced values.
	for i, key := range page.Keys() {
		id := uint32(i) + 1
		if page.Level() != 0 {
			fx.walk(ctx, t, store, refs[id])
			continue
		}
		if value, _ := page.TreeValueRef(id); value {
			fx.external[string(key)] = true
		}
	}
}

// changedKeyStrings returns the keys ChangedKeys reports between two trees,
// which it requires to be complete.
func changedKeyStrings(t *testing.T, store block.StoreOps, before, after *block.BlockRef) []string {
	// Compare the two stored roots.
	t.Helper()
	_, a := block.NewTransaction(store, nil, before, nil)
	_, b := block.NewTransaction(store, nil, after, nil)
	keys, complete, err := ChangedKeys(t.Context(), a, b, 1<<20)
	if err != nil || !complete {
		t.Fatalf("compare: complete=%v: %v", complete, err)
	}

	// Return the keys as strings.
	out := make([]string, len(keys))
	for i, key := range keys {
		out[i] = string(key)
	}
	return out
}

// pageTreeTestValue returns n bytes that differ by seed.
func pageTreeTestValue(n int, seed uint64) []byte {
	// Fill the value from a generator seeded by seed.
	rng := rand.New(rand.NewPCG(seed, 17))
	value := make([]byte, n)
	for i := range value {
		value[i] = byte(rng.Uint32())
	}
	return value
}

// TestChangedKeysPageTreeInlineAndSpilled checks the comparison of a value a
// leaf holds inline in one tree and spilled in the other: the same bytes are
// no change in either direction, and other bytes of the same length are one.
func TestChangedKeysPageTreeInlineAndSpilled(t *testing.T) {
	// Describe the key among long neighbors that make its leaf spill it.
	store := newSelectorOkraStore()
	value, other := pageTreeTestValue(1000, 1), pageTreeTestValue(1000, 2)
	var neighbors []string
	crowd := func(value []byte) map[string][]byte {
		pairs := map[string][]byte{"k/05": value}
		for i := range 12 {
			pairs[fmt.Sprintf("k/1%02d", i)] = pageTreeTestValue(900, uint64(100+i))
		}
		return pairs
	}
	for key := range crowd(nil) {
		if key != "k/05" {
			neighbors = append(neighbors, key)
		}
	}
	slices.Sort(neighbors)

	// Store the three trees and require the forms the comparison is about.
	lone := buildPageTree(t, store, map[string][]byte{"k/05": value})
	crowded := buildPageTree(t, store, crowd(value))
	crowdedOther := buildPageTree(t, store, crowd(other))
	if lone.external["k/05"] || !crowded.external["k/05"] || !crowdedOther.external["k/05"] {
		t.Fatalf("value is referenced alone=%v, crowded=%v, want inline and spilled", lone.external["k/05"], crowded.external["k/05"])
	}

	// The same bytes in two forms are no change, in either direction.
	for _, pair := range [][2]*pageTreeFixture{{lone, crowded}, {crowded, lone}} {
		if got := changedKeyStrings(t, store, pair[0].ref, pair[1].ref); !slices.Equal(got, neighbors) {
			t.Fatalf("same bytes inline and spilled: changed %v, want %v", got, neighbors)
		}
	}

	// Other bytes of the same length are a change, in either direction and
	// between the two spilled forms.
	changed := append([]string{"k/05"}, neighbors...)
	for _, pair := range [][2]*pageTreeFixture{{lone, crowdedOther}, {crowdedOther, lone}} {
		if got := changedKeyStrings(t, store, pair[0].ref, pair[1].ref); !slices.Equal(got, changed) {
			t.Fatalf("other bytes inline and spilled: changed %v, want %v", got, changed)
		}
	}
	if got := changedKeyStrings(t, store, crowded.ref, crowdedOther.ref); !slices.Equal(got, []string{"k/05"}) {
		t.Fatalf("other bytes spilled and spilled: changed %v, want k/05", got)
	}

	// A comparison restricted to the key agrees.
	for other, want := range map[*pageTreeFixture]int{crowded: 0, crowdedOther: 1} {
		_, a := block.NewTransaction(store, nil, lone.ref, nil)
		_, b := block.NewTransaction(store, nil, other.ref, nil)
		keys, err := ChangedKeysIn(t.Context(), a, b, []KeyRange{ExactKeyRange([]byte("k/05"))})
		if err != nil || len(keys) != want {
			t.Fatalf("restricted comparison reports %d keys, want %d: %v", len(keys), want, err)
		}
	}
}

// TestChangedKeysPageTreeHeights checks the comparison of trees of heights
// 1, 2 and 3 that share keys: it reports exactly the keys one tree adds and
// the shared keys whose value differs, in either direction.
func TestChangedKeysPageTreeHeights(t *testing.T) {
	// Build three trees, each holding the one before it, with one shared
	// key changed in the tallest.
	store := newSelectorOkraStore()
	sizes := []int{3, 600, 30000}
	keyAt := func(i int) string { return fmt.Sprintf("key/%06d", (i*7919)%100003) }
	var trees []*pageTreeFixture
	for n, size := range sizes {
		pairs := make(map[string][]byte, size)
		for i := range size {
			pairs[keyAt(i)] = []byte(fmt.Sprintf("value-%d", i))
		}
		if n == 2 {
			pairs[keyAt(1)] = []byte("changed")
		}
		trees = append(trees, buildPageTree(t, store, pairs))
	}
	if trees[0].height != 1 || trees[1].height != 2 || trees[2].height < 3 {
		t.Fatalf("heights are %d, %d and %d, want 1, 2 and at least 3", trees[0].height, trees[1].height, trees[2].height)
	}

	// Compare every pair of heights in both directions.
	for a := range trees {
		for b := range trees {
			if a == b {
				continue
			}

			// The taller tree adds the keys past the shorter one's size.
			lo, hi := min(a, b), max(a, b)
			var want []string
			for i := sizes[lo]; i < sizes[hi]; i++ {
				want = append(want, keyAt(i))
			}
			if hi == 2 {
				want = append(want, keyAt(1))
			}
			slices.Sort(want)
			if got := changedKeyStrings(t, store, trees[a].ref, trees[b].ref); !slices.Equal(got, want) {
				t.Fatalf("heights %d and %d: %d keys changed, want %d", trees[a].height, trees[b].height, len(got), len(want))
			}
		}
	}

	// A tree compared with itself changes nothing.
	if got := changedKeyStrings(t, store, trees[2].ref, trees[2].ref); len(got) != 0 {
		t.Fatalf("a tree differs from itself by %d keys", len(got))
	}
}
