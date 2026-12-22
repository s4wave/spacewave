package kvtx_block_pagetree

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"math/rand/v2"
	"slices"
	"strconv"
	"testing"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/kvtx"
)

// objectValue returns a value shaped like the World's: empty for a graph
// quad, and a short object record for an object key.
func objectValue(key []byte, seed uint64) []byte {
	if !bytes.HasPrefix(key, []byte("o/")) {
		return nil
	}
	return testValue(60+int(seed%60), seed)
}

// setObjects stores each key with its World-shaped value in one transaction.
func (tt *testTree) setObjects(keys [][]byte) {
	tt.tb.Helper()
	tt.update(func(tx *Tx) {
		for i, key := range keys {
			if err := tx.Set(context.Background(), key, objectValue(key, uint64(i))); err != nil {
				tt.tb.Fatal(err)
			}
		}
	})
}

// TestValueUpdateKeepsShape checks that page boundaries follow keys alone: a
// value that grows from empty to 500 bytes to 2 KiB and shrinks to 10 bytes
// moves no boundary on any level of a multi-level tree, and each update
// rewrites one page per level.
func TestValueUpdateKeepsShape(t *testing.T) {
	// Build a tree of several levels.
	ctx := t.Context()
	keys := graphKeys(30000, 2)
	tt := newTestTree(t)
	tt.setObjects(keys)
	shape := tt.levels()
	if len(shape) < 3 {
		t.Fatalf("tree has %d levels, want at least 3", len(shape))
	}

	// Update keys across the tree, including its first and last key.
	sorted := slices.Clone(keys)
	slices.SortFunc(sorted, bytes.Compare)
	rng := rand.New(rand.NewPCG(4, 4))
	targets := [][]byte{sorted[0], sorted[len(sorted)-1]}
	for range 10 {
		targets = append(targets, sorted[rng.IntN(len(sorted))])
	}
	for _, key := range targets {
		for _, size := range []int{0, 500, 2048, 10} {
			// Replace the value in its own commit.
			before := tt.levels()
			value := testValue(size, uint64(size)+1)
			tt.update(func(tx *Tx) {
				if err := tx.Set(ctx, key, value); err != nil {
					t.Fatal(err)
				}
			})
			after := tt.levels()

			// No boundary moves on any level.
			if len(after) != len(shape) {
				t.Fatalf("value of %d bytes changed the height to %d", size, len(after))
			}
			for level := range after {
				if !slices.Equal(boundaries(after[level]), boundaries(shape[level])) {
					t.Fatalf("value of %d bytes moved a boundary on level %d", size, level)
				}
			}

			// At most one page per level is new.
			for level, n := range changedPages(before, after) {
				if n > 1 {
					t.Fatalf("value of %d bytes rewrote %d pages on level %d", size, n, level)
				}
			}
		}
	}
}

// TestPageSizeDistribution checks the page size bounds over 12,000
// World-shaped keys: every page but the top one is within 512 bytes and
// 8 KiB, on every level and whatever the values hold. With the World's own
// values, empty quads and short object records, the pages of each level
// average near the 2 KiB target.
func TestPageSizeDistribution(t *testing.T) {
	keys := graphKeys(12000, 5)
	shapes := []struct {
		name string
		// value returns the value of the key at index i.
		value func(key []byte, i int) []byte
		// centered requires the mean page size to be near the target.
		centered bool
	}{
		{name: "world", value: func(key []byte, i int) []byte { return objectValue(key, uint64(i)) }, centered: true},
		{name: "empty", value: func([]byte, int) []byte { return nil }},
		{name: "short", value: func(_ []byte, i int) []byte { return testValue(47+i%44, uint64(i)) }},
		{name: "long", value: func(_ []byte, i int) []byte { return testValue(300+i%725, uint64(i)) }},
	}
	for _, shape := range shapes {
		t.Run(shape.name, func(t *testing.T) {
			// Build the tree and collect its pages.
			ctx := t.Context()
			tt := newTestTree(t)
			tt.update(func(tx *Tx) {
				for i, key := range keys {
					if err := tx.Set(ctx, key, shape.value(key, i)); err != nil {
						t.Fatal(err)
					}
				}
			})
			levels := tt.levels()

			for level, pages := range levels[:len(levels)-1] {
				// Bound every page below the top.
				sizes := make([]int, len(pages))
				total := 0
				for i, page := range pages {
					if page.size < 512 || page.size > 8192 {
						t.Fatalf("level %d page %d of %d is %d bytes", level, i, len(pages), page.size)
					}
					sizes[i] = page.size
					total += page.size
				}
				slices.Sort(sizes)
				mean := total / len(sizes)
				t.Logf("level %d: %d pages, min %d, median %d, mean %d, max %d bytes", level, len(sizes), sizes[0], sizes[len(sizes)/2], mean, sizes[len(sizes)-1])

				// The mean is within half the target of the target.
				if shape.centered && (mean < 1024 || mean > 3072) {
					t.Fatalf("level %d pages average %d bytes, far from the target of 2048", level, mean)
				}
			}
		})
	}
}

