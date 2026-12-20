//go:build darwin || linux

package rootwalk_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	space_world "github.com/s4wave/spacewave/core/space/world"
	"github.com/s4wave/spacewave/core/space/world/rootwalk"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/block/blob"
	block_gc "github.com/s4wave/spacewave/db/block/gc"
	"github.com/s4wave/spacewave/db/block/refscan"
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
	"github.com/s4wave/spacewave/db/world/refwalk"
	world_types "github.com/s4wave/spacewave/db/world/types"
	"github.com/s4wave/spacewave/net/hash"
	"github.com/sirupsen/logrus"
)

const (
	// shadowAltBlobType is a second registered type name for multi-type parity tests.
	shadowAltBlobType = "bench.alt.blob"
)

// procIOStats holds process-level I/O byte counters from Linux /proc/self/io.
type procIOStats struct {
	// Supported is true when /proc/self/io was readable.
	Supported bool
	// RChar is total logical bytes passed to read syscalls.
	RChar uint64
	// WChar is total logical bytes passed to write syscalls.
	WChar uint64
	// ReadBytes is storage-layer bytes fetched from block devices.
	ReadBytes uint64
	// WriteBytes is storage-layer bytes sent to block devices.
	WriteBytes uint64
}

// readProcIOStats reads Linux /proc/self/io when present on the host.
func readProcIOStats() procIOStats {
	// Skip silently on hosts without procfs (such as macOS).
	raw, err := os.ReadFile("/proc/self/io")
	if err != nil {
		return procIOStats{}
	}

	// Parse rchar, wchar, read_bytes, and write_bytes fields.
	st := procIOStats{Supported: true}
	for _, line := range strings.Split(string(raw), "\n") {
		parts := strings.SplitN(line, ":", 2)
		if len(parts) != 2 {
			continue
		}
		val, perr := strconv.ParseUint(strings.TrimSpace(parts[1]), 10, 64)
		if perr != nil {
			continue
		}
		switch strings.TrimSpace(parts[0]) {
		case "rchar":
			st.RChar = val
		case "wchar":
			st.WChar = val
		case "read_bytes":
			st.ReadBytes = val
		case "write_bytes":
			st.WriteBytes = val
		}
	}
	return st
}

// diffProcIOStats computes the non-negative delta between two /proc/self/io snapshots.
func diffProcIOStats(before, after procIOStats) procIOStats {
	if !before.Supported || !after.Supported {
		return procIOStats{}
	}
	return procIOStats{
		Supported:  true,
		RChar:      after.RChar - before.RChar,
		WChar:      after.WChar - before.WChar,
		ReadBytes:  after.ReadBytes - before.ReadBytes,
		WriteBytes: after.WriteBytes - before.WriteBytes,
	}
}

// shadowFixture holds a read-only on-disk s4db Stage 2 fixture and its Space metadata.
type shadowFixture struct {
	// dbPath is the path to the immutable s4db fixture file.
	dbPath string
	// spaceHead holds each Space's head World ObjectRef.
	spaceHead []*bucket.ObjectRef
	// spaceBase holds each Space's base World ObjectRef.
	spaceBase []*bucket.ObjectRef
	// fgRefs holds foreground hot block refs for concurrent latency measurements.
	fgRefs []*block.BlockRef
	// multiTypeRef is a block ref reached both as a typed Blob and via untyped scan.
	multiTypeRef *block.BlockRef
}

