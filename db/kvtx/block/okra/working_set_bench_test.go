package kvtx_block_okra

import (
	"bytes"
	"context"
	"fmt"
	"runtime"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/block"
)

// TestOkraColdWarmCacheTradeoff measures cold and warm point Get versus
// GetBatch latency, block reads, and decoded-block cache hits at two tree
// sizes across cache budgets, verifying identical read results in every case.
func TestOkraColdWarmCacheTradeoff(t *testing.T) {
	// Compare 1x (512 keys) and 10x (5,120 keys) Okra trees.
	for _, keyCount := range []int{512, 5120} {
		t.Run(fmt.Sprintf("keys=%d", keyCount), func(t *testing.T) {
			// Build and publish the fixture tree once.
			ctx := t.Context()
			store := newOkraTestStore()
			fixture := newOkraFixture(t, ctx, store, keyCount)
			rootRef, _ := writeOkraFixture(t, ctx, store, fixture)

			// Select 64 evenly spaced keys for point Get and GetBatch reads.
			const sampleN = 64
			batchKeys := make([][]byte, sampleN)
			batchVals := make([][]byte, sampleN)
			for i := range sampleN {
				idx := (i * len(fixture.keys)) / sampleN
				batchKeys[i] = fixture.keys[idx]
				batchVals[i] = fixture.values[idx]
			}

			// Sweep decoded-block cache budgets from cold (0) to warm (4 MiB),
			// tracking latency, block reads, cache hits, and allocations.
			var coldReads uint64
			for _, budget := range []int64{0, 64 << 10, 512 << 10, 4 << 20} {
				var cache *block.DecodedBlockCache
				if budget > 0 {
					var err error
					cache, err = block.NewDecodedBlockCacheWithOptions(block.DecodedBlockCacheOptions{MaxCost: budget})
					if err != nil {
						t.Fatal(err)
					}
					defer cache.Close()
				}
				openTx := func(rctx context.Context) (*Tx, error) {
					btx, cursor := block.NewTransaction(store, nil, rootRef, nil)
					if cache != nil {
						btx.SetDecodedBlockCache(cache)
					}
					btx.SetReadOnly()
					return NewTx(rctx, cursor, nil, false, nil)
				}
				type runMetrics struct {
					dur       time.Duration
					snap      block.ReadCounterSnapshot
					allocByte uint64
					allocObj  uint64
				}
				measure := func(fn func(context.Context)) runMetrics {
					// Record read counts and heap allocation deltas around fn.
					rctx, counter := block.WithReadCounter(ctx)
					var before, after runtime.MemStats
					runtime.ReadMemStats(&before)
					start := time.Now()
					fn(rctx)
					dur := time.Since(start)
					runtime.ReadMemStats(&after)
					return runMetrics{
						dur:       dur,
						snap:      counter.Snapshot(),
						allocByte: after.TotalAlloc - before.TotalAlloc,
						allocObj:  after.Mallocs - before.Mallocs,
					}
				}
				runPoint := func() runMetrics {
					return measure(func(rctx context.Context) {
						// Read every sampled key individually and compare values.
						rtx, err := openTx(rctx)
						if err != nil {
							t.Fatal(err)
						}
						defer rtx.Discard()
						for i, k := range batchKeys {
							got, ok, err := rtx.Get(rctx, k)
							if err != nil || !ok || !bytes.Equal(got, batchVals[i]) {
								t.Fatalf("point key %d mismatch: ok=%v err=%v", i, ok, err)
							}
						}
					})
				}
				runBatch := func() runMetrics {
					return measure(func(rctx context.Context) {
						// Read every sampled key in one batch and compare values.
						rtx, err := openTx(rctx)
						if err != nil {
							t.Fatal(err)
						}
						defer rtx.Discard()
						gotVals, found, err := rtx.GetBatch(rctx, batchKeys)
						if err != nil {
							t.Fatal(err)
						}
						for i := range batchKeys {
							if !found[i] || !bytes.Equal(gotVals[i], batchVals[i]) {
								t.Fatalf("batch key %d mismatch: found=%v", i, found[i])
							}
						}
					})
				}

				coldBatch := runBatch()
				warmBatch := runBatch()
				warmPoint := runPoint()
				if budget == 0 {
					coldReads = coldBatch.snap.BlockReadCount
				}
				if budget == 4<<20 && warmBatch.snap.BlockReadCount >= coldReads {
					t.Fatalf("keys=%d 4MiB warm batch reads %d did not improve over cold reads %d",
						keyCount, warmBatch.snap.BlockReadCount, coldReads)
				}
				t.Logf("keys=%d budget=%dKiB cold_batch=%v(reads=%d,hits=%d,alloc=%dKiB/%d) warm_batch=%v(reads=%d,hits=%d,alloc=%dKiB/%d) warm_point=%v(reads=%d,hits=%d,alloc=%dKiB/%d)",
					keyCount, budget>>10,
					coldBatch.dur.Round(time.Microsecond), coldBatch.snap.BlockReadCount, coldBatch.snap.DecodedBlockCacheHitCount, coldBatch.allocByte>>10, coldBatch.allocObj,
					warmBatch.dur.Round(time.Microsecond), warmBatch.snap.BlockReadCount, warmBatch.snap.DecodedBlockCacheHitCount, warmBatch.allocByte>>10, warmBatch.allocObj,
					warmPoint.dur.Round(time.Microsecond), warmPoint.snap.BlockReadCount, warmPoint.snap.DecodedBlockCacheHitCount, warmPoint.allocByte>>10, warmPoint.allocObj)
			}
		})
	}
}