// TestInsertIntoDenseKeysRewritesFewPages inserts single keys across a tree
// of keys that share long prefixes, as numbered object records do, and
// requires the inserts to rewrite about two leaves each. Such keys reach the
// least page size at more than half the forced size, so a threshold that
// rose with the page's size would end every page next to its least size, and
// an inserted key would move every boundary after it.
func TestInsertIntoDenseKeysRewritesFewPages(t *testing.T) {
	// Load 10,000 numbered keys under one prefix.
	ctx := t.Context()
	tt := newTestTree(t)
	keys := make([][]byte, 10000)
	for i := range keys {
		keys[i] = []byte("o/bench/seeded/object/" + strconv.Itoa(i))
	}
	tt.set(keys, testValue(40, 1))

	// Insert keys before, between and after the loaded ones, one a commit.
	const inserts = 200
	total, worst := 0, 0
	before := tt.levels()
	for i := range inserts {
		key := []byte("o/bench/seeded/object/" + strconv.Itoa(i*47) + "/new")
		if i%4 == 0 {
			key = []byte("o/bench/scale/new/" + strconv.Itoa(i))
		}
		tt.update(func(tx *Tx) {
			if err := tx.Set(ctx, key, testValue(40, 2)); err != nil {
				t.Fatal(err)
			}
		})
		after := tt.levels()
		leaves := changedPages(before, after)[0]
		total += leaves
		worst = max(worst, leaves)
		before = after
	}

	// An insert rewrites its own leaf and at times the ones up to the next
	// stored boundary the new pages meet. A rule that moved every later
	// boundary would rewrite ten leaves an insert here.
	t.Logf("%d inserts rewrote %d leaves, at most %d in one, of %d", inserts, total, worst, len(before[0]))
	if total > inserts*3 {
		t.Fatalf("%d inserts rewrote %d leaves, at most %d in one, of %d", inserts, total, worst, len(before[0]))
	}
}

// TestFormatIsPinned pins the stored format: the size constants the chunker
// and the value rule use, and the root of a fixed set of entries. A change
// to the boundary hash, the threshold, the page encoding or a limit
// gives stored trees another shape, so it must be a new KVImplType rather
// than an edit that lets this test's constants drift.
func TestFormatIsPinned(t *testing.T) {
	// Pin the constants of the page rule and the value rule.
	got := []int{PageMinSize, PageTargetSize, PageMaxSize, InlineValueLimit, restartInterval, leafValueBudget, spillFloor, childValueBudget, pageForceNominal, int(boundaryThreshold), MaxValueSize, boundaryValueSize}
	want := []int{512, 2048, 8192, 1024, 16, 48, 46, 36, 7168, 357913941, 512, 128}
	if !slices.Equal(got, want) {
		t.Fatalf("format constants are %v, want %v", got, want)
	}

	// Pin the root of entries with values of every kind.
	ctx := t.Context()
	keys := graphKeys(5000, 1)
	tt := newTestTree(t)
	tt.update(func(tx *Tx) {
		for i, key := range keys {
			if err := tx.Set(ctx, key, testValue([]int{0, 0, 30, 90, 700, 1024, 1500}[i%7], uint64(i))); err != nil {
				t.Fatal(err)
			}
		}
	})
	tx := tt.read()
	defer tx.Discard()
	if got, want := tx.root.GetPageRef().MarshalString(), "2W1M3RQW8CnwmE4rNDA9bDmMawQq6JgDuUgobCvRaQsQ82KcDnXv"; got != want || tx.root.GetHeight() != 3 {
		t.Fatalf("root is %s at height %d, want %s at height 3", got, tx.root.GetHeight(), want)
	}
}

