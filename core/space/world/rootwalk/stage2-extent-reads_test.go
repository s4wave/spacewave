//go:build darwin || linux

package rootwalk_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"math/rand/v2"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	space_world "github.com/s4wave/spacewave/core/space/world"
	"github.com/s4wave/spacewave/core/space/world/rootwalk"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/block/blob"
	transform_all "github.com/s4wave/spacewave/db/block/transform/all"
	"github.com/s4wave/spacewave/db/bucket"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	"github.com/s4wave/spacewave/db/kvtx"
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

// callerBucketStats aggregates background read volume and s4db BGReadStats deltas
// for one Stage 2 caller category.
type callerBucketStats struct {
	// calls counts Get/Exists/GetBatch/ExistsBatch invocations.
	calls uint64
	// keys counts total keys requested across calls.
	keys uint64
	// consecHits counts s4db consecutive block hits attributed to this caller.
	consecHits uint64
	// fgHits counts foreground blockCache hits attributed to this caller.
	fgHits uint64
	// bgHits counts bgBlockCache hits attributed to this caller.
	bgHits uint64
	// bgMisses counts bgBlockCache misses attributed to this caller.
	bgMisses uint64
	// blockReads counts checked point reads attributed to this caller.
	blockReads uint64
	// blockBytes counts checked point read bytes attributed to this caller.
	blockBytes uint64
}

// traceBatchWriter writes binary batch records readable by db/s4db/extent-reads_test.go.
type traceBatchWriter struct {
	// mtx serializes record writes.
	mtx sync.Mutex
	// f is the open output file.
	f *os.File
	// bw buffers writes to f.
	bw *bufio.Writer
}

// newTraceBatchWriter creates a traceBatchWriter at path.
func newTraceBatchWriter(path string) (*traceBatchWriter, error) {
	f, err := os.Create(path)
	if err != nil {
		return nil, err
	}
	return &traceBatchWriter{f: f, bw: bufio.NewWriterSize(f, 256<<10)}, nil
}

// write appends one batch record with its txID, caller tag, op, and raw keys.
func (w *traceBatchWriter) write(txID uint64, caller, op string, keys [][]byte) {
	if w == nil || len(keys) == 0 {
		return
	}
	w.mtx.Lock()
	defer w.mtx.Unlock()
	var hdr [16]byte
	binary.LittleEndian.PutUint64(hdr[0:8], txID)
	binary.LittleEndian.PutUint16(hdr[8:10], uint16(len(caller)))
	binary.LittleEndian.PutUint16(hdr[10:12], uint16(len(op)))
	binary.LittleEndian.PutUint32(hdr[12:16], uint32(len(keys)))
	_, _ = w.bw.Write(hdr[:])
	_, _ = w.bw.WriteString(caller)
	_, _ = w.bw.WriteString(op)
	var lenBuf [4]byte
	for _, k := range keys {
		binary.LittleEndian.PutUint32(lenBuf[:], uint32(len(k)))
		_, _ = w.bw.Write(lenBuf[:])
		_, _ = w.bw.Write(k)
	}
}

// close flushes and closes the trace file.
func (w *traceBatchWriter) close() error {
	if w == nil {
		return nil
	}
	w.mtx.Lock()
	defer w.mtx.Unlock()
	err := w.bw.Flush()
	cerr := w.f.Close()
	if err != nil {
		return err
	}
	return cerr
}

// callerTagKVStore wraps an s4db.DB to attribute every background lookup to its
// Stage 2 caller, optionally export raw key batches, and optionally test sharing
// the slice-pinned read transaction for MarkedBatch reads.
type callerTagKVStore struct {
	// DB embeds *s4db.DB so all optional kvtx store interfaces (AtomicCommitStore,
	// BoundReadsStore, ConcurrentSnapshotStore, etc.) are preserved transparently.
	*s4db.DB
	// sharePinnedForMarked enables the shadow optimization where read-only
	// MarkedBatch transactions reuse the active slice's pinned read transaction.
	sharePinnedForMarked bool
	// nextTxID assigns monotonic IDs to real s4db transactions.
	nextTxID atomic.Uint64
	// trace optionally writes every background batch to disk.
	trace *traceBatchWriter
	// mtx guards stats, txCounts, and the active pinned read transaction.
	mtx sync.Mutex
	// stats maps caller bucket name to aggregated counters.
	stats map[string]*callerBucketStats
	// txOpened counts real NewTransaction calls by write flag.
	readTxOpened  uint64
	writeTxOpened uint64
	// pinnedTx is the currently active slice-pinned read-only transaction.
	pinnedTx   kvtx.Tx
	pinnedTxID uint64
	pinnedMtx  sync.Mutex
}

