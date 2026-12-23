package kvtx_block

import (
	"context"
	"fmt"
	"testing"

	"github.com/s4wave/spacewave/db/block"
)

// BenchmarkChangedKeysPageTree compares two versions of a page tree of 100,000
// keys that differ in 1 and in 50 scattered values, from newly opened roots. The
// cached runs lend both transactions one decoded-block cache, as a bucket cursor
// lends its own, and the others open them without one.
func BenchmarkChangedKeysPageTree(b *testing.B) {
	ctx := context.Background()
	tree := buildBenchKVTree(b, KVImplType_KV_IMPL_TYPE_PAGE_TREE, makeBenchKeys(100000, benchKeyGraph), false, false)
	for _, changed := range []int{1, 50} {
		// Store the second version.
		btx, tx := newBenchKVWriteTx(b, ctx, tree)
		for i := range changed {
			if err := tx.Set(ctx, tree.keys[(i*1999+777)%len(tree.keys)], []byte("changed")); err != nil {
				b.Fatal(err)
			}
		}
		updated := commitBenchKVTx(b, ctx, btx, tx)

		// Compare the versions with and without a cache.
		for _, cached := range []bool{false, true} {
			b.Run(fmt.Sprintf("changed-%d/cached-%t", changed, cached), func(b *testing.B) {
				// Make the lent cache.
				var cache *block.DecodedBlockCache
				if cached {
					cache = block.NewDecodedBlockCache()
				}

				// Open both roots and compare them.
				b.ReportAllocs()
				for b.Loop() {
					beforeTx, before := block.NewTransaction(tree.storeOps(), nil, tree.rootRef, nil)
					afterTx, after := block.NewTransaction(tree.storeOps(), nil, updated, nil)
					beforeTx.SetDecodedBlockCache(cache)
					afterTx.SetDecodedBlockCache(cache)
					keys, err := ChangedKeysIn(ctx, before, after, []KeyRange{{}})
					if err != nil || len(keys) != changed {
						b.Fatalf("%d keys changed, want %d: %v", len(keys), changed, err)
					}
				}
			})
		}
	}
}
