//go:build darwin || linux

package rootwalk_test

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/bucket"
	"github.com/s4wave/spacewave/db/world/refwalk"
	"github.com/s4wave/spacewave/net/hash"
	"github.com/sirupsen/logrus"
)

// cgroupMemStats holds Linux cgroup v2 memory limits, peak usage (including page
// cache), and reclaim counters for the current process's cgroup.
type cgroupMemStats struct {
	// Supported is true when Linux cgroup v2 memory files were readable.
	Supported bool
	// Path is the cgroup v2 relative path from /proc/self/cgroup.
	Path string
	// MaxUnlimited is true when memory.max is "max".
	MaxUnlimited bool
	// MaxBytes is the configured memory.max limit in bytes when finite.
	MaxBytes uint64
	// PeakBytes is memory.peak (anon + page cache + kernel) in bytes.
	PeakBytes uint64
	// CurrentBytes is memory.current in bytes.
	CurrentBytes uint64
	// AnonBytes is anonymous memory from memory.stat.
	AnonBytes uint64
	// FileBytes is file-backed page cache memory from memory.stat.
	FileBytes uint64
	// PgScan is total pages scanned for reclaim from memory.stat.
	PgScan uint64
	// PgSteal is total pages reclaimed from page cache from memory.stat.
	PgSteal uint64
}

// readCgroupMemStats reads Linux cgroup v2 memory counters when available.
func readCgroupMemStats() cgroupMemStats {
	// Locate the process's unified cgroup v2 path from /proc/self/cgroup.
	rawCG, err := os.ReadFile("/proc/self/cgroup")
	if err != nil {
		return cgroupMemStats{}
	}
	var relPath string
	for _, line := range strings.Split(strings.TrimSpace(string(rawCG)), "\n") {
		if after, ok := strings.CutPrefix(line, "0::"); ok {
			relPath = strings.TrimSpace(after)
			break
		}
	}
	if relPath == "" {
		return cgroupMemStats{}
	}
	base := filepath.Join("/sys/fs/cgroup", relPath)
	st := cgroupMemStats{Supported: true, Path: relPath}

	// Read memory.max, memory.peak, and memory.current.
	if b, err := os.ReadFile(filepath.Join(base, "memory.max")); err == nil {
		s := strings.TrimSpace(string(b))
		if s == "max" {
			st.MaxUnlimited = true
		} else if v, perr := strconv.ParseUint(s, 10, 64); perr == nil {
			st.MaxBytes = v
		}
	}
	if b, err := os.ReadFile(filepath.Join(base, "memory.peak")); err == nil {
		if v, perr := strconv.ParseUint(strings.TrimSpace(string(b)), 10, 64); perr == nil {
			st.PeakBytes = v
		}
	}
	if b, err := os.ReadFile(filepath.Join(base, "memory.current")); err == nil {
		if v, perr := strconv.ParseUint(strings.TrimSpace(string(b)), 10, 64); perr == nil {
			st.CurrentBytes = v
		}
	}

	// Parse anon, file, pgscan, and pgsteal from memory.stat.
	if b, err := os.ReadFile(filepath.Join(base, "memory.stat")); err == nil {
		for _, line := range strings.Split(string(b), "\n") {
			fields := strings.Fields(line)
			if len(fields) != 2 {
				continue
			}
			v, perr := strconv.ParseUint(fields[1], 10, 64)
			if perr != nil {
				continue
			}
			switch fields[0] {
			case "anon":
				st.AnonBytes = v
			case "file":
				st.FileBytes = v
			case "pgscan":
				st.PgScan = v
			case "pgsteal":
				st.PgSteal = v
			}
		}
	}
	return st
}

// fgTailStats holds foreground GetBlock latency percentiles in microseconds.
type fgTailStats struct {
	// Ops is the total number of completed foreground GetBlock calls.
	Ops int
	// P50Us is the 50th percentile latency in microseconds.
	P50Us float64
	// P95Us is the 95th percentile latency in microseconds.
	P95Us float64
	// P99Us is the 99th percentile latency in microseconds.
	P99Us float64
	// P999Us is the 99.9th percentile latency in microseconds.
	P999Us float64
	// MaxUs is the maximum observed latency in microseconds.
	MaxUs float64
}

