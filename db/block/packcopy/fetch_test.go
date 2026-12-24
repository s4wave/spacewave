package packcopy

import (
	"context"
	"fmt"
	"io"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/block/packcopy/measurecache"
	block_store_s3 "github.com/s4wave/spacewave/db/block/store/s3"
	"github.com/s4wave/spacewave/db/block/store/s3/s3test"
	"github.com/s4wave/spacewave/db/kvtx"
	store_kvtx_inmem "github.com/s4wave/spacewave/db/store/kvtx/inmem"
	"github.com/sirupsen/logrus"
)

// SaveType saves the type's name.
func (lineTyper) SaveType(typ any) ([]byte, error) { return []byte(typ.(string)), nil }

// LoadType reads a saved name.
func (lineTyper) LoadType(data []byte) (any, bool, error) { return string(data), true, nil }

// rangeCounter counts range reads, and fails those after the first limit when
// limit is set.
type rangeCounter struct {
	block_store_s3.ObjectStore
	// reads counts the range reads.
	reads atomic.Int64
	// limit is the reads allowed, zero for no limit.
	limit int64
	// err is what a refused read returns.
	err error
}

// GetObject counts as a read too, so none goes uncounted.
func (c *rangeCounter) GetObject(ctx context.Context, bucket, key string) (io.ReadCloser, error) {
	c.reads.Add(1)
	return c.ObjectStore.GetObject(ctx, bucket, key)
}

// GetObjectRange counts and forwards the read, or refuses it.
func (c *rangeCounter) GetObjectRange(ctx context.Context, bucket, key string, off int64, length int) ([]byte, error) {
	if n := c.reads.Add(1); c.limit != 0 && n > c.limit {
		return nil, c.err
	}
	return c.ObjectStore.GetObjectRange(ctx, bucket, key, off, length)
}

// fetchFixture holds a tree packed out of its walk order, and what a fetch of
// it keeps between runs.
type fetchFixture struct {
	// root is the tree's root and blocks counts its blocks.
	root   *typedBlock
	blocks int
	// client reaches the bucket and index is its pack index.
	client *block_store_s3.Client
	index  kvtx.Store
	// queue and proofs outlive a run.
	queue, proofs kvtx.Store
	// cachePath is the measure cache's file.
	cachePath string
}

// newFetchFixture packs a root of width nodes with width leaves each. Pack i
// holds leaf i of every node, so the leaves of one node are spread over every
// pack and only a read of many nodes finds neighbors. The packs list no refs.
func newFetchFixture(t *testing.T, width int) *fetchFixture {
	t.Helper()

	// Build the tree, one leaf column a pack.
	columns := make([][]*block.PutBatchEntry, width)
	var tops []*block.PutBatchEntry
	add := func(to *[]*block.PutBatchEntry, b *typedBlock) {
		*to = append(*to, &block.PutBatchEntry{Ref: b.ref, Data: b.data})
	}
	var nodes []any
	for i := range width {
		var leaves []any
		for j := range width {
			leaf := newTypedBlock(t, fmt.Sprintf("leaf %d %d", i, j))
			add(&columns[j], leaf)
			leaves = append(leaves, "leaf", leaf)
		}
		node := newTypedBlock(t, fmt.Sprintf("node %d", i), leaves...)
		add(&tops, node)
		nodes = append(nodes, "node", node)
	}
	root := newTypedBlock(t, "root", nodes...)
	add(&tops, root)

	// Pack it.
	_, client := s3test.New(t)
	f := &fetchFixture{
		root: root, blocks: 1 + width + width*width, client: client,
		index: store_kvtx_inmem.NewStore(), queue: store_kvtx_inmem.NewStore(), proofs: store_kvtx_inmem.NewStore(),
		cachePath: filepath.Join(t.TempDir(), "measure.db"),
	}
	seed := f.open(client)
	defer seed.Close()
	for _, pack := range append(columns, tops) {
		if _, err := seed.PutBlockBatch(t.Context(), pack); err != nil {
			t.Fatal(err)
		}
	}
	if err := seed.BuildIndex(t.Context(), 2, nil); err != nil {
		t.Fatal(err)
	}
	return f
}

// open opens the source's pack store over objects.
func (f *fetchFixture) open(objects block_store_s3.ObjectStore) *block_store_s3.PackStore {
	return block_store_s3.NewPackStore(logrus.NewEntry(logrus.New()), objects, s3test.BucketName, "src/", &block_store_s3.PackStoreOptions{
		KeepPacks: true, Index: f.index, SoleWriter: true, ExactReads: true, BatchGap: 16 << 10,
	})
}

