package packtable

import (
	"encoding/binary"
	"maps"
	"math/rand/v2"
	"runtime"
	"slices"
	"sync"
	"testing"
)

// randomKey returns a key as a digest's tail is: evenly spread bytes.
func randomKey(r *rand.Rand) Key {
	var k Key
	binary.BigEndian.PutUint64(k[:8], r.Uint64())
	binary.BigEndian.PutUint64(k[8:], r.Uint64())
	return k
}

// randomLocation returns a location that uses the whole width of each field.
func randomLocation(r *rand.Rand) Location {
	return Location{
		Pack: r.Uint32N(MaxPacks), Offset: r.Uint32N(MaxPackBytes), Size: r.Uint32N(MaxPackBytes),
		Read: r.Uint32()&1 == 0,
	}
}

// requireSame fails unless t locates exactly the entries of want.
func requireSame(tb testing.TB, t *Table, want map[Key]Location) {
	tb.Helper()
	if got := t.Len(); got != len(want) {
		tb.Fatalf("the table holds %d entries, want %d", got, len(want))
	}
	for k, loc := range want {
		if got, ok := t.Get(k); !ok || got != loc {
			tb.Fatalf("Get(%x) = %+v, %v, want %+v", k, got, ok, loc)
		}
	}
}

// TestTableMatchesMap runs random puts, replacements, drops and lookups on a
// Table and a Go map, growing, shrinking and growing again, so segments split
// and dropped entries are cleared. Both always give the same answer.
func TestTableMatchesMap(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	table, want := New(0), make(map[Key]Location)
	var keys []Key
	for _, phase := range []struct {
		// ops is how many operations run.
		ops int
		// puts is how many of ten add a key.
		puts int
	}{{60_000, 8}, {80_000, 1}, {60_000, 7}} {
		for range phase.ops {
			// Pick a held key, one dropped earlier or an absent one.
			k := randomKey(r)
			if len(keys) != 0 && r.IntN(10) != 0 {
				k = keys[r.IntN(len(keys))]
			}
			got, ok := table.Get(k)
			if loc, held := want[k]; ok != held || got != loc {
				t.Fatalf("Get(%x) = %+v, %v, want %+v, %v", k, got, ok, loc, held)
			}

			// Drop it, replace it, or add another.
			switch n := r.IntN(10); {
			case n < phase.puts:
				k = randomKey(r)
				keys = append(keys, k)
				fallthrough
			case n == 9:
				loc := randomLocation(r)
				table.Put(k, loc)
				want[k] = loc
			default:
				_, held := want[k]
				if table.Delete(k) != held {
					t.Fatalf("Delete(%x) reported %v", k, !held)
				}
				delete(want, k)
			}
		}
		requireSame(t, table, want)
	}
}

// TestTableTellsSimilarKeysApart stores keys that differ in a few bits of one
// end, as no digest does. The table still places them evenly and never takes
// one for another.
func TestTableTellsSimilarKeysApart(t *testing.T) {
	for name, at := range map[string]int{"first bytes": 0, "middle bytes": 6, "last bytes": 12} {
		t.Run(name, func(t *testing.T) {
			// Count in four bytes of the key.
			table, want := New(0), make(map[Key]Location)
			for i := range uint32(50_000) {
				var k Key
				binary.BigEndian.PutUint32(k[at:], i)
				loc := Location{Pack: i, Offset: i + 1, Size: i + 2}
				table.Put(k, loc)
				want[k] = loc
			}
			requireSame(t, table, want)

			// The next numbers are absent.
			for i := range uint32(50_000) {
				var k Key
				binary.BigEndian.PutUint32(k[at:], 50_000+i)
				if loc, ok := table.Get(k); ok {
					t.Fatalf("Get(%x) = %+v, want none", k, loc)
				}
			}
		})
	}
}

