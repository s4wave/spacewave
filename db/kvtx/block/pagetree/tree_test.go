package kvtx_block_pagetree

import (
	"bytes"
	"context"
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/s4wave/spacewave/db/block"
	block_mock "github.com/s4wave/spacewave/db/block/mock"
	world_parent "github.com/s4wave/spacewave/db/world/parent"
)

// testStore counts the blocks a tree reads from and writes to a mock store.
type testStore struct {
	block.StoreOps
	gets, puts, putBytes atomic.Int64

	// mtx guards refs.
	mtx sync.Mutex
	// refs holds the outgoing references each block was written with, by
	// the block's reference.
	refs map[string][]*block.BlockRef
	// read holds the digests of the blocks read, when it is not nil.
	read map[string]bool
}

// newTestStore returns a counting store over an empty mock store.
func newTestStore() *testStore {
	return &testStore{StoreOps: block_mock.NewMockStore(0), refs: make(map[string][]*block.BlockRef)}
}

// BeginReadOperation keeps reads on the counting store.
func (s *testStore) BeginReadOperation(context.Context) (block.StoreOps, func(), error) {
	return s, func() {}, nil
}

// GetBlock counts a block read.
func (s *testStore) GetBlock(ctx context.Context, ref *block.BlockRef) ([]byte, bool, error) {
	s.gets.Add(1)
	if s.read != nil {
		s.mtx.Lock()
		s.read[string(ref.GetHash().GetHash())] = true
		s.mtx.Unlock()
	}
	return s.StoreOps.GetBlock(ctx, ref)
}

// GetStoredBlock reads through GetBlock, so the read is counted.
func (s *testStore) GetStoredBlock(ctx context.Context, ref *block.BlockRef) (*block.StoredBlock, error) {
	return block.GetBlockWithoutRefs(ctx, s, ref)
}

// record keeps the outgoing references a block was written with.
func (s *testStore) record(ref *block.BlockRef, refs []*block.BlockRef) {
	s.mtx.Lock()
	defer s.mtx.Unlock()
	s.refs[ref.MarshalString()] = refs
}

// PutBlock counts a block write and records its references.
func (s *testStore) PutBlock(ctx context.Context, data []byte, opts *block.PutOpts) (*block.BlockRef, bool, error) {
	// Count the write.
	s.puts.Add(1)
	s.putBytes.Add(int64(len(data)))

	// Store the block and record what it references.
	ref, existed, err := s.StoreOps.PutBlock(ctx, data, opts)
	if err == nil {
		s.record(ref, opts.GetRefs())
	}
	return ref, existed, err
}

// PutBlockBatch counts each block of a batch write.
func (s *testStore) PutBlockBatch(ctx context.Context, entries []*block.PutBatchEntry) ([]bool, error) {
	for _, entry := range entries {
		if !entry.Tombstone {
			s.puts.Add(1)
			s.putBytes.Add(int64(len(entry.Data)))
			s.record(entry.Ref, entry.Refs)
		}
	}
	return s.StoreOps.PutBlockBatch(ctx, entries)
}

// reset zeroes the counters.
func (s *testStore) reset() {
	s.gets.Store(0)
	s.puts.Store(0)
	s.putBytes.Store(0)
}

// testTree is a stored page tree that each update advances.
type testTree struct {
	tb    testing.TB
	store *testStore
	// ref is the block of the tree's Root, or nil before the first update.
	ref *block.BlockRef
}

// newTestTree returns an empty tree in its own store.
func newTestTree(tb testing.TB) *testTree {
	return &testTree{tb: tb, store: newTestStore()}
}

// newSizedTestTree returns an empty tree cut for values of valueSize bytes.
func newSizedTestTree(tb testing.TB, valueSize int) *testTree {
	tb.Helper()
	tt := newTestTree(tb)
	btx, cursor := block.NewTransaction(tt.store, nil, nil, nil)
	cursor.SetBlock(NewSizedRoot(valueSize), true)
	ref, _, err := btx.Write(context.Background(), true)
	if err != nil {
		tb.Fatal(err)
	}
	tt.ref = ref
	return tt
}