// run fetches the tree through objects, as a new process does.
func (f *fetchFixture) run(t *testing.T, objects block_store_s3.ObjectStore, set func(*FetchOptions)) (*FetchResult, error) {
	t.Helper()
	cache, err := measurecache.OpenWritable(t.Context(), f.cachePath)
	if err != nil {
		t.Fatal(err)
	}
	defer cache.Close()
	source := f.open(objects)
	defer source.Close()
	opts := &FetchOptions{
		Roots:   []*block.BlockRef{f.root.ref},
		Sources: []Source{cache, NewWriteThroughSource(source, cache)},
		Placer:  source,
		Cache:   cache,
		Queue:   f.queue,
		Proofs:  f.proofs,
		Typer:   lineTyper{root: "node"},
	}
	if set != nil {
		set(opts)
	}
	return Fetch(t.Context(), opts)
}

// TestFetchReadsByPack fetches trees of two sizes and checks that a batch
// reads each pack once however the tree spreads over the packs, and that a
// copy after it reads nothing from the source.
func TestFetchReadsByPack(t *testing.T) {
	for _, width := range []int{8, 32} {
		f := newFetchFixture(t, width)
		objects := &rangeCounter{ObjectStore: f.client}
		result, err := f.run(t, objects, nil)
		if err != nil {
			t.Fatal(err)
		}
		if result.Fetched != uint64(f.blocks) || result.Queued != 0 || len(result.Dropped) != 0 {
			t.Fatalf("width %d: %+v, want %d blocks fetched", width, result, f.blocks)
		}

		// The root and the nodes take one read each, and each column one.
		if got, want := objects.reads.Load(), int64(width+2); got > want {
			t.Fatalf("width %d: %d requests for %d blocks, want at most %d", width, got, f.blocks, want)
		}
		f.checkCopy(t)
	}
}

// checkCopy copies the tree with a source that refuses every request.
func (f *fetchFixture) checkCopy(t *testing.T) {
	t.Helper()
	cache, err := measurecache.Open(t.Context(), f.cachePath)
	if err != nil {
		t.Fatal(err)
	}
	defer cache.Close()
	source := f.open(&rangeCounter{ObjectStore: f.client, limit: -1, err: ErrBudget})
	defer source.Close()
	target := block_store_s3.NewPackStore(logrus.NewEntry(logrus.New()), f.client, s3test.BucketName, "v3/", &block_store_s3.PackStoreOptions{KeepPacks: true, Index: store_kvtx_inmem.NewStore()})
	defer target.Close()
	result, err := Copy(t.Context(), &Options{
		Roots:   []*block.BlockRef{f.root.ref},
		Target:  target,
		Sources: []Source{cache, source},
		Proofs:  f.proofs,
		Holes:   func(*block.BlockRef, string) error { return nil },
		Typer:   lineTyper{root: "node"},
	})
	if err != nil || !result.Complete || result.Written != uint64(f.blocks) {
		t.Fatalf("copy after the fetch: %+v, %v", result, err)
	}
}

// TestFetchResumes stops a fetch at every request in turn and checks that the
// next run goes on from there and reads no block twice.
func TestFetchResumes(t *testing.T) {
	for _, stop := range []error{ErrBudget, ErrSlowDown} {
		f := newFetchFixture(t, 8)
		var fetched uint64
		for run := 0; ; run++ {
			if run > 2*f.blocks {
				t.Fatal("the fetch does not end")
			}
			result, err := f.run(t, &rangeCounter{ObjectStore: f.client, limit: 1, err: stop}, func(o *FetchOptions) {
				o.localBatch, o.remoteBatch = 5, 16
			})
			fetched += result.Fetched
			if err == nil {
				break
			}
			if !errors.Is(err, stop) {
				t.Fatal(err)
			}
		}
		if fetched != uint64(f.blocks) {
			t.Fatalf("fetched %d blocks in all, want %d", fetched, f.blocks)
		}
		f.checkCopy(t)
	}
}

// forgetfulTyper cannot load the type it saved for leaves.
type forgetfulTyper struct{ lineTyper }

// LoadType loads the root's type, which the nodes share, and no other.
func (f forgetfulTyper) LoadType(data []byte) (any, bool, error) {
	if string(data) != f.root {
		return nil, false, nil
	}
	return string(data), true, nil
}

