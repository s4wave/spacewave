package kvtx

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/block"
	block_gc "github.com/s4wave/spacewave/db/block/gc"
	"github.com/s4wave/spacewave/db/s4db"
)

// TestAdoptPerfComparison measures adoption CPU, s4db read amplification,
// memory, wall time, and concurrent foreground latency in both synchronous
// and paced background modes on a representative DAG fixture.
func TestAdoptPerfComparison(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping adoption perf fixture in short mode")
	}

	for _, tc := range []struct {
		name  string
		paced bool
	}{
		{name: "sync", paced: false},
		{name: "background_paced", paced: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runAdoptPerfFixture(t, tc.paced)
		})
	}
}

// runAdoptPerfFixture builds a 50,200-block / 330,000-edge DAG in s4db with a
// 4 MiB foreground cache, runs Adopt alongside a foreground read+write
// workload, logs all metrics, and verifies exact counts via Audit.
func runAdoptPerfFixture(t *testing.T, paced bool) {
	// Build a 50,200-block / 330,000-edge DAG with a 4 MiB foreground cache.
	t.Helper()
	ctx := t.Context()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "adopt-perf.s4db")
	db, err := s4db.Open(dbPath, s4db.Options{
		CacheBytes: 4 << 20,
	})
	if err != nil {
		t.Fatalf("s4db.Open: %v", err)
	}
	setUnadopted(t, db)
	v, _ := openUnadoptedVolume(t, db)

	const (
		numLeaves   = 40000
		numInternal = 10000
		fanout      = 32
	)
	leaves := make([]*block.BlockRef, numLeaves)
	leafEntries := make([]*block.PutBatchEntry, 0, 512)
	for i := range numLeaves {
		data := make([]byte, 256)
		binary.LittleEndian.PutUint64(data[0:8], uint64(i))
		binary.LittleEndian.PutUint64(data[8:16], 0xdeadbeefcafebabe)
		bref, err := block.BuildBlockRef(data, nil)
		if err != nil {
			t.Fatal(err)
		}
		leaves[i] = bref
		leafEntries = append(leafEntries, &block.PutBatchEntry{
			Ref:       bref,
			Data:      data,
			RefsKnown: true,
		})
		if len(leafEntries) == 512 || i == numLeaves-1 {
			if _, err := v.PutBlockBatch(ctx, leafEntries); err != nil {
				t.Fatalf("PutBlockBatch leaves: %v", err)
			}
			leafEntries = leafEntries[:0]
		}
	}

	internals := make([]*block.BlockRef, numInternal)
	internalEntries := make([]*block.PutBatchEntry, 0, 256)
	rng := uint64(0x123456789abcdef0)
	nextRand := func() uint64 {
		// Deterministic xorshift64 for repeatable DAG fanout.
		rng ^= rng << 13
		rng ^= rng >> 7
		rng ^= rng << 17
		return rng
	}
	for i := range numInternal {
		refs := make([]*block.BlockRef, 0, fanout)
		seen := make(map[int]struct{}, fanout)
		for j := range 4 {
			idx := i*4 + j
			seen[idx] = struct{}{}
			refs = append(refs, leaves[idx])
		}
		for len(refs) < fanout {
			var idx int
			if len(refs) < 18 {
				idx = int(nextRand() % 2000)
			} else {
				idx = int(nextRand() % numLeaves)
			}
			if _, ok := seen[idx]; ok {
				continue
			}
			seen[idx] = struct{}{}
			refs = append(refs, leaves[idx])
		}
		data := make([]byte, 128)
		binary.LittleEndian.PutUint64(data[0:8], uint64(i))
		binary.LittleEndian.PutUint64(data[8:16], 0xfeedface01020304)
		bref, err := block.BuildBlockRef(data, nil)
		if err != nil {
			t.Fatal(err)
		}
		internals[i] = bref
		internalEntries = append(internalEntries, &block.PutBatchEntry{
			Ref:       bref,
			Data:      data,
			Refs:      refs,
			RefsKnown: true,
		})
		if len(internalEntries) == 256 || i == numInternal-1 {
			if _, err := v.PutBlockBatch(ctx, internalEntries); err != nil {
				t.Fatalf("PutBlockBatch internal: %v", err)
			}
			internalEntries = internalEntries[:0]
		}
	}

	const numRoots = 200
	const internalsPerRoot = numInternal / numRoots
	roots := make([]block.NamedRoot, 0, numRoots)
	rootEntries := make([]*block.PutBatchEntry, 0, numRoots)
	for i := range numRoots {
		refs := internals[i*internalsPerRoot : (i+1)*internalsPerRoot]
		data := make([]byte, 96)
		binary.LittleEndian.PutUint64(data[0:8], uint64(i))
		binary.LittleEndian.PutUint64(data[8:16], 0xc0ffee1122334455)
		bref, err := block.BuildBlockRef(data, nil)
		if err != nil {
			t.Fatal(err)
		}
		rootEntries = append(rootEntries, &block.PutBatchEntry{
			Ref:       bref,
			Data:      data,
			Refs:      refs,
			RefsKnown: true,
		})
		roots = append(roots, block.NamedRoot{
			Name: fmt.Sprintf("root-%04d", i),
			Ref:  bref,
		})
	}
	if err := v.SetBucketRoots(ctx, "bench", rootEntries, roots); err != nil {
		t.Fatalf("SetBucketRoots: %v", err)
	}

	// Close and reopen so memtable flushes to runs on disk and caches start cold.
	if err := v.Close(); err != nil {
		t.Fatalf("Close 1: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("db.Close 1: %v", err)
	}

	db, err = s4db.Open(dbPath, s4db.Options{
		CacheBytes: 4 << 20,
	})
	if err != nil {
		t.Fatalf("s4db.Open 2: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	setUnadopted(t, db)
	v, vclk := openUnadoptedVolume(t, db)

	// Start a concurrent foreground workload (reads + small writes every 5ms).
	fgCtx, fgCancel := context.WithCancel(ctx)
	var fgWG sync.WaitGroup
	var fgLatMu sync.Mutex
	var fgReadLat []time.Duration
	var fgWriteLat []time.Duration
	var fgErr atomic.Value

	fgWG.Add(1)
	go func() {
		defer fgWG.Done()
		ticker := time.NewTicker(5 * time.Millisecond)
		defer ticker.Stop()
		var seq uint64
		var prevFgRef *block.BlockRef
		for {
			select {
			case <-fgCtx.Done():
				return
			case <-ticker.C:
			}
			seq++
			t0 := time.Now()
			_, ok, err := v.GetBlock(fgCtx, leaves[seq%numLeaves])
			dt := time.Since(t0)
			if err != nil && fgCtx.Err() == nil {
				fgErr.Store(err)
				return
			}
			if fgCtx.Err() == nil && ok {
				fgLatMu.Lock()
				fgReadLat = append(fgReadLat, dt)
				fgLatMu.Unlock()
			}
			if seq%4 == 0 {
				buf := make([]byte, 64)
				binary.LittleEndian.PutUint64(buf[0:8], seq)
				binary.LittleEndian.PutUint64(buf[8:16], 0xabcdef1234567890)
				ref, err := block.BuildBlockRef(buf, nil)
				if err != nil {
					fgErr.Store(err)
					return
				}
				wt0 := time.Now()
				err = v.SetBucketRoots(fgCtx, "fg", []*block.PutBatchEntry{{
					Ref:       ref,
					Data:      buf,
					RefsKnown: true,
				}}, []block.NamedRoot{{Name: "fg-live", Previous: prevFgRef, Ref: ref}})
				wdt := time.Since(wt0)
				if err == nil {
					prevFgRef = ref
				}
				if err != nil && fgCtx.Err() == nil {
					fgErr.Store(err)
					return
				}
				if fgCtx.Err() == nil {
					fgLatMu.Lock()
					fgWriteLat = append(fgWriteLat, wdt)
					fgLatMu.Unlock()
				}
			}
		}
	}()

	// Snapshot counters before Adopt.
	runtime.GC()
	var msBefore, msAfter runtime.MemStats
	runtime.ReadMemStats(&msBefore)
	var ruBefore, ruAfter syscall.Rusage
	_ = syscall.Getrusage(syscall.RUSAGE_SELF, &ruBefore)
	bgBefore := s4db.ProcessBGReadStats()
	hBefore := db.HandleReadStats()

	adoptCtx := ctx
	if paced {
		adoptCtx = withBackgroundAdopt(ctx)
	}
	wallStart := time.Now()
	res, err := v.Adopt(adoptCtx)
	wallDur := time.Since(wallStart)

	fgCancel()
	fgWG.Wait()
	if err != nil {
		t.Fatalf("Adopt: %v", err)
	}
	if v := fgErr.Load(); v != nil {
		t.Fatalf("foreground workload error: %v", v)
	}

	bgAfter := s4db.ProcessBGReadStats()
	hAfter := db.HandleReadStats()
	_ = syscall.Getrusage(syscall.RUSAGE_SELF, &ruAfter)
	runtime.ReadMemStats(&msAfter)

	userCPU := time.Duration(ruAfter.Utime.Nano()-ruBefore.Utime.Nano()) * time.Nanosecond
	sysCPU := time.Duration(ruAfter.Stime.Nano()-ruBefore.Stime.Nano()) * time.Nanosecond
	totalCPU := userCPU + sysCPU

	pct := func(s []time.Duration, p float64) time.Duration {
		// Compute percentile on a sorted copy of latency samples.
		if len(s) == 0 {
			return 0
		}
		cp := slices.Clone(s)
		slices.Sort(cp)
		idx := min(int(float64(len(cp)-1)*p), len(cp)-1)
		return cp[idx]
	}

	t.Logf("=== ADOPT PERF (paced=%v) ===", paced)
	t.Logf("Result: blocks=%d roots=%d counted=%d queued=%d unknown=%d", res.Blocks, res.Roots, res.Counted, res.Queued, res.Unknown)
	t.Logf("Wall: %v | CPU: total=%v (user=%v sys=%v) | CPU/wall=%.2fx", wallDur, totalCPU, userCPU, sysCPU, float64(totalCPU)/float64(wallDur))
	t.Logf("Mem: totalAllocDelta=%.2f MiB | heapInuseAfter=%.2f MiB | maxRSS=%d KiB",
		float64(msAfter.TotalAlloc-msBefore.TotalAlloc)/(1<<20),
		float64(msAfter.HeapInuse)/(1<<20),
		ruAfter.Maxrss)
	t.Logf("BGReadStats: blockReads=%d blockBytes=%.2f MiB consecHits=%d fgCacheHits=%d bgCacheHits=%d bgCacheMisses=%d bgCacheAdmits=%d bgCacheEvictions=%d",
		bgAfter.BlockReads-bgBefore.BlockReads,
		float64(bgAfter.BlockBytes-bgBefore.BlockBytes)/(1<<20),
		bgAfter.ConsecHits-bgBefore.ConsecHits,
		bgAfter.FGCacheHits-bgBefore.FGCacheHits,
		bgAfter.BGCacheHits-bgBefore.BGCacheHits,
		bgAfter.BGCacheMisses-bgBefore.BGCacheMisses,
		bgAfter.BGCacheAdmits-bgBefore.BGCacheAdmits,
		bgAfter.BGCacheEvictions-bgBefore.BGCacheEvictions)
	t.Logf("HandleReadStats: checkedReads=%d checkedBytes=%.2f MiB",
		hAfter.CheckedBlockReads-hBefore.CheckedBlockReads,
		float64(hAfter.CheckedBlockBytes-hBefore.CheckedBlockBytes)/(1<<20))
	t.Logf("FG Read  (n=%d): p50=%v p95=%v p99=%v max=%v",
		len(fgReadLat), pct(fgReadLat, 0.50), pct(fgReadLat, 0.95), pct(fgReadLat, 0.99), pct(fgReadLat, 1.0))
	t.Logf("FG Write (n=%d): p50=%v p95=%v p99=%v max=%v",
		len(fgWriteLat), pct(fgWriteLat, 0.50), pct(fgWriteLat, 0.95), pct(fgWriteLat, 0.99), pct(fgWriteLat, 1.0))

	// Advance past grace, net logs, and verify exact counts and live references via Audit.
	vclk.Add(block_gc.DefaultGrace + time.Second)
	collectAll(t, v)
	requireAudit(t, v, 0)
}

// TestAdoptBackgroundInterruptResumeAndConcurrentWrites verifies that paced
// background adoption handles mid-pass cancellation, resumes cleanly from its
// committed cursor while concurrent foreground writers mutate blocks and roots,
// and finishes with exact counts and readable live blocks.
func TestAdoptBackgroundInterruptResumeAndConcurrentWrites(t *testing.T) {
	// Open an unadopted Volume backed by s4db.
	ctx := t.Context()
	dbPath := filepath.Join(t.TempDir(), "adopt-resume.s4db")
	db, err := s4db.Open(dbPath, s4db.Options{CacheBytes: 512 << 10})
	if err != nil {
		t.Fatalf("s4db.Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	setUnadopted(t, db)
	v, vclk := openUnadoptedVolume(t, db)

	// Build a 1,200-leaf / 300-internal DAG with shared children.
	const (
		numLeaves   = 1200
		numInternal = 300
		fanout      = 16
	)
	leaves := make([]*block.BlockRef, numLeaves)
	leafData := make([][]byte, numLeaves)
	entries := make([]*block.PutBatchEntry, 0, 256)
	for i := range numLeaves {
		data := make([]byte, 128)
		binary.LittleEndian.PutUint64(data[0:8], uint64(i))
		ref, err := block.BuildBlockRef(data, nil)
		if err != nil {
			t.Fatal(err)
		}
		leaves[i], leafData[i] = ref, data
		entries = append(entries, &block.PutBatchEntry{Ref: ref, Data: data, RefsKnown: true})
		if len(entries) == 256 || i == numLeaves-1 {
			if _, err := v.PutBlockBatch(ctx, entries); err != nil {
				t.Fatalf("PutBlockBatch leaves: %v", err)
			}
			entries = entries[:0]
		}
	}

	var roots []block.NamedRoot
	for i := range numInternal {
		refs := make([]*block.BlockRef, 0, fanout)
		seen := make(map[int]struct{}, fanout)
		for j := range 4 {
			idx := i*4 + j
			seen[idx] = struct{}{}
			refs = append(refs, leaves[idx])
		}
		for j := range fanout - 4 {
			idx := (i*7 + j*13) % numLeaves
			if _, ok := seen[idx]; ok {
				continue
			}
			seen[idx] = struct{}{}
			refs = append(refs, leaves[idx])
		}
		data := make([]byte, 96)
		binary.LittleEndian.PutUint64(data[0:8], uint64(i))
		binary.LittleEndian.PutUint64(data[8:16], 0x55aa55aa)
		ref, err := block.BuildBlockRef(data, nil)
		if err != nil {
			t.Fatal(err)
		}
		entries = append(entries, &block.PutBatchEntry{Ref: ref, Data: data, Refs: refs, RefsKnown: true})
		roots = append(roots, block.NamedRoot{Name: fmt.Sprintf("r-%03d", i), Ref: ref})
		if len(entries) == 128 || i == numInternal-1 {
			if _, err := v.PutBlockBatch(ctx, entries); err != nil {
				t.Fatalf("PutBlockBatch internal: %v", err)
			}
			entries = entries[:0]
		}
	}
	if err := v.SetBucketRoots(ctx, "b", nil, roots); err != nil {
		t.Fatalf("SetBucketRoots: %v", err)
	}

	// Start concurrent foreground writes while adoption interrupts and resumes.
	fgCtx, fgCancel := context.WithCancel(ctx)
	var fgWG sync.WaitGroup
	var fgErr atomic.Value
	fgWG.Add(1)
	go func() {
		defer fgWG.Done()
		var prev *block.BlockRef
		for seq := uint64(1); fgCtx.Err() == nil; seq++ {
			buf := make([]byte, 64)
			binary.LittleEndian.PutUint64(buf[0:8], seq)
			binary.LittleEndian.PutUint64(buf[8:16], 0x99887766)
			ref, err := block.BuildBlockRef(buf, nil)
			if err != nil {
				fgErr.Store(err)
				return
			}
			err = v.SetBucketRoots(fgCtx, "fg", []*block.PutBatchEntry{{
				Ref: ref, Data: buf, RefsKnown: true,
			}}, []block.NamedRoot{{Name: "live", Previous: prev, Ref: ref}})
			if err != nil && fgCtx.Err() == nil {
				fgErr.Store(err)
				return
			}
			if err == nil {
				prev = ref
			}
			time.Sleep(2 * time.Millisecond)
		}
	}()

	// First pass: cancel mid-adoption to test interruption and cursor preservation.
	intCtx, intCancel := context.WithTimeout(withBackgroundAdopt(ctx), 15*time.Millisecond)
	_, err = v.Adopt(intCtx)
	intCancel()
	if err != nil && !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, context.Canceled) {
		fgCancel()
		fgWG.Wait()
		t.Fatalf("interrupted Adopt err = %v", err)
	}

	// Second pass: resume paced background adoption to completion.
	if _, err := v.Adopt(withBackgroundAdopt(ctx)); err != nil {
		fgCancel()
		fgWG.Wait()
		t.Fatalf("resumed Adopt err = %v", err)
	}
	fgCancel()
	fgWG.Wait()
	if v := fgErr.Load(); v != nil {
		t.Fatalf("concurrent writer err: %v", v)
	}

	// Advance past grace, collect, audit exact counts, and verify live block reads.
	vclk.Add(block_gc.DefaultGrace + time.Second)
	collectAll(t, v)
	requireAudit(t, v, 0)
	for i := 0; i < numLeaves; i += 25 {
		got, found, err := v.GetBlock(ctx, leaves[i])
		if err != nil || !found || !bytes.Equal(got, leafData[i]) {
			t.Fatalf("leaf %d: found=%v err=%v", i, found, err)
		}
	}
}
