package packahead

import (
	"context"
	"os"
	"runtime"
	"testing"

	"github.com/s4wave/spacewave/db/block"
	block_mock "github.com/s4wave/spacewave/db/block/mock"
	"github.com/s4wave/spacewave/db/packfile"
)

// noSync skips a data sync, so a benchmark measures the Log and not the drive.
func noSync(*os.File) error { return nil }

// openBenchLog opens a Log that skips data syncs and holds blocks.
func openBenchLog(b *testing.B, opts Options, blocks []Block) *Log {
	b.Helper()
	opts.SyncData = noSync
	l, err := Open(b.Context(), b.TempDir(), opts)
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(l.Close)
	if err := l.Append(b.Context(), blocks); err != nil {
		b.Fatal(err)
	}
	return l
}

// benchBlocks returns n blocks of size bytes, numbered from first.
func benchBlocks(b *testing.B, first, n, size int) []Block {
	b.Helper()
	blocks := make([]Block, n)
	for i := range blocks {
		blocks[i] = testBlock(b, first+i, size)
	}
	return blocks
}

// BenchmarkLookup measures one lookup of a held value in the open pack.
func BenchmarkLookup(b *testing.B) {
	// Hold a pack's worth of small values.
	blocks := benchBlocks(b, 1, 1024, 64)
	l := openBenchLog(b, Options{}, blocks)

	// Look each value up in turn, through every read entry point.
	b.Run("Get", func(b *testing.B) {
		b.ReportAllocs()
		for i := range b.N {
			if _, found, err := l.Get(blocks[i%len(blocks)].Key); err != nil || !found {
				b.Fatalf("found %v, err %v", found, err)
			}
		}
	})
	b.Run("Has", func(b *testing.B) {
		b.ReportAllocs()
		for i := range b.N {
			if found, err := l.Has(blocks[i%len(blocks)].Key); err != nil || !found {
				b.Fatalf("found %v, err %v", found, err)
			}
		}
	})
	b.Run("HasDurable", func(b *testing.B) {
		b.ReportAllocs()
		for i := range b.N {
			if !l.HasDurable(blocks[i%len(blocks)].Key) {
				b.Fatal("value not durable")
			}
		}
	})
}

// BenchmarkFinalize measures finalizing a full pack of 32 MiB with the default
// PackID.
func BenchmarkFinalize(b *testing.B) {
	// Fill one pack and stop the maintainer from finalizing it.
	l := openBenchLog(b, Options{}, benchBlocks(b, 1, 4000, 8<<10))
	p := l.open
	data := p.buf[:p.written]
	b.SetBytes(p.written)
	b.ReportAllocs()

	// Finalize the same pack again each time, from its current name.
	for b.Loop() {
		fin, err := p.finalize(l.dir, data, l.opts)
		if err != nil {
			b.Fatal(err)
		}
		p.path, p.renamed = fin.path, nil
	}
}

// BenchmarkFillPack measures writing a pack of 32 MiB into a Log that has no
// buffer to reuse. retained-B is the heap the filled open pack keeps alive.
func BenchmarkFillPack(b *testing.B) {
	blocks := benchBlocks(b, 1, 4000, 8<<10)
	b.ReportAllocs()
	var retained uint64
	for b.Loop() {
		// Open an empty Log outside the timer.
		b.StopTimer()
		l, err := Open(b.Context(), b.TempDir(), Options{SyncData: noSync})
		if err != nil {
			b.Fatal(err)
		}
		before := liveHeap()
		b.StartTimer()

		// Fill the pack in batches, as a store writes them.
		for at := 0; at < len(blocks); at += 100 {
			if err := l.AppendUnsynced(b.Context(), blocks[at:at+100]); err != nil {
				b.Fatal(err)
			}
		}

		// Measure what the open pack keeps.
		b.StopTimer()
		retained += liveHeap() - before
		l.Close()
		b.StartTimer()
	}
	b.ReportMetric(float64(retained)/float64(b.N), "retained-B/op")
}

// liveHeap returns the heap bytes still reachable.
func liveHeap() uint64 {
	runtime.GC()
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return m.HeapAlloc
}