// TestFetchRestartsWithoutTypes stops a fetch at every request in turn, with a
// typer that cannot load the types the queue saved, and checks that no run
// drops a block for want of its type or reads one twice.
func TestFetchRestartsWithoutTypes(t *testing.T) {
	f := newFetchFixture(t, 8)
	var fetched uint64
	var restarts int
	for run := 0; ; run++ {
		if run > 2*f.blocks {
			t.Fatal("the fetch does not end")
		}
		result, err := f.run(t, &rangeCounter{ObjectStore: f.client, limit: 1, err: ErrBudget}, func(o *FetchOptions) {
			o.localBatch, o.remoteBatch = 5, 16
			o.Typer = forgetfulTyper{lineTyper{root: "node"}}
		})
		fetched += result.Fetched
		if result.Restarted {
			restarts++
		}
		if len(result.Dropped) != 0 {
			t.Fatalf("run %d dropped %v", run, result.Dropped)
		}
		if err == nil {
			break
		}
		if !errors.Is(err, ErrBudget) {
			t.Fatal(err)
		}
	}
	if restarts == 0 || fetched != uint64(f.blocks) {
		t.Fatalf("%d restarts, fetched %d blocks in all, want %d", restarts, fetched, f.blocks)
	}
	f.checkCopy(t)
}

// TestFetchStopsAtProofs checks that a fetch does not go below a proven block,
// and that one from a newer root reads only what that root adds.
func TestFetchStopsAtProofs(t *testing.T) {
	f := newFetchFixture(t, 8)
	if _, err := f.run(t, f.client, nil); err != nil {
		t.Fatal(err)
	}
	f.checkCopy(t)

	// Fetch the copied tree again with an empty queue and cache.
	f.queue = store_kvtx_inmem.NewStore()
	f.cachePath = filepath.Join(t.TempDir(), "measure.db")
	objects := &rangeCounter{ObjectStore: f.client}
	if result, err := f.run(t, objects, nil); err != nil || result.Fetched != 0 || objects.reads.Load() != 0 {
		t.Fatalf("fetch of a proven root: %+v, %v, %d requests", result, err, objects.reads.Load())
	}

	// Fetch a new root over the proven one.
	leaf := newTypedBlock(t, "new leaf")
	newer := newTypedBlock(t, "newer", "node", f.root, "leaf", leaf)
	seed := f.open(f.client)
	defer seed.Close()
	if _, err := seed.PutBlockBatch(t.Context(), []*block.PutBatchEntry{{Ref: leaf.ref, Data: leaf.data}, {Ref: newer.ref, Data: newer.data}}); err != nil {
		t.Fatal(err)
	}
	if err := seed.BuildIndex(t.Context(), 1, nil); err != nil {
		t.Fatal(err)
	}
	f.root = newer
	if result, err := f.run(t, f.client, nil); err != nil || result.Fetched != 2 {
		t.Fatalf("fetch of a newer root: %+v, %v; want 2 blocks", result, err)
	}
}

// flakySource fails the first reads of each block.
type flakySource struct {
	Source
	// fails is the reads that fail for each block.
	fails int
	// mtx guards tries.
	mtx sync.Mutex
	// tries counts the reads of each block.
	tries map[string]int
	// always is the block whose every read fails.
	always *block.BlockRef
}

// GetStoredBlock fails or forwards the read.
func (s *flakySource) GetStoredBlock(ctx context.Context, ref *block.BlockRef) (*block.StoredBlock, error) {
	s.mtx.Lock()
	s.tries[ref.MarshalString()]++
	n := s.tries[ref.MarshalString()]
	s.mtx.Unlock()
	if n <= s.fails || ref.EqualsRef(s.always) {
		return nil, errors.New("connection reset")
	}
	return s.Source.GetStoredBlock(ctx, ref)
}