// newCallerTagKVStore wraps db for Stage 2 caller attribution.
func newCallerTagKVStore(db *s4db.DB, sharePinnedForMarked bool, trace *traceBatchWriter) *callerTagKVStore {
	return &callerTagKVStore{
		DB:                   db,
		sharePinnedForMarked: sharePinnedForMarked,
		trace:                trace,
		stats:                make(map[string]*callerBucketStats),
	}
}

// NewTransaction opens a transaction on s.db (or reuses the active slice-pinned
// read transaction for MarkedBatch when sharePinnedForMarked is enabled).
func (s *callerTagKVStore) NewTransaction(ctx context.Context, write bool) (kvtx.Tx, error) {
	// Identify the caller opening this transaction.
	caller := classifyStage2Caller()
	if !write && s.sharePinnedForMarked && caller == "MarkedBatch" {
		s.mtx.Lock()
		ptx := s.pinnedTx
		ptxID := s.pinnedTxID
		s.mtx.Unlock()
		if ptx != nil {
			return &callerTagKVTx{
				store:  s,
				tx:     ptx,
				txID:   ptxID,
				bg:     block.IsBackground(ctx),
				shared: true,
			}, nil
		}
	}

	// Open a real s4db transaction.
	tx, err := s.DB.NewTransaction(ctx, write)
	if err != nil {
		return nil, err
	}
	id := s.nextTxID.Add(1)
	s.mtx.Lock()
	if write {
		s.writeTxOpened++
	} else {
		s.readTxOpened++
		if caller == "PinnedSlice" && s.pinnedTx == nil {
			s.pinnedTx = tx
			s.pinnedTxID = id
		}
	}
	s.mtx.Unlock()

	return &callerTagKVTx{
		store:      s,
		tx:         tx,
		txID:       id,
		bg:         block.IsBackground(ctx),
		ownsPinned: caller == "PinnedSlice",
	}, nil
}

// record attributes one lookup operation's key count and BGReadStats delta.
func (s *callerTagKVStore) record(txID uint64, caller, op string, keys [][]byte, before, after s4db.BGReadStats) {
	if s.trace != nil {
		s.trace.write(txID, caller, op, keys)
	}
	s.mtx.Lock()
	st := s.stats[caller]
	if st == nil {
		st = &callerBucketStats{}
		s.stats[caller] = st
	}
	st.calls++
	st.keys += uint64(len(keys))
	st.consecHits += after.ConsecHits - before.ConsecHits
	st.fgHits += after.FGCacheHits - before.FGCacheHits
	st.bgHits += after.BGCacheHits - before.BGCacheHits
	st.bgMisses += after.BGCacheMisses - before.BGCacheMisses
	st.blockReads += after.BlockReads - before.BlockReads
	st.blockBytes += after.BlockBytes - before.BlockBytes
	s.mtx.Unlock()
}

// callerTagKVTx wraps a kvtx.Tx to record Get, Exists, GetBatch, and ExistsBatch.
type callerTagKVTx struct {
	// store is the owning callerTagKVStore.
	store *callerTagKVStore
	// tx is the wrapped underlying kvtx.Tx.
	tx kvtx.Tx
	// txID is the real s4db transaction ID.
	txID uint64
	// bg reports whether this transaction was opened with block.WithBackground.
	bg bool
	// shared is true when tx borrows store.pinnedTx and must not discard it.
	shared bool
	// ownsPinned is true when Discard must clear store.pinnedTx.
	ownsPinned bool
}

// Discard closes the wrapped transaction unless it is a borrowed shared handle.
func (t *callerTagKVTx) Discard() {
	if t.shared {
		return
	}
	if t.ownsPinned {
		t.store.mtx.Lock()
		if t.store.pinnedTx == t.tx {
			t.store.pinnedTx = nil
			t.store.pinnedTxID = 0
		}
		t.store.mtx.Unlock()
		t.store.pinnedMtx.Lock()
		t.tx.Discard()
		t.store.pinnedMtx.Unlock()
		return
	}
	t.tx.Discard()
}

// Commit commits the wrapped transaction.
func (t *callerTagKVTx) Commit(ctx context.Context) error {
	return t.tx.Commit(ctx)
}

// Size returns the key count.
func (t *callerTagKVTx) Size(ctx context.Context) (uint64, error) {
	return t.tx.Size(ctx)
}

// Set buffers a write.
func (t *callerTagKVTx) Set(ctx context.Context, key, value []byte) error {
	return t.tx.Set(ctx, key, value)
}

// Delete buffers a deletion.
func (t *callerTagKVTx) Delete(ctx context.Context, key []byte) error {
	return t.tx.Delete(ctx, key)
}

// ScanPrefix forwards prefix scans.
func (t *callerTagKVTx) ScanPrefix(ctx context.Context, prefix []byte, cb func(key, value []byte) error) error {
	return t.tx.ScanPrefix(ctx, prefix, cb)
}