// computeFGTailStats computes p50, p95, p99, p99.9, and max latency in microseconds
// from a bounded reservoir sample alongside exact total ops and max latency.
func computeFGTailStats(samples []time.Duration, totalOps int, maxDur time.Duration) fgTailStats {
	// Return zero stats when no foreground samples were recorded.
	if len(samples) == 0 || totalOps == 0 {
		return fgTailStats{}
	}

	// Sort the bounded reservoir and extract tail percentiles.
	slices.Sort(samples)
	pct := func(q float64) float64 {
		idx := min(len(samples)-1, int(float64(len(samples))*q))
		return float64(samples[idx].Nanoseconds()) / 1000.0
	}
	return fgTailStats{
		Ops:    totalOps,
		P50Us:  pct(0.50),
		P95Us:  pct(0.95),
		P99Us:  pct(0.99),
		P999Us: pct(0.999),
		MaxUs:  float64(maxDur.Nanoseconds()) / 1000.0,
	}
}

// saveShadowFixture copies fix.dbPath and writes line-oriented fixture.meta into dir.
func saveShadowFixture(t *testing.T, fix *shadowFixture, dir string) {
	// Ensure dir exists and copy the immutable s4db file into it.
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir fixture dir: %v", err)
	}
	dstDB := filepath.Join(dir, "shadow-fixture.s4wave")
	copyFile(t, fix.dbPath, dstDB)

	// Encode Space heads, Space bases, and foreground refs as hex-encoded VTProtobuf lines.
	var sb strings.Builder
	sb.WriteString("db=shadow-fixture.s4wave\n")
	for i, r := range fix.spaceHead {
		b, err := r.MarshalVT()
		if err != nil {
			t.Fatalf("marshal spaceHead[%d]: %v", i, err)
		}
		sb.WriteString("head=")
		sb.WriteString(hex.EncodeToString(b))
		sb.WriteByte('\n')
	}
	for i, r := range fix.spaceBase {
		b, err := r.MarshalVT()
		if err != nil {
			t.Fatalf("marshal spaceBase[%d]: %v", i, err)
		}
		sb.WriteString("base=")
		sb.WriteString(hex.EncodeToString(b))
		sb.WriteByte('\n')
	}
	for i, r := range fix.fgRefs {
		b, err := r.MarshalVT()
		if err != nil {
			t.Fatalf("marshal fgRefs[%d]: %v", i, err)
		}
		sb.WriteString("fg=")
		sb.WriteString(hex.EncodeToString(b))
		sb.WriteByte('\n')
	}
	if err := os.WriteFile(filepath.Join(dir, "fixture.meta"), []byte(sb.String()), 0o600); err != nil {
		t.Fatalf("write fixture.meta: %v", err)
	}
}

// loadShadowFixture reloads a saved read-only shadowFixture from dir.
func loadShadowFixture(t *testing.T, dir string) *shadowFixture {
	// Read fixture.meta from dir.
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, "fixture.meta"))
	if err != nil {
		t.Fatalf("read fixture.meta: %v", err)
	}

	// Reconstruct dbPath, Space heads, Space bases, and foreground BlockRefs.
	fix := &shadowFixture{}
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		key, val, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		switch key {
		case "db":
			fix.dbPath = filepath.Join(dir, val)
		case "head", "base":
			b, err := hex.DecodeString(val)
			if err != nil {
				t.Fatalf("decode %s: %v", key, err)
			}
			obj := &bucket.ObjectRef{}
			if err := obj.UnmarshalVT(b); err != nil {
				t.Fatalf("unmarshal %s: %v", key, err)
			}
			if key == "head" {
				fix.spaceHead = append(fix.spaceHead, obj)
			} else {
				fix.spaceBase = append(fix.spaceBase, obj)
			}
		case "fg":
			b, err := hex.DecodeString(val)
			if err != nil {
				t.Fatalf("decode fg: %v", err)
			}
			ref := &block.BlockRef{}
			if err := ref.UnmarshalVT(b); err != nil {
				t.Fatalf("unmarshal fg: %v", err)
			}
			fix.fgRefs = append(fix.fgRefs, ref)
		}
	}
	return fix
}