// TestFetchRetriesFailedReads checks that a failed read is tried again on the
// next batches, that a block whose reads all fail is dropped alone, and that a
// source that is down stops the pass with every block still queued.
func TestFetchRetriesFailedReads(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()

	// Build a root over enough leaves for an outage.
	var kids []any
	blocks := mapSource{}
	add := func(b *typedBlock) *typedBlock {
		blocks[b.ref.MarshalString()] = &block.StoredBlock{Data: b.data}
		return b
	}
	for i := range 2 * fetchOutage {
		kids = append(kids, "leaf", add(newTypedBlock(t, fmt.Sprintf("leaf %d", i))))
	}
	root := add(newTypedBlock(t, "root", kids...))

	// Fetch it through a source.
	queue := store_kvtx_inmem.NewStore()
	path := filepath.Join(t.TempDir(), "measure.db")
	fetch := func(source Source) (*FetchResult, error) {
		cache, err := measurecache.OpenWritable(ctx, path)
		if err != nil {
			t.Fatal(err)
		}
		defer cache.Close()
		return Fetch(ctx, &FetchOptions{
			Roots:   []*block.BlockRef{root.ref},
			Sources: []Source{cache, NewWriteThroughSource(source, cache)},
			Placer:  noPlaces{},
			Cache:   cache,
			Queue:   queue,
			Proofs:  store_kvtx_inmem.NewStore(),
			Typer:   lineTyper{root: "node"},
		})
	}

	// Each block's first two reads fail. The root is read on its third try.
	// Its leaves then fail together, which stops the pass.
	source := &flakySource{Source: blocks, tries: make(map[string]int), fails: 2}
	result, err := fetch(source)
	if err == nil || result.Fetched != 1 || len(result.Dropped) != 0 {
		t.Fatalf("a source that is down: %+v, %v", result, err)
	}

	// The source is back, but for one block.
	source.fails = 0
	source.always = kids[1].(*typedBlock).ref
	result, err = fetch(source)
	if err != nil || result.Fetched != 2*fetchOutage-1 || result.Dropped[ReasonError] != 1 {
		t.Fatalf("a source with one bad block: %+v, %v", result, err)
	}
}

// noPlaces places no block.
type noPlaces struct{}

// PlaceBlocks returns the zero place for each ref.
func (noPlaces) PlaceBlocks(_ context.Context, refs []*block.BlockRef) ([]block_store_s3.BlockPlace, error) {
	return make([]block_store_s3.BlockPlace, len(refs)), nil
}

// heldTyper adds held-only refs to one block of a line-typed tree.
type heldTyper struct {
	lineTyper
	// holder is the block that holds them.
	holder *block.BlockRef
	// held are the refs.
	held []*block.BlockRef
}

// Decode decodes the block, adding the held-only refs to the holder's.
func (h heldTyper) Decode(ctx context.Context, typ any, ref *block.BlockRef, data []byte) (Decoded, bool, error) {
	dec, ok, err := h.lineTyper.Decode(ctx, typ, ref, data)
	if ref.EqualVT(h.holder) {
		dec.Held = h.held
	}
	return dec, ok, err
}

// TestFetchReportsStranded checks that a pass reports a held-only ref whose
// target its store holds, and no held-only ref to a block of another store.
func TestFetchReportsStranded(t *testing.T) {
	// Hold one block of the store that no walk reaches, and one of no store.
	f := newFetchFixture(t, 3)
	here, elsewhere := newTypedBlock(t, "here"), newTypedBlock(t, "elsewhere")
	seed := f.open(f.client)
	if _, err := seed.PutBlockBatch(t.Context(), []*block.PutBatchEntry{{Ref: here.ref, Data: here.data}}); err != nil {
		t.Fatal(err)
	}
	if err := seed.BuildIndex(t.Context(), 2, nil); err != nil {
		t.Fatal(err)
	}
	seed.Close()

	// Fetch, and compare what the pass reported.
	var got []HeldRef
	run := func() *FetchResult {
		got = nil
		result, err := f.run(t, f.client, func(opts *FetchOptions) {
			opts.Holder = opts.Placer.(Locator)
			opts.Typer = heldTyper{lineTyper: lineTyper{root: "node"}, holder: f.root.ref, held: []*block.BlockRef{elsewhere.ref, here.ref, f.root.refs[0]}}
			opts.Stranded = func(ref HeldRef) { got = append(got, ref) }
		})
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	result := run()
	if result.Stranded != 1 || len(got) != 1 || !got[0].Target.EqualVT(here.ref) || !got[0].Block.EqualVT(f.root.ref) {
		t.Fatalf("reported %d held refs, %v; want the root's ref to %s", result.Stranded, got, here.ref.MarshalString())
	}

	// A second pass, with nothing left to read, still reports it.
	if result = run(); result.Stranded != 1 || len(got) != 1 {
		t.Fatalf("a second pass reported %d held refs, %v; want 1", result.Stranded, got)
	}
}
