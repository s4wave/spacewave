package kvtx_block_okra

import (
	"bytes"
	"context"
	"fmt"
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

			// Sweep decoded-block cache budgets from cold (0) to warm (4 MiB).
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
				runPoint := func() (time.Duration, block.ReadCounterSnapshot) {
					rctx, counter := block.WithReadCounter(ctx)
					start := time.Now()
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
					return time.Since(start), counter.Snapshot()
				}
				runBatch := func() (time.Duration, block.ReadCounterSnapshot) {
					rctx, counter := block.WithReadCounter(ctx)
					start := time.Now()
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
					return time.Since(start), counter.Snapshot()
				}

				coldBatchDur, coldBatchSnap := runBatch()
				warmBatchDur, warmBatchSnap := runBatch()
				warmPointDur, warmPointSnap := runPoint()
				t.Logf("keys=%d budget=%dKiB cold_batch=%v(reads=%d,hits=%d) warm_batch=%v(reads=%d,hits=%d) warm_point=%v(reads=%d,hits=%d)",
					keyCount, budget>>10,
					coldBatchDur.Round(time.Microsecond), coldBatchSnap.BlockReadCount, coldBatchSnap.DecodedBlockCacheHitCount,
					warmBatchDur.Round(time.Microsecond), warmBatchSnap.BlockReadCount, warmBatchSnap.DecodedBlockCacheHitCount,
					warmPointDur.Round(time.Microsecond), warmPointSnap.BlockReadCount, warmPointSnap.DecodedBlockCacheHitCount)
			}
		})
	}
}