// update runs fn in a write transaction and commits it.
func (tt *testTree) update(fn func(tx *Tx)) {
	// Open a write transaction on the stored Root.
	tt.tb.Helper()
	ctx := context.Background()
	btx, cursor := block.NewTransaction(tt.store, nil, tt.ref, nil)
	tx, err := NewTx(ctx, cursor, nil, true, nil)
	if err != nil {
		tt.tb.Fatal(err)
	}
	defer tx.Discard()

	// Apply the writes and store the new Root.
	fn(tx)
	if err := tx.Commit(ctx); err != nil {
		tt.tb.Fatal(err)
	}
	ref, _, err := btx.Write(ctx, true)
	if err != nil {
		tt.tb.Fatal(err)
	}
	tt.ref = ref
}

// read opens a read transaction on the stored Root.
func (tt *testTree) read() *Tx {
	tt.tb.Helper()
	_, cursor := block.NewTransaction(tt.store, nil, tt.ref, nil)
	tx, err := NewTx(context.Background(), cursor, nil, false, nil)
	if err != nil {
		tt.tb.Fatal(err)
	}
	return tx
}

// write opens a write transaction on the stored Root.
func (tt *testTree) write() *Tx {
	tt.tb.Helper()
	_, cursor := block.NewTransaction(tt.store, nil, tt.ref, nil)
	tx, err := NewTx(context.Background(), cursor, nil, true, nil)
	if err != nil {
		tt.tb.Fatal(err)
	}
	return tx
}

// set stores value at each key in one transaction.
func (tt *testTree) set(keys [][]byte, value []byte) {
	tt.tb.Helper()
	tt.update(func(tx *Tx) {
		for _, key := range keys {
			if err := tx.Set(context.Background(), key, value); err != nil {
				tt.tb.Fatal(err)
			}
		}
	})
}

// testPage describes one stored page.
type testPage struct {
	// id is the digest of the page's reference.
	id string
	// size is the page's encoded size, and count its number of entries.
	size, count int
}

// levels returns the tree's pages by level, leaves first, each in key order.
func (tt *testTree) levels() [][]testPage {
	// Start at the top page of a tree that has one.
	tt.tb.Helper()
	ctx := context.Background()
	tx := tt.read()
	defer tx.Discard()
	if tx.reader == nil {
		return nil
	}

	// Walk the tree from the top page down, one level at a time.
	levels := make([][]testPage, tx.root.GetHeight())
	type located struct {
		reader block.ReadCursor
		id     string
	}
	row := []located{{reader: *tx.reader, id: string(tx.root.GetPageRef().GetHash().GetHash())}}
	for level := len(levels) - 1; level >= 0; level-- {
		var next []located
		for _, loc := range row {
			page, err := loadPage(ctx, loc.reader)
			if err != nil {
				tt.tb.Fatal(err)
			}
			if page.Level() != level {
				tt.tb.Fatalf("page at level %d records level %d", level, page.Level())
			}
			levels[level] = append(levels[level], testPage{id: loc.id, size: page.EncodedSize(), count: page.Len()})
			for i := 0; level != 0 && i < page.Len(); i++ {
				next = append(next, located{reader: childReader(loc.reader, page, i), id: string(page.ChildID(i))})
			}
		}
		row = next
	}
	return levels
}

// changedPages returns the number of pages of each level of after that
// before lacks.
func changedPages(before, after [][]testPage) []int {
	changed := make([]int, len(after))
	for level := range after {
		old := make(map[string]struct{})
		if level < len(before) {
			for _, page := range before[level] {
				old[page.id] = struct{}{}
			}
		}
		for _, page := range after[level] {
			if _, ok := old[page.id]; !ok {
				changed[level]++
			}
		}
	}
	return changed
}

// boundaries returns where the pages of a level end: for each page, the
// number of the level's entries up to its last one.
func boundaries(pages []testPage) []int {
	ends := make([]int, len(pages))
	total := 0
	for i, page := range pages {
		total += page.count
		ends[i] = total
	}
	return ends
}