// copiesStore reads blocks from a Log of copies as the fill cache does: a
// slower store holds every value, so each hit is a durable read.
type copiesStore struct {
	block.StoreOps
	log *Log
}

// GetBlock returns the block the Log holds, marked durable.
func (s copiesStore) GetBlock(ctx context.Context, ref *block.BlockRef) ([]byte, bool, error) {
	// Sample the generation before the log lookup.
	gen := block.DurableReadGeneration()
	data, found, err := s.log.Get(packfile.BlockKey(ref.GetHash()))
	if found {
		block.MarkDurableRead(ctx, ref, gen)
	}
	return data, found, err
}

// exampleBlock returns a decodable block for label, under its pack index key.
func exampleBlock(tb testing.TB, label string) (*block.BlockRef, Block) {
	tb.Helper()
	data, err := block_mock.NewExample(label).MarshalVT()
	if err != nil {
		tb.Fatal(err)
	}
	ref, err := block.BuildBlockRef(data, nil)
	if err != nil {
		tb.Fatal(err)
	}
	return ref, Block{Key: packfile.BlockKey(ref.GetHash()), Value: data}
}

// readDecoded reads ref through cache in a fresh transaction and returns what
// the read counted.
func readDecoded(ctx context.Context, store block.StoreOps, cache *block.DecodedBlockCache, ref *block.BlockRef) (block.ReadCounterSnapshot, error) {
	ctx, counter := block.WithReadCounter(ctx)
	tx, cursor := block.NewTransaction(store, nil, ref, &block.PutOpts{HashType: block.DefaultHashType})
	tx.SetDecodedBlockCache(cache)
	_, err := cursor.Unmarshal(ctx, block_mock.NewExampleBlock)
	return counter.Snapshot(), err
}

// BenchmarkEvictCarry measures evicting a pack whose 1024 values were all read
// and so all move to the open pack. carried-miss is how many of them then miss
// the decoded block cache that held them, and other-miss how many of 8192
// cached blocks the eviction did not touch.
func BenchmarkEvictCarry(b *testing.B) {
	// Hold the values to carry in one finalized pack, and the others in the next.
	const carried, others = 1024, 8192
	refs := make([]*block.BlockRef, carried+others)
	blocks := make([]Block, len(refs))
	for i := range refs {
		refs[i], blocks[i] = exampleBlock(b, "value "+seqText(uint64(i)))
	}
	l := openBenchLog(b, Options{Copies: true, MaxPackBlocks: 2 * others}, blocks[:carried])
	seq := finalizeOpen(b, l)
	if err := l.Append(b.Context(), blocks[carried:]); err != nil {
		b.Fatal(err)
	}
	finalizeOpen(b, l)

	// misses reads values through the cache and counts those it lacked.
	cache := block.NewDecodedBlockCache()
	defer cache.Close()
	misses := func(refs []*block.BlockRef) int {
		var n int
		for _, ref := range refs {
			got, err := readDecoded(b.Context(), copiesStore{log: l}, cache, ref)
			if err != nil {
				b.Fatal(err)
			}
			if got.DecodedBlockCacheHitCount == 0 {
				n++
			}
		}
		return n
	}
	b.ReportAllocs()
	var carriedMiss, otherMiss int
	for b.Loop() {
		// Cache and mark every value outside the timer.
		b.StopTimer()
		misses(refs)
		keys := make([][]byte, carried)
		for i := range keys {
			keys[i] = blocks[i].Key
		}
		l.MarkRead(keys)
		b.StartTimer()

		// Carry the pack, which relocates each value.
		n, err := l.EvictCarry(b.Context(), seq, 1<<30)
		if err != nil || n != carried {
			b.Fatalf("carried %d, err %v", n, err)
		}

		// Count the reads the eviction made cold.
		b.StopTimer()
		otherMiss += misses(refs[carried:])
		carriedMiss += misses(refs[:carried])
		seq = finalizeOpen(b, l)
		b.StartTimer()
	}
	b.ReportMetric(float64(carriedMiss)/float64(b.N), "carried-miss/op")
	b.ReportMetric(float64(otherMiss)/float64(b.N), "other-miss/op")
}