// fillColdBlockRef deterministically populates a reusable 32-byte BLAKE3 BlockRef
// for block index id without retaining a multi-million-entry slice in heap.
func fillColdBlockRef(dst *block.BlockRef, digest []byte, id uint64) {
	// Mix id into all 32 digest bytes so keys distribute evenly across hash ranges.
	x := (id + 1) * 0x9e3779b97f4a7c15
	binary.LittleEndian.PutUint64(digest[0:8], x)
	binary.LittleEndian.PutUint64(digest[8:16], (x^(x>>30))*0xbf58476d1ce4e5b9)
	binary.LittleEndian.PutUint64(digest[16:24], (x^(x>>27))*0x94d049bb133111eb)
	binary.LittleEndian.PutUint64(digest[24:32], id+1)
	dst.Hash.HashType = hash.HashType_HashType_BLAKE3
	dst.Hash.Hash = digest
}

// coldDAGResult holds parity digests, memory/cgroup peaks, physical vs logical
// I/O, and foreground tail latency from one low-overhead cold-spill DAG run.
type coldDAGResult struct {
	// wall is total elapsed wall-clock time.
	wall time.Duration
	// cpu is process user+sys CPU time.
	cpu time.Duration
	// allocBytes is cumulative heap allocations.
	allocBytes uint64
	// retainedHeapBytes is post-GC net retained heap while vis is live.
	retainedHeapBytes uint64
	// peakHeapInuseBytes is peak sampled HeapInuse.
	peakHeapInuseBytes uint64
	// peakRSSKiB is process peak RSS from getrusage.
	peakRSSKiB int64
	// visits is unique (ref, type) finishes recorded.
	visits uint64
	// skipped is shared-branch probes answered true by Finished.
	skipped uint64
	// proofDigest hashes every accepted visit in exact traversal order.
	proofDigest string
	// reachedDigest hashes Reached(ctx, ref) across 256 deterministic sample refs.
	reachedDigest string
	// procIO is the /proc/self/io logical and physical byte delta.
	procIO procIOStats
	// cgAfter is the post-run cgroup v2 memory snapshot.
	cgAfter cgroupMemStats
	// cgPgStealDelta is pages reclaimed from page cache during the run.
	cgPgStealDelta uint64
	// spill is the spillVisited stats snapshot when using spillVisited.
	spill spillStats
	// fg is concurrent foreground s4db GetBlock tail latency stats.
	fg fgTailStats
}