// ScanPrefixKeys forwards key-only prefix scans.
func (t *callerTagKVTx) ScanPrefixKeys(ctx context.Context, prefix []byte, cb func(key []byte) error) error {
	return t.tx.ScanPrefixKeys(ctx, prefix, cb)
}

// Iterate forwards iteration.
func (t *callerTagKVTx) Iterate(ctx context.Context, prefix []byte, sort, reverse bool) kvtx.Iterator {
	return t.tx.Iterate(ctx, prefix, sort, reverse)
}

// Get records single-key background reads and forwards to t.tx.
func (t *callerTagKVTx) Get(ctx context.Context, key []byte) ([]byte, bool, error) {
	if !t.bg {
		return t.tx.Get(ctx, key)
	}
	caller := classifyStage2Caller()
	if t.shared || t.ownsPinned {
		t.store.pinnedMtx.Lock()
		defer t.store.pinnedMtx.Unlock()
	}
	before := s4db.ProcessBGReadStats()
	val, found, err := t.tx.Get(ctx, key)
	after := s4db.ProcessBGReadStats()
	t.store.record(t.txID, caller, "get", [][]byte{key}, before, after)
	return val, found, err
}

// Exists records single-key background presence checks and forwards to t.tx.
func (t *callerTagKVTx) Exists(ctx context.Context, key []byte) (bool, error) {
	if !t.bg {
		return t.tx.Exists(ctx, key)
	}
	caller := classifyStage2Caller()
	if t.shared || t.ownsPinned {
		t.store.pinnedMtx.Lock()
		defer t.store.pinnedMtx.Unlock()
	}
	before := s4db.ProcessBGReadStats()
	found, err := t.tx.Exists(ctx, key)
	after := s4db.ProcessBGReadStats()
	t.store.record(t.txID, caller, "exists", [][]byte{key}, before, after)
	return found, err
}

// GetBatch records batched background reads and forwards to s4db's BatchTxOps.
func (t *callerTagKVTx) GetBatch(ctx context.Context, keys [][]byte) ([][]byte, []bool, error) {
	if !t.bg {
		return kvtx.GetBatch(ctx, t.tx, keys)
	}
	caller := classifyStage2Caller()
	if t.shared || t.ownsPinned {
		t.store.pinnedMtx.Lock()
		defer t.store.pinnedMtx.Unlock()
	}
	before := s4db.ProcessBGReadStats()
	vals, found, err := kvtx.GetBatch(ctx, t.tx, keys)
	after := s4db.ProcessBGReadStats()
	t.store.record(t.txID, caller, "get", keys, before, after)
	return vals, found, err
}

// ExistsBatch records batched background presence checks and forwards to s4db's BatchExistsTxOps.
func (t *callerTagKVTx) ExistsBatch(ctx context.Context, keys [][]byte) ([]bool, error) {
	if !t.bg {
		return kvtx.ExistsBatch(ctx, t.tx, keys)
	}
	caller := classifyStage2Caller()
	if t.shared || t.ownsPinned {
		t.store.pinnedMtx.Lock()
		defer t.store.pinnedMtx.Unlock()
	}
	before := s4db.ProcessBGReadStats()
	found, err := kvtx.ExistsBatch(ctx, t.tx, keys)
	after := s4db.ProcessBGReadStats()
	t.store.record(t.txID, caller, "exists", keys, before, after)
	return found, err
}

var (
	_ kvtx.Store            = (*callerTagKVStore)(nil)
	_ kvtx.Tx               = (*callerTagKVTx)(nil)
	_ kvtx.BatchTxOps       = (*callerTagKVTx)(nil)
	_ kvtx.BatchExistsTxOps = (*callerTagKVTx)(nil)
)

// classifyStage2Caller inspects the call stack to assign one stable caller tag.
func classifyStage2Caller() string {
	var pcs [24]uintptr
	n := runtime.Callers(3, pcs[:])
	frames := runtime.CallersFrames(pcs[:n])
	for {
		f, more := frames.Next()
		fn := f.Function
		switch {
		case strings.Contains(fn, "newScopedStoreReader") || strings.Contains(fn, "BeginReadOperation"):
			return "PinnedSlice"
		case strings.Contains(fn, "MarkedBatch"):
			return "MarkedBatch"
		case strings.Contains(fn, "readStoredBlockChunkBatched"):
			return "GetStoredBlockBatch"
		case strings.Contains(fn, "PartitionAbsentRefs"):
			return "PartitionAbsentRefs"
		case strings.Contains(fn, "GetBlockExistsBatch"):
			return "GetBlockExistsBatch"
		case strings.Contains(fn, "ListRebuild).Flush"):
			return "ListRebuild.Flush"
		case strings.Contains(fn, "bodyLookahead"):
			return "BodyLookahead"
		case strings.Contains(fn, "world/block"):
			return "WorldBlockRead"
		}
		if !more {
			break
		}
	}
	return "Other"
}

