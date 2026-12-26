package packcopy

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"slices"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/block/packcopy/measurecache"
	block_store_s3 "github.com/s4wave/spacewave/db/block/store/s3"
	"github.com/s4wave/spacewave/db/block/store/s3/s3test"
	"github.com/s4wave/spacewave/db/kvtx"
	"github.com/s4wave/spacewave/db/packfile"
	store_kvtx_inmem "github.com/s4wave/spacewave/db/store/kvtx/inmem"
	"github.com/sirupsen/logrus"
)

// countingStore counts the GETs and bytes an ObjectStore serves.
type countingStore struct {
	block_store_s3.ObjectStore
	// gets counts GetObject and GetObjectRange calls.
	gets atomic.Int64
	// bytes counts the bytes the range reads returned.
	bytes atomic.Int64
}

// GetObject counts one GET.
func (c *countingStore) GetObject(ctx context.Context, bucket, key string) (io.ReadCloser, error) {
	c.gets.Add(1)
	return c.ObjectStore.GetObject(ctx, bucket, key)
}

// GetObjectRange counts one GET and its bytes.
func (c *countingStore) GetObjectRange(ctx context.Context, bucket, key string, off int64, length int) ([]byte, error) {
	c.gets.Add(1)
	data, err := c.ObjectStore.GetObjectRange(ctx, bucket, key, off, length)
	c.bytes.Add(int64(len(data)))
	return data, err
}

// packRecorder records which pack each block of a copy went to.
type packRecorder struct {
	Target
	// blocks bounds a pack's block count.
	blocks int
	// bytes bounds a pack's bytes when set.
	bytes int64
	// failAfter fails every pack after the first failAfter when set.
	failAfter int
	// mtx guards the fields below.
	mtx sync.Mutex
	// packOf maps a marshaled ref to the pack that holds it.
	packOf map[string]int
	// packs counts the packs written.
	packs int
	// durable holds the marshaled refs of the blocks in packs whose write
	// returned, across runs.
	durable map[string]struct{}
}

// GetBatchLimits caps a pack at r.blocks.
func (r *packRecorder) GetBatchLimits() block.BatchLimits {
	limits := r.Target.GetBatchLimits()
	limits.Blocks = r.blocks
	if r.bytes != 0 {
		limits.Bytes = r.bytes
	}
	return limits
}

// PutBlockBatch records the pack of each block, writes it, and marks its
// blocks durable once the write returns.
func (r *packRecorder) PutBlockBatch(ctx context.Context, batch []*block.PutBatchEntry) ([]bool, error) {
	// Record the pack, or fail it.
	r.mtx.Lock()
	id := r.packs
	r.packs++
	if r.failAfter != 0 && id >= r.failAfter {
		r.mtx.Unlock()
		return nil, errors.New("test: pack failed")
	}
	for _, e := range batch {
		r.packOf[e.Ref.MarshalString()] = id
	}
	r.mtx.Unlock()

	// Write it, then mark it durable.
	exists, err := r.Target.PutBlockBatch(ctx, batch)
	if err != nil {
		return nil, err
	}
	r.mtx.Lock()
	for _, e := range batch {
		r.durable[e.Ref.MarshalString()] = struct{}{}
	}
	r.mtx.Unlock()
	return exists, nil
}

// leadCheck is a proofs store that fails the test when a proof commits while
// its block or any block under it is outside the packs whose write returned.
type leadCheck struct {
	kvtx.Store
	// t reports a leading proof.
	t *testing.T
	// rec knows the durable blocks.
	rec *packRecorder
	// byKey maps a proof key to its block.
	byKey map[string]*testBlock
	// byRef maps a marshaled ref to its block.
	byRef map[string]*testBlock
	// commits counts the proof commits checked.
	commits atomic.Int64
}

// NewTransaction wraps a write transaction to check its proofs at commit.
func (l *leadCheck) NewTransaction(ctx context.Context, write bool) (kvtx.Tx, error) {
	tx, err := l.Store.NewTransaction(ctx, write)
	if err != nil || !write {
		return tx, err
	}
	return &leadCheckTx{Tx: tx, check: l}, nil
}

// leadCheckTx is one write transaction of a leadCheck.
type leadCheckTx struct {
	kvtx.Tx
	// check owns the tx.
	check *leadCheck
	// keys holds the proof keys set.
	keys [][]byte
}

