//go:build darwin || linux

package rootwalk_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"math/rand/v2"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	space_world "github.com/s4wave/spacewave/core/space/world"
	"github.com/s4wave/spacewave/core/space/world/rootwalk"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/block/blob"
	transform_all "github.com/s4wave/spacewave/db/block/transform/all"
	"github.com/s4wave/spacewave/db/blocktype"
	"github.com/s4wave/spacewave/db/bucket"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	"github.com/s4wave/spacewave/db/s4db"
	store_kvkey "github.com/s4wave/spacewave/db/store/kvkey"
	store_kvtx "github.com/s4wave/spacewave/db/store/kvtx"
	store_kvtx_inmem "github.com/s4wave/spacewave/db/store/kvtx/inmem"
	volume_kvtx "github.com/s4wave/spacewave/db/volume/common/kvtx"
	"github.com/s4wave/spacewave/db/world"
	world_block "github.com/s4wave/spacewave/db/world/block"
	world_types "github.com/s4wave/spacewave/db/world/types"
	"github.com/sirupsen/logrus"
)

const (
	benchTypedBlobType   = "bench.typed.blob"
	benchUntypedPlugType = "bench.untyped.plugin"
	benchSmallCacheBytes = 2 << 20
	benchSpacesCount     = 2
	benchTypedPerSpace   = 600
	benchUntypedPerSpace = 350
	benchQuadsPerSpace   = 1400
)

// countingVolume wraps *volume_kvtx.Volume while preserving StoreOps,
// StoredBlockBatcher, and StoredBlockReader on the same pointer so sameStore
// sees identical blocks and stored handles.
type countingVolume struct {
	*volume_kvtx.Volume
	getStoredCalls      atomic.Uint64
	getStoredBatchCalls atomic.Uint64
	getStoredBatchRefs  atomic.Uint64
	getBlockCalls       atomic.Uint64
	getExistsBatchCalls atomic.Uint64
}

type countingScope struct {
	block.StoreOps
	parent *countingVolume
}

func (c *countingScope) GetBlock(ctx context.Context, ref *block.BlockRef) ([]byte, bool, error) {
	c.parent.getBlockCalls.Add(1)
	return c.StoreOps.GetBlock(ctx, ref)
}

func (c *countingScope) GetStoredBlock(ctx context.Context, ref *block.BlockRef) (*block.StoredBlock, error) {
	c.parent.getStoredCalls.Add(1)
	return c.StoreOps.GetStoredBlock(ctx, ref)
}

func (c *countingScope) GetStoredBlockBatch(ctx context.Context, refs []*block.BlockRef, fn block.StoredBlockFunc) error {
	c.parent.getStoredBatchCalls.Add(1)
	c.parent.getStoredBatchRefs.Add(uint64(len(refs)))
	return block.GetStoredBlockBatch(ctx, c.StoreOps, refs, fn)
}

func (c *countingScope) GetBlockExistsBatch(ctx context.Context, refs []*block.BlockRef) ([]bool, error) {
	c.parent.getExistsBatchCalls.Add(1)
	return c.StoreOps.GetBlockExistsBatch(ctx, refs)
}

func (c *countingVolume) BeginReadOperation(ctx context.Context) (block.StoreOps, func(), error) {
	scoped, release, err := c.Volume.BeginReadOperation(ctx)
	if err != nil {
		return nil, nil, err
	}
	return &countingScope{StoreOps: scoped, parent: c}, release, nil
}

func (c *countingVolume) GetBlock(ctx context.Context, ref *block.BlockRef) ([]byte, bool, error) {
	c.getBlockCalls.Add(1)
	return c.Volume.GetBlock(ctx, ref)
}

func (c *countingVolume) GetStoredBlock(ctx context.Context, ref *block.BlockRef) (*block.StoredBlock, error) {
	c.getStoredCalls.Add(1)
	return c.Volume.GetStoredBlock(ctx, ref)
}