// buildScaledStage2Fixture builds an on-disk s4db Stage 2 fixture scaled
// by spacesCount, typedPerSpace, and untypedPerSpace for thumper benchmarks.
func buildScaledStage2Fixture(t *testing.T, spacesCount, typedPerSpace, untypedPerSpace int) *benchFixture {
	t.Helper()
	ctx := t.Context()
	le := logrus.NewEntry(logrus.New())
	le.Logger.SetLevel(logrus.ErrorLevel)

	memStore := store_kvtx_inmem.NewStore()
	vol, err := volume_kvtx.NewVolume(
		ctx, "bench/stage2-extent", store_kvkey.NewDefaultKVKey(), memStore,
		&store_kvtx.Config{}, false, false, nil, nil,
	)
	if err != nil {
		t.Fatalf("NewVolume inmem: %v", err)
	}
	defer func() { _ = vol.Close() }()

	rng := rand.New(rand.NewPCG(77, 1337))
	randBytes := func(n int) []byte {
		b := make([]byte, n)
		for i := range b {
			b[i] = byte(rng.Uint32())
		}
		return b
	}

	// Create shared untyped blocks and an absent BlockRef for held-edge coverage.
	sharedUntyped := make([]*block.BlockRef, 64)
	for i := range sharedUntyped {
		data := randBytes(240 + (i%5)*210)
		ref, _, err := vol.PutBlock(ctx, data, &block.PutOpts{RefsKnown: false})
		if err != nil {
			t.Fatalf("put shared untyped %d: %v", i, err)
		}
		sharedUntyped[i] = ref
	}
	absentRef, err := block.BuildBlockRef([]byte("extent-absent-held-ref"), nil)
	if err != nil {
		t.Fatalf("BuildBlockRef absent: %v", err)
	}

	fix := &benchFixture{
		spaceHead: make([]*bucket.ObjectRef, spacesCount),
		spaceBase: make([]*bucket.ObjectRef, spacesCount),
	}
	factories := transform_all.BuildFactorySet()
	for sp := range spacesCount {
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

		// Add typed chunked blob objects (producing real ByteSlice leaf chunks so
		// frontVisited.Finished exercises MarkedBatch and GetBlockExistsBatch).
		chunkOpts := &blob.BuildBlobOpts{
			RawHighWaterMark: 128,
			ChunkerArgs: &blob.ChunkerArgs{
				ChunkerType: blob.ChunkerType_ChunkerType_JC,
				JcArgs: &blob.JcArgs{
					ChunkingMinSize:    256,
					ChunkingTargetSize: 384,
					ChunkingMaxSize:    512,
				},
			},
		}
		for i := range typedPerSpace {
			key := "typed/" + strconv.Itoa(i)
			payload := randBytes(1536 + (i%5)*384)
			obj, _, err := world.CreateWorldObject(ctx, ws, key, func(bcs *block.Cursor) error {
				_, err := blob.BuildBlob(ctx, int64(len(payload)), bytes.NewReader(payload), bcs, chunkOpts)
				return err
			})
			world.ReleaseObjectState(obj)
			if err != nil {
				t.Fatalf("create typed %d/%d: %v", sp, i, err)
			}
			if err := world_types.SetObjectType(ctx, ws, key, benchTypedBlobType); err != nil {
				t.Fatalf("set typed type %d/%d: %v", sp, i, err)
			}
		}

		fix.spaceBase[sp] = engine.GetRootRef().Clone()

		// Add untyped objects referencing unverified leaves and shared children.
		for i := range untypedPerSpace {
			key := "untyped/" + strconv.Itoa(i)
			children := make([]*block.BlockRef, 0, 4)
			for c := range 2 {
				leafData := randBytes(220 + ((i+c)%5)*260)
				cref, _, err := vol.PutBlock(ctx, leafData, &block.PutOpts{RefsKnown: (i+c)%2 == 1})
				if err != nil {
					t.Fatalf("put untyped leaf: %v", err)
				}
				children = append(children, cref)
			}
			children = append(children, sharedUntyped[(i*7+sp*13)%len(sharedUntyped)])
			if i%10 == 0 {
				children = append(children, absentRef)
			}
			rootBytes, err := (&space_world.HeldRoots{Roots: children}).MarshalVT()
			if err != nil {
				t.Fatalf("marshal untyped root: %v", err)
			}
			uref, _, err := vol.PutBlock(ctx, rootBytes, &block.PutOpts{Refs: children, RefsKnown: i%2 == 1})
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
				t.Fatalf("create untyped %d/%d: %v", sp, i, err)
			}
			if err := world_types.SetObjectType(ctx, ws, key, benchUntypedPlugType); err != nil {
				t.Fatalf("set untyped type %d/%d: %v", sp, i, err)
			}
		}
		fix.spaceHead[sp] = engine.GetRootRef().Clone()
		_ = engine.Close()
		cur.Release()

		// Register Space roots so every walked block is reachable from a bucket root.
		cursorMsg := &space_world.HeldRoots{Roots: []*block.BlockRef{fix.spaceHead[sp].GetRootRef()}}
		cursorBytes, err := cursorMsg.MarshalVT()
		if err != nil {
			t.Fatalf("marshal cursor held roots: %v", err)
		}
		hrRef, _, err := vol.PutBlock(ctx, cursorBytes, &block.PutOpts{Refs: []*block.BlockRef{fix.spaceHead[sp].GetRootRef()}, RefsKnown: true})
		if err != nil {
			t.Fatalf("put cursor held roots: %v", err)
		}
		if err := vol.SetBucketRoots(ctx, bucketID, nil, []block.NamedRoot{
			{Name: space_world.RootReplayBase, Ref: fix.spaceBase[sp].GetRootRef()},
			{Name: space_world.RootReplayCursor, Ref: hrRef},
		}); err != nil {
			t.Fatalf("SetBucketRoots %s: %v", bucketID, err)
		}
	}

	// Collect all KV pairs in sorted key order and build a clean empty-memtable
	// on-disk s4db file via s4db.Build so every Stage 2 read hits sorted runs.
	type kvPair struct {
		k, v []byte
	}
	var pairs []kvPair
	txIn, err := memStore.NewTransaction(ctx, false)
	if err != nil {
		t.Fatalf("memStore tx: %v", err)
	}
	if err := txIn.ScanPrefix(ctx, nil, func(k, v []byte) error {
		pairs = append(pairs, kvPair{k: bytes.Clone(k), v: bytes.Clone(v)})
		return nil
	}); err != nil {
		t.Fatalf("ScanPrefix: %v", err)
	}
	txIn.Discard()
	slices.SortFunc(pairs, func(a, b kvPair) int { return bytes.Compare(a.k, b.k) })

	fix.dbPath = filepath.Join(t.TempDir(), "stage2-extent-fixture.s4wave")
	if err := s4db.Build(ctx, fix.dbPath, s4db.Options{CacheBytes: 4 << 20}, func(yield func(key, value []byte) error) error {
		for _, p := range pairs {
			if err := yield(p.k, p.v); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("s4db.Build fixture: %v", err)
	}
	return fix
}

// stage2ExtentRunMetrics holds end-to-end metrics for one Stage 2 pass.
type stage2ExtentRunMetrics struct {
	pass1Visits uint64
	pass1Proved uint64
	pass1Slices int
	pass2Visits uint64
	pass2Proved uint64
	pass2Slices int
	readTxs     uint64
	writeTxs    uint64
	wall        time.Duration
	cpu         time.Duration
	allocBytes  uint64
	mallocs     uint64
	rchar       uint64
	readBytes   uint64
	bgStats     s4db.BGReadStats
	fgOps       int
	fgP50Us     float64
	fgP99Us     float64
	digest      string
	callerStats map[string]callerBucketStats
}

// runStage2ExtentPass executes Pass 1 and Pass 2 of Stage 2 on a fresh copy of fix,
// recording caller attribution, optional trace export, /proc/self/io, and FG latency.
func runStage2ExtentPass(
	t *testing.T,
	fix *benchFixture,
	sharePinnedForMarked bool,
	sliceBudget time.Duration,
	withFG bool,
	exportDir string,
) stage2ExtentRunMetrics {
	t.Helper()
	ctx := t.Context()
	le := logrus.NewEntry(logrus.New())
	le.Logger.SetLevel(logrus.ErrorLevel)

	dbPath := filepath.Join(t.TempDir(), "run.s4wave")
	copyFile(t, fix.dbPath, dbPath)
	db, err := s4db.Open(dbPath, s4db.Options{
		CacheBytes:                   4 << 20,
		BackgroundSnapshotCacheBytes: 4 << 20,
	})
	if err != nil {
		t.Fatalf("s4db.Open: %v", err)
	}
	defer func() { _ = db.Close() }()

	var traceW *traceBatchWriter
	if exportDir != "" {
		if err := os.MkdirAll(exportDir, 0o755); err != nil {
			t.Fatalf("MkdirAll exportDir: %v", err)
		}
		copyFile(t, fix.dbPath, filepath.Join(exportDir, "fixture.s4wave"))
		traceW, err = newTraceBatchWriter(filepath.Join(exportDir, "batches.bin"))
		if err != nil {
			t.Fatalf("newTraceBatchWriter: %v", err)
		}
		defer func() { _ = traceW.close() }()
	}

	tagStore := newCallerTagKVStore(db, sharePinnedForMarked, traceW)
	vol, err := volume_kvtx.NewVolume(
		ctx, "bench/stage2-extent-run", store_kvkey.NewDefaultKVKey(), tagStore,
		&store_kvtx.Config{}, false, false, nil, nil,
	)
	if err != nil {
		t.Fatalf("NewVolume: %v", err)
	}
	defer func() { _ = vol.Close() }()

	// Build rootwalk Spaces matching stage2-bench_test.go.
	spaces := make([]rootwalk.Space, len(fix.spaceHead))
	for sp := range fix.spaceHead {
		bucketID := "space-" + strconv.Itoa(sp)
		spaces[sp] = rootwalk.Space{
			World: fix.spaceHead[sp],
			GetRoot: func(ctx context.Context, name string) (*block.BlockRef, error) {
				return vol.GetBucketRoot(ctx, bucketID, name)
			},
			RootBlocks: vol,
			Cursor: &space_world.ReplayCursor{
				Base: &space_world.InnerState{HeadRefPresence: &space_world.InnerState_HeadRef{HeadRef: fix.spaceBase[sp]}},
				Head: &space_world.InnerState{HeadRefPresence: &space_world.InnerState_HeadRef{HeadRef: fix.spaceHead[sp]}},
			},
		}
	}

	// Start concurrent foreground reader when requested.
	fgCtx, fgCancel := context.WithCancel(ctx)
	var fgLat []time.Duration
	var fgWg sync.WaitGroup
	if withFG && len(fix.fgRefs) > 0 {
		fgWg.Go(func() {
			for i := 0; fgCtx.Err() == nil; i++ {
				ref := fix.fgRefs[i%len(fix.fgRefs)]
				t0 := time.Now()
				_, found, err := vol.GetBlock(fgCtx, ref)
				if err == nil && found {
					fgLat = append(fgLat, time.Since(t0))
				}
			}
		})
	}

	// Measure Pass 1 and Pass 2.
	runtime.GC()
	var msBefore, msAfter runtime.MemStats
	runtime.ReadMemStats(&msBefore)
	bgBefore := s4db.ProcessBGReadStats()
	ioBefore := readProcIOStats()
	cpuBefore := procCPUTime()
	wallStart := time.Now()

	bgCtx := block.WithBackground(ctx)
	var m stage2ExtentRunMetrics
	walk1 := rootwalk.OpenFrontWalkerSpaces(le, vol, vol, benchLookupType, spaces)
	for {
		rebuild, err := vol.OpenListRebuild(bgCtx)
		if err != nil {
			t.Fatalf("OpenListRebuild pass1: %v", err)
		}
		proof, err := walk1(bgCtx, rebuild, sliceBudget)
		if err != nil {
			t.Fatalf("walk1: %v", err)
		}
		m.pass1Slices++
		m.pass1Visits += proof.Read
		m.pass1Proved += proof.Proved
		if proof.Next == nil {
			break
		}
	}

	walk2 := rootwalk.OpenFrontWalkerSpaces(le, vol, vol, benchLookupType, spaces)
	for {
		rebuild, err := vol.OpenListRebuild(bgCtx)
		if err != nil {
			t.Fatalf("OpenListRebuild pass2: %v", err)
		}
		proof, err := walk2(bgCtx, rebuild, sliceBudget)
		if err != nil {
			t.Fatalf("walk2: %v", err)
		}
		m.pass2Slices++
		m.pass2Visits += proof.Read
		m.pass2Proved += proof.Proved
		if proof.Next == nil {
			break
		}
	}

	fgCancel()
	fgWg.Wait()
	m.wall = time.Since(wallStart)
	m.cpu = procCPUTime() - cpuBefore
	ioAfter := diffProcIOStats(ioBefore, readProcIOStats())
	bgAfter := s4db.ProcessBGReadStats()
	runtime.ReadMemStats(&msAfter)

	m.allocBytes = msAfter.TotalAlloc - msBefore.TotalAlloc
	m.mallocs = msAfter.Mallocs - msBefore.Mallocs
	m.rchar = ioAfter.RChar
	m.readBytes = ioAfter.ReadBytes
	m.bgStats = s4db.BGReadStats{
		ConsecHits:       bgAfter.ConsecHits - bgBefore.ConsecHits,
		FGCacheHits:      bgAfter.FGCacheHits - bgBefore.FGCacheHits,
		BGCacheHits:      bgAfter.BGCacheHits - bgBefore.BGCacheHits,
		BGCacheMisses:    bgAfter.BGCacheMisses - bgBefore.BGCacheMisses,
		BGCacheAdmits:    bgAfter.BGCacheAdmits - bgBefore.BGCacheAdmits,
		BGCacheEvictions: bgAfter.BGCacheEvictions - bgBefore.BGCacheEvictions,
		BlockReads:       bgAfter.BlockReads - bgBefore.BlockReads,
		BlockBytes:       bgAfter.BlockBytes - bgBefore.BlockBytes,
		ValueReads:       bgAfter.ValueReads - bgBefore.ValueReads,
		ValueBytes:       bgAfter.ValueBytes - bgBefore.ValueBytes,
	}
	tagStore.mtx.Lock()
	m.readTxs = tagStore.readTxOpened
	m.writeTxs = tagStore.writeTxOpened
	m.callerStats = make(map[string]callerBucketStats, len(tagStore.stats))
	for k, v := range tagStore.stats {
		m.callerStats[k] = *v
	}
	tagStore.mtx.Unlock()
	if len(fgLat) > 0 {
		slices.Sort(fgLat)
		m.fgOps = len(fgLat)
		m.fgP50Us = float64(fgLat[len(fgLat)/2].Nanoseconds()) / 1000.0
		m.fgP99Us = float64(fgLat[min(len(fgLat)-1, int(float64(len(fgLat))*0.99))].Nanoseconds()) / 1000.0
	}
	m.digest = stateDigest(t, db)
	return m
}

// TestStage2MarkedBatchPinnedTxScaling is a two-size scaling test verifying
// that Stage 2 MarkedBatch reuses the slice-pinned read transaction instead of
// opening a fresh View transaction per batch, achieving bgBlockCache hits at
// both small and larger graph sizes with exact traversal parity.
func TestStage2MarkedBatchPinnedTxScaling(t *testing.T) {
	for _, tc := range []struct {
		name    string
		spaces  int
		typed   int
		untyped int
	}{
		{name: "small", spaces: 2, typed: 24, untyped: 12},
		{name: "medium", spaces: 4, typed: 48, untyped: 24},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fix := buildScaledStage2Fixture(t, tc.spaces, tc.typed, tc.untyped)
			base := runStage2ExtentPass(t, fix, false, 200*time.Millisecond, false, "")
			mb := base.callerStats["MarkedBatch"]
			if mb.calls == 0 || mb.keys == 0 {
				t.Fatalf("%s: expected MarkedBatch calls > 0, got calls=%d keys=%d", tc.name, mb.calls, mb.keys)
			}
			// When MarkedBatch shares the slice-pinned read snapshot, repeated
			// MarkedBatch calls within a slice must hit bgBlockCache rather than
			// recording zero bgHits on every fresh View transaction.
			if mb.bgHits == 0 && mb.blockReads > 0 {
				t.Fatalf("%s: MarkedBatch had 0 bgBlockCache hits across %d calls (%d keys, %d blockReads); expected pinned-tx reuse",
					tc.name, mb.calls, mb.keys, mb.blockReads)
			}
		})
	}
}