// graphKeys returns n keys shaped like the World's graph quads and objects:
// long shared prefixes, a few predicates per subject, and ULID-like ids.
func graphKeys(n int, seed uint64) [][]byte {
	rng := rand.New(rand.NewPCG(seed, 0x5eed))
	seen := make(map[string]struct{}, n)
	keys := make([][]byte, 0, n)
	predicates := []string{world_parent.ParentPred.String(), "<type>", "<owner>", "<member-of>", "<depends-on>", "<session>"}
	for len(keys) < n {
		subject := fmt.Sprintf("objects/%016x%010x", rng.Uint64(), rng.Uint64()&0xffffffffff)
		var key string
		switch rng.IntN(4) {
		case 0:
			key = "o/" + subject
		case 1:
			key = fmt.Sprintf("g/spo/%s/%s/types/%s", subject, predicates[rng.IntN(len(predicates))], predicates[rng.IntN(len(predicates))])
		case 2:
			key = fmt.Sprintf("g/pos/%s/objects/%016x/%s", predicates[rng.IntN(len(predicates))], rng.Uint64(), subject)
		default:
			key = fmt.Sprintf("g/osp/objects/%016x/%s/%s", rng.Uint64(), subject, predicates[rng.IntN(len(predicates))])
		}
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		keys = append(keys, []byte(key))
	}
	return keys
}

// testValue returns a value of n bytes that differs by seed.
func testValue(n int, seed uint64) []byte {
	value := make([]byte, n)
	rng := rand.New(rand.NewPCG(seed, uint64(n)))
	for i := range value {
		value[i] = byte(rng.Uint32())
	}
	return value
}

// bulkRoot returns the Root a bulk load of model builds in a fresh store.
func bulkRoot(tb testing.TB, model map[string][]byte) *Root {
	tb.Helper()
	return sizedBulkRoot(tb, model, 0)
}

// sizedBulkRoot returns the Root a bulk load of model builds in a fresh store,
// in a tree cut for values of valueSize bytes.
func sizedBulkRoot(tb testing.TB, model map[string][]byte, valueSize int) *Root {
	// Load the sorted model into an empty tree.
	tb.Helper()
	ctx := context.Background()
	tt := newSizedTestTree(tb, valueSize)
	keys := slices.Sorted(maps.Keys(model))
	tt.update(func(tx *Tx) {
		err := tx.ReplaceAll(ctx, func(yield func([]byte, []byte) bool) {
			for _, key := range keys {
				if !yield([]byte(key), model[key]) {
					return
				}
			}
		})
		if err != nil {
			tb.Fatal(err)
		}
	})
	tx := tt.read()
	defer tx.Discard()
	return tx.root
}

// checkModel requires tx to hold exactly model, by Get, by Size and by
// iterating in both directions.
func checkModel(tb testing.TB, tx *Tx, model map[string][]byte) {
	// Compare the key count.
	tb.Helper()
	ctx := context.Background()
	size, err := tx.Size(ctx)
	if err != nil {
		tb.Fatal(err)
	}
	if size != uint64(len(model)) {
		tb.Fatalf("size %d, want %d", size, len(model))
	}

	// Compare a forward and a reverse iteration with the sorted model.
	keys := slices.Sorted(maps.Keys(model))
	for _, reverse := range []bool{false, true} {
		it := tx.BlockIterate(ctx, nil, true, reverse)
		want := slices.Clone(keys)
		if reverse {
			slices.Reverse(want)
		}
		for i, key := range want {
			if !it.Next() {
				tb.Fatalf("reverse=%v: iterator ended at %d of %d: %v", reverse, i, len(want), it.Err())
			}
			if string(it.Key()) != key {
				tb.Fatalf("reverse=%v: key %d is %q, want %q", reverse, i, it.Key(), key)
			}
			value, err := it.Value()
			if err != nil {
				tb.Fatal(err)
			}
			if !bytes.Equal(value, model[key]) {
				tb.Fatalf("reverse=%v: value of %q differs", reverse, key)
			}
		}
		if it.Next() {
			tb.Fatalf("reverse=%v: iterator passed the last key", reverse)
		}
		it.Close()
	}

	// Compare point reads, including a key the model lacks.
	for i, key := range keys {
		if i%7 != 0 {
			continue
		}
		value, found, err := tx.Get(ctx, []byte(key))
		if err != nil || !found || !bytes.Equal(value, model[key]) {
			tb.Fatalf("get %q: found=%v err=%v", key, found, err)
		}
	}
	if _, found, err := tx.Get(ctx, []byte("zzz/absent")); err != nil || found {
		tb.Fatalf("get of an absent key: found=%v err=%v", found, err)
	}
}