// Set records the proof key.
func (x *leadCheckTx) Set(ctx context.Context, key, value []byte) error {
	x.keys = append(x.keys, slices.Clone(key))
	return x.Tx.Set(ctx, key, value)
}

// Commit checks every proven subtree is durable, then commits.
func (x *leadCheckTx) Commit(ctx context.Context) error {
	// Check each proof's subtree against the durable packs.
	l := x.check
	l.rec.mtx.Lock()
	var walk func(b *testBlock)
	walk = func(b *testBlock) {
		if _, ok := l.rec.durable[b.ref.MarshalString()]; !ok {
			l.t.Errorf("proof commits ahead of block %.12q", b.data)
		}
		for _, ref := range b.refs {
			walk(l.byRef[ref.MarshalString()])
		}
	}
	for _, key := range x.keys {
		if b := l.byKey[string(key)]; b != nil {
			walk(b)
		}
	}
	l.rec.mtx.Unlock()
	l.commits.Add(1)
	return x.Tx.Commit(ctx)
}

// placementGraph is a root over mids, each over its own leaves: the shape of
// a world whose objects each own a subtree a reader walks together.
type placementGraph struct {
	root   *testBlock
	mids   []*testBlock
	leaves [][]*testBlock
	all    []*testBlock
}

// newPlacementGraph builds a graph of mids subtrees of fan leaves, each block
// padded to size bytes.
func newPlacementGraph(t *testing.T, mids, fan, size int) *placementGraph {
	t.Helper()
	pad := func(name string) string {
		b := []byte(name)
		for len(b) < size {
			b = append(b, '.')
		}
		return string(b)
	}
	g := &placementGraph{}
	for m := range mids {
		var leaves []*testBlock
		for l := range fan {
			leaves = append(leaves, newTestBlock(t, pad(fmt.Sprintf("leaf-%d-%d", m, l))))
		}
		mid := newTestBlock(t, pad(fmt.Sprintf("mid-%d", m)), leaves...)
		g.mids = append(g.mids, mid)
		g.leaves = append(g.leaves, leaves)
		g.all = append(g.all, mid)
		g.all = append(g.all, leaves...)
	}
	g.root = newTestBlock(t, pad("root"), g.mids...)
	g.all = append(g.all, g.root)
	return g
}

// placementStats is what a copy's placement costs a later reader.
type placementStats struct {
	// packs is the packs the copy wrote.
	packs int
	// subtreePacks sums, over the mids, the packs holding the mid and its
	// leaves: the packs a reader of one subtree must touch.
	subtreePacks int
	// switches counts the pack changes along a depth first walk.
	switches int
	// coldGets is the GETs a cold reader makes walking the target depth
	// first one block at a time, index tails included.
	coldGets int64
	// warmGets is the GETs the same reader makes walking it again.
	warmGets int64
	// fetched is the bytes the cold walk downloaded.
	fetched int64
	// useful is the bytes of the blocks the walk asked for.
	useful int64
	// srcGets and srcBytes are the GETs and bytes the copy read from the
	// remote source, its last run when a first run failed.
	srcGets, srcBytes int64
}

// placementCase configures copyPlacement.
type placementCase struct {
	// packBlocks bounds a target pack's blocks.
	packBlocks int
	// packBytes bounds a target pack's bytes when set, which also sets the
	// placement limit when minPlaceBytes is lowered.
	packBytes int64
	// failAfter fails every target pack after the first failAfter, for a
	// first run that must fail, when set.
	failAfter int
}