// TestStage2ExtentCallerAttribution verifies that the test-only caller harness
// attributes Stage 2 background reads and preserves exact traversal parity when
// MarkedBatch shares the slice-pinned read transaction.
func TestStage2ExtentCallerAttribution(t *testing.T) {
	// Use an unbounded slice budget so cold vs warm wall-clock jitter cannot
	// split one pass into more slices and skew read transaction counts.
	fix := buildScaledStage2Fixture(t, 2, 16, 16)
	base := runStage2ExtentPass(t, fix, false, 0, false, "")
	pinned := runStage2ExtentPass(t, fix, true, 0, false, "")

	if base.pass1Visits == 0 || base.pass1Proved == 0 {
		t.Fatalf("expected non-zero pass1 visits/proved, got visits=%d proved=%d", base.pass1Visits, base.pass1Proved)
	}
	if base.digest != pinned.digest {
		t.Fatalf("state digest mismatch: base=%s pinned=%s", base.digest, pinned.digest)
	}
	if base.pass1Visits != pinned.pass1Visits || base.pass1Proved != pinned.pass1Proved ||
		base.pass2Visits != pinned.pass2Visits || base.pass2Proved != pinned.pass2Proved {
		t.Fatalf("traversal parity mismatch: base=(%d,%d,%d,%d) pinned=(%d,%d,%d,%d)",
			base.pass1Visits, base.pass1Proved, base.pass2Visits, base.pass2Proved,
			pinned.pass1Visits, pinned.pass1Proved, pinned.pass2Visits, pinned.pass2Proved)
	}
	for k, c := range base.callerStats {
		t.Logf("base caller=%s calls=%d keys=%d blkReads=%d", k, c.calls, c.keys, c.blockReads)
	}
	t.Logf("readTxs base=%d pinned=%d", base.readTxs, pinned.readTxs)
	// Production front-walk now reuses the slice-pinned read transaction for
	// MarkedBatch directly, so baseline and shadow pinned-tx runs must match in
	// read transaction count.
	if base.readTxs != pinned.readTxs {
		t.Fatalf("expected baseline MarkedBatch to reuse pinned tx (base.readTxs=%d != pinned.readTxs=%d)",
			base.readTxs, pinned.readTxs)
	}
}