// TestLoadKeepsNewestPack loads packs that share keys from many goroutines in a
// random order. Each key ends at its highest pack, and at its last place in it.
func TestLoadKeepsNewestPack(t *testing.T) {
	// Fill 64 packs from a pool of keys small enough that most repeat.
	r := rand.New(rand.NewPCG(3, 4))
	pool := make([]Key, 40_000)
	for i := range pool {
		pool[i] = randomKey(r)
	}
	packs, want := make([][]Entry, 64), make(map[Key]Location)
	for i := range packs {
		for range 2_500 {
			loc := randomLocation(r)
			loc.Pack = uint32(i) //nolint:gosec // below 64.
			e := Entry{Key: pool[r.IntN(len(pool))], Location: loc}
			packs[i] = append(packs[i], e)
			want[e.Key] = loc
		}
	}
	r.Shuffle(len(packs), func(i, j int) { packs[i], packs[j] = packs[j], packs[i] })

	// Load them into a small table that must split, and into one of full width.
	for _, entries := range []int{0, 1 << 20} {
		table := New(entries)
		var wg sync.WaitGroup
		for part := range slices.Chunk(packs, 8) {
			wg.Go(func() {
				for _, pack := range part {
					table.Load(pack)
				}
			})
		}
		wg.Wait()
		requireSame(t, table, want)
	}
}

// TestTableScaling fills a table with n and 10n entries, then replaces a tenth
// of them over and over. A lookup's walk and the entries one put copies stay
// the same, and the slots stay in proportion to the entries.
func TestTableScaling(t *testing.T) {
	// measure returns the mean walk of a held and of an absent key, and the
	// bytes the slots take for each entry.
	measure := func(n int) (held, absent, bytes float64) {
		// Fill the table, then replace entries by other keys.
		r := rand.New(rand.NewPCG(5, uint64(n))) //nolint:gosec // positive.
		table, live := New(0), make(map[Key]Location, n)
		keys := make([]Key, n)
		for i := range keys {
			keys[i] = randomKey(r)
			table.Put(keys[i], Location{Size: 1})
		}
		for range n / 2 {
			i := r.IntN(n)
			table.Delete(keys[i])
			keys[i] = randomKey(r)
			table.Put(keys[i], Location{Size: 1})
		}
		for _, k := range keys {
			live[k] = Location{Size: 1}
		}
		requireSame(t, table, live)

		// Count the slots a lookup reads.
		walk := func(k Key) int {
			w := table.words(k)
			s := table.partition(w.hash).segment(w.hash << table.bits)
			steps := 1
			for i := home(w.hash); !s.slots[i].isEmpty() && !s.slots[i].holds(w); i = after(i) {
				steps++
			}
			return steps
		}
		for k := range maps.Keys(live) {
			held += float64(walk(k))
			absent += float64(walk(randomKey(r)))
		}
		for i := range table.parts {
			for _, s := range table.parts[i].dir {
				if s.filled > maxFilled {
					t.Fatalf("a segment fills %d slots, more than %d", s.filled, maxFilled)
				}
			}
		}
		return held / float64(n), absent / float64(n), float64(segmentsOf(table)*segmentSlots*24) / float64(n)
	}

	// Compare the two sizes.
	for _, n := range []int{30_000, 300_000} {
		held, absent, bytes := measure(n)
		t.Logf("%d entries: a held key reads %.2f slots, an absent one %.2f, %.0f bytes an entry", n, held, absent, bytes)
		if held > 2.5 || absent > 8 || bytes > 80 {
			t.Errorf("%d entries: a held key reads %.2f slots, an absent one %.2f, %.0f bytes an entry, want at most 2.5, 8 and 80", n, held, absent, bytes)
		}
	}
}

// segmentsOf counts the segments of table.
func segmentsOf(table *Table) int {
	segments := make(map[*segment]bool)
	for i := range table.parts {
		for _, s := range table.parts[i].dir {
			segments[s] = true
		}
	}
	return len(segments)
}

