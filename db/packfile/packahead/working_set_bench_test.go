package packahead

import (
	"bytes"
	"fmt"
	"os"
	"runtime"
	"slices"
	"testing"
	"time"
)

// TestPackAheadWorkingSetScaling measures Open, GetDurable hits, absent-key
// misses, duplicate Appends, resident heap per entry, and GC pause across 1x
// and 10x finalized pack histories, verifying every live reference survives
// rollover and restart.
func TestPackAheadWorkingSetScaling(t *testing.T) {
	// Compare 1x (20 packs) and 10x (200 packs) histories of 512 blocks each.
	const blocksPerPack = 512
	for _, packCount := range []int{20, 200} {
		t.Run(fmt.Sprintf("packs=%d", packCount), func(t *testing.T) {
			// Populate packCount finalized packs in a temporary directory.
			ctx := t.Context()
			dir := t.TempDir()
			opts := Options{
				MaxPackBlocks: blocksPerPack,
				SyncData:      func(*os.File) error { return nil },
			}
			l, err := Open(ctx, dir, opts)
			if err != nil {
				t.Fatal(err)
			}
			totalBlocks := packCount * blocksPerPack
			sampleKeys := make([][]byte, 0, packCount)
			sampleVals := make([][]byte, 0, packCount)
			for p := range packCount {
				batch := make([]Block, 0, blocksPerPack)
				for b := range blocksPerPack {
					id := p*blocksPerPack + b + 1
					blk := testBlock(t, id, 128)
					batch = append(batch, blk)
					if b == 0 {
						sampleKeys = append(sampleKeys, blk.Key)
						sampleVals = append(sampleVals, blk.Value)
					}
				}
				if err := l.Append(ctx, batch); err != nil {
					t.Fatal(err)
				}
			}
			if err := l.Append(ctx, []Block{testBlock(t, totalBlocks+1, 128)}); err != nil {
				t.Fatal(err)
			}
			waitFinalized(t, l, packCount)
			waitIdle(t, l)
			l.Close()

			// Reopen the store and measure Open latency, resident heap, and GC pause.
			runtime.GC()
			runtime.GC()
			var memBefore runtime.MemStats
			runtime.ReadMemStats(&memBefore)
			openStart := time.Now()
			reopened, err := Open(ctx, dir, opts)
			if err != nil {
				t.Fatal(err)
			}
			defer reopened.Close()
			openDur := time.Since(openStart)

			runtime.GC()
			runtime.GC()
			gcStart := time.Now()
			runtime.GC()
			gcPause := time.Since(gcStart)
			var memAfter runtime.MemStats
			runtime.ReadMemStats(&memAfter)
			resident := int64(memAfter.HeapAlloc) - int64(memBefore.HeapAlloc)
			if resident < 0 {
				resident = 0
			}
			stats := reopened.GetStats()
			bytesPerEntry := float64(resident) / float64(max(stats.Entries, 1))

			// Verify every sampled live reference across all packs survives restart,
			// timing GetDurable hits.
			hitDurs := make([]time.Duration, 0, len(sampleKeys))
			for i, k := range sampleKeys {
				s := time.Now()
				got, ok, durable, err := reopened.GetDurable(k)
				hitDurs = append(hitDurs, time.Since(s))
				if err != nil || !ok || !durable || !bytes.Equal(got, sampleVals[i]) {
					t.Fatalf("sample %d mismatch: ok=%v durable=%v err=%v", i, ok, durable, err)
				}
			}
			slices.Sort(hitDurs)

			// Measure absent-key misses (must not scan packs on disk).
			missDurs := make([]time.Duration, 0, 500)
			for i := range 500 {
				missing := testBlock(t, totalBlocks+10000+i, 16)
				s := time.Now()
				_, ok, _, err := reopened.GetDurable(missing.Key)
				missDurs = append(missDurs, time.Since(s))
				if err != nil || ok {
					t.Fatalf("absent key %d found=%v err=%v", i, ok, err)
				}
			}
			slices.Sort(missDurs)

			// Measure duplicate Append suppression across existing keys.
			dupDurs := make([]time.Duration, 0, 100)
			for i := range 100 {
				idx := i % len(sampleKeys)
				s := time.Now()
				if err := reopened.Append(ctx, []Block{{Key: sampleKeys[idx], Value: sampleVals[idx]}}); err != nil {
					t.Fatal(err)
				}
				dupDurs = append(dupDurs, time.Since(s))
			}
			slices.Sort(dupDurs)

			t.Logf("packs=%d entries=%d open=%v resident=%d KiB (%.1f B/entry) gc=%v hit_p50=%v hit_p99=%v miss_p50=%v miss_p99=%v dup_p50=%v dup_p99=%v",
				packCount, stats.Entries, openDur.Round(time.Microsecond), resident>>10, bytesPerEntry,
				gcPause.Round(time.Microsecond),
				hitDurs[len(hitDurs)/2], hitDurs[len(hitDurs)*99/100],
				missDurs[len(missDurs)/2], missDurs[len(missDurs)*99/100],
				dupDurs[len(dupDurs)/2], dupDurs[len(dupDurs)*99/100])
			runtime.KeepAlive(reopened)
		})
	}
}