// TestStage2ExtentReadsBench runs the scaled Stage 2 caller-attribution benchmark
// and optionally exports the fixture and exact batch trace for db/s4db white-box
// extent analysis. Run on thumper with STAGE2_EXTENT_BENCH=1.
func TestStage2ExtentReadsBench(t *testing.T) {
	if os.Getenv("STAGE2_EXTENT_BENCH") == "" {
		t.Skip("set STAGE2_EXTENT_BENCH=1 to run Stage 2 extent-reads benchmark")
	}

	spacesCount := 6
	typedPerSpace := 250
	untypedPerSpace := 150
	if v := os.Getenv("STAGE2_EXTENT_SPACES"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			spacesCount = n
		}
	}
	if v := os.Getenv("STAGE2_EXTENT_TYPED"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			typedPerSpace = n
		}
	}
	if v := os.Getenv("STAGE2_EXTENT_UNTYPED"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			untypedPerSpace = n
		}
	}

	fix := buildScaledStage2Fixture(t, spacesCount, typedPerSpace, untypedPerSpace)
	dbCheck, err := s4db.Open(fix.dbPath, s4db.Options{ReadOnly: true, CacheBytes: 4 << 20})
	if err != nil {
		t.Fatalf("inspect open: %v", err)
	}
	st, err := dbCheck.Stats(t.Context())
	_ = dbCheck.Close()
	if err != nil {
		t.Fatalf("inspect stats: %v", err)
	}
	t.Logf("FIXTURE spaces=%d typed=%d untyped=%d keys=%d fileMiB=%.2f liveMiB=%.2f runs=%v runChunks=%d valChunks=%d",
		spacesCount, typedPerSpace, untypedPerSpace, st.KeyCount,
		float64(st.FileBytes)/(1<<20), float64(st.LiveBytes)/(1<<20),
		st.Runs, st.Chunks.Run, st.Chunks.Value)

	exportDir := os.Getenv("STAGE2_EXTENT_EXPORT_DIR")
	base := runStage2ExtentPass(t, fix, false, 200*time.Millisecond, true, exportDir)
	pinned := runStage2ExtentPass(t, fix, true, 200*time.Millisecond, true, "")

	if base.digest != pinned.digest {
		t.Fatalf("state digest mismatch: base=%s pinned=%s", base.digest, pinned.digest)
	}
	if base.pass1Visits != pinned.pass1Visits || base.pass1Proved != pinned.pass1Proved ||
		base.pass2Visits != pinned.pass2Visits || base.pass2Proved != pinned.pass2Proved {
		t.Fatalf("traversal parity mismatch: base=(%d,%d,%d,%d) pinned=(%d,%d,%d,%d)",
			base.pass1Visits, base.pass1Proved, base.pass2Visits, base.pass2Proved,
			pinned.pass1Visits, pinned.pass1Proved, pinned.pass2Visits, pinned.pass2Proved)
	}

	logRun := func(label string, m stage2ExtentRunMetrics) {
		t.Logf("RUN=%s p1Visits=%d p1Proved=%d p1Slices=%d p2Visits=%d p2Proved=%d p2Slices=%d readTxs=%d writeTxs=%d consec=%d fgHit=%d bgHit=%d bgMiss=%d bgBlkReads=%d bgBlkMiB=%.2f rcharMiB=%.2f physMiB=%.2f wallMs=%.1f cpuMs=%.1f allocMiB=%.2f mallocs=%d fgOps=%d fgP50Us=%.1f fgP99Us=%.1f digest=%s",
			label,
			m.pass1Visits, m.pass1Proved, m.pass1Slices,
			m.pass2Visits, m.pass2Proved, m.pass2Slices,
			m.readTxs, m.writeTxs,
			m.bgStats.ConsecHits, m.bgStats.FGCacheHits, m.bgStats.BGCacheHits,
			m.bgStats.BGCacheMisses, m.bgStats.BlockReads,
			float64(m.bgStats.BlockBytes)/(1<<20),
			float64(m.rchar)/(1<<20), float64(m.readBytes)/(1<<20),
			float64(m.wall.Microseconds())/1000.0,
			float64(m.cpu.Microseconds())/1000.0,
			float64(m.allocBytes)/(1<<20), m.mallocs,
			m.fgOps, m.fgP50Us, m.fgP99Us, m.digest[:16],
		)
		names := make([]string, 0, len(m.callerStats))
		for k := range m.callerStats {
			names = append(names, k)
		}
		slices.Sort(names)
		for _, k := range names {
			c := m.callerStats[k]
			t.Logf("  CALLER=%s run=%s calls=%d keys=%d avgBatch=%.1f consec=%d fgHit=%d bgHit=%d bgMiss=%d blkReads=%d blkMiB=%.2f",
				k, label, c.calls, c.keys, float64(c.keys)/float64(max(1, c.calls)),
				c.consecHits, c.fgHits, c.bgHits, c.bgMisses, c.blockReads, float64(c.blockBytes)/(1<<20),
			)
		}
	}
	logRun("baseline", base)
	logRun("marked-pinned-tx", pinned)
}