// TestTableKeepsSizeUnderChurn replaces every entry of a table eight times over,
// oldest first, as a cache at its bound does, and checks that the table keeps
// its segments.
func TestTableKeepsSizeUnderChurn(t *testing.T) {
	// Fill 64 segments to a common depth.
	const n = 64 * 1200
	r := rand.New(rand.NewPCG(9, 10))
	table, keys := New(0), make([]Key, n)
	for i := range keys {
		keys[i] = randomKey(r)
		table.Put(keys[i], Location{Size: 1})
	}
	fresh := segmentsOf(table)

	// Replace the oldest entry again and again.
	for i := range 8 * n {
		k := &keys[i%n]
		if !table.Delete(*k) {
			t.Fatal("a held key is missing")
		}
		*k = randomKey(r)
		table.Put(*k, Location{Size: 1})
	}
	if got := segmentsOf(table); got != fresh || table.Len() != n {
		t.Errorf("the table holds %d entries in %d segments after the replacements, want %d in %d", table.Len(), got, n, fresh)
	}
}

// BenchmarkGet measures a lookup of a held key among a million.
func BenchmarkGet(b *testing.B) {
	r := rand.New(rand.NewPCG(7, 8))
	table, keys := New(0), make([]Key, 1<<20)
	for i := range keys {
		keys[i] = randomKey(r)
		table.Put(keys[i], Location{Size: 1})
	}
	for i := 0; b.Loop(); i++ {
		if _, ok := table.Get(keys[i&(len(keys)-1)]); !ok {
			b.Fatal("a held key is missing")
		}
	}
}

// BenchmarkLoad loads 1,000 packs of 2,500 entries into a table of full width,
// from one goroutine for each processor.
func BenchmarkLoad(b *testing.B) {
	// Build the packs.
	r := rand.New(rand.NewPCG(9, 10))
	packs := make([][]Entry, 1_000)
	for i := range packs {
		packs[i] = make([]Entry, 2_500)
		for j := range packs[i] {
			packs[i][j] = Entry{Key: randomKey(r), Location: Location{Pack: uint32(i), Size: 1}} //nolint:gosec // below 1,000.
		}
	}

	// Load them all into a new table each time.
	workers := runtime.GOMAXPROCS(0)
	for b.Loop() {
		table := New(1 << 18)
		var wg sync.WaitGroup
		for w := range workers {
			wg.Go(func() {
				for i := w; i < len(packs); i += workers {
					table.Load(packs[i])
				}
			})
		}
		wg.Wait()
	}
	b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N*len(packs)*2_500), "ns/entry")
}

// TestLoadScratchCapDropsOversized verifies that putLoadScratch keeps bounded
// scratches and drops scratches whose slices exceed maxPooledLoadScratchEntries.
func TestLoadScratchCapDropsOversized(t *testing.T) {
	// Drain any previously pooled scratch so assertions see only our puts.
	for loadScratches.Get() != nil {
	}

	// Verify an oversized scratch is dropped instead of returned to the pool.
	oversized := &loadScratch{
		words: make([]words, 0, maxPooledLoadScratchEntries+1),
		order: make([]int, 0, 16),
	}
	putLoadScratch(oversized)
	if got := loadScratches.Get(); got != nil {
		t.Fatalf("oversized scratch was pooled: %T", got)
	}

	// Verify a bounded scratch is accepted and reset before returning to the
	// pool. The race detector makes a pool drop some puts at random, so put it
	// until the pool keeps it.
	var got *loadScratch
	var bounded *loadScratch
	for range 100 {
		bounded = &loadScratch{
			words: make([]words, 4, maxPooledLoadScratchEntries),
			order: make([]int, 4, maxPooledLoadScratchEntries),
		}
		putLoadScratch(bounded)
		if got, _ = loadScratches.Get().(*loadScratch); got != nil {
			break
		}
	}
	if got != bounded || len(got.words) != 0 || len(got.order) != 0 {
		t.Fatalf("bounded scratch not pooled/reset cleanly: got=%v", got)
	}
}