// TestSingleKeyUpdateWritesOnePagePerLevel advances a one-key update across
// a tree of 16,384 keys, and requires each commit to write one page per
// level and the block that holds the Root, and nothing else.
func TestSingleKeyUpdateWritesOnePagePerLevel(t *testing.T) {
	// Build the tree.
	ctx := t.Context()
	keys := graphKeys(16384, 6)
	tt := newTestTree(t)
	tt.setObjects(keys)
	slices.SortFunc(keys, bytes.Compare)
	height := len(tt.levels())

	for i := range 128 {
		// Replace one value, advancing through the keys.
		key := keys[i*len(keys)/128]
		before := tt.levels()
		tt.store.reset()
		tt.update(func(tx *Tx) {
			if err := tx.Set(ctx, key, testValue(64, uint64(i))); err != nil {
				t.Fatal(err)
			}
		})

		// The commit reads and writes one page per level.
		if puts := tt.store.puts.Load(); puts > int64(height)+1 {
			t.Fatalf("update %d wrote %d blocks to a tree of height %d", i, puts, height)
		}
		if gets := tt.store.gets.Load(); gets > int64(height)+1 {
			t.Fatalf("update %d read %d blocks from a tree of height %d", i, gets, height)
		}
		for level, n := range changedPages(before, tt.levels()) {
			if n > 1 {
				t.Fatalf("update %d rewrote %d pages on level %d", i, n, level)
			}
		}
	}
}