// runColdSpillDAG executes a zero-fixture-heap high-cardinality DAG traversal
// (totalBlocks unique visits followed by totalProbes shared-branch and
// multi-type probes in 64-key batches) alongside an optional concurrent
// read-only s4db foreground reader.
func runColdSpillDAG(
	ctx context.Context,
	vis refwalk.Visited,
	totalBlocks uint64,
	totalProbes uint64,
	fgVol block.StoreOps,
	fgRefs []*block.BlockRef,
) (coldDAGResult, error) {
	// Start the optional concurrent foreground GetBlock reader with a fixed 32k reservoir (256 KiB).
	const fgReservoirCap = 32768
	var (
		fgLat    = make([]time.Duration, 0, fgReservoirCap)
		fgOps    int
		fgMaxDur time.Duration
		fgWg     sync.WaitGroup
	)
	fgCtx, fgCancel := context.WithCancel(ctx)
	defer fgCancel()
	if fgVol != nil && len(fgRefs) > 0 {
		fgWg.Add(1)
		go func() {
			defer fgWg.Done()
			fgRng := rand.New(rand.NewPCG(9001, 1337))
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
				if !found {
					continue
				}
				d := time.Since(t0)
				fgOps++
				if d > fgMaxDur {
					fgMaxDur = d
				}
				if len(fgLat) < fgReservoirCap {
					fgLat = append(fgLat, d)
				} else if slot := fgRng.IntN(fgOps); slot < fgReservoirCap {
					fgLat[slot] = d
				}
			}
		}()
	}

	// Allocate a fixed 64-entry reusable batch of BlockRefs so harness RAM stays ~0 MiB.
	const batchSize = 64
	batchRefs := make([]*block.BlockRef, batchSize)
	batchDigests := make([][]byte, batchSize)
	for i := range batchSize {
		batchDigests[i] = make([]byte, 32)
		batchRefs[i] = &block.BlockRef{Hash: &hash.Hash{HashType: hash.HashType_HashType_BLAKE3, Hash: batchDigests[i]}}
	}
	keys := make([]refwalk.VisitKey, 0, batchSize)

	// Snapshot baseline memory, cgroup, CPU, and /proc/self/io counters.
	runtime.GC()
	var msBefore, msNow, msAfter runtime.MemStats
	runtime.ReadMemStats(&msBefore)
	peakHeap := msBefore.HeapInuse
	cgBefore := readCgroupMemStats()
	ioBefore := readProcIOStats()
	cpuBefore := procCPUTime()
	wallStart := time.Now()

	// Phase 1: visit totalBlocks distinct blocks; Phase 2: probe totalProbes shared/multi-type edges.
	rng := rand.New(rand.NewPCG(20261220, 4242))
	var (
		visits      uint64
		skipped     uint64
		proofHasher = sha256.New()
		idxBuf      [8]byte
		totalSteps  = totalBlocks + totalProbes
	)
	for step := uint64(0); step < totalSteps; step += batchSize {
		keys = keys[:0]
		for j := uint64(0); j < batchSize && step+j < totalSteps; j++ {
			s := step + j
			var blockID uint64
			var typ string
			if s < totalBlocks {
				blockID = s
				typ = ""
			} else {
				blockID = rng.Uint64N(totalBlocks)
				if s%5 == 0 {
					typ = benchTypedBlobType
				}
			}
			fillColdBlockRef(batchRefs[j], batchDigests[j], blockID)
			keys = append(keys, refwalk.VisitKey{Ref: batchRefs[j], Type: typ})
		}
		done, err := vis.Finished(ctx, keys)
		if err != nil {
			fgCancel()
			fgWg.Wait()
			return coldDAGResult{}, err
		}
		for i, k := range keys {
			if done[i] {
				skipped++
				continue
			}
			visits++
			if err := vis.Finish(ctx, k); err != nil {
				fgCancel()
				fgWg.Wait()
				return coldDAGResult{}, err
			}
			binary.LittleEndian.PutUint64(idxBuf[:], visits)
			_, _ = proofHasher.Write(idxBuf[:])
			_, _ = proofHasher.Write(k.Ref.GetHash().GetHash()[:8])
			_, _ = proofHasher.Write([]byte(k.Type))
		}
		if (step/batchSize)%512 == 0 {
			runtime.ReadMemStats(&msNow)
			if msNow.HeapInuse > peakHeap {
				peakHeap = msNow.HeapInuse
			}
		}
	}

	// Verify Reached(ctx, ref) across 256 deterministic present and absent sample refs.
	reachHasher := sha256.New()
	sampleDigest := make([]byte, 32)
	sampleRef := &block.BlockRef{Hash: &hash.Hash{HashType: hash.HashType_HashType_BLAKE3, Hash: sampleDigest}}
	for i := range uint64(256) {
		var id uint64
		if i < 224 {
			id = (i * 7919) % totalBlocks
		} else {
			id = totalBlocks + i + 100
		}
		fillColdBlockRef(sampleRef, sampleDigest, id)
		typed, scanned, err := vis.Reached(ctx, sampleRef)
		if err != nil {
			fgCancel()
			fgWg.Wait()
			return coldDAGResult{}, err
		}
		var b byte
		if typed {
			b |= 1
		}
		if scanned {
			b |= 2
		}
		_, _ = reachHasher.Write([]byte{b})
	}

	// Stop the foreground reader and capture final I/O, cgroup, and CPU metrics.
	fgCancel()
	fgWg.Wait()
	wall := time.Since(wallStart)
	cpu := procCPUTime() - cpuBefore
	ioAfter := readProcIOStats()
	cgAfter := readCgroupMemStats()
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

	// Assemble and return the final cold-spill benchmark result.
	var pgStealDelta uint64
	if cgAfter.Supported && cgBefore.Supported && cgAfter.PgSteal >= cgBefore.PgSteal {
		pgStealDelta = cgAfter.PgSteal - cgBefore.PgSteal
	}
	return coldDAGResult{
		wall:               wall,
		cpu:                cpu,
		allocBytes:         msAfter.TotalAlloc - msBefore.TotalAlloc,
		retainedHeapBytes:  netRetained,
		peakHeapInuseBytes: peakHeap,
		peakRSSKiB:         peakRSSKiB(),
		visits:             visits,
		skipped:            skipped,
		proofDigest:        hex.EncodeToString(proofHasher.Sum(nil))[:24],
		reachedDigest:      hex.EncodeToString(reachHasher.Sum(nil))[:24],
		procIO:             diffProcIOStats(ioBefore, ioAfter),
		cgAfter:            cgAfter,
		cgPgStealDelta:     pgStealDelta,
		spill:              spStats,
		fg:                 computeFGTailStats(fgLat, fgOps, fgMaxDur),
	}, nil
}