// copyPlacement copies g from a remote pack source written in shuffled order
// and a local measure cache holding the root, the mids and the leaves of every
// other mid, then measures the target's placement and a cold reader's GETs.
// With failAfter set, a first run fails partway and leaves only true proofs.
func copyPlacement(t *testing.T, g *placementGraph, pc placementCase) placementStats {
	t.Helper()
	ctx := t.Context()
	le := logrus.NewEntry(logrus.New())
	block_store_s3.SetPackGraphOrder(true)
	_, client := s3test.New(t)

	// Write the remote source in an order unrelated to the graph, as a store
	// written over time holds it.
	srcCounter := &countingStore{ObjectStore: client}
	source := block_store_s3.NewPackStore(le, srcCounter, s3test.BucketName, "src/", &block_store_s3.PackStoreOptions{KeepPacks: true, Index: store_kvtx_inmem.NewStore()})
	defer source.Close()
	shuffled := append([]*testBlock(nil), g.all...)
	rand.New(rand.NewPCG(1, 2)).Shuffle(len(shuffled), func(i, j int) { shuffled[i], shuffled[j] = shuffled[j], shuffled[i] })
	var batch []*block.PutBatchEntry
	for _, b := range shuffled {
		batch = append(batch, &block.PutBatchEntry{Ref: b.ref, Data: b.data, Refs: b.refs, RefsKnown: true})
	}
	if _, err := source.PutBlockBatch(ctx, batch); err != nil {
		t.Fatal(err)
	}

	// Hold the structure and half the subtrees locally.
	local := []*testBlock{g.root}
	for m, mid := range g.mids {
		local = append(local, mid)
		if m%2 == 0 {
			local = append(local, g.leaves[m]...)
		}
	}
	cache, err := measurecache.Open(ctx, buildTestMeasureDB(t, local...))
	if err != nil {
		t.Fatal(err)
	}
	defer cache.Close()

	// Copy into a target of small packs, each run opening it afresh as a
	// restart does.
	// Every proof commit is checked against the packs whose write returned.
	index := store_kvtx_inmem.NewStore()
	rec := &packRecorder{blocks: pc.packBlocks, bytes: pc.packBytes, failAfter: pc.failAfter, packOf: make(map[string]int), durable: make(map[string]struct{})}
	proofs := &leadCheck{Store: store_kvtx_inmem.NewStore(), t: t, rec: rec, byKey: make(map[string]*testBlock), byRef: make(map[string]*testBlock)}
	for _, b := range g.all {
		proofs.byKey[string(packfile.BlockKey(b.ref.GetHash()))] = b
		proofs.byRef[b.ref.MarshalString()] = b
	}
	pass := func() (*Result, error) {
		target := block_store_s3.NewPackStore(le, client, s3test.BucketName, "v2/", &block_store_s3.PackStoreOptions{KeepPacks: true, Index: index})
		defer target.Close()
		if err := target.BuildIndex(ctx, 2, nil); err != nil {
			t.Fatal(err)
		}
		rec.Target = target
		return Copy(ctx, &Options{
			Roots:   []*block.BlockRef{g.root.ref},
			Target:  rec,
			Sources: []Source{cache, source},
			Proofs:  proofs,
			Holes:   func(*block.BlockRef, string) error { return nil },
			Uploads: 3,
		})
	}

	// Fail packs partway when asked: no proof may lead its blocks.
	if pc.failAfter != 0 {
		if _, err := pass(); err == nil {
			t.Fatal("a failed pack must fail the run")
		}
		checkProofs(t, ctx, client, proofs, g.all)
		rec.failAfter = 0
		rec.packOf, rec.packs = make(map[string]int), 0
	}
	srcGets, srcBytes := srcCounter.gets.Load(), srcCounter.bytes.Load()
	result, err := pass()
	if err != nil || !result.Complete {
		t.Fatalf("copy: %+v, %v", result, err)
	}
	checkProofs(t, ctx, client, proofs, g.all)
	if proofs.commits.Load() == 0 {
		t.Fatal("no proof commit was checked")
	}

	// Count the packs each subtree touches and the switches along a walk.
	st := placementStats{packs: rec.packs, srcGets: srcCounter.gets.Load() - srcGets, srcBytes: srcCounter.bytes.Load() - srcBytes}
	last := rec.packOf[g.root.ref.MarshalString()]
	for m, mid := range g.mids {
		touched := map[int]struct{}{}
		for _, b := range append([]*testBlock{mid}, g.leaves[m]...) {
			p := rec.packOf[b.ref.MarshalString()]
			touched[p] = struct{}{}
			if p != last {
				st.switches++
				last = p
			}
		}
		st.subtreePacks += len(touched)
	}

	// Walk the target cold, then warm, one block at a time.
	counter := &countingStore{ObjectStore: client}
	reader := block_store_s3.NewPackStore(le, counter, s3test.BucketName, "v2/", &block_store_s3.PackStoreOptions{KeepPacks: true})
	defer reader.Close()
	walk := func() {
		for _, b := range append([]*testBlock{g.root}, g.all[:len(g.all)-1]...) {
			stored, err := reader.GetStoredBlock(ctx, b.ref)
			if err != nil || stored == nil {
				t.Fatalf("read %q: %v", b.data[:12], err)
			}
			st.useful += int64(len(b.data))
		}
	}
	walk()
	st.coldGets, st.fetched = counter.gets.Load(), counter.bytes.Load()
	useful := st.useful
	walk()
	st.warmGets = counter.gets.Load() - st.coldGets
	st.useful = useful
	return st
}