// TestWarmReadsWhatFlushRewrites warms scattered writes and requires the warm
// pass to store nothing, to leave the tree as it was, and to read every page
// that the same writes then replace.
func TestWarmReadsWhatFlushRewrites(t *testing.T) {
	// Build the tree.
	ctx := t.Context()
	keys := graphKeys(16384, 6)
	tt := newTestTree(t)
	tt.setObjects(keys)
	slices.SortFunc(keys, bytes.Compare)
	pages := make(map[string]bool)
	for _, level := range tt.levels() {
		for _, page := range level {
			pages[page.id] = true
		}
	}

	// Warm new values, a removal and new keys, then discard them.
	write := func(tx *Tx) {
		for i := range 20 {
			if err := tx.Set(ctx, keys[i*700], testValue(64, uint64(i))); err != nil {
				t.Fatal(err)
			}
		}
		if err := tx.Delete(ctx, keys[9001]); err != nil {
			t.Fatal(err)
		}
		if err := tx.Set(ctx, []byte("zzz"), testValue(64, 1)); err != nil {
			t.Fatal(err)
		}
	}
	ref := tt.ref
	tt.store.reset()
	tt.store.read = make(map[string]bool)
	btx, cursor := block.NewTransaction(tt.store, nil, ref, nil)
	tx, err := NewTx(ctx, cursor, btx, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	write(tx)
	if err := tx.Warm(ctx); err != nil {
		t.Fatal(err)
	}
	if tx.Buffered() != 22 || !tx.root.GetPageRef().EqualsRef(tt.read().root.GetPageRef()) {
		t.Fatalf("warming left %d writes and moved the root", tx.Buffered())
	}
	tx.Discard()
	if puts := tt.store.puts.Load(); puts != 0 {
		t.Fatalf("warming stored %d blocks", puts)
	}

	// Commit the same writes: each page they replace was read.
	warmed := tt.store.read
	tt.store.read = nil
	tt.update(write)
	for _, level := range tt.levels() {
		for _, page := range level {
			delete(pages, page.id)
		}
	}
	if len(pages) < 20 {
		t.Fatalf("the writes replaced %d pages, want at least 20", len(pages))
	}
	for page := range pages {
		if !warmed[page] {
			t.Errorf("the writes replaced page %s, which warming did not read", page)
		}
	}
}

// TestWriteOrdersGiveOneRoot checks that the tree is a function of its
// entries: random order, reverse order, a commit per key, one write batch and
// a bulk load give the same Root block, bit for bit.
func TestWriteOrdersGiveOneRoot(t *testing.T) {
	// Give the keys values of every kind: empty, inline, spilled and Blob.
	keys := graphKeys(4000, 9)
	slices.SortFunc(keys, bytes.Compare)
	values := make(map[string][]byte, len(keys))
	for i, key := range keys {
		values[string(key)] = testValue([]int{0, 0, 30, 90, 700, 1024, 1500}[i%7], uint64(i))
	}
	for _, size := range []int{0, 110, 400} {
		t.Run(strconv.Itoa(size), func(t *testing.T) { testWriteOrders(t, size, keys, values) })
	}
}

// testWriteOrders writes values, whose sorted keys are keys, along every write
// path into trees cut for values of valueSize bytes.
func testWriteOrders(t *testing.T, valueSize int, keys [][]byte, values map[string][]byte) {
	// Start each path from an empty tree of the size.
	ctx := t.Context()
	newTestTree := func(t *testing.T) *testTree { return newSizedTestTree(t, valueSize) }
	setAll := func(tx *Tx, order [][]byte) {
		for _, key := range order {
			if err := tx.Set(ctx, key, values[string(key)]); err != nil {
				t.Fatal(err)
			}
		}
	}

	// Write the entries in a random order in one commit.
	shuffled := slices.Clone(keys)
	rand.New(rand.NewPCG(1, 2)).Shuffle(len(shuffled), func(i, j int) { shuffled[i], shuffled[j] = shuffled[j], shuffled[i] })
	random := newTestTree(t)
	random.update(func(tx *Tx) { setAll(tx, shuffled) })

	// Write them in reverse order in one commit.
	reversed := slices.Clone(keys)
	slices.Reverse(reversed)
	reverse := newTestTree(t)
	reverse.update(func(tx *Tx) { setAll(tx, reversed) })

	// Write them one commit per key, in the random order.
	single := newTestTree(t)
	for _, key := range shuffled {
		single.update(func(tx *Tx) { setAll(tx, [][]byte{key}) })
	}

	// Write them as one batch, with stale entries the last write overrides.
	batch := newTestTree(t)
	entries := make([]kvtx.WriteBatchEntry, 0, 2*len(keys))
	for i, key := range shuffled {
		entries = append(entries, kvtx.WriteBatchEntry{Key: key, Value: []byte("stale"), Delete: i%2 == 0})
	}
	for _, key := range shuffled {
		entries = append(entries, kvtx.WriteBatchEntry{Key: key, Value: values[string(key)]})
	}
	batch.update(func(tx *Tx) {
		if err := tx.ApplyWriteBatch(ctx, entries); err != nil {
			t.Fatal(err)
		}
	})

	// Load them in bulk over a tree that held other keys.
	bulk := newTestTree(t)
	bulk.set(graphKeys(500, 77), []byte("replaced"))
	bulk.update(func(tx *Tx) {
		err := tx.ReplaceAll(ctx, func(yield func([]byte, []byte) bool) {
			for _, key := range keys {
				if !yield(key, values[string(key)]) {
					return
				}
			}
		})
		if err != nil {
			t.Fatal(err)
		}
	})

	// Every path stored the same Root block.
	for name, tt := range map[string]*testTree{"reverse": reverse, "single": single, "batch": batch, "bulk": bulk} {
		if !tt.ref.EqualVT(random.ref) {
			t.Fatalf("%s order stored root %v, random order %v", name, tt.ref, random.ref)
		}
	}
	tx := random.read()
	defer tx.Discard()
	checkModel(t, tx, values)

	// Emptying the tree keeps the size its next pages are cut for.
	random.update(func(tx *Tx) {
		for _, key := range keys {
			if err := tx.Delete(ctx, key); err != nil {
				t.Fatal(err)
			}
		}
	})
	empty := random.read()
	defer empty.Discard()
	if !empty.root.EqualVT(NewSizedRoot(valueSize)) {
		t.Fatalf("emptied tree has root %v", empty.root)
	}
}

// TestSizedTreeKeepsValuesInline loads rows under dense numeric keys, which cost
// so few bytes that an unsized tree gathers more rows than a page can hold. A tree
// told the row size stores every row in its leaf, in pages near the target.
func TestSizedTreeKeepsValuesInline(t *testing.T) {
	for _, size := range []int{60, 110, 250, 450} {
		// Load the rows in one commit.
		tt := newSizedTestTree(t, size)
		tt.store.reset()
		tt.update(func(tx *Tx) {
			err := tx.ReplaceAll(t.Context(), func(yield func([]byte, []byte) bool) {
				for i := range 20000 {
					if !yield(binary.BigEndian.AppendUint64(nil, uint64(i)), testValue(size, uint64(i))) { //nolint:gosec // i is not negative
						return
					}
				}
			})
			if err != nil {
				t.Fatal(err)
			}
		})

		// Count the pages and the bytes of the leaves.
		pages, leafBytes := 0, 0
		levels := tt.levels()
		for _, level := range levels {
			pages += len(level)
		}
		for _, leaf := range levels[0] {
			leafBytes += leaf.size
		}

		// Require a store of the pages and the Root alone, and a mean leaf that
		// keeps both a commit of one row and a scan cheap.
		mean := leafBytes / len(levels[0])
		spilled := int(tt.store.puts.Load()) - pages - 1
		t.Logf("values of %d bytes: %d leaves of %d bytes on average, %d spilled", size, len(levels[0]), mean, spilled)
		if spilled != 0 || mean < 1024 || mean > 3072 {
			t.Errorf("values of %d bytes: mean leaf is %d bytes with %d values spilled", size, mean, spilled)
		}
	}
}

// TestIteratorSeekMatchesModel seeks random keys under random prefixes in
// both directions, over a stored tree with buffered writes and removals on
// top, and compares each position with a sorted model.
func TestIteratorSeekMatchesModel(t *testing.T) {
	// Store a tree, then buffer writes and removals over it.
	ctx := t.Context()
	rng := rand.New(rand.NewPCG(8, 8))
	pool := graphKeys(3000, 12)
	tt := newTestTree(t)
	model := make(map[string][]byte)
	for _, key := range pool[:2000] {
		model[string(key)] = nil
	}
	tt.set(pool[:2000], nil)
	tt.update(func(tx *Tx) {
		for _, key := range pool[1500:] {
			if err := tx.Set(ctx, key, []byte("new")); err != nil {
				t.Fatal(err)
			}
			model[string(key)] = []byte("new")
		}
		for _, key := range pool[:700] {
			if err := tx.Delete(ctx, key); err != nil {
				t.Fatal(err)
			}
			delete(model, string(key))
		}

		for range 3000 {
			// Pick a prefix of a pool key and a seek key near another.
			prefix := pool[rng.IntN(len(pool))]
			prefix = prefix[:rng.IntN(min(len(prefix), 30))]
			seek := bytes.Clone(pool[rng.IntN(len(pool))])
			seek = seek[:len(seek)-rng.IntN(3)]
			if rng.IntN(4) == 0 {
				seek = append(bytes.Clone(prefix), seek[:rng.IntN(len(seek))]...)
			}
			reverse := rng.IntN(2) == 0

			// Find the position in the model.
			var matching []string
			for key := range model {
				if bytes.HasPrefix([]byte(key), prefix) {
					matching = append(matching, key)
				}
			}
			slices.Sort(matching)
			at, found := slices.BinarySearch(matching, string(seek))
			step := 1
			if reverse {
				step = -1
				if !found {
					at--
				}
			}

			// Seek and take a few steps, comparing each position.
			it := tx.BlockIterate(ctx, prefix, true, reverse)
			if err := it.Seek(seek); err != nil {
				t.Fatal(err)
			}
			for range 4 {
				inRange := at >= 0 && at < len(matching)
				if it.Valid() != inRange {
					t.Fatalf("prefix %q seek %q reverse=%v: valid=%v, want %v", prefix, seek, reverse, it.Valid(), inRange)
				}
				if !inRange {
					break
				}
				if string(it.Key()) != matching[at] {
					t.Fatalf("prefix %q seek %q reverse=%v: at %q, want %q", prefix, seek, reverse, it.Key(), matching[at])
				}
				value, err := it.Value()
				if err != nil || !bytes.Equal(value, model[matching[at]]) {
					t.Fatalf("value of %q: %q, %v", matching[at], value, err)
				}
				it.Next()
				at += step
			}
			it.Close()
		}
	})
}

// TestPageSearchMatchesKeys builds pages of random sorted keys, and checks
// that a page decodes to the keys it was built from and finds each of them
// and each gap between them without allocating.
func TestPageSearchMatchesKeys(t *testing.T) {
	rng := rand.New(rand.NewPCG(21, 22))
	for round := range 200 {
		// Build a page of sorted keys with shared prefixes.
		keys := graphKeys(1+rng.IntN(120), uint64(round))
		for i := range keys {
			keys[i] = keys[i][:1+rng.IntN(len(keys[i]))]
		}
		slices.SortFunc(keys, bytes.Compare)
		keys = slices.CompactFunc(keys, bytes.Equal)
		w := newPageWriter(0, 0, len(keys))
		for i, key := range keys {
			w.add(key, kindInline, []byte(fmt.Sprint(i)))
		}

		// Decode the page from its bytes.
		data, err := w.finish().MarshalVT()
		if err != nil {
			t.Fatal(err)
		}
		page := &Page{}
		if err := page.UnmarshalVT(data); err != nil {
			t.Fatal(err)
		}
		if page.Len() != len(keys) {
			t.Fatalf("page holds %d entries, want %d", page.Len(), len(keys))
		}

		// Find every key, and the gap before and after it.
		for i, key := range keys {
			if !bytes.Equal(page.Key(i), key) || string(page.payload(i)) != fmt.Sprint(i) {
				t.Fatalf("entry %d decodes to %q", i, page.Key(i))
			}
			if at, found := page.search(key); at != i || !found {
				t.Fatalf("search of key %d returned %d, %v", i, at, found)
			}
			after := append(bytes.Clone(key), 0)
			if at, found := page.search(after); at != i+1 || found && !bytes.Equal(keys[min(i+1, len(keys)-1)], after) {
				t.Fatalf("search after key %d returned %d, %v", i, at, found)
			}
		}
		probe := keys[len(keys)/2]
		if allocs := testing.AllocsPerRun(20, func() { page.search(probe) }); allocs != 0 {
			t.Fatalf("search allocates %v times", allocs)
		}

		// A page cut short or with a damaged byte never decodes to a
		// different valid page of the same bytes, and never panics.
		for range 20 {
			damaged := bytes.Clone(data)
			if rng.IntN(2) == 0 {
				damaged = damaged[:rng.IntN(len(damaged))]
			} else {
				damaged[rng.IntN(len(damaged))] ^= byte(1 + rng.IntN(255))
			}
			next := &Page{}
			if err := next.UnmarshalVT(damaged); err != nil {
				continue
			}
			again, err := next.MarshalVT()
			if err != nil || !bytes.Equal(again, damaged) {
				t.Fatalf("damaged page decoded and encodes differently: %v", err)
			}
		}
	}
}