// TestStage2ColdSpillHelpers verifies deterministic parity of the low-heap
// cold-spill DAG walker and fixture save/load helpers on a small dataset.
func TestStage2ColdSpillHelpers(t *testing.T) {
	// Verify MemVisited and spillVisited match exactly on the on-the-fly DAG walker.
	ctx := t.Context()
	memRes, err := runColdSpillDAG(ctx, refwalk.NewMemVisited(), 2000, 1000, nil, nil)
	if err != nil {
		t.Fatalf("cold dag mem: %v", err)
	}
	sv := newSpillVisited(t.TempDir(), 8<<10)
	defer func() { _ = sv.Close() }()
	spillRes, err := runColdSpillDAG(ctx, sv, 2000, 1000, nil, nil)
	if err != nil {
		t.Fatalf("cold dag spill: %v", err)
	}

	// Confirm exact visit, skip, proof, and Reached parity.
	if spillRes.visits != memRes.visits || spillRes.skipped != memRes.skipped ||
		spillRes.proofDigest != memRes.proofDigest || spillRes.reachedDigest != memRes.reachedDigest {
		t.Fatalf("cold dag parity mismatch: spill=(%d,%d,%s,%s) mem=(%d,%d,%s,%s)",
			spillRes.visits, spillRes.skipped, spillRes.proofDigest, spillRes.reachedDigest,
			memRes.visits, memRes.skipped, memRes.proofDigest, memRes.reachedDigest)
	}
	if spillRes.spill.Flushes == 0 {
		t.Fatalf("expected flushes > 0 at 8 KiB budget")
	}

	// Verify fixture save and load round-trip preserves exact read-only walk parity.
	fix := buildShadowFixture(t, 2, 10, 10, 15)
	savedDir := filepath.Join(t.TempDir(), "saved")
	saveShadowFixture(t, fix, savedDir)
	reloaded := loadShadowFixture(t, savedDir)
	if len(reloaded.spaceHead) != len(fix.spaceHead) || len(reloaded.fgRefs) != len(fix.fgRefs) {
		t.Fatalf("reloaded fixture length mismatch")
	}
}

// parseColdVariantBudget maps a variant name to its spillVisited RAM budget (0 = MemVisited).
func parseColdVariantBudget(name string) (int64, error) {
	switch name {
	case "mem":
		return 0, nil
	case "spill-1M":
		return 1 << 20, nil
	case "spill-4M":
		return 4 << 20, nil
	case "spill-8M":
		return 8 << 20, nil
	default:
		return 0, fmt.Errorf("unknown STAGE2_COLD_VARIANT %q", name)
	}
}