// TestCopyPlacementMixedSources checks that a copy reading a graph from a
// local cache and a remote store at once places each subtree in one pack, at
// two sizes, so the packs a subtree touches stay flat as the graph grows.
// Before placement followed pop order, each 32-block subtree touched 2.25
// packs at 8 subtrees and 2.45 at 80.
func TestCopyPlacementMixedSources(t *testing.T) {
	const fan, size = 31, 256
	for _, mids := range []int{8, 80} {
		g := newPlacementGraph(t, mids, fan, size)
		st := copyPlacement(t, g, placementCase{packBlocks: 64})
		t.Logf("mids=%d blocks=%d packs=%d subtreePacks=%d switches=%d coldGets=%d warmGets=%d fetched=%d useful=%d srcGets=%d srcBytes=%d",
			mids, len(g.all), st.packs, st.subtreePacks, st.switches, st.coldGets, st.warmGets, st.fetched, st.useful, st.srcGets, st.srcBytes)

		// Two subtrees fill a pack, so a layout in graph order touches at
		// most 1.5 packs per subtree. Arrival order touched about 2.4.
		if st.subtreePacks*2 > mids*3 {
			t.Fatalf("mids=%d: subtrees touch %d packs, want at most %d", mids, st.subtreePacks, mids*3/2)
		}
		if st.warmGets != 0 {
			t.Fatalf("mids=%d: a warm walk made %d GETs", mids, st.warmGets)
		}
	}
}

// TestCopyPlacementFailAndSpill fails target packs partway through a batched
// copy whose placement limit is one small pack, so blocks spill out of order
// and riding blocks are placed early, and checks at every proof commit that
// no proof leads its blocks, and that a resumed run completes.
//
// At the default limit the resumed run finds subtrees proven, so their parents
// write with no child placed and must still enter a pack before their proofs.
func TestCopyPlacementFailAndSpill(t *testing.T) {
	prev := minPlaceBytes
	defer func() { minPlaceBytes = prev }()
	for _, limit := range []int{1, prev} {
		minPlaceBytes = limit
		g := newPlacementGraph(t, 24, 31, 256)
		st := copyPlacement(t, g, placementCase{packBlocks: 64, packBytes: 4096, failAfter: 3})
		t.Logf("limit=%d packs=%d subtreePacks=%d", limit, st.packs, st.subtreePacks)
	}
}

// TestCopyMissingBlockReleasesProofs copies a graph whose blocks are all local
// except one early leaf that no source holds, and checks that proofs commit
// close behind the packs. Before a spill made the walk read its remote misses,
// the leaf waited for thousands of others, every later proof waited for the
// leaf, and the copy's memory grew with the graph.
func TestCopyMissingBlockReleasesProofs(t *testing.T) {
	prev := minPlaceBytes
	defer func() { minPlaceBytes = prev }()
	minPlaceBytes = 1
	ctx := t.Context()
	le := logrus.NewEntry(logrus.New())
	_, client := s3test.New(t)

	// Hold every block locally but the first leaf the walk pops: it takes the
	// mids in one batch, last first, then their leaves from the newest.
	g := newPlacementGraph(t, 100, 31, 256)
	missing := g.leaves[0][len(g.leaves[0])-1]
	local := slices.DeleteFunc(slices.Clone(g.all), func(b *testBlock) bool { return b == missing })
	cache, err := measurecache.Open(ctx, buildTestMeasureDB(t, local...))
	if err != nil {
		t.Fatal(err)
	}
	defer cache.Close()

	// Open an empty remote source and a target of small packs.
	source := block_store_s3.NewPackStore(le, client, s3test.BucketName, "src/", &block_store_s3.PackStoreOptions{KeepPacks: true, Index: store_kvtx_inmem.NewStore()})
	defer source.Close()
	target := block_store_s3.NewPackStore(le, client, s3test.BucketName, "v2/", &block_store_s3.PackStoreOptions{KeepPacks: true, Index: store_kvtx_inmem.NewStore()})
	defer target.Close()
	rec := &packRecorder{Target: target, blocks: 64, bytes: 4096, packOf: make(map[string]int), durable: make(map[string]struct{})}

	// Copy, noting the most blocks written ahead of the proofs.
	var lag, holes uint64
	result, err := Copy(ctx, &Options{
		Roots:   []*block.BlockRef{g.root.ref},
		Target:  rec,
		Sources: []Source{cache, source},
		Proofs:  store_kvtx_inmem.NewStore(),
		Holes: func(ref *block.BlockRef, reason string) error {
			holes++
			if !ref.EqualsRef(missing.ref) || reason != ReasonMissing {
				t.Errorf("hole %s: %s", ref.MarshalString(), reason)
			}
			return nil
		},
		Progress: func(p Result) { lag = max(lag, p.Written-min(p.Written, p.Proven)) },
	})
	if err != nil || result.Complete || holes != 1 {
		t.Fatalf("copy: %+v, %d holes, %v", result, holes, err)
	}

	// The walk pops blocks 256 at a time, so a few batches may wait.
	t.Logf("blocks=%d written=%d proven=%d lag=%d", len(g.all), result.Written, result.Proven, lag)
	if most := uint64(4 * localBatchMax); lag > most {
		t.Fatalf("%d blocks were written ahead of their proofs, want at most %d", lag, most)
	}
}