func (c *countingVolume) GetStoredBlockBatch(ctx context.Context, refs []*block.BlockRef, fn block.StoredBlockFunc) error {
	c.getStoredBatchCalls.Add(1)
	c.getStoredBatchRefs.Add(uint64(len(refs)))
	return c.Volume.GetStoredBlockBatch(ctx, refs, fn)
}

func (c *countingVolume) GetBlockExistsBatch(ctx context.Context, refs []*block.BlockRef) ([]bool, error) {
	c.getExistsBatchCalls.Add(1)
	return c.Volume.GetBlockExistsBatch(ctx, refs)
}

type benchFixture struct {
	dbPath    string
	spaceHead []*bucket.ObjectRef
	spaceBase []*bucket.ObjectRef
	fgRefs    []*block.BlockRef
	allKeys   [][]byte
	totalKeys int
}

// buildStage2Fixture builds a realistic file-backed s4db Volume with two
// Spaces, typed blob objects, untyped multi-block objects (including unverified
// child lists and absent refs), graph quads, and named roots, packed cleanly
// into on-disk s4db runs via s4db.Build so the memtable starts empty.
func buildStage2Fixture(t *testing.T) *benchFixture {
	t.Helper()
	ctx := t.Context()
	log := logrus.New()
	log.SetLevel(logrus.ErrorLevel)
	le := logrus.NewEntry(log)

	// Build all blocks and liveness records inside an in-memory atomic Volume.
	memStore := store_kvtx_inmem.NewStore()
	vol, err := volume_kvtx.NewVolume(
		ctx, "bench/stage2", store_kvkey.NewDefaultKVKey(), memStore,
		&store_kvtx.Config{}, false, false, nil, nil,
	)
	if err != nil {
		t.Fatalf("NewVolume inmem: %v", err)
	}
	defer func() { _ = vol.Close() }()

	rng := rand.New(rand.NewPCG(42, 99))
	randBytes := func(n int) []byte {
		b := make([]byte, n)
		for i := range b {
			b[i] = byte(rng.Uint32())
		}
		return b
	}

	// Create a pool of shared untyped child blocks (mix of inline <=512 B and external >512 B).
	sharedUntyped := make([]*block.BlockRef, 40)
	for i := range sharedUntyped {
		sz := 220 + (i%5)*210 // 220..1060 bytes (straddles inlineMax=512)
		data := randBytes(sz)
		ref, _, err := vol.PutBlock(ctx, data, &block.PutOpts{RefsKnown: false})
		if err != nil {
			t.Fatalf("put shared untyped %d: %v", i, err)
		}
		sharedUntyped[i] = ref
	}

	// Build an absent BlockRef for held-only edge demotion tests.
	absentRef, err := block.BuildBlockRef([]byte("absent-held-edge-target"), nil)
	if err != nil {
		t.Fatalf("build absent ref: %v", err)
	}

	fix := &benchFixture{
		spaceHead: make([]*bucket.ObjectRef, benchSpacesCount),
		spaceBase: make([]*bucket.ObjectRef, benchSpacesCount),
	}

	factories := transform_all.BuildFactorySet()
	for sp := range benchSpacesCount {
		bucketID := "space-" + strconv.Itoa(sp)
		cur := bucket_lookup.NewCursor(ctx, nil, le, factories, vol, nil, &bucket.ObjectRef{BucketId: bucketID}, &bucket.BucketOpArgs{BucketId: bucketID}, nil)
		btx, bcs := cur.BuildTransaction(nil)
		bcs.SetBlock(world_block.NewWorld(world_block.WorldFormat_WORLD_FORMAT_PAGE_TREE, false), true)
		rootRef, _, err := btx.Write(ctx, true)
		if err != nil {
			t.Fatalf("write empty world %d: %v", sp, err)
		}
		cur.SetRootRef(rootRef)
		engine, err := world_block.NewEngine(ctx, le, cur, nil, nil, false)
		if err != nil {
			t.Fatalf("NewEngine %d: %v", sp, err)
		}
		ws := world.NewEngineWorldState(engine, true)

		// Add typed blob objects (with mix of inline and external ByteSlice chunks).
		for i := range benchTypedPerSpace {
			key := "typed/" + strconv.Itoa(i)
			chunkSize := 240 + (i%6)*220 // 240..1340 bytes
			payload := randBytes(chunkSize * 2)
			obj, _, err := world.CreateWorldObject(ctx, ws, key, func(bcs *block.Cursor) error {
				_, err := blob.BuildBlobWithBytes(ctx, payload, bcs)
				return err
			})
			world.ReleaseObjectState(obj)
			if err != nil {
				t.Fatalf("create typed obj %d/%d: %v", sp, i, err)
			}
			if err := world_types.SetObjectType(ctx, ws, key, benchTypedBlobType); err != nil {
				t.Fatalf("set typed type %d/%d: %v", sp, i, err)
			}
		}

		// Capture a base World midway so the Space has both Base and Head sharing subtrees.
		fix.spaceBase[sp] = engine.GetRootRef().Clone()

		// Add untyped objects whose roots are unencrypted HeldRoots protos referencing
		// 2-3 untyped leaf/mid blocks (some inline, some external, some shared, some with absent ref).
		for i := range benchUntypedPerSpace {
			key := "untyped/" + strconv.Itoa(i)
			children := make([]*block.BlockRef, 0, 4)
			for c := range 2 {
				sz := 200 + ((i+c)%5)*260 // 200..1240 bytes
				leafData := randBytes(sz)
				// Store half unverified (RefsKnown: false) so Stage 2 proves real lists!
				known := (i+c)%2 == 1
				cref, _, err := vol.PutBlock(ctx, leafData, &block.PutOpts{RefsKnown: known})
				if err != nil {
					t.Fatalf("put untyped leaf: %v", err)
				}
				children = append(children, cref)
			}
			children = append(children, sharedUntyped[(i*7+sp*13)%len(sharedUntyped)])
			if i%10 == 0 {
				children = append(children, absentRef)
			}
			rootMsg := &space_world.HeldRoots{Roots: children}
			rootBytes, err := rootMsg.MarshalVT()
			if err != nil {
				t.Fatalf("marshal untyped root: %v", err)
			}
			// Put root with unverified list on half of them.
			rootKnown := i%2 == 1
			uref, _, err := vol.PutBlock(ctx, rootBytes, &block.PutOpts{Refs: children, RefsKnown: rootKnown})
			if err != nil {
				t.Fatalf("put untyped root: %v", err)
			}
			if sp == 0 && len(fix.fgRefs) < 128 {
				fix.fgRefs = append(fix.fgRefs, uref)
			}
			obj, _, err := world.CreateWorldObject(ctx, ws, key, func(bcs *block.Cursor) error {
				bcs.SetRefAtCursor(uref, true)
				return nil
			})
			world.ReleaseObjectState(obj)
			if err != nil {
				t.Fatalf("create untyped obj %d/%d: %v", sp, i, err)
			}
			if err := world_types.SetObjectType(ctx, ws, key, benchUntypedPlugType); err != nil {
				t.Fatalf("set untyped type %d/%d: %v", sp, i, err)
			}
		}

		// Add graph quads across typed and untyped objects.
		for i := range benchQuadsPerSpace {
			subj := "typed/" + strconv.Itoa(i%benchTypedPerSpace)
			obj := "untyped/" + strconv.Itoa((i*3)%benchUntypedPerSpace)
			q := world.NewGraphQuadWithKeys(subj, "<rel-"+strconv.Itoa(i%17)+">", obj, "")
			if err := ws.SetGraphQuad(ctx, q); err != nil {
				t.Fatalf("set quad %d/%d: %v", sp, i, err)
			}
		}

		head := engine.GetRootRef().Clone()
		fix.spaceHead[sp] = head
		_ = engine.Close()
		cur.Release()

		// Record named roots in the Volume for this Space.
		hr := &space_world.HeldRoots{Roots: []*block.BlockRef{head.GetRootRef(), fix.spaceBase[sp].GetRootRef()}}
		hrBytes, err := hr.MarshalVT()
		if err != nil {
			t.Fatalf("marshal cursor held roots: %v", err)
		}
		hrRef, _, err := vol.PutBlock(ctx, hrBytes, &block.PutOpts{Refs: hr.GetRoots(), RefsKnown: false})
		if err != nil {
			t.Fatalf("put cursor held roots: %v", err)
		}
		err = vol.SetBucketRoots(ctx, bucketID, nil, []block.NamedRoot{
			{Name: space_world.RootReplayBase, Ref: fix.spaceBase[sp].GetRootRef()},
			{Name: space_world.RootReplayCursor, Ref: hrRef},
		})
		if err != nil {
			t.Fatalf("SetBucketRoots %s: %v", bucketID, err)
		}
	}

	// Collect all KV pairs from the in-memory store in ascending key order and
	// build a clean, compacted, empty-memtable on-disk s4db file via s4db.Build.
	type kvPair struct {
		k, v []byte
	}
	var pairs []kvPair
	tx, err := memStore.NewTransaction(ctx, false)
	if err != nil {
		t.Fatalf("memStore tx: %v", err)
	}
	err = tx.ScanPrefix(ctx, nil, func(k, v []byte) error {
		pairs = append(pairs, kvPair{k: bytes.Clone(k), v: bytes.Clone(v)})
		return nil
	})
	tx.Discard()
	if err != nil {
		t.Fatalf("scan memStore: %v", err)
	}
	slices.SortFunc(pairs, func(a, b kvPair) int { return bytes.Compare(a.k, b.k) })

	// Save key sample for scattered-read control.
	for _, p := range pairs {
		fix.allKeys = append(fix.allKeys, p.k)
	}
	fix.totalKeys = len(pairs)

	dbPath := filepath.Join(t.TempDir(), "fixture.s4wave")
	err = s4db.Build(ctx, dbPath, s4db.Options{CacheBytes: benchSmallCacheBytes}, func(yield func(key, value []byte) error) error {
		for _, p := range pairs {
			if err := yield(p.k, p.v); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("s4db.Build: %v", err)
	}
	fix.dbPath = dbPath
	return fix
}

func copyFile(t *testing.T, src, dst string) {
	t.Helper()
	in, err := os.Open(src)
	if err != nil {
		t.Fatalf("open %s: %v", src, err)
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		t.Fatalf("create %s: %v", dst, err)
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		t.Fatalf("copy %s -> %s: %v", src, dst, err)
	}
	if err := out.Close(); err != nil {
		t.Fatalf("close %s: %v", dst, err)
	}
}

func procCPUTime() time.Duration {
	var ru syscall.Rusage
	_ = syscall.Getrusage(syscall.RUSAGE_SELF, &ru)
	u := time.Duration(ru.Utime.Sec)*time.Second + time.Duration(ru.Utime.Usec)*time.Microsecond
	s := time.Duration(ru.Stime.Sec)*time.Second + time.Duration(ru.Stime.Usec)*time.Microsecond
	return u + s
}

func peakRSSKiB() int64 {
	var ru syscall.Rusage
	_ = syscall.Getrusage(syscall.RUSAGE_SELF, &ru)
	if runtime.GOOS == "darwin" {
		return ru.Maxrss / 1024
	}
	return ru.Maxrss
}

func benchLookupType(_ context.Context, typeID string) (blocktype.BlockType, error) {
	if typeID == benchTypedBlobType {
		return blocktype.New[blob.Blob](typeID), nil
	}
	return nil, nil
}

// stateDigest hashes all verified child lists, held-edge sidecars, settle front
// entries, and named roots in db so every variant asserts byte-for-byte equal
// final roots and verified lists.
func stateDigest(t *testing.T, db *s4db.DB) string {
	t.Helper()
	tx, err := db.NewTransaction(t.Context(), false)
	if err != nil {
		t.Fatalf("digest tx: %v", err)
	}
	defer tx.Discard()
	h := sha256.New()
	for _, kind := range []byte{'c', 'j', 'G', 'R'} {
		err = tx.ScanPrefix(t.Context(), []byte{2, kind}, func(k, v []byte) error {
			_, _ = h.Write(k)
			_, _ = h.Write([]byte{0})
			_, _ = h.Write(v)
			_, _ = h.Write([]byte{1})
			return nil
		})
		if err != nil {
			t.Fatalf("digest scan %q: %v", kind, err)
		}
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// stage2RunResult holds timing, allocation, foreground latency, and progress
// metrics from one Stage 2 front-walk trial.
type stage2RunResult struct {
	wall        time.Duration
	cpu         time.Duration
	allocBytes  uint64
	mallocs     uint64
	peakRSSKiB  int64
	slices      int
	visits      uint64
	proved      uint64
	rewritten   uint64
	pass2Visits uint64
	pass2Proved uint64
	fgOps       int
	fgP50Us     float64
	fgP99Us     float64
	dupStored   uint64
	batchCalls  uint64
	batchRefs   uint64
	getBlock    uint64
	existsBatch uint64
	digest      string
}

// runStage2Once executes one full Stage 2 walk (plus zero-verified second pass)
// on a fresh copy of fix with the given background snapshot cache budget.
func runStage2Once(t *testing.T, fix *benchFixture, bgCacheBytes int, sliceBudget time.Duration, warmFG bool, withConcurrentFG bool) stage2RunResult {
	// Open a fresh copy of the fixture database and atomic Volume.
	t.Helper()
	ctx := t.Context()
	log := logrus.New()
	log.SetLevel(logrus.ErrorLevel)
	le := logrus.NewEntry(log)
	dbPath := filepath.Join(t.TempDir(), "run.s4wave")
	copyFile(t, fix.dbPath, dbPath)
	db, err := s4db.Open(dbPath, s4db.Options{
		CacheBytes:                   benchSmallCacheBytes,
		BackgroundSnapshotCacheBytes: bgCacheBytes,
	})
	if err != nil {
		t.Fatalf("s4db.Open: %v", err)
	}
	defer func() { _ = db.Close() }()
	vol, err := volume_kvtx.NewVolume(
		ctx, "bench/stage2", store_kvkey.NewDefaultKVKey(), db,
		&store_kvtx.Config{}, false, false, nil, nil,
	)
	if err != nil {
		t.Fatalf("NewVolume: %v", err)
	}
	defer func() { _ = vol.Close() }()

	// Pre-warm foreground working set when requested (skipped on cold-start control).
	if warmFG {
		for _, ref := range fix.fgRefs {
			if _, found, err := vol.GetBlock(ctx, ref); err != nil || !found {
				t.Fatalf("warm fg GetBlock: found=%v err=%v", found, err)
			}
		}
	}

	// Wire Spaces around the counting Volume wrapper.
	cvol := &countingVolume{Volume: vol}
	spaces := make([]rootwalk.Space, benchSpacesCount)
	for sp := range benchSpacesCount {
		bucketID := "space-" + strconv.Itoa(sp)
		spaces[sp] = rootwalk.Space{
			World: fix.spaceHead[sp],
			GetRoot: func(ctx context.Context, name string) (*block.BlockRef, error) {
				return vol.GetBucketRoot(ctx, bucketID, name)
			},
			RootBlocks: cvol,
			Cursor: &space_world.ReplayCursor{
				Base: &space_world.InnerState{HeadRefPresence: &space_world.InnerState_HeadRef{HeadRef: fix.spaceBase[sp]}},
				Head: &space_world.InnerState{HeadRefPresence: &space_world.InnerState_HeadRef{HeadRef: fix.spaceHead[sp]}},
			},
		}
	}

	// Start concurrent foreground reader if requested.
	var fgLat []time.Duration
	var fgWg sync.WaitGroup
	fgCtx, fgCancel := context.WithCancel(ctx)
	defer fgCancel()
	if withConcurrentFG {
		fgWg.Add(1)
		go func() {
			defer fgWg.Done()
			idx := 0
			for fgCtx.Err() == nil {
				ref := fix.fgRefs[idx%len(fix.fgRefs)]
				idx++
				t0 := time.Now()
				_, found, err := vol.GetBlock(fgCtx, ref)
				if err != nil {
					if fgCtx.Err() != nil {
						return
					}
					continue
				}
				if found {
					fgLat = append(fgLat, time.Since(t0))
				}
			}
		}()
	}

	// Snapshot GC, CPU, and memory counters before Pass 1.
	runtime.GC()
	var msBefore, msAfter runtime.MemStats
	runtime.ReadMemStats(&msBefore)
	cpuBefore := procCPUTime()
	wallStart := time.Now()

	// Run Pass 1 of Stage 2 across bounded slices under block.WithBackground.
	bgCtx := block.WithBackground(ctx)
	walkFn := rootwalk.OpenFrontWalkerSpaces(le, cvol, cvol, benchLookupType, spaces)
	var res stage2RunResult
	for {
		rebuild, err := vol.OpenListRebuild(bgCtx)
		if err != nil {
			t.Fatalf("OpenListRebuild: %v", err)
		}
		proof, err := walkFn(bgCtx, rebuild, sliceBudget)
		if err != nil {
			t.Fatalf("walk slice: %v", err)
		}
		res.slices++
		res.visits += proof.Read
		res.proved += proof.Proved
		res.rewritten += proof.Rebuild.Rewritten
		if proof.Next == nil {
			break
		}
	}

	// Stop the concurrent foreground reader and capture Pass 1 metrics.
	fgCancel()
	fgWg.Wait()
	res.wall = time.Since(wallStart)
	res.cpu = procCPUTime() - cpuBefore
	runtime.ReadMemStats(&msAfter)
	res.allocBytes = msAfter.TotalAlloc - msBefore.TotalAlloc
	res.mallocs = msAfter.Mallocs - msBefore.Mallocs
	res.peakRSSKiB = peakRSSKiB()
	res.dupStored = cvol.getStoredCalls.Load()
	res.batchCalls = cvol.getStoredBatchCalls.Load()
	res.batchRefs = cvol.getStoredBatchRefs.Load()
	res.getBlock = cvol.getBlockCalls.Load()
	res.existsBatch = cvol.getExistsBatchCalls.Load()
	res.digest = stateDigest(t, db)
	if len(fgLat) > 0 {
		slices.Sort(fgLat)
		res.fgOps = len(fgLat)
		res.fgP50Us = float64(fgLat[len(fgLat)/2].Nanoseconds()) / 1000.0
		p99Idx := min(len(fgLat)-1, int(float64(len(fgLat))*0.99))
		res.fgP99Us = float64(fgLat[p99Idx].Nanoseconds()) / 1000.0
	}

	// Run Pass 2 to confirm zero newly verified lists never skips descendants.
	walkFn2 := rootwalk.OpenFrontWalkerSpaces(le, cvol, cvol, benchLookupType, spaces)
	for {
		rebuild, err := vol.OpenListRebuild(bgCtx)
		if err != nil {
			t.Fatalf("OpenListRebuild pass2: %v", err)
		}
		proof, err := walkFn2(bgCtx, rebuild, 5*time.Second)
		if err != nil {
			t.Fatalf("walk pass2: %v", err)
		}
		res.pass2Visits += proof.Read
		res.pass2Proved += proof.Proved
		if proof.Next == nil {
			break
		}
	}
	return res
}

// scatteredResult holds timing and allocation metrics from a scattered-read control.
type scatteredResult struct {
	wall       time.Duration
	cpu        time.Duration
	allocBytes uint64
	mallocs    uint64
}

// runScatteredControl executes background GetBatch lookups with zero key
// locality to verify that snapshot caching adds no scattered-read regression.
func runScatteredControl(t *testing.T, fix *benchFixture, bgCacheBytes int, singleTx bool) scatteredResult {
	// Open a fresh copy of the fixture database.
	t.Helper()
	ctx := t.Context()
	dbPath := filepath.Join(t.TempDir(), "scattered.s4wave")
	copyFile(t, fix.dbPath, dbPath)
	db, err := s4db.Open(dbPath, s4db.Options{
		CacheBytes:                   benchSmallCacheBytes,
		BackgroundSnapshotCacheBytes: bgCacheBytes,
	})
	if err != nil {
		t.Fatalf("s4db.Open: %v", err)
	}
	defer func() { _ = db.Close() }()

	// Build strided multi-Tx batches or one 512-key 1-touch batch.
	bgCtx := block.WithBackground(ctx)
	n := len(fix.allKeys)
	var batchKeys [][][]byte
	if singleTx {
		ks := make([][]byte, 512)
		step := max(n/len(ks), 1)
		for j := range ks {
			ks[j] = fix.allKeys[(j*step)%n]
		}
		batchKeys = [][][]byte{ks}
	} else {
		const batches = 128
		const width = 64
		const stride = 997
		batchKeys = make([][][]byte, batches)
		pos := 0
		for b := range batches {
			ks := make([][]byte, width)
			for j := range width {
				ks[j] = fix.allKeys[pos%n]
				pos += stride
			}
			batchKeys[b] = ks
		}
	}

	// Execute all scattered batches and measure wall, CPU, and allocations.
	runtime.GC()
	var msBefore, msAfter runtime.MemStats
	runtime.ReadMemStats(&msBefore)
	cpuBefore := procCPUTime()
	wallStart := time.Now()
	for _, ks := range batchKeys {
		tx, err := db.NewTransaction(bgCtx, false)
		if err != nil {
			t.Fatalf("scattered tx: %v", err)
		}
		vals, found, err := tx.(*s4db.Tx).GetBatch(bgCtx, ks)
		tx.Discard()
		if err != nil {
			t.Fatalf("scattered GetBatch: %v", err)
		}
		for j := range ks {
			if !found[j] {
				t.Fatalf("scattered key missing at %d", j)
			}
			_ = vals[j]
		}
	}
	wall := time.Since(wallStart)
	cpu := procCPUTime() - cpuBefore
	runtime.ReadMemStats(&msAfter)
	return scatteredResult{
		wall:       wall,
		cpu:        cpu,
		allocBytes: msAfter.TotalAlloc - msBefore.TotalAlloc,
		mallocs:    msAfter.Mallocs - msBefore.Mallocs,
	}
}

// TestStage2ReadAmpBench sweeps Stage 2 front-walk, cold-start, and scattered
// controls across background snapshot cache budgets when STAGE2_BENCH=1 is set.
func TestStage2ReadAmpBench(t *testing.T) {
	// Skip during ordinary test runs unless explicitly requested.
	if os.Getenv("STAGE2_BENCH") == "" {
		t.Skip("set STAGE2_BENCH=1 to run Stage 2 read-amp benchmark")
	}

	// Build and inspect the on-disk s4db fixture once.
	fix := buildStage2Fixture(t)
	dbCheck, err := s4db.Open(fix.dbPath, s4db.Options{ReadOnly: true, CacheBytes: benchSmallCacheBytes})
	if err != nil {
		t.Fatalf("inspect open: %v", err)
	}
	st, err := dbCheck.Stats(t.Context())
	_ = dbCheck.Close()
	if err != nil {
		t.Fatalf("inspect stats: %v", err)
	}
	t.Logf("FIXTURE keys=%d fileMiB=%.2f liveMiB=%.2f runs=%v memBytes=%d runChunks=%d valChunks=%d",
		st.KeyCount, float64(st.FileBytes)/(1<<20), float64(st.LiveBytes)/(1<<20),
		st.Runs, st.MemtableBytes, st.Chunks.Run, st.Chunks.Value)

	// Sweep disabled, 256 KiB, 1 MiB, and 4 MiB background snapshot caches.
	trials := 3
	if v := os.Getenv("STAGE2_TRIALS"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			trials = n
		}
	}
	type bgCfg struct {
		name  string
		bytes int
	}
	configs := []bgCfg{
		{name: "off", bytes: -1},
		{name: "256K", bytes: 256 << 10},
		{name: "1M", bytes: 1 << 20},
		{name: "4M", bytes: 4 << 20},
	}
	var refDigest string
	for _, cfg := range configs {
		logStage2 := func(label string, budget time.Duration, warmFG, withFG bool) {
			for tr := range trials {
				r := runStage2Once(t, fix, cfg.bytes, budget, warmFG, withFG)
				if refDigest == "" {
					refDigest = r.digest
				} else if r.digest != refDigest {
					t.Fatalf("%s[%s] trial %d digest mismatch: %s != %s", label, cfg.name, tr, r.digest, refDigest)
				}
				t.Logf("STAGE2[%s/%s] trial=%d wallMs=%.2f cpuMs=%.2f allocMiB=%.2f mallocs=%d rssKiB=%d slices=%d visits=%d proved=%d rewr=%d p2Visits=%d p2Proved=%d fgOps=%d fgP50Us=%.1f fgP99Us=%.1f dupStored=%d batchCalls=%d batchRefs=%d getBlk=%d existsBatch=%d digest=%s",
					label, cfg.name, tr,
					float64(r.wall.Nanoseconds())/1e6,
					float64(r.cpu.Nanoseconds())/1e6,
					float64(r.allocBytes)/(1<<20),
					r.mallocs, r.peakRSSKiB,
					r.slices, r.visits, r.proved, r.rewritten,
					r.pass2Visits, r.pass2Proved,
					r.fgOps, r.fgP50Us, r.fgP99Us,
					r.dupStored, r.batchCalls, r.batchRefs, r.getBlock, r.existsBatch, r.digest)
			}
		}

		logStage2("multi-slice-fg", 25*time.Millisecond, true, true)
		logStage2("single-slice-fg", 5*time.Second, true, true)
		logStage2("cold-start", 5*time.Second, false, false)

		for tr := range trials {
			sc := runScatteredControl(t, fix, cfg.bytes, false)
			t.Logf("SCATTERED-MULTI[%s] trial=%d wallMs=%.2f cpuMs=%.2f allocMiB=%.2f mallocs=%d",
				cfg.name, tr,
				float64(sc.wall.Nanoseconds())/1e6,
				float64(sc.cpu.Nanoseconds())/1e6,
				float64(sc.allocBytes)/(1<<20),
				sc.mallocs)
			sc1 := runScatteredControl(t, fix, cfg.bytes, true)
			t.Logf("SCATTERED-1TX[%s] trial=%d wallMs=%.2f cpuMs=%.2f allocMiB=%.2f mallocs=%d",
				cfg.name, tr,
				float64(sc1.wall.Nanoseconds())/1e6,
				float64(sc1.cpu.Nanoseconds())/1e6,
				float64(sc1.allocBytes)/(1<<20),
				sc1.mallocs)
		}
	}
}
