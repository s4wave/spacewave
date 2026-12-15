package kvtx_block

import (
	"context"
	"testing"

	"github.com/s4wave/spacewave/db/block"
)

// pageTreeCosts are the block reads and allocations of one of each operation
// on a page tree of one size.
type pageTreeCosts struct {
	height                                      int64
	getReads, updateReads, scanReads, diffReads int64
	updateWrites                                int64
	getAllocs, updateAllocs, scanAllocs         float64
	diffAllocs                                  float64
}

// measurePageTreeCosts builds a page tree of size graph keys and measures a
// point lookup, a one-key update commit, a scan of one key group and a diff
// of the one-key update, each from a newly opened root with no page cached.
func measurePageTreeCosts(t *testing.T, size int) pageTreeCosts {
	// Build the tree, and a second root that differs in one key's value.
	ctx := context.Background()
	tree := buildBenchKVTree(t, KVImplType_KV_IMPL_TYPE_PAGE_TREE, makeBenchKeys(size, benchKeyGraph), false, false)
	key := tree.keys[size/2]
	update := func() *block.BlockRef {
		btx, tx := newBenchKVWriteTx(t, ctx, tree)
		if err := tx.Set(ctx, key, benchValue(size+7)); err != nil {
			t.Fatal(err)
		}
		return commitBenchKVTx(t, ctx, btx, tx)
	}
	updated := update()
	costs := pageTreeCosts{height: int64(measureBenchKVRoot(t, ctx, tree).height)}

	// Look the key up.
	get := func() {
		tx := newBenchKVReadTx(t, ctx, tree)
		defer tx.Discard()
		if _, found, err := tx.Get(ctx, key); err != nil || !found {
			t.Fatalf("get: found=%v err=%v", found, err)
		}
	}
	tree.store.resetCounts()
	get()
	costs.getReads = tree.store.getBlocks.Load()
	costs.getAllocs = testing.AllocsPerRun(20, get)

	// Commit the one-key update again.
	tree.store.resetCounts()
	update()
	costs.updateReads = tree.store.getBlocks.Load()
	costs.updateWrites = tree.store.putBlocks.Load()
	costs.updateAllocs = testing.AllocsPerRun(20, func() { update() })

	// Scan the key group in the middle of the tree.
	scan := func() {
		// Count the entries under the group's prefix.
		tx := newBenchKVReadTx(t, ctx, tree)
		defer tx.Discard()
		var count int
		err := tx.ScanPrefix(ctx, benchGraphPrefix(size/2/benchGraphGroupSize), func(_, _ []byte) error {
			count++
			return nil
		})
		if err != nil || count != benchGraphGroupSize {
			t.Fatalf("scan: count=%d err=%v", count, err)
		}
	}
	tree.store.resetCounts()
	scan()
	costs.scanReads = tree.store.getBlocks.Load()
	costs.scanAllocs = testing.AllocsPerRun(20, scan)

	// Diff the two roots, which share every page off one path.
	diff := func() {
		// Open both roots and collect the keys that differ.
		_, before := block.NewTransaction(tree.storeOps(), nil, tree.rootRef, nil)
		_, after := block.NewTransaction(tree.storeOps(), nil, updated, nil)
		keys, complete, err := ChangedKeys(ctx, before, after, 8)
		if err != nil || !complete || len(keys) != 1 || string(keys[0]) != string(key) {
			t.Fatalf("diff: keys=%q complete=%v err=%v", keys, complete, err)
		}
	}
	tree.store.resetCounts()
	diff()
	costs.diffReads = tree.store.getBlocks.Load()
	costs.diffAllocs = testing.AllocsPerRun(20, diff)
	return costs
}

// TestPageTreeCostsFollowHeight measures the page tree at 2,000 and 20,000
// keys. Each operation reads one page per level, so ten times the keys may
// add only the reads of the added levels, and allocations stay flat.
func TestPageTreeCostsFollowHeight(t *testing.T) {
	// Measure both sizes.
	small := measurePageTreeCosts(t, 2000)
	large := measurePageTreeCosts(t, 20000)
	t.Logf("2,000 keys: %+v", small)
	t.Logf("20,000 keys: %+v", large)
	grown := large.height - small.height
	if grown < 0 || grown > 2 {
		t.Fatalf("height went from %d to %d", small.height, large.height)
	}

	// A lookup and an update read the root block and one page per level,
	// and an update writes as many.
	for _, c := range []pageTreeCosts{small, large} {
		if c.getReads > c.height+1 || c.updateReads > c.height+1 || c.updateWrites > c.height+1 {
			t.Fatalf("height %d: get reads %d, update reads %d and writes %d blocks", c.height, c.getReads, c.updateReads, c.updateWrites)
		}

		// A diff reads the two root blocks and the two paths that differ.
		if c.diffReads > 2*(c.height+1) {
			t.Fatalf("height %d: diff reads %d blocks", c.height, c.diffReads)
		}
	}

	// A scan of one group reads the same leaves at both sizes.
	if large.scanReads > small.scanReads+grown+1 {
		t.Fatalf("scan reads grew from %d to %d blocks", small.scanReads, large.scanReads)
	}

	// Allocations grow with the added levels, not with the keys.
	for name, pair := range map[string][2]float64{
		"get":    {small.getAllocs, large.getAllocs},
		"update": {small.updateAllocs, large.updateAllocs},
		"scan":   {small.scanAllocs, large.scanAllocs},
		"diff":   {small.diffAllocs, large.diffAllocs},
	} {
		if pair[1] > pair[0]*2 {
			t.Fatalf("%s allocations grew from %.0f to %.0f", name, pair[0], pair[1])
		}
	}
}