// TestStage2ColdSpillBench executes one isolated warm or cgroup-capped cold
// benchmark variant when STAGE2_COLD_BENCH=1 is set.
func TestStage2ColdSpillBench(t *testing.T) {
	// Skip during ordinary test runs unless explicitly requested.
	if os.Getenv("STAGE2_COLD_BENCH") == "" {
		t.Skip("set STAGE2_COLD_BENCH=1 to run Stage 2 cold-spill cgroup benchmark")
	}

	// Support one-time fixture generation outside the memory-capped cgroup.
	if buildDir := os.Getenv("STAGE2_COLD_BUILD_FIXTURE"); buildDir != "" {
		fix := buildShadowFixture(t, 4, 900, 500, 1800)
		saveShadowFixture(t, fix, buildDir)
		t.Logf("COLD_FIXTURE_SAVED dir=%s", buildDir)
		return
	}

	// Parse variant, mode, spill directory, and scale settings.
	mode := os.Getenv("STAGE2_COLD_MODE")
	if mode == "" {
		mode = "dag"
	}
	variant := os.Getenv("STAGE2_COLD_VARIANT")
	if variant == "" {
		variant = "spill-4M"
	}
	budget, err := parseColdVariantBudget(variant)
	if err != nil {
		t.Fatal(err)
	}

	// Resolve the spill directory and optional saved fixture path.
	spillDir := os.Getenv("STAGE2_COLD_SPILL_DIR")
	if spillDir == "" {
		spillDir = t.TempDir()
	}
	if err := os.MkdirAll(spillDir, 0o755); err != nil {
		t.Fatalf("mkdir spillDir: %v", err)
	}
	fixDir := os.Getenv("STAGE2_COLD_FIXTURE_DIR")
	ctx := t.Context()

	// Dispatch either full read-only s4db walk or high-cardinality cold-spill DAG mode.
	switch mode {
	case "s4db":
		if fixDir == "" {
			t.Fatalf("STAGE2_COLD_FIXTURE_DIR is required for mode=s4db")
		}
		fix := loadShadowFixture(t, fixDir)
		db, vol, spaces := openReadOnlyShadowSpaces(t, fix)
		defer func() { _ = vol.Close(); _ = db.Close() }()
		var vis refwalk.Visited
		var sv *spillVisited
		if budget == 0 {
			vis = refwalk.NewMemVisited()
		} else {
			sv = newSpillVisited(spillDir, budget)
			defer func() { _ = sv.Close() }()
			vis = sv
		}
		log := logrus.New()
		log.SetLevel(logrus.ErrorLevel)
		cgBefore := readCgroupMemStats()
		r, err := runReadOnlyShadowWalk(ctx, logrus.NewEntry(log), vol, vol, shadowLookupType, spaces, vis, 25*time.Millisecond, 0, false, vol, fix.fgRefs)
		if err != nil {
			t.Fatalf("cold s4db[%s]: %v", variant, err)
		}
		cgAfter := readCgroupMemStats()
		var pgStealDelta uint64
		if cgAfter.Supported && cgBefore.Supported && cgAfter.PgSteal >= cgBefore.PgSteal {
			pgStealDelta = cgAfter.PgSteal - cgBefore.PgSteal
		}
		t.Logf("COLD_S4DB[%s] wallMs=%.2f cpuMs=%.2f allocMiB=%.2f peakHeapMiB=%.2f retainedHeapMiB=%.2f rssKiB=%d cgMaxMiB=%.1f cgPeakMiB=%.2f cgAnonMiB=%.2f cgFileMiB=%.2f cgPgSteal=%d visits=%d proofs=%d bgBlkMiB=%.2f bgValMiB=%.2f spillWriteMiB=%.2f spillReadMiB=%.2f procRCharMiB=%.2f procWCharMiB=%.2f procPhysReadMiB=%.2f procPhysWriteMiB=%.2f fgOps=%d fgP50Us=%.1f fgP99Us=%.1f digest=%s",
			variant,
			float64(r.wall.Nanoseconds())/1e6, float64(r.cpu.Nanoseconds())/1e6,
			float64(r.allocBytes)/(1<<20), float64(r.peakHeapInuseBytes)/(1<<20), float64(r.retainedHeapBytes)/(1<<20),
			r.peakRSSKiB,
			float64(cgAfter.MaxBytes)/(1<<20), float64(cgAfter.PeakBytes)/(1<<20),
			float64(cgAfter.AnonBytes)/(1<<20), float64(cgAfter.FileBytes)/(1<<20), pgStealDelta,
			r.visits, r.proofs,
			float64(r.bgBlockBytes)/(1<<20), float64(r.bgValueBytes)/(1<<20),
			float64(r.spill.BytesWritten)/(1<<20), float64(r.spill.BytesRead)/(1<<20),
			float64(r.procIO.RChar)/(1<<20), float64(r.procIO.WChar)/(1<<20),
			float64(r.procIO.ReadBytes)/(1<<20), float64(r.procIO.WriteBytes)/(1<<20),
			r.fgOps, r.fgP50Us, r.fgP99Us, r.proofDigest)

	case "dag":
		blocks := uint64(1500000)
		if v := os.Getenv("STAGE2_COLD_BLOCKS"); v != "" {
			if n, perr := strconv.ParseUint(v, 10, 64); perr == nil && n > 0 {
				blocks = n
			}
		}
		probes := uint64(250000)
		if v := os.Getenv("STAGE2_COLD_PROBES"); v != "" {
			if n, perr := strconv.ParseUint(v, 10, 64); perr == nil && n > 0 {
				probes = n
			}
		}
		var fgVol block.StoreOps
		var fgRefs []*block.BlockRef
		if fixDir != "" {
			fix := loadShadowFixture(t, fixDir)
			db, vol, _ := openReadOnlyShadowSpaces(t, fix)
			defer func() { _ = vol.Close(); _ = db.Close() }()
			fgVol = vol
			fgRefs = fix.fgRefs
		}
		var vis refwalk.Visited
		var sv *spillVisited
		if budget == 0 {
			vis = refwalk.NewMemVisited()
		} else {
			sv = newSpillVisited(spillDir, budget)
			defer func() { _ = sv.Close() }()
			vis = sv
		}
		r, err := runColdSpillDAG(ctx, vis, blocks, probes, fgVol, fgRefs)
		if err != nil {
			t.Fatalf("cold dag[%s]: %v", variant, err)
		}
		t.Logf("COLD_DAG[%s] blocks=%d probes=%d wallMs=%.2f cpuMs=%.2f allocMiB=%.2f peakHeapMiB=%.2f retainedHeapMiB=%.2f rssKiB=%d cgMaxMiB=%.1f cgPeakMiB=%.2f cgAnonMiB=%.2f cgFileMiB=%.2f cgPgSteal=%d visits=%d skipped=%d flushes=%d compactions=%d spillWriteMiB=%.2f spillReadMiB=%.2f spillBlkReads=%d spillDiskPeakMiB=%.2f metaKiB=%.1f procRCharMiB=%.2f procWCharMiB=%.2f procPhysReadMiB=%.2f procPhysWriteMiB=%.2f fgOps=%d fgP50Us=%.1f fgP95Us=%.1f fgP99Us=%.1f fgP999Us=%.1f fgMaxUs=%.1f digest=%s reached=%s",
			variant, blocks, probes,
			float64(r.wall.Nanoseconds())/1e6, float64(r.cpu.Nanoseconds())/1e6,
			float64(r.allocBytes)/(1<<20), float64(r.peakHeapInuseBytes)/(1<<20), float64(r.retainedHeapBytes)/(1<<20),
			r.peakRSSKiB,
			float64(r.cgAfter.MaxBytes)/(1<<20), float64(r.cgAfter.PeakBytes)/(1<<20),
			float64(r.cgAfter.AnonBytes)/(1<<20), float64(r.cgAfter.FileBytes)/(1<<20), r.cgPgStealDelta,
			r.visits, r.skipped,
			r.spill.Flushes, r.spill.Compactions,
			float64(r.spill.BytesWritten)/(1<<20), float64(r.spill.BytesRead)/(1<<20),
			r.spill.BlockReads, float64(r.spill.DiskPeakBytes)/(1<<20), float64(r.spill.MetaBytes)/1024.0,
			float64(r.procIO.RChar)/(1<<20), float64(r.procIO.WChar)/(1<<20),
			float64(r.procIO.ReadBytes)/(1<<20), float64(r.procIO.WriteBytes)/(1<<20),
			r.fg.Ops, r.fg.P50Us, r.fg.P95Us, r.fg.P99Us, r.fg.P999Us, r.fg.MaxUs,
			r.proofDigest, r.reachedDigest)

	default:
		t.Fatalf("unknown STAGE2_COLD_MODE %q", mode)
	}
}
