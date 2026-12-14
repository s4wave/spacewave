package viewcache

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/world"
)

// TestInvalidationScalingUnrelatedWatchers measures Advance latency and
// allocations at 1,000 and 2,000 unrelated faceted watchers when an isolated
// key or an unrelated facet part changes, and verifies exact wake sets,
// change-gap conservative invalidation, and Forget cleanup.
func TestInvalidationScalingUnrelatedWatchers(t *testing.T) {
	for _, unrelated := range []int{1000, 2000} {
		t.Run(fmt.Sprintf("unrelated=%d", unrelated), func(t *testing.T) {
			// Seed two independent facet boards plus one isolated key.
			_, engine := readsStore(t)
			ctx := t.Context()
			cache := &Cache{engine: engine}
			seed(t, engine, "board-unrelated")
			seed(t, engine, "board-active")
			seed(t, engine, "isolated")

			mutate := func(key string) uint64 {
				tx, err := engine.NewTransaction(ctx, true)
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Discard()
				if _, err := tx.DeleteObject(ctx, key); err != nil {
					t.Fatal(err)
				}
				obj, err := tx.CreateObject(ctx, key, nil)
				if err != nil {
					t.Fatal(err)
				}
				world.ReleaseObjectState(obj)
				if err := tx.Commit(ctx); err != nil {
					t.Fatal(err)
				}
				seqno, err := engine.GetSeqno(ctx)
				if err != nil {
					t.Fatal(err)
				}
				return seqno
			}

			// Register unrelated faceted watchers on board-unrelated and 4 active
			// faceted watchers on board-active, plus 1 isolated watcher.
			boardCompute := func(key string) func(context.Context, world.WorldState) (any, error) {
				return func(ctx context.Context, tx world.WorldState) (any, error) {
					if _, err := tx.HasObject(ctx, key); err != nil {
						return nil, err
					}
					return tx.GetSeqno(ctx)
				}
			}
			unrelatedBoard := boardCompute("board-unrelated")
			activeBoard := boardCompute("board-active")
			tx, err := engine.NewTransaction(ctx, false)
			if err != nil {
				t.Fatal(err)
			}
			for w := range unrelated {
				name := fmt.Sprintf("uwatch:%d", w)
				if _, err := cache.Get(ctx, tx, name, func(ctx context.Context, tx world.WorldState) (any, error) {
					v, err := cache.Get(ctx, tx, "part:unrelated", unrelatedBoard)
					if err != nil {
						return nil, err
					}
					cache.Facet(ctx, "part:unrelated", unrelatedBoard, func(prev, next any) bool {
						return prev.(uint64) != next.(uint64)
					})
					return v, nil
				}); err != nil {
					t.Fatal(err)
				}
			}
			for w := range 4 {
				name := fmt.Sprintf("awatch:%d", w)
				if _, err := cache.Get(ctx, tx, name, func(ctx context.Context, tx world.WorldState) (any, error) {
					v, err := cache.Get(ctx, tx, "part:active", activeBoard)
					if err != nil {
						return nil, err
					}
					cache.Facet(ctx, "part:active", activeBoard, func(prev, next any) bool {
						return prev.(uint64) != next.(uint64)
					})
					return v, nil
				}); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := cache.Get(ctx, tx, "isolated-watch", func(ctx context.Context, tx world.WorldState) (any, error) {
				if _, err := tx.HasObject(ctx, "isolated"); err != nil {
					return nil, err
				}
				return tx.GetSeqno(ctx)
			}); err != nil {
				t.Fatal(err)
			}
			tx.Discard()

			// Measure Advance on 20 isolated writes (no facet part touched).
			isoDurs := make([]time.Duration, 0, 20)
			for range 20 {
				seqno := mutate("isolated")
				start := time.Now()
				if err := cache.Advance(ctx, seqno); err != nil {
					t.Fatal(err)
				}
				isoDurs = append(isoDurs, time.Since(start))
			}
			slices.Sort(isoDurs)

			// Verify isolated-watch dropped while all unrelated watchers survived.
			cache.mtx.Lock()
			isoPresent := cache.entries["isolated-watch"] != nil
			unrelatedKept := 0
			for w := range unrelated {
				if cache.entries[fmt.Sprintf("uwatch:%d", w)] != nil {
					unrelatedKept++
				}
			}
			cache.mtx.Unlock()
			if isoPresent {
				t.Fatal("isolated-watch was not invalidated")
			}
			if unrelatedKept != unrelated {
				t.Fatalf("unrelated watchers kept = %d, want %d", unrelatedKept, unrelated)
			}

			// Measure Advance on 20 active-board writes where facet reports unchanged
			// (repointing only active watchers, never touching unrelated watchers).
			activeNoChangeBoard := boardCompute("board-active")
			tx2, err := engine.NewTransaction(ctx, false)
			if err != nil {
				t.Fatal(err)
			}
			for w := range 4 {
				name := fmt.Sprintf("repoint:%d", w)
				if _, err := cache.Get(ctx, tx2, name, func(ctx context.Context, tx world.WorldState) (any, error) {
					v, err := cache.Get(ctx, tx, "part:active", activeNoChangeBoard)
					if err != nil {
						return nil, err
					}
					cache.Facet(ctx, "part:active", activeNoChangeBoard, func(_, _ any) bool {
						return false
					})
					return v, nil
				}); err != nil {
					t.Fatal(err)
				}
			}
			tx2.Discard()

			repointDurs := make([]time.Duration, 0, 20)
			for range 20 {
				seqno := mutate("board-active")
				start := time.Now()
				if err := cache.Advance(ctx, seqno); err != nil {
					t.Fatal(err)
				}
				repointDurs = append(repointDurs, time.Since(start))
			}
			slices.Sort(repointDurs)

			// Verify Forget cleans up all unrelated watchers and reverse maps.
			for w := range unrelated {
				cache.Forget(fmt.Sprintf("uwatch:%d", w))
			}
			cache.mtx.Lock()
			remainingFacetParts := len(cache.facetHolders)
			remainingActiveHolders := 0
			for _, holders := range cache.facetHolders {
				remainingActiveHolders += len(holders)
			}
			cache.mtx.Unlock()
			if remainingFacetParts != 1 || remainingActiveHolders != 4 {
				t.Fatalf("after Forget, facetHolders=%d activeHolders=%d want 1, 4", remainingFacetParts, remainingActiveHolders)
			}

			// Verify multi-hop transitive partHolders BFS re-indexing when a
			// plain outer entry depends on a faceted repoint entry.
			tx3, err := engine.NewTransaction(ctx, false)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := cache.Get(ctx, tx3, "outer-transitive", func(ctx context.Context, tx world.WorldState) (any, error) {
				return cache.Get(ctx, tx, "repoint:0", func(context.Context, world.WorldState) (any, error) {
					return nil, fmt.Errorf("repoint:0 should be cached")
				})
			}); err != nil {
				t.Fatal(err)
			}
			tx3.Discard()
			seqAfterOuter := mutate("board-active")
			if err := cache.Advance(ctx, seqAfterOuter); err != nil {
				t.Fatal(err)
			}
			cache.mtx.Lock()
			outerKept := cache.entries["outer-transitive"] != nil
			cache.mtx.Unlock()
			if !outerKept {
				t.Fatal("outer-transitive was unexpectedly dropped on unchanged facet repoint")
			}

			// Verify conservative invalidation on an unknown change gap and that
			// resumed reads match a fresh snapshot.
			cache.mtx.Lock()
			cache.dropTouchedLocked(&world.ChangeSet{Unknown: true}, nil, cache.seqno.Load())
			afterUnknownEntries := len(cache.entries)
			afterUnknownFacetHolders := len(cache.facetHolders)
			afterUnknownPartHolders := len(cache.partHolders)
			cache.mtx.Unlock()
			if afterUnknownEntries != 0 || afterUnknownFacetHolders != 0 || afterUnknownPartHolders != 0 {
				t.Fatalf("after Unknown change, entries=%d facetHolders=%d partHolders=%d (want 0,0,0)",
					afterUnknownEntries, afterUnknownFacetHolders, afterUnknownPartHolders)
			}

			freshTx, err := engine.NewTransaction(ctx, false)
			if err != nil {
				t.Fatal(err)
			}
			defer freshTx.Discard()
			freshSeq, err := freshTx.GetSeqno(ctx)
			if err != nil {
				t.Fatal(err)
			}
			resumedVal, err := cache.Get(ctx, freshTx, "part:active", activeBoard)
			if err != nil || resumedVal.(uint64) != freshSeq {
				t.Fatalf("resumed value = %v (%v), want seqno %d", resumedVal, err, freshSeq)
			}

			t.Logf("unrelated=%d isolated_p50=%v isolated_p99=%v repoint_p50=%v repoint_p99=%v",
				unrelated,
				isoDurs[len(isoDurs)/2], isoDurs[len(isoDurs)-1],
				repointDurs[len(repointDurs)/2], repointDurs[len(repointDurs)-1])
		})
	}
}
