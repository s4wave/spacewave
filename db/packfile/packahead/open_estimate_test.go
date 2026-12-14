package packahead

import (
	"bytes"
	"os"
	"runtime"
	"testing"
	"time"
)

// packShape is a run of packs holding blocks of one size, which sets how many
// values each pack holds before it reaches its byte bound.
type packShape struct {
	// packs counts the packs in the run.
	packs int
	// blockSize is the size of each value.
	blockSize int
}

// TestPackAheadOpenTableEstimate reopens histories whose packs differ in
// density and order, and checks that the table Open builds costs about the
// same per value whichever pack comes first. Open sizes the table before it
// has read every index, so an estimate taken from one pack is wrong by the
// ratio between that pack's density and the rest.
func TestPackAheadOpenTableEstimate(t *testing.T) {
	// A dense pack holds 2,048 values of 64 bytes, and a sparse pack about 15
	// values of 16 KiB, both within the same pack bounds.
	const dense, sparse = 64, 16 << 10
	shapes := []struct {
		name string
		runs []packShape
	}{
		{"uniform-dense", []packShape{{40, dense}}},
		{"uniform-sparse", []packShape{{200, sparse}}},
		{"dense-first", []packShape{{1, dense}, {200, sparse}}},
		{"sparse-first", []packShape{{1, sparse}, {40, dense}}},
		{"mixed", []packShape{{20, dense}, {100, sparse}, {20, dense}, {100, sparse}}},
	}
	for _, shape := range shapes {
		t.Run(shape.name, func(t *testing.T) {
			// Write the runs in order, one pack per batch.
			ctx := t.Context()
			dir := t.TempDir()
			opts := Options{
				MaxPackBlocks: 2048,
				MaxPackBytes:  256 << 10,
				SyncData:      func(*os.File) error { return nil },
			}
			l, err := Open(ctx, dir, opts)
			if err != nil {
				t.Fatal(err)
			}
			var all []Block
			id := 0
			for _, run := range shape.runs {
				perPack := min(opts.MaxPackBlocks, int(opts.MaxPackBytes*7/8)/run.blockSize)
				for range run.packs {
					batch := make([]Block, 0, perPack)
					for range perPack {
						id++
						batch = append(batch, testBlock(t, id, run.blockSize))
					}
					if err := l.Append(ctx, batch); err != nil {
						t.Fatal(err)
					}
					all = append(all, batch[0], batch[len(batch)-1])
				}
			}
			l.Close()

			// Reopen once so recovery finalizes every pack, leaving the
			// measured Open only finalized indexes to load.
			l, err = Open(ctx, dir, opts)
			if err != nil {
				t.Fatal(err)
			}
			waitIdle(t, l)
			l.Close()

			// Reopen with the collector off, so the bytes allocated are the
			// peak the table could reach, then collect for the steady size.
			runtime.GC()
			runtime.GC()
			var before, opened, after runtime.MemStats
			runtime.ReadMemStats(&before)
			started := time.Now()
			reopened, err := Open(ctx, dir, opts)
			if err != nil {
				t.Fatal(err)
			}
			defer reopened.Close()
			took := time.Since(started)
			runtime.ReadMemStats(&opened)
			runtime.GC()
			runtime.GC()
			runtime.ReadMemStats(&after)
			stats := reopened.GetStats()
			entries := max(stats.Entries, 1)
			steady := float64(max(int64(after.HeapAlloc)-int64(before.HeapAlloc), 0)) / float64(entries)
			allocated := float64(opened.TotalAlloc-before.TotalAlloc) / float64(entries)

			// Read the first and last value of every pack.
			for i, b := range all {
				got, ok, durable, err := reopened.GetDurable(b.Key)
				if err != nil || !ok || !durable || !bytes.Equal(got, b.Value) {
					t.Fatalf("value %d: ok=%v durable=%v err=%v", i, ok, durable, err)
				}
			}
			t.Logf("%s packs=%d entries=%d open=%v steady=%.1f B/entry allocated=%.1f B/entry",
				shape.name, stats.Finalized, stats.Entries, took.Round(time.Microsecond), steady, allocated)

			// The steady heap follows the values located and the packs
			// tracked, whatever the first pack held: a table sized from one
			// dense pack cost 3,503 bytes per value on the dense-first shape.
			held := steady * float64(entries)
			if limit := float64(80*entries + 2048*stats.Finalized); held > limit {
				t.Errorf("steady table holds %.0f bytes, over %.0f for %d values in %d packs", held, limit, stats.Entries, stats.Finalized)
			}
		})
	}
}