// TestCopyHeldBlocksReleaseProofs walks a graph the target holds with no
// proofs, as a resumed copy does, and checks that the proofs commit along the
// way though no pack is written, also behind a block no source serves.
func TestCopyHeldBlocksReleaseProofs(t *testing.T) {
	prev := maxWaiting
	defer func() { maxWaiting = prev }()
	maxWaiting = 256
	ctx := t.Context()
	le := logrus.NewEntry(logrus.New())

	// The walk takes the mids in one batch, last first, then their leaves from
	// the newest, so this is the first leaf it pops.
	g := newPlacementGraph(t, 100, 31, 256)
	first := g.leaves[0][len(g.leaves[0])-1]
	blocks := uint64(len(g.all))
	for _, tc := range []struct {
		// name is the case's name.
		name string
		// missing is the block the second pass finds in no source.
		missing *testBlock
	}{{"served", nil}, {"missing", first}} {
		t.Run(tc.name, func(t *testing.T) {
			// Open an empty remote source and an empty target.
			_, client := s3test.New(t)
			source := block_store_s3.NewPackStore(le, client, s3test.BucketName, "src/", &block_store_s3.PackStoreOptions{KeepPacks: true, Index: store_kvtx_inmem.NewStore()})
			defer source.Close()
			target := block_store_s3.NewPackStore(le, client, s3test.BucketName, "v2/", &block_store_s3.PackStoreOptions{KeepPacks: true, Index: store_kvtx_inmem.NewStore()})
			defer target.Close()

			// pass copies the graph from local blocks with empty proofs.
			var holes uint64
			pass := func(local []*testBlock, progress func(Result)) *Result {
				cache, err := measurecache.Open(ctx, buildTestMeasureDB(t, local...))
				if err != nil {
					t.Fatal(err)
				}
				defer cache.Close()
				result, err := Copy(ctx, &Options{
					Roots:    []*block.BlockRef{g.root.ref},
					Target:   target,
					Sources:  []Source{cache, source},
					Proofs:   store_kvtx_inmem.NewStore(),
					Holes:    func(*block.BlockRef, string) error { holes++; return nil },
					Progress: progress,
				})
				if err != nil {
					t.Fatal(err)
				}
				return result
			}

			// Copy it, then walk it again. A pass reports only when it commits,
			// so compare each report with the proofs of the one before it to
			// find the most blocks read between commits.
			if result := pass(g.all, nil); !result.Complete {
				t.Fatalf("first pass: %+v", result)
			}
			local := slices.DeleteFunc(slices.Clone(g.all), func(b *testBlock) bool { return b == tc.missing })
			var lag, proven uint64
			result := pass(local, func(p Result) {
				lag = max(lag, p.Held-min(p.Held, proven))
				proven = p.Proven
			})
			if want := blocks - uint64(len(local)); holes != want || result.Held != uint64(len(local)) || result.Packs != 0 || result.Complete != (want == 0) {
				t.Fatalf("second pass over %d blocks: %+v, %d holes", blocks, result, holes)
			}

			// The walk reads blocks 256 at a time, so a few batches may wait.
			t.Logf("blocks=%d lag=%d", blocks, lag)
			if most := uint64(6 * localBatchMax); lag > most {
				t.Fatalf("%d blocks were read between commits of their proofs, want at most %d", lag, most)
			}
		})
	}
}