// TestTailEditsMatchBulkLoad grows and shrinks a tree at its end, where a
// short last page joins the page before it, and requires the bulk load's
// Root after each commit.
func TestTailEditsMatchBulkLoad(t *testing.T) {
	// Keep the keys in order, so the model's end is the tree's end.
	ctx := t.Context()
	rng := rand.New(rand.NewPCG(3, 5))
	tt := newTestTree(t)
	model := make(map[string][]byte)
	var keys []string
	next := 0

	for round := range 400 {
		tt.update(func(tx *Tx) {
			// Append a few keys, or many on some rounds.
			grow := rng.IntN(12)
			if rng.IntN(8) == 0 {
				grow = rng.IntN(700)
			}
			for range grow {
				key := fmt.Sprintf("log/%s/%08d", []string{"a", "bb"}[next/1500%2], next)
				next++
				value := testValue([]int{0, 30, 200}[rng.IntN(3)], uint64(next))
				if err := tx.Set(ctx, []byte(key), value); err != nil {
					t.Fatal(err)
				}
				keys, model[key] = append(keys, key), value
			}

			// Remove keys from the end, or near it, on other rounds.
			slices.Sort(keys)
			shrink := []int{0, 0, 1, 5, 60, 500}[rng.IntN(6)]
			for range min(shrink, len(keys)) {
				i := len(keys) - 1 - rng.IntN(min(len(keys), 1+rng.IntN(90)))
				if err := tx.Delete(ctx, []byte(keys[i])); err != nil {
					t.Fatal(err)
				}
				delete(model, keys[i])
				keys = slices.Delete(keys, i, i+1)
			}
		})

		// The committed tree has the bulk load's Root.
		tx := tt.read()
		if want := bulkRoot(t, model); !tx.root.EqualVT(want) {
			t.Fatalf("round %d: root %v differs from the bulk load's %v", round, tx.root, want)
		}
		if round%50 == 0 {
			checkModel(t, tx, model)
		}
		tx.Discard()
	}
}

// TestShortLastPageJoinsAfterNeighbourShrinks covers a last page too short
// to stand alone that could not join a full page before it: once that page
// loses a key the two fit, and the commit must join them as a bulk load does.
func TestShortLastPageJoinsAfterNeighbourShrinks(t *testing.T) {
	ctx := t.Context()
	var stranded, joined int
	for seed := range uint64(400) {
		// Fill pages with long keys up to the forced size, then end the
		// level with a few short keys.
		tt := newTestTree(t)
		model := make(map[string][]byte)
		var long []string
		for i := range 8 * (1 + int(seed%3)) {
			key := fmt.Sprintf("a/%02d/%x", i, testValue(464+int(seed%4), seed*100+uint64(i)))
			long, model[key] = append(long, key), nil
		}
		for i := range 6 + int(seed%4) {
			model[fmt.Sprintf("b/%02d", i)] = nil
		}
		tt.set(slices.Collect(func(yield func([]byte) bool) {
			for key := range model {
				if !yield([]byte(key)) {
					return
				}
			}
		}), nil)

		// Keep the trees whose short last page stands alone.
		leaves := tt.levels()[0]
		if len(leaves) < 2 || leaves[len(leaves)-1].size >= PageMinSize {
			continue
		}
		stranded++

		// Remove the first key of the page before the last, which no run
		// that reads the last page would otherwise reach.
		first := long[len(long)-leaves[len(leaves)-2].count]
		delete(model, first)
		tt.update(func(tx *Tx) {
			if err := tx.Delete(ctx, []byte(first)); err != nil {
				t.Fatal(err)
			}
		})
		tx := tt.read()
		if want := bulkRoot(t, model); !tx.root.EqualVT(want) {
			t.Fatalf("seed %d: root differs from the bulk load's", seed)
		}
		tx.Discard()
		if after := tt.levels()[0]; len(after) < len(leaves) {
			joined++
		}
	}

	// The seeds must reach the case, or the test checks nothing.
	if stranded == 0 || joined == 0 {
		t.Fatalf("stranded %d short last pages and joined %d", stranded, joined)
	}
	t.Logf("stranded %d short last pages and joined %d", stranded, joined)
}