// buildShadowFixture builds a read-only s4db fixture with multiple Spaces,
// shared branches, typed and untyped objects, a block reached under multiple
// types, absent held-edge refs, and named roots.
func buildShadowFixture(t *testing.T, spacesCount, typedPerSpace, untypedPerSpace, quadsPerSpace int) *shadowFixture {
	// Build all blocks inside an in-memory Volume before packing a clean s4db file.
	t.Helper()
	ctx := t.Context()
	log := logrus.New()
	log.SetLevel(logrus.ErrorLevel)
	le := logrus.NewEntry(log)
	memStore := store_kvtx_inmem.NewStore()
	vol, err := volume_kvtx.NewVolume(
		ctx, "bench/stage2-shadow", store_kvkey.NewDefaultKVKey(), memStore,
		&store_kvtx.Config{}, false, false, nil, nil,
	)
	if err != nil {
		t.Fatalf("NewVolume inmem: %v", err)
	}
	defer func() { _ = vol.Close() }()

	// Create shared untyped blocks and an absent held-edge target reused across Spaces.
	rng := rand.New(rand.NewPCG(77, 1337))
	randBytes := func(n int) []byte {
		b := make([]byte, n)
		for i := range b {
			b[i] = byte(rng.Uint32())
		}
		return b
	}
	sharedUntyped := make([]*block.BlockRef, 64)
	for i := range sharedUntyped {
		sz := 220 + (i%5)*210
		ref, _, err := vol.PutBlock(ctx, randBytes(sz), &block.PutOpts{RefsKnown: false})
		if err != nil {
			t.Fatalf("put shared untyped %d: %v", i, err)
		}
		sharedUntyped[i] = ref
	}
	absentRef, err := block.BuildBlockRef([]byte("shadow-absent-held-edge"), nil)
	if err != nil {
		t.Fatalf("build absent ref: %v", err)
	}

	// Build each Space with shared typed blobs, untyped HeldRoots, and multi-type overlap.
	fix := &shadowFixture{
		spaceHead: make([]*bucket.ObjectRef, spacesCount),
		spaceBase: make([]*bucket.ObjectRef, spacesCount),
	}
	factories := transform_all.BuildFactorySet()
	var sharedTypedRef *block.BlockRef
	for sp := range spacesCount {
		bucketID := "shadow-space-" + strconv.Itoa(sp)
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

		// Add typed blob objects, reusing the first blob root across Spaces and untyped scans.
		for i := range typedPerSpace {
			key := "typed/" + strconv.Itoa(i)
			chunkSize := 240 + (i%6)*220
			payload := randBytes(chunkSize * 2)
			obj, _, err := world.CreateWorldObject(ctx, ws, key, func(bcs *block.Cursor) error {
				// Reuse the shared typed blob root across Spaces or build a fresh blob.
				if i == 0 && sharedTypedRef != nil {
					bcs.SetRefAtCursor(sharedTypedRef, true)
					return nil
				}
				_, berr := blob.BuildBlobWithBytes(ctx, payload, bcs)
				return berr
			})
			if err != nil {
				world.ReleaseObjectState(obj)
				t.Fatalf("create typed obj %d/%d: %v", sp, i, err)
			}
			if i == 0 && sharedTypedRef == nil {
				objRef, _, rerr := obj.GetRootRef(ctx)
				if rerr != nil {
					world.ReleaseObjectState(obj)
					t.Fatalf("get typed obj root %d/%d: %v", sp, i, rerr)
				}
				sharedTypedRef = objRef.GetRootRef().Clone()
				fix.multiTypeRef = sharedTypedRef
			}
			world.ReleaseObjectState(obj)
			typeName := benchTypedBlobType
			if i == 0 && sp > 0 {
				typeName = shadowAltBlobType
			}
			if err := world_types.SetObjectType(ctx, ws, key, typeName); err != nil {
				t.Fatalf("set typed type %d/%d: %v", sp, i, err)
			}
		}

		// Snapshot a base World midway so Base and Head share subtrees.
		fix.spaceBase[sp] = engine.GetRootRef().Clone()

		// Add untyped HeldRoots objects including a direct reference to sharedTypedRef.
		for i := range untypedPerSpace {
			key := "untyped/" + strconv.Itoa(i)
			children := make([]*block.BlockRef, 0, 5)
			for c := range 2 {
				sz := 200 + ((i+c)%5)*260
				known := (i+c)%2 == 1
				cref, _, err := vol.PutBlock(ctx, randBytes(sz), &block.PutOpts{RefsKnown: known})
				if err != nil {
					t.Fatalf("put untyped leaf: %v", err)
				}
				children = append(children, cref)
			}
			children = append(children, sharedUntyped[(i*7+sp*13)%len(sharedUntyped)])
			if i == 0 && sharedTypedRef != nil {
				children = append(children, sharedTypedRef)
			}
			if i%10 == 0 {
				children = append(children, absentRef)
			}
			rootMsg := &space_world.HeldRoots{Roots: children}
			rootBytes, err := rootMsg.MarshalVT()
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
				t.Fatalf("create untyped obj %d/%d: %v", sp, i, err)
			}
			if err := world_types.SetObjectType(ctx, ws, key, benchUntypedPlugType); err != nil {
				t.Fatalf("set untyped type %d/%d: %v", sp, i, err)
			}
		}

		// Add graph quads linking typed and untyped objects.
		for i := range quadsPerSpace {
			subj := "typed/" + strconv.Itoa(i%max(1, typedPerSpace))
			obj := "untyped/" + strconv.Itoa((i*3)%max(1, untypedPerSpace))
			q := world.NewGraphQuadWithKeys(subj, "<rel-"+strconv.Itoa(i%17)+">", obj, "")
			if err := ws.SetGraphQuad(ctx, q); err != nil {
				t.Fatalf("set quad %d/%d: %v", sp, i, err)
			}
		}

		// Record named roots for Base and Cursor so rootwalk visits both.
		head := engine.GetRootRef().Clone()
		fix.spaceHead[sp] = head
		_ = engine.Close()
		cur.Release()
		hr := &space_world.HeldRoots{Roots: []*block.BlockRef{head.GetRootRef(), fix.spaceBase[sp].GetRootRef()}}
		hrBytes, err := hr.MarshalVT()
		if err != nil {
			t.Fatalf("marshal cursor held roots: %v", err)
		}
		hrRef, _, err := vol.PutBlock(ctx, hrBytes, &block.PutOpts{Refs: hr.GetRoots(), RefsKnown: false})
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

	// Collect all KV pairs and build a clean read-only s4db file on disk.
	type kvPair struct {
		k []byte
		v []byte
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

	// Pack the sorted KV pairs into an immutable on-disk s4db file.
	dbPath := filepath.Join(t.TempDir(), "shadow-fixture.s4wave")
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

// shadowLookupType resolves both primary and alternate typed Blob names.
func shadowLookupType(_ context.Context, typeID string) (blocktype.BlockType, error) {
	if typeID == benchTypedBlobType || typeID == shadowAltBlobType {
		return blocktype.New[blob.Blob](typeID), nil
	}
	return nil, nil
}

// shadowWalkResult holds parity digests, frontier counts, and resource metrics
// from one read-only Stage 2 shadow walk pass.
type shadowWalkResult struct {
	// wall is total elapsed wall-clock time for the pass.
	wall time.Duration
	// cpu is process user+sys CPU time consumed during the pass.
	cpu time.Duration
	// allocBytes is cumulative heap allocations during the pass.
	allocBytes uint64
	// mallocs is cumulative heap allocation count during the pass.
	mallocs uint64
	// peakHeapInuseBytes is the peak sampled HeapInuse during the pass.
	peakHeapInuseBytes uint64
	// retainedHeapBytes is HeapAlloc after runtime.GC() while vis is still live.
	retainedHeapBytes uint64
	// peakRSSKiB is the process peak RSS reported by getrusage.
	peakRSSKiB int64
	// slices is the number of bounded slices executed.
	slices int
	// visits is the total number of root and block visits verified.
	visits uint64
	// rootVisits is the number of named-root visits verified.
	rootVisits uint64
	// blockVisits is the number of graph block visits verified.
	blockVisits uint64
	// proofs is the total number of proof records emitted into the shadow ledger.
	proofs uint64
	// proofDigest is the SHA-256 hex digest over every sorted shadow proof record.
	proofDigest string
	// spaceCheckpoints records cumulative visits at the completion of each Space.
	spaceCheckpoints []uint64
	// bgBlockReads is the delta in s4db background verified block reads.
	bgBlockReads uint64
	// bgBlockBytes is the delta in s4db background verified block bytes read.
	bgBlockBytes uint64
	// bgValueReads is the delta in s4db background external value reads.
	bgValueReads uint64
	// bgValueBytes is the delta in s4db background external value bytes read.
	bgValueBytes uint64
	// procIO is the /proc/self/io byte delta on Linux hosts.
	procIO procIOStats
	// spill is the final spillVisited statistics snapshot when using spillVisited.
	spill spillStats
	// fgOps is the number of concurrent foreground GetBlock ops completed.
	fgOps int
	// fgP50Us is the median concurrent foreground GetBlock latency in microseconds.
	fgP50Us float64
	// fgP99Us is the p99 concurrent foreground GetBlock latency in microseconds.
	fgP99Us float64
	// visitedRefs holds every distinct visited BlockRef when collectRefs is enabled.
	visitedRefs []*block.BlockRef
}

// hashProofRecord appends one canonical shadow proof record to records.
func formatShadowProof(kind string, ref *block.BlockRef, typ string, walkRefs, heldRefs, named []*block.BlockRef) string {
	// Format ref, type, and sorted edge digests into one deterministic record string.
	var sb strings.Builder
	sb.WriteString(kind)
	sb.WriteByte('|')
	sb.WriteString(ref.MarshalString())
	sb.WriteByte('|')
	sb.WriteString(typ)
	sb.WriteByte('|')
	writeRefs := func(refs []*block.BlockRef) {
		strs := make([]string, len(refs))
		for i, r := range refs {
			strs[i] = r.MarshalString()
		}
		slices.Sort(strs)
		for i, s := range strs {
			if i > 0 {
				sb.WriteByte(',')
			}
			sb.WriteString(s)
		}
	}

	// Emit sorted walk refs, held refs, and named extras.
	writeRefs(walkRefs)
	sb.WriteByte('|')
	writeRefs(heldRefs)
	sb.WriteByte('|')
	writeRefs(named)
	return sb.String()
}

// runReadOnlyShadowWalk executes a strictly read-only Stage 2 shadow walk over
// spaces using vis, verifying identical proof logic without publishing proofs
// or mutating storage.
func runReadOnlyShadowWalk(
	ctx context.Context,
	le *logrus.Entry,
	blocks block.StoreOps,
	stored block_gc.StoredBlockReader,
	lookup refwalk.LookupBlockType,
	spaces []rootwalk.Space,
	vis refwalk.Visited,
	sliceBudget time.Duration,
	maxSlices int,
	collectRefs bool,
	fgVol block.StoreOps,
	fgRefs []*block.BlockRef,
) (shadowWalkResult, error) {
	// Configure a Walker with untyped scanning and the caller's Visited backend.
	walker := refwalk.NewWalker(le, blocks, lookup)
	walker.ScanUntyped()
	walker.VisitIn(vis)
	defer walker.Close()

	// Collect proofs and optional distinct refs in memory with zero store writes.
	var (
		res       shadowWalkResult
		proofs    []string
		curBlocks = blocks
		seenRefs  map[string]*block.BlockRef
	)
	if collectRefs {
		seenRefs = make(map[string]*block.BlockRef)
	}
	recordRef := func(r *block.BlockRef) {
		if !collectRefs || r == nil {
			return
		}
		mk := r.MarshalString()
		if _, ok := seenRefs[mk]; !ok {
			seenRefs[mk] = r
		}
	}

	visitor := rootwalk.Visitor{
		Root: func(_ context.Context, rb rootwalk.RootBlock) error {
			if !rb.Found || rb.DecodeErr != nil {
				return nil
			}
			res.visits++
			res.rootVisits++
			res.proofs++
			recordRef(rb.Ref)
			proofs = append(proofs, formatShadowProof("R", rb.Ref, rb.Type, rb.Refs, nil, nil))
			return nil
		},
		Blocks: func(vctx context.Context, batch []refwalk.Visit) error {
			for _, rd := range batch {
				if !rd.Found || rd.Unsure || rd.DecodeErr != nil {
					continue
				}
				res.visits++
				res.blockVisits++
				recordRef(rd.Node.Ref)

				var list []*block.BlockRef
				var hasList bool
				if rd.Node.Untyped != "" && stored != nil {
					if rd.HasStored {
						list, hasList = rd.StoredRefs, rd.RefsSource.Recorded()
					} else {
						sb, err := stored.GetStoredBlock(vctx, rd.Node.Ref)
						if err != nil {
							return err
						}
						if sb == nil {
							continue
						}
						list, hasList = sb.Refs, sb.RefsSource.Recorded()
					}
				}
				known := func(context.Context, refscan.Hit) (bool, error) { return false, nil }
				proof, err := refwalk.VerifyBlockRefs(vctx, rd, list, hasList, known)
				if err != nil {
					return err
				}
				if proof.Cause != "" {
					continue
				}
				if rd.Node.Untyped != "" && len(proof.Refs) != 0 && curBlocks != nil {
					walk, held, err := refwalk.PartitionAbsentRefs(vctx, proof.Refs, curBlocks.GetBlockExistsBatch, nil)
					if err != nil {
						return err
					}
					proof.Refs = walk
					proof.Held = append(proof.Held, held...)
				}
				typ := ""
				if rd.Node.Ctor != nil {
					typ = reflect.TypeOf(rd.Node.Ctor()).String()
				}
				res.proofs++
				proofs = append(proofs, formatShadowProof("B", rd.Node.Ref, typ, proof.Refs, proof.Held, proof.Named))
			}
			return nil
		},
	}

	// Start an optional concurrent foreground reader to measure foreground latency impact.
	var (
		fgLat []time.Duration
		fgWg  sync.WaitGroup
	)
	fgCtx, fgCancel := context.WithCancel(ctx)
	defer fgCancel()
	if fgVol != nil && len(fgRefs) > 0 {
		fgWg.Add(1)
		go func() {
			defer fgWg.Done()
			idx := 0
			for fgCtx.Err() == nil {
				ref := fgRefs[idx%len(fgRefs)]
				idx++
				t0 := time.Now()
				_, found, err := fgVol.GetBlock(fgCtx, ref)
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

	// Snapshot baseline CPU, memory, s4db read, and Linux procfs I/O counters.
	runtime.GC()
	var msBefore, msNow, msAfter runtime.MemStats
	runtime.ReadMemStats(&msBefore)
	peakHeap := msBefore.HeapInuse
	bgBefore := s4db.ProcessBGReadStats()
	ioBefore := readProcIOStats()
	cpuBefore := procCPUTime()
	wallStart := time.Now()

	// Step through every Space in bounded slices under block.WithBackground.
	bgCtx := block.WithBackground(ctx)
	spaceIdx := 0
	var sess *rootwalk.Session
	for spaceIdx < len(spaces) {
		if err := bgCtx.Err(); err != nil {
			fgCancel()
			fgWg.Wait()
			return shadowWalkResult{}, err
		}
		if maxSlices > 0 && res.slices >= maxSlices {
			fgCancel()
			fgWg.Wait()
			return shadowWalkResult{}, context.Canceled
		}

		// Pin one bounded read scope per slice and release it when the slice ends.
		scoped, release, err := blocks.BeginReadOperation(bgCtx)
		if err != nil {
			fgCancel()
			fgWg.Wait()
			return shadowWalkResult{}, err
		}
		curBlocks = scoped
		walker.SetStore(scoped)

		var deadline time.Time
		if sliceBudget > 0 {
			deadline = time.Now().Add(sliceBudget)
		}
		stepped := false
		var stepErr error
		for spaceIdx < len(spaces) {
			if err := bgCtx.Err(); err != nil {
				stepErr = err
				break
			}
			if sess == nil {
				sess = rootwalk.NewSession(walker, spaces[spaceIdx], visitor)
			}
			var rem time.Duration
			if !deadline.IsZero() {
				rem = time.Until(deadline)
				if rem <= 0 {
					if stepped {
						break
					}
					rem = time.Nanosecond
				}
			}
			stepped = true
			done, err := sess.Step(bgCtx, rem)
			if err != nil {
				stepErr = err
				break
			}
			if !done {
				break
			}
			sess = nil
			spaceIdx++
			res.spaceCheckpoints = append(res.spaceCheckpoints, res.visits)
		}
		walker.Close()
		walker.SetStore(blocks)
		release()
		curBlocks = blocks
		res.slices++
		runtime.ReadMemStats(&msNow)
		if msNow.HeapInuse > peakHeap {
			peakHeap = msNow.HeapInuse
		}
		if stepErr != nil {
			fgCancel()
			fgWg.Wait()
			return shadowWalkResult{}, stepErr
		}
	}

	// Stop the foreground reader and record final resource metrics before releasing vis.
	fgCancel()
	fgWg.Wait()
	res.wall = time.Since(wallStart)
	res.cpu = procCPUTime() - cpuBefore
	ioAfter := readProcIOStats()
	bgAfter := s4db.ProcessBGReadStats()
	runtime.ReadMemStats(&msAfter)
	if msAfter.HeapInuse > peakHeap {
		peakHeap = msAfter.HeapInuse
	}
	res.allocBytes = msAfter.TotalAlloc - msBefore.TotalAlloc
	res.mallocs = msAfter.Mallocs - msBefore.Mallocs
	res.peakHeapInuseBytes = peakHeap
	res.peakRSSKiB = peakRSSKiB()
	res.bgBlockReads = bgAfter.BlockReads - bgBefore.BlockReads
	res.bgBlockBytes = bgAfter.BlockBytes - bgBefore.BlockBytes
	res.bgValueReads = bgAfter.ValueReads - bgBefore.ValueReads
	res.bgValueBytes = bgAfter.ValueBytes - bgBefore.ValueBytes
	res.procIO = diffProcIOStats(ioBefore, ioAfter)
	if sv, ok := vis.(*spillVisited); ok {
		res.spill = sv.Stats()
	}
	if len(fgLat) > 0 {
		slices.Sort(fgLat)
		res.fgOps = len(fgLat)
		res.fgP50Us = float64(fgLat[len(fgLat)/2].Nanoseconds()) / 1000.0
		p99Idx := min(len(fgLat)-1, int(float64(len(fgLat))*0.99))
		res.fgP99Us = float64(fgLat[p99Idx].Nanoseconds()) / 1000.0
	}

	// Compute the canonical sorted proof digest and drop temporary proof slices before measuring retained heap.
	slices.Sort(proofs)
	h := sha256.New()
	for _, p := range proofs {
		_, _ = h.Write([]byte(p))
		_, _ = h.Write([]byte{'\n'})
	}
	res.proofDigest = hex.EncodeToString(h.Sum(nil))[:24]
	proofs = nil
	if collectRefs {
		res.visitedRefs = make([]*block.BlockRef, 0, len(seenRefs))
		for _, r := range seenRefs {
			res.visitedRefs = append(res.visitedRefs, r)
		}
		seenRefs = nil
	}

	// Measure post-GC net retained heap attributable to vis while keeping it alive.
	runtime.GC()
	var msRetained runtime.MemStats
	runtime.ReadMemStats(&msRetained)
	if msRetained.HeapAlloc > msBefore.HeapAlloc {
		res.retainedHeapBytes = msRetained.HeapAlloc - msBefore.HeapAlloc
	}
	runtime.KeepAlive(vis)
	return res, nil
}

// openReadOnlyShadowSpaces opens fix.dbPath strictly read-only and wires rootwalk.Spaces.
func openReadOnlyShadowSpaces(t *testing.T, fix *shadowFixture) (*s4db.DB, *volume_kvtx.Volume, []rootwalk.Space) {
	// Open the s4db fixture in strict ReadOnly mode so zero storage writes can happen.
	t.Helper()
	ctx := t.Context()
	db, err := s4db.Open(fix.dbPath, s4db.Options{
		ReadOnly:                     true,
		CacheBytes:                   benchSmallCacheBytes,
		BackgroundSnapshotCacheBytes: 4 << 20,
	})
	if err != nil {
		t.Fatalf("s4db.Open ReadOnly: %v", err)
	}
	vol, err := volume_kvtx.NewVolume(
		ctx, "bench/stage2-shadow", store_kvkey.NewDefaultKVKey(), db,
		&store_kvtx.Config{}, false, false, nil, nil,
	)
	if err != nil {
		_ = db.Close()
		t.Fatalf("NewVolume ReadOnly: %v", err)
	}

	// Wire each Space against the read-only Volume.
	spaces := make([]rootwalk.Space, len(fix.spaceHead))
	for sp := range fix.spaceHead {
		bucketID := "shadow-space-" + strconv.Itoa(sp)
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
	return db, vol, spaces
}

// TestStage2ShadowVisitedParity verifies exact reached-set, multi-type, fallback-key,
// and proof parity between MemVisited and bounded-RAM spillVisited across flushes
// and k-way compactions.
func TestStage2ShadowVisitedParity(t *testing.T) {
	// Exercise fast keys, slow non-32-byte keys, nil ref, >64 types, and multi-type merges across spills.
	ctx := t.Context()
	mem := refwalk.NewMemVisited()
	spill := newSpillVisited(t.TempDir(), 4<<10)
	defer func() { _ = spill.Close() }()

	makeFastRef := func(id uint64) *block.BlockRef {
		d := make([]byte, 32)
		binary.LittleEndian.PutUint64(d[:8], id)
		d[31] = byte(id)
		return &block.BlockRef{Hash: &hash.Hash{HashType: hash.HashType_HashType_BLAKE3, Hash: d}}
	}
	makeSlowRef := func(id uint64) *block.BlockRef {
		d := make([]byte, 20)
		binary.LittleEndian.PutUint64(d[:8], id)
		return &block.BlockRef{Hash: &hash.Hash{HashType: hash.HashType_HashType_SHA1, Hash: d}}
	}

	// Finish 400 keys across scan, typeA, and typeB so bits merge across multiple runs and compactions.
	var checkRefs []*block.BlockRef
	for i := range uint64(400) {
		r := makeFastRef(i)
		if i%17 == 0 {
			r = makeSlowRef(i)
		}
		checkRefs = append(checkRefs, r)
		if err := mem.Finish(ctx, refwalk.VisitKey{Ref: r, Type: ""}); err != nil {
			t.Fatal(err)
		}
		if err := spill.Finish(ctx, refwalk.VisitKey{Ref: r, Type: ""}); err != nil {
			t.Fatal(err)
		}
	}
	for i := uint64(0); i < 400; i += 2 {
		if err := mem.Finish(ctx, refwalk.VisitKey{Ref: checkRefs[i], Type: "pkg.TypeA"}); err != nil {
			t.Fatal(err)
		}
		if err := spill.Finish(ctx, refwalk.VisitKey{Ref: checkRefs[i], Type: "pkg.TypeA"}); err != nil {
			t.Fatal(err)
		}
	}
	for i := uint64(0); i < 400; i += 3 {
		if err := mem.Finish(ctx, refwalk.VisitKey{Ref: checkRefs[i], Type: "pkg.TypeB"}); err != nil {
			t.Fatal(err)
		}
		if err := spill.Finish(ctx, refwalk.VisitKey{Ref: checkRefs[i], Type: "pkg.TypeB"}); err != nil {
			t.Fatal(err)
		}
	}
	var nilRef *block.BlockRef
	if err := mem.Finish(ctx, refwalk.VisitKey{Ref: nilRef, Type: "pkg.NilType"}); err != nil {
		t.Fatal(err)
	}
	if err := spill.Finish(ctx, refwalk.VisitKey{Ref: nilRef, Type: "pkg.NilType"}); err != nil {
		t.Fatal(err)
	}
	st := spill.Stats()
	if st.Flushes < 4 || st.Compactions < 1 {
		t.Fatalf("expected multiple flushes and at least 1 compaction, got flushes=%d compactions=%d", st.Flushes, st.Compactions)
	}

	// Verify batched Finished and Reached agree for every key, type, nil ref, and absent ref.
	var batchKeys []refwalk.VisitKey
	for _, r := range checkRefs {
		batchKeys = append(batchKeys,
			refwalk.VisitKey{Ref: r, Type: ""},
			refwalk.VisitKey{Ref: r, Type: "pkg.TypeA"},
			refwalk.VisitKey{Ref: r, Type: "pkg.TypeB"},
			refwalk.VisitKey{Ref: r, Type: "pkg.NeverSeen"},
		)
	}
	batchKeys = append(batchKeys,
		refwalk.VisitKey{Ref: nilRef, Type: "pkg.NilType"},
		refwalk.VisitKey{Ref: nilRef, Type: ""},
		refwalk.VisitKey{Ref: makeFastRef(99999), Type: "pkg.TypeA"},
	)
	wantDone, err := mem.Finished(ctx, batchKeys)
	if err != nil {
		t.Fatal(err)
	}
	gotDone, err := spill.Finished(ctx, batchKeys)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(wantDone, gotDone) {
		t.Fatalf("Finished batch mismatch between MemVisited and spillVisited")
	}
	for _, r := range append(checkRefs, nilRef, makeFastRef(99999)) {
		wt, ws, err := mem.Reached(ctx, r)
		if err != nil {
			t.Fatal(err)
		}
		gt, gs, err := spill.Reached(ctx, r)
		if err != nil {
			t.Fatal(err)
		}
		if wt != gt || ws != gs {
			t.Fatalf("Reached(%s) = (%v,%v), want (%v,%v)", r.MarshalString(), gt, gs, wt, ws)
		}
	}

	// Verify >64 distinct types fails identically on spillVisited.
	typeLimit := newSpillVisited(t.TempDir(), 4<<10)
	defer func() { _ = typeLimit.Close() }()
	r0 := makeFastRef(1)
	for i := range 63 {
		if err := typeLimit.Finish(ctx, refwalk.VisitKey{Ref: r0, Type: fmt.Sprintf("t%d", i)}); err != nil {
			t.Fatalf("type %d unexpected err: %v", i, err)
		}
	}
	if err := typeLimit.Finish(ctx, refwalk.VisitKey{Ref: r0, Type: "t63-overflow"}); err == nil {
		t.Fatalf("expected error on 65th type name")
	}

	// Run full read-only Stage 2 shadow walk parity over a multi-Space s4db fixture.
	fix := buildShadowFixture(t, 2, 40, 25, 60)
	log := logrus.New()
	log.SetLevel(logrus.ErrorLevel)
	le := logrus.NewEntry(log)

	db1, vol1, spaces1 := openReadOnlyShadowSpaces(t, fix)
	baseVis := refwalk.NewMemVisited()
	baseRes, err := runReadOnlyShadowWalk(ctx, le, vol1, vol1, shadowLookupType, spaces1, baseVis, 0, 0, true, nil, nil)
	_ = vol1.Close()
	_ = db1.Close()
	if err != nil {
		t.Fatalf("baseline shadow walk: %v", err)
	}

	db2, vol2, spaces2 := openReadOnlyShadowSpaces(t, fix)
	defer func() { _ = vol2.Close(); _ = db2.Close() }()
	spillVis := newSpillVisited(t.TempDir(), 8<<10)
	defer func() { _ = spillVis.Close() }()
	spillRes, err := runReadOnlyShadowWalk(ctx, le, vol2, vol2, shadowLookupType, spaces2, spillVis, 0, 0, true, nil, nil)
	if err != nil {
		t.Fatalf("spill shadow walk: %v", err)
	}

	// Confirm identical visits, proofs, Space checkpoints, multi-type reach, and Reached sets.
	if spillRes.visits != baseRes.visits || spillRes.proofs != baseRes.proofs || spillRes.proofDigest != baseRes.proofDigest {
		t.Fatalf("shadow parity mismatch: spill=(visits=%d proofs=%d digest=%s) base=(visits=%d proofs=%d digest=%s)",
			spillRes.visits, spillRes.proofs, spillRes.proofDigest,
			baseRes.visits, baseRes.proofs, baseRes.proofDigest)
	}
	if !slices.Equal(spillRes.spaceCheckpoints, baseRes.spaceCheckpoints) {
		t.Fatalf("space checkpoints mismatch: spill=%v base=%v", spillRes.spaceCheckpoints, baseRes.spaceCheckpoints)
	}
	if spillRes.spill.Flushes == 0 {
		t.Fatalf("expected spill flushes > 0 at 8 KiB budget")
	}
	mtTyped, mtScanned, err := spillVis.Reached(ctx, fix.multiTypeRef)
	if err != nil || !mtTyped || !mtScanned {
		t.Fatalf("multiTypeRef Reached = (%v,%v,%v), want (true,true,nil)", mtTyped, mtScanned, err)
	}
	for _, r := range baseRes.visitedRefs {
		wt, ws, err := baseVis.Reached(ctx, r)
		if err != nil {
			t.Fatal(err)
		}
		gt, gs, err := spillVis.Reached(ctx, r)
		if err != nil {
			t.Fatal(err)
		}
		if wt != gt || ws != gs {
			t.Fatalf("fixture Reached(%s) = (%v,%v), want (%v,%v)", r.MarshalString(), gt, gs, wt, ws)
		}
	}
}

// TestStage2ShadowCancelAndRestart verifies that early cancellation aborts the
// shadow walk cleanly, cleans up spill files, and a restarted pass matches MemVisited.
func TestStage2ShadowCancelAndRestart(t *testing.T) {
	// Build a small read-only fixture and capture the MemVisited baseline.
	ctx := t.Context()
	fix := buildShadowFixture(t, 2, 35, 20, 40)
	log := logrus.New()
	log.SetLevel(logrus.ErrorLevel)
	le := logrus.NewEntry(log)

	dbBase, volBase, spacesBase := openReadOnlyShadowSpaces(t, fix)
	baseRes, err := runReadOnlyShadowWalk(ctx, le, volBase, volBase, shadowLookupType, spacesBase, refwalk.NewMemVisited(), 0, 0, false, nil, nil)
	_ = volBase.Close()
	_ = dbBase.Close()
	if err != nil {
		t.Fatalf("baseline walk: %v", err)
	}

	// Cancel a sliced spill walk after 1 slice and verify clean abort.
	spillDir := t.TempDir()
	dbCancel, volCancel, spacesCancel := openReadOnlyShadowSpaces(t, fix)
	cancelVis := newSpillVisited(spillDir, 4<<10)
	_, err = runReadOnlyShadowWalk(ctx, le, volCancel, volCancel, shadowLookupType, spacesCancel, cancelVis, time.Millisecond, 1, false, nil, nil)
	_ = volCancel.Close()
	_ = dbCancel.Close()
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled on early stop, got %v", err)
	}

	// Close the cancelled spillVisited and confirm zero temporary files remain.
	if err := cancelVis.Close(); err != nil {
		t.Fatalf("close cancelled spillVisited: %v", err)
	}
	leftover, err := os.ReadDir(spillDir)
	if err != nil {
		t.Fatalf("readdir spillDir: %v", err)
	}
	if len(leftover) != 0 {
		t.Fatalf("expected 0 leftover spill files after Close, got %d", len(leftover))
	}

	// Verify an already-cancelled context aborts spillVisited operations immediately.
	deadCtx, deadCancel := context.WithCancel(ctx)
	deadCancel()
	deadVis := newSpillVisited(spillDir, 4<<10)
	defer func() { _ = deadVis.Close() }()
	if err := deadVis.Finish(deadCtx, refwalk.VisitKey{Ref: fix.multiTypeRef, Type: ""}); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled from Finish, got %v", err)
	}

	// Restart a fresh shadow pass and confirm exact parity with MemVisited.
	dbRestart, volRestart, spacesRestart := openReadOnlyShadowSpaces(t, fix)
	defer func() { _ = volRestart.Close(); _ = dbRestart.Close() }()
	restartVis := newSpillVisited(spillDir, 4<<10)
	defer func() { _ = restartVis.Close() }()
	restartRes, err := runReadOnlyShadowWalk(ctx, le, volRestart, volRestart, shadowLookupType, spacesRestart, restartVis, 10*time.Millisecond, 0, false, nil, nil)
	if err != nil {
		t.Fatalf("restarted walk: %v", err)
	}
	if restartRes.visits != baseRes.visits || restartRes.proofDigest != baseRes.proofDigest {
		t.Fatalf("restarted walk mismatch: got=(visits=%d digest=%s) want=(visits=%d digest=%s)",
			restartRes.visits, restartRes.proofDigest, baseRes.visits, baseRes.proofDigest)
	}
}

// TestStage2ShadowFailClosed verifies that write I/O failures, lost spill files,
// truncated spill files, and bit-flipped spill blocks all fail closed.
func TestStage2ShadowFailClosed(t *testing.T) {
	// Helper to build deterministic 32-byte BlockRefs.
	ctx := t.Context()
	makeRef := func(id uint64) *block.BlockRef {
		d := make([]byte, 32)
		binary.LittleEndian.PutUint64(d[:8], id)
		return &block.BlockRef{Hash: &hash.Hash{HashType: hash.HashType_HashType_BLAKE3, Hash: d}}
	}

	// Verify write I/O error aborts Finish and latches fail-closed state.
	t.Run("WriteIOError", func(t *testing.T) {
		v := newSpillVisited(t.TempDir(), 4<<10)
		defer func() { _ = v.Close() }()
		v.injectWriteErr = errors.New("injected disk full")
		v.injectAfterWrites = 1
		var gotErr error
		for i := range uint64(300) {
			if err := v.Finish(ctx, refwalk.VisitKey{Ref: makeRef(i), Type: ""}); err != nil {
				gotErr = err
				break
			}
		}
		if gotErr == nil {
			t.Fatalf("expected injected write error during spill")
		}
		if _, err := v.Finished(ctx, []refwalk.VisitKey{{Ref: makeRef(0), Type: ""}}); err == nil {
			t.Fatalf("expected Finished to fail closed after write error")
		}
		if _, _, err := v.Reached(ctx, makeRef(0)); err == nil {
			t.Fatalf("expected Reached to fail closed after write error")
		}
	})

	// Verify an unlinked spill run file fails closed on Finished and Reached.
	t.Run("LostSpillFile", func(t *testing.T) {
		v := newSpillVisited(t.TempDir(), 4<<10)
		defer func() { _ = v.Close() }()
		for i := range uint64(120) {
			if err := v.Finish(ctx, refwalk.VisitKey{Ref: makeRef(i), Type: "t"}); err != nil {
				t.Fatal(err)
			}
		}
		if len(v.runs) == 0 {
			t.Fatalf("expected at least one spill run")
		}
		if err := os.Remove(v.runs[0].path); err != nil {
			t.Fatal(err)
		}
		if _, err := v.Finished(ctx, []refwalk.VisitKey{{Ref: makeRef(0), Type: "t"}}); err == nil {
			t.Fatalf("expected Finished to fail closed on missing spill file")
		}
		if _, _, err := v.Reached(ctx, makeRef(0)); err == nil {
			t.Fatalf("expected Reached to fail closed after lost spill file")
		}
	})

	// Verify a corrupted spill payload fails CRC32C and latches fail-closed.
	t.Run("CorruptedSpillFile", func(t *testing.T) {
		v := newSpillVisited(t.TempDir(), 4<<10)
		defer func() { _ = v.Close() }()
		for i := range uint64(120) {
			if err := v.Finish(ctx, refwalk.VisitKey{Ref: makeRef(i), Type: "t"}); err != nil {
				t.Fatal(err)
			}
		}
		raw, err := os.ReadFile(v.runs[0].path)
		if err != nil {
			t.Fatal(err)
		}
		raw[8] ^= 0xff
		if err := os.WriteFile(v.runs[0].path, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := v.Finished(ctx, []refwalk.VisitKey{{Ref: makeRef(0), Type: "t"}}); err == nil {
			t.Fatalf("expected Finished to fail closed on corrupted spill block")
		}
	})

	// Verify a truncated spill file fails size verification and latches fail-closed.
	t.Run("TruncatedSpillFile", func(t *testing.T) {
		v := newSpillVisited(t.TempDir(), 4<<10)
		defer func() { _ = v.Close() }()
		for i := range uint64(120) {
			if err := v.Finish(ctx, refwalk.VisitKey{Ref: makeRef(i), Type: "t"}); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.Truncate(v.runs[0].path, v.runs[0].fileBytes-10); err != nil {
			t.Fatal(err)
		}
		if _, _, err := v.Reached(ctx, makeRef(0)); err == nil {
			t.Fatalf("expected Reached to fail closed on truncated spill file")
		}
	})
}

// runLargeDAGBench exercises MemVisited vs spillVisited at high block cardinality
// with heavy shared-branch DAG fan-in and multi-type visits at identical frontier progress.
func runLargeDAGBench(t *testing.T, totalBlocks int, budgets []int64, trials int) {
	// Pre-generate deterministic 32-byte refs and a multi-type shared-branch DAG order.
	t.Helper()
	ctx := t.Context()
	refs := make([]*block.BlockRef, totalBlocks)
	for i := range totalBlocks {
		d := make([]byte, 32)
		binary.LittleEndian.PutUint64(d[:8], uint64(i+1))
		binary.LittleEndian.PutUint64(d[8:16], uint64(i+1)*0x9e3779b97f4a7c15)
		refs[i] = &block.BlockRef{Hash: &hash.Hash{HashType: hash.HashType_HashType_BLAKE3, Hash: d}}
	}

	// Simulate refwalk's exact batch-Finished + Finish access pattern across 2 passes of
	// shared branches and 2 types (scan "" and typed Blob) in fixed 64-key batches.
	const batchSize = 64
	runPass := func(vis refwalk.Visited) (shadowWalkResult, error) {
		runtime.GC()
		var msBefore, msNow, msAfter runtime.MemStats
		runtime.ReadMemStats(&msBefore)
		peakHeap := msBefore.HeapInuse
		ioBefore := readProcIOStats()
		cpuBefore := procCPUTime()
		wallStart := time.Now()

		rng := rand.New(rand.NewPCG(2026, 1220))
		keys := make([]refwalk.VisitKey, 0, batchSize)
		var (
			visits      uint64
			skipped     uint64
			proofHasher = sha256.New()
			idxBuf      [8]byte
		)
		// Walk 2.5x totalBlocks edge encounters: unique first visits, shared DAG revisits,
		// and 20% multi-type visits on already-scanned blocks.
		totalSteps := totalBlocks*2 + totalBlocks/2
		for step := 0; step < totalSteps; step += batchSize {
			keys = keys[:0]
			for j := range batchSize {
				s := step + j
				if s >= totalSteps {
					break
				}
				var refIdx int
				var typ string
				if s < totalBlocks {
					refIdx = s
					typ = ""
				} else if s < totalBlocks*2 {
					// Shared-branch revisit across the graph.
					refIdx = rng.IntN(totalBlocks)
					if s%5 == 0 {
						typ = benchTypedBlobType
					}
				} else {
					// Second-Space shared revisit probing both scan and typed masks.
					refIdx = rng.IntN(totalBlocks)
					if s%2 == 0 {
						typ = benchTypedBlobType
					}
				}
				keys = append(keys, refwalk.VisitKey{Ref: refs[refIdx], Type: typ})
			}
			done, err := vis.Finished(ctx, keys)
			if err != nil {
				return shadowWalkResult{}, err
			}
			for i, k := range keys {
				if done[i] {
					skipped++
					continue
				}
				visits++
				if err := vis.Finish(ctx, k); err != nil {
					return shadowWalkResult{}, err
				}
				binary.LittleEndian.PutUint64(idxBuf[:], visits)
				_, _ = proofHasher.Write(idxBuf[:])
				_, _ = proofHasher.Write(k.Ref.GetHash().GetHash()[:8])
				_, _ = proofHasher.Write([]byte(k.Type))
			}
			if (step/batchSize)%256 == 0 {
				runtime.ReadMemStats(&msNow)
				if msNow.HeapInuse > peakHeap {
					peakHeap = msNow.HeapInuse
				}
			}
		}

		wall := time.Since(wallStart)
		cpu := procCPUTime() - cpuBefore
		ioAfter := readProcIOStats()
		runtime.ReadMemStats(&msAfter)
		if msAfter.HeapInuse > peakHeap {
			peakHeap = msAfter.HeapInuse
		}

		// Capture spill counters and post-GC net retained heap while vis is live.
		var spStats spillStats
		if sv, ok := vis.(*spillVisited); ok {
			spStats = sv.Stats()
		}
		runtime.GC()
		var msRetained runtime.MemStats
		runtime.ReadMemStats(&msRetained)
		var netRetained uint64
		if msRetained.HeapAlloc > msBefore.HeapAlloc {
			netRetained = msRetained.HeapAlloc - msBefore.HeapAlloc
		}
		runtime.KeepAlive(vis)
		return shadowWalkResult{
			wall:               wall,
			cpu:                cpu,
			allocBytes:         msAfter.TotalAlloc - msBefore.TotalAlloc,
			mallocs:            msAfter.Mallocs - msBefore.Mallocs,
			peakHeapInuseBytes: peakHeap,
			retainedHeapBytes:  netRetained,
			peakRSSKiB:         peakRSSKiB(),
			visits:             visits,
			proofs:             skipped,
			proofDigest:        hex.EncodeToString(proofHasher.Sum(nil))[:24],
			procIO:             diffProcIOStats(ioBefore, ioAfter),
			spill:              spStats,
		}, nil
	}

	// Run MemVisited baseline and every spillVisited RAM budget, asserting exact digest parity.
	var refDigest string
	var refVisits uint64
	for tr := range trials {
		vis := refwalk.NewMemVisited()
		r, err := runPass(vis)
		if err != nil {
			t.Fatalf("large-dag mem trial %d: %v", tr, err)
		}
		if refDigest == "" {
			refDigest = r.proofDigest
			refVisits = r.visits
		} else if r.proofDigest != refDigest || r.visits != refVisits {
			t.Fatalf("large-dag mem trial %d mismatch", tr)
		}
		t.Logf("LARGE_DAG[mem] blocks=%d trial=%d wallMs=%.2f cpuMs=%.2f allocMiB=%.2f peakHeapMiB=%.2f retainedHeapMiB=%.2f visits=%d skipped=%d procRCharMiB=%.2f procWCharMiB=%.2f digest=%s",
			totalBlocks, tr,
			float64(r.wall.Nanoseconds())/1e6, float64(r.cpu.Nanoseconds())/1e6,
			float64(r.allocBytes)/(1<<20), float64(r.peakHeapInuseBytes)/(1<<20), float64(r.retainedHeapBytes)/(1<<20),
			r.visits, r.proofs,
			float64(r.procIO.RChar)/(1<<20), float64(r.procIO.WChar)/(1<<20), r.proofDigest)
	}
	for _, budget := range budgets {
		label := fmt.Sprintf("%dK", budget>>10)
		if budget >= 1<<20 {
			label = fmt.Sprintf("%dM", budget>>20)
		}
		for tr := range trials {
			vis := newSpillVisited(t.TempDir(), budget)
			r, err := runPass(vis)
			_ = vis.Close()
			if err != nil {
				t.Fatalf("large-dag spill[%s] trial %d: %v", label, tr, err)
			}
			if r.proofDigest != refDigest || r.visits != refVisits {
				t.Fatalf("large-dag spill[%s] trial %d parity mismatch: got=(%d,%s) want=(%d,%s)",
					label, tr, r.visits, r.proofDigest, refVisits, refDigest)
			}
			t.Logf("LARGE_DAG[spill-%s] blocks=%d trial=%d wallMs=%.2f cpuMs=%.2f allocMiB=%.2f peakHeapMiB=%.2f retainedHeapMiB=%.2f visits=%d skipped=%d flushes=%d compactions=%d spillWriteMiB=%.2f spillReadMiB=%.2f spillBlkReads=%d spillOpens=%d bloomSkips=%d bloomFP=%d spillDiskPeakMiB=%.2f metaKiB=%.1f procRCharMiB=%.2f procWCharMiB=%.2f digest=%s",
				label, totalBlocks, tr,
				float64(r.wall.Nanoseconds())/1e6, float64(r.cpu.Nanoseconds())/1e6,
				float64(r.allocBytes)/(1<<20), float64(r.peakHeapInuseBytes)/(1<<20), float64(r.retainedHeapBytes)/(1<<20),
				r.visits, r.proofs,
				r.spill.Flushes, r.spill.Compactions,
				float64(r.spill.BytesWritten)/(1<<20), float64(r.spill.BytesRead)/(1<<20),
				r.spill.BlockReads, r.spill.FileOpens, r.spill.BloomSkips, r.spill.BloomFalsePos,
				float64(r.spill.DiskPeakBytes)/(1<<20), float64(r.spill.MetaBytes)/1024.0,
				float64(r.procIO.RChar)/(1<<20), float64(r.procIO.WChar)/(1<<20), r.proofDigest)
		}
	}
}

// TestStage2ShadowBench runs the full read-only Stage 2 shadow walk benchmark
// comparing MemVisited against fixed-RAM exact spillVisited across s4db-world
// and large-dag workloads when STAGE2_SHADOW_BENCH=1 is set.
func TestStage2ShadowBench(t *testing.T) {
	// Skip during ordinary test runs unless explicitly requested.
	if os.Getenv("STAGE2_SHADOW_BENCH") == "" {
		t.Skip("set STAGE2_SHADOW_BENCH=1 to run Stage 2 shadow visited benchmark")
	}

	// Read optional trial and scale overrides from environment.
	trials := 3
	if v := os.Getenv("STAGE2_SHADOW_TRIALS"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			trials = n
		}
	}
	largeBlocks := 200000
	if v := os.Getenv("STAGE2_LARGE_BLOCKS"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			largeBlocks = n
		}
	}

	// Workload 1: Realistic read-only s4db multi-Space Stage 2 shadow walk with concurrent FG reader.
	fix := buildShadowFixture(t, 4, 900, 500, 1800)
	dbCheck, err := s4db.Open(fix.dbPath, s4db.Options{ReadOnly: true, CacheBytes: benchSmallCacheBytes})
	if err != nil {
		t.Fatalf("inspect s4db: %v", err)
	}
	st, err := dbCheck.Stats(t.Context())
	_ = dbCheck.Close()
	if err != nil {
		t.Fatalf("inspect stats: %v", err)
	}
	t.Logf("SHADOW_FIXTURE keys=%d fileMiB=%.2f liveMiB=%.2f runs=%v",
		st.KeyCount, float64(st.FileBytes)/(1<<20), float64(st.LiveBytes)/(1<<20), st.Runs)

	ctx := t.Context()
	log := logrus.New()
	log.SetLevel(logrus.ErrorLevel)
	le := logrus.NewEntry(log)

	type variant struct {
		name   string
		budget int64
	}
	variants := []variant{
		{name: "mem", budget: 0},
		{name: "spill-64K", budget: 64 << 10},
		{name: "spill-256K", budget: 256 << 10},
		{name: "spill-1M", budget: 1 << 20},
	}
	var refDigest string
	var refVisits uint64
	for _, vr := range variants {
		for tr := range trials {
			db, vol, spaces := openReadOnlyShadowSpaces(t, fix)
			for _, ref := range fix.fgRefs {
				if _, found, err := vol.GetBlock(ctx, ref); err != nil || !found {
					_ = vol.Close()
					_ = db.Close()
					t.Fatalf("warm fg GetBlock: found=%v err=%v", found, err)
				}
			}
			var vis refwalk.Visited
			var sv *spillVisited
			if vr.budget == 0 {
				vis = refwalk.NewMemVisited()
			} else {
				sv = newSpillVisited(t.TempDir(), vr.budget)
				vis = sv
			}
			r, err := runReadOnlyShadowWalk(ctx, le, vol, vol, shadowLookupType, spaces, vis, 25*time.Millisecond, 0, false, vol, fix.fgRefs)
			if sv != nil {
				_ = sv.Close()
			}
			_ = vol.Close()
			_ = db.Close()
			if err != nil {
				t.Fatalf("s4db-world[%s] trial %d: %v", vr.name, tr, err)
			}
			if refDigest == "" {
				refDigest = r.proofDigest
				refVisits = r.visits
			} else if r.proofDigest != refDigest || r.visits != refVisits {
				t.Fatalf("s4db-world[%s] trial %d parity mismatch: got=(%d,%s) want=(%d,%s)",
					vr.name, tr, r.visits, r.proofDigest, refVisits, refDigest)
			}
			t.Logf("S4DB_WORLD[%s] trial=%d wallMs=%.2f cpuMs=%.2f allocMiB=%.2f peakHeapMiB=%.2f retainedHeapMiB=%.2f slices=%d visits=%d proofs=%d bgBlkReads=%d bgBlkMiB=%.2f bgValMiB=%.2f flushes=%d compactions=%d spillWriteMiB=%.2f spillReadMiB=%.2f spillBlkReads=%d bloomSkips=%d bloomFP=%d spillDiskPeakMiB=%.2f metaKiB=%.1f procRCharMiB=%.2f procWCharMiB=%.2f fgOps=%d fgP50Us=%.1f fgP99Us=%.1f digest=%s",
				vr.name, tr,
				float64(r.wall.Nanoseconds())/1e6, float64(r.cpu.Nanoseconds())/1e6,
				float64(r.allocBytes)/(1<<20), float64(r.peakHeapInuseBytes)/(1<<20), float64(r.retainedHeapBytes)/(1<<20),
				r.slices, r.visits, r.proofs,
				r.bgBlockReads, float64(r.bgBlockBytes)/(1<<20), float64(r.bgValueBytes)/(1<<20),
				r.spill.Flushes, r.spill.Compactions,
				float64(r.spill.BytesWritten)/(1<<20), float64(r.spill.BytesRead)/(1<<20),
				r.spill.BlockReads, r.spill.BloomSkips, r.spill.BloomFalsePos,
				float64(r.spill.DiskPeakBytes)/(1<<20), float64(r.spill.MetaBytes)/1024.0,
				float64(r.procIO.RChar)/(1<<20), float64(r.procIO.WChar)/(1<<20),
				r.fgOps, r.fgP50Us, r.fgP99Us, r.proofDigest)
		}
	}

	// Workload 2: High-cardinality shared-branch multi-type DAG scaling comparison.
	runLargeDAGBench(t, largeBlocks, []int64{256 << 10, 1 << 20, 4 << 20}, trials)
}