// TestRandomEditsMatchBulkLoad applies rounds of random sets and deletes of
// every value size, and requires after each commit the Root a bulk load of
// the same entries builds: the tree is a function of its entries.
func TestRandomEditsMatchBulkLoad(t *testing.T) {
	// Draw keys from a fixed pool, so rounds revisit and remove keys.
	ctx := t.Context()
	pool := graphKeys(6000, 1)
	sizes := []int{0, 0, 8, 40, 46, 47, 120, 500, 1024, 1025, 3000}
	rng := rand.New(rand.NewPCG(7, 11))
	tt := newTestTree(t)
	model := make(map[string][]byte)

	for round := range 60 {
		// Vary the round from one key to a large share of the pool, and
		// lean some rounds toward removals so the tree also shrinks.
		count := []int{1, 3, 40, 400, 2500}[rng.IntN(5)]
		deletes := []int{0, 2, 5, 9}[rng.IntN(4)]
		tt.update(func(tx *Tx) {
			for range count {
				key := pool[rng.IntN(len(pool))]
				if rng.IntN(10) < deletes {
					if err := tx.Delete(ctx, key); err != nil {
						t.Fatal(err)
					}
					delete(model, string(key))
					continue
				}
				value := testValue(sizes[rng.IntN(len(sizes))], rng.Uint64())
				if err := tx.Set(ctx, key, value); err != nil {
					t.Fatal(err)
				}
				model[string(key)] = value
			}

			// The transaction reads its own buffered writes.
			if round%6 == 0 {
				checkModel(t, tx, model)
			}
		})

		// The committed tree holds the model and has the bulk load's Root.
		tx := tt.read()
		if round%6 == 0 || round == 59 {
			checkModel(t, tx, model)
		}
		if want := bulkRoot(t, model); !tx.root.EqualVT(want) {
			t.Fatalf("round %d: root %v differs from the bulk load's %v", round, tx.root, want)
		}
		tx.Discard()
	}
}

// TestGrowthKeepsAnUnchangedTopPage grows trees from one page at their end and
// at their start, by batches and row sizes that leave the old top page as it
// was beside the new pages. The tree must keep that page: each commit has to
// hold every key and have the bulk load's Root.
func TestGrowthKeepsAnUnchangedTopPage(t *testing.T) {
	const commits = 40
	for _, valueSize := range []int{0, 100, MaxValueSize} {
		for _, batch := range []int{1, 2, 5, 12, 40, 700} {
			for _, down := range []bool{false, true} {
				t.Run(fmt.Sprintf("value=%d/batch=%d/down=%v", valueSize, batch, down), func(t *testing.T) {
					// Commit batches of consecutive keys in one direction.
					tt := newSizedTestTree(t, valueSize)
					model := make(map[string][]byte)
					for commit := range commits {
						var keys [][]byte
						for i := range batch {
							n := commit*batch + i
							if down {
								n = commits*batch - n
							}
							keys = append(keys, fmt.Appendf(nil, "object/%08d", n))
							model[string(keys[i])] = []byte("v")
						}
						tt.set(keys, []byte("v"))

						// Compare the tree with a load of the same keys.
						tx := tt.read()
						if size := tx.root.GetSize(); size != uint64(len(model)) {
							t.Fatalf("commit %d: size %d, want %d", commit, size, len(model))
						}
						if want := sizedBulkRoot(t, model, valueSize); !tx.root.EqualVT(want) {
							t.Fatalf("commit %d: root %v differs from the bulk load's %v", commit, tx.root, want)
						}
						tx.Discard()
					}

					// Read every key back.
					tx := tt.read()
					defer tx.Discard()
					checkModel(t, tx, model)
				})
			}
		}
	}
}
