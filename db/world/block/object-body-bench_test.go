//go:build !js && linux

package world_block_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/cespare/xxhash/v2"
	device_policy "github.com/s4wave/spacewave/core/device/policy"
	resource_world "github.com/s4wave/spacewave/core/resource/world"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/bucket"
	"github.com/s4wave/spacewave/db/s4db"
	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
	s4wave_world "github.com/s4wave/spacewave/sdk/world"
	"github.com/sirupsen/logrus"
)

// benchVariant configures one Change 2 evaluation strategy under a fixed
// small-device memory budget.
type benchVariant struct {
	name              string
	s4CacheBytes      int
	disableValueCache bool
	useMechACond      bool
	useMechAWatch     bool
}

// benchMetrics captures raw measurements for one workload/variant run.
type benchMetrics struct {
	workload          string
	variant           string
	ops               int
	returnedBodies    uint64
	returnedBodyBytes uint64
	checkedBlockReads uint64
	checkedBlockBytes uint64
	checkedValueReads uint64
	checkedValueBytes uint64
	valueCacheHits    uint64
	valueCacheMisses  uint64
	blockCounterReads uint64
	blockCounterBytes uint64
	cpuUsPerOp        float64
	p50Us             float64
	p99Us             float64
	wallMs            float64
	opsPerSec         float64
	allocBytesPerOp   uint64
	allocObjsPerOp    uint64
	rssMiB            float64
	hwmMiB            float64
	outputDigest      uint64
	finalRootHex      string
}

// benchStream captures streamed GetObjectBodiesBatchResponse pages in-memory.
type benchStream struct {
	s4wave_world.SRPCWorldStateResourceService_GetObjectBodiesBatchStream
	ctx   context.Context
	pages []*s4wave_world.GetObjectBodiesBatchResponse
}

// Context returns the stream context.
func (s *benchStream) Context() context.Context {
	return s.ctx
}

// Send appends resp to pages.
func (s *benchStream) Send(resp *s4wave_world.GetObjectBodiesBatchResponse) error {
	s.pages = append(s.pages, resp)
	return nil
}

// procCPUUs returns user+system CPU microseconds for the current process.
func procCPUUs() float64 {
	var ru syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &ru); err != nil {
		return 0
	}
	user := float64(ru.Utime.Sec)*1e6 + float64(ru.Utime.Usec)
	sys := float64(ru.Stime.Sec)*1e6 + float64(ru.Stime.Usec)
	return user + sys
}

// procMemoryMiB reads current VmRSS and peak VmHWM from /proc/self/status.
func procMemoryMiB() (rssMiB, hwmMiB float64) {
	data, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return 0, 0
	}
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		switch fields[0] {
		case "VmRSS:":
			if kb, err := strconv.ParseFloat(fields[1], 64); err == nil {
				rssMiB = kb / 1024.0
			}
		case "VmHWM:":
			if kb, err := strconv.ParseFloat(fields[1], 64); err == nil {
				hwmMiB = kb / 1024.0
			}
		}
	}
	return rssMiB, hwmMiB
}

// percentileUs computes the p-th percentile (0..100) from latencies in ns.
func percentileUs(samples []int64, p float64) float64 {
	if len(samples) == 0 {
		return 0
	}
	sorted := slices.Clone(samples)
	slices.Sort(sorted)
	idx := int(float64(len(sorted)-1) * p / 100.0)
	if idx < 0 {
		idx = 0
	}
	if idx >= len(sorted) {
		idx = len(sorted) - 1
	}
	return float64(sorted[idx]) / 1000.0
}

// hashBodies produces a deterministic content digest over returned bodies so
// every variant is verified byte-for-byte equal to baseline.
func hashBodies(prev uint64, bodies []*world.ObjectBody) uint64 {
	var d xxhash.Digest
	var buf [24]byte
	binary.LittleEndian.PutUint64(buf[0:8], prev)
	_, _ = d.Write(buf[0:8])
	for _, b := range bodies {
		binary.LittleEndian.PutUint64(buf[0:8], b.Rev)
		binary.LittleEndian.PutUint64(buf[8:16], b.ModSeqno)
		binary.LittleEndian.PutUint64(buf[16:24], b.WithheldSize)
		_, _ = d.Write(buf[:])
		_, _ = d.WriteString(b.ObjectKey)
		if b.Exists {
			_, _ = d.Write([]byte{1})
		} else {
			_, _ = d.Write([]byte{0})
		}
		_, _ = d.Write(b.Body)
	}
	return d.Sum64()
}

// makeRealisticBody builds deterministic object body bytes matching the
// size distribution measured in astra-review.org (~4 KiB external bodies plus
// small 256 B inline bodies).
func makeRealisticBody(objIdx, rev int) []byte {
	size := 4096
	switch objIdx % 5 {
	case 0:
		size = 256 // inline in s4db (<= 512 B)
	case 1:
		size = 1536
	case 2:
		size = 3072
	case 3:
		size = 4096
	case 4:
		size = 6144
	}
	out := make([]byte, size)
	rng := rand.New(rand.NewPCG(uint64(objIdx+1), uint64(rev+1)*0x9e3779b97f4a7c15))
	for i := 0; i < len(out); i += 8 {
		v := rng.Uint64()
		for j := 0; j < 8 && i+j < len(out); j++ {
			out[i+j] = byte(v >> (8 * j))
		}
	}
	return out
}

// buildSeededWorld creates a file-backed encrypted World containing numObjects
// typed objects flushed into on-disk s4db LSM runs so benchmarks exercise both
// 16 KiB run data blocks and external value chunks under tight cache budgets.
func buildSeededWorld(t *testing.T, dir string, numObjects int) (string, *bucket.ObjectRef) {
	t.Helper()
	ctx := context.Background()
	path := filepath.Join(dir, "seed.s4wave")
	fx := newEncryptedFileWorldFixture(t, path, s4db.Options{
		CacheBytes:        4 << 20,
		DisableValueCache: true,
	}, nil)

	// Write objects in batches of 64 to populate IAVL + Cayley graph + bodies.
	for start := 0; start < numObjects; start += 64 {
		end := min(start+64, numObjects)
		err := world.ExecTransaction(ctx, fx.engine, true, func(ctx context.Context, ws world.WorldState) error {
			stage, err := ws.StageWorldState(ctx)
			if err != nil {
				return err
			}
			defer stage.Release()
			sc, err := stage.BuildStorageCursor(ctx)
			if err != nil {
				return err
			}
			defer sc.Release()
			for i := start; i < end; i++ {
				key := fmt.Sprintf("items/group%d/obj-%04d", i%4, i)
				body := makeRealisticBody(i, 0)
				ref, _, err := sc.PutBlock(ctx, body, nil)
				if err != nil {
					return err
				}
				obj, err := ws.CreateObject(ctx, key, &bucket.ObjectRef{RootRef: ref})
				world.ReleaseObjectState(obj)
				if err != nil {
					return err
				}
				if err := world_types.SetObjectType(ctx, ws, key, "type/item"); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			fx.close()
			t.Fatalf("seed batch %d..%d: %v", start, end, err)
		}
	}

	// Write padding keys to push logBytes past s4db's 8 MiB replayBound so the
	// background scheduler flushes all seeded World keys into on-disk LSM runs.
	padVal := bytes.Repeat([]byte("p"), 400)
	for batch := range 40 {
		wtx, err := fx.db.NewTransaction(ctx, true)
		if err != nil {
			fx.close()
			t.Fatal(err)
		}
		for j := range 600 {
			k := fmt.Appendf(nil, "zzz/pad/%03d/%04d", batch, j)
			if err := wtx.Set(ctx, k, padVal); err != nil {
				wtx.Discard()
				fx.close()
				t.Fatal(err)
			}
		}
		if err := wtx.Commit(ctx); err != nil {
			fx.close()
			t.Fatal(err)
		}
		if st, err := fx.db.Stats(ctx); err == nil && len(st.Runs) > 0 && st.MemtableBytes < 2<<20 {
			break
		}
	}
	// Wait briefly for the background flush to complete and verify runs exist.
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		st, err := fx.db.Stats(ctx)
		if err == nil && len(st.Runs) > 0 && st.MemtableBytes < 2<<20 {
			t.Logf("flushed seed s4db: file=%.1f MiB keys=%d runs=%v memtable=%d B",
				float64(st.FileBytes)/(1024*1024), st.KeyCount, st.Runs, st.MemtableBytes)
			break
		}
		time.Sleep(50 * time.Millisecond)
	}

	rootRef, err := fx.currentRootRef(ctx)
	if err != nil {
		fx.close()
		t.Fatal(err)
	}
	fx.close()
	return path, rootRef
}

// copyFile copies src to dst so every benchmark variant runs against an
// identical starting database file.
func copyFile(t *testing.T, src, dst string) {
	t.Helper()
	data, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestObjectBodyReadAmpBench benchmarks Change 2 variants independently on
// thumper under a small-device memory budget, verifying identical outputs and
// final roots across every variant. Run with OBJBODY_BENCH=1.
func TestObjectBodyReadAmpBench(t *testing.T) {
	if os.Getenv("OBJBODY_BENCH") != "1" {
		t.Skip("set OBJBODY_BENCH=1 to run the Change 2 benchmark suite on thumper")
	}

	// Enforce a realistic small-device decoded-block cache cap (4 MiB).
	block.SetSharedDecodedBlockCacheMaxCost(4 << 20)

	// Build or reuse one shared 1,024-object flushed encrypted World seed.
	const numObjects = 1024
	var seedPath string
	var seedRoot *bucket.ObjectRef
	if extDir := os.Getenv("OBJBODY_SEED_DIR"); extDir != "" {
		seedPath = filepath.Join(extDir, "seed.s4wave")
		rootFile := filepath.Join(extDir, "seed.root")
		if rawRoot, err := os.ReadFile(rootFile); err == nil {
			seedRoot = &bucket.ObjectRef{}
			if err := seedRoot.UnmarshalVT(rawRoot); err != nil {
				t.Fatal(err)
			}
		} else {
			seedPath, seedRoot = buildSeededWorld(t, extDir, numObjects)
			raw, err := seedRoot.MarshalVT()
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(rootFile, raw, 0o600); err != nil {
				t.Fatal(err)
			}
			if os.Getenv("OBJBODY_SEED_ONLY") == "1" {
				return
			}
		}
	} else {
		seedDir := t.TempDir()
		seedPath, seedRoot = buildSeededWorld(t, seedDir, numObjects)
	}
	t.Logf("using flushed %d-object encrypted World seed in %s", numObjects, seedPath)

	// Allow filtering to a single variant per process for clean per-variant RSS.
	onlyVariant := os.Getenv("OBJBODY_VARIANT")
	if onlyVariant == "" {
		// Measure reuse telemetry breakdown separately on realistic RPC workloads.
		runReuseTelemetryBreakdown(t, seedPath, seedRoot)
	}

	filterVariants := func(in []benchVariant) []benchVariant {
		if onlyVariant == "" {
			return in
		}
		var out []benchVariant
		for _, v := range in {
			if v.name == onlyVariant {
				out = append(out, v)
			}
		}
		return out
	}

	// Compare all kept variants under an EQUAL 4 MiB total small-device storage
	// cache budget (except W3 scattered stress which uses a tight 2 MiB budget).
	variants := []benchVariant{
		{name: "Baseline", s4CacheBytes: 4 << 20, disableValueCache: true},
		{name: "MechA-Cond", s4CacheBytes: 4 << 20, disableValueCache: true, useMechACond: true},
		{name: "MechA-Watch", s4CacheBytes: 4 << 20, disableValueCache: true, useMechAWatch: true},
		{name: "MechB1", s4CacheBytes: 4 << 20, disableValueCache: false},
		{name: "Comb-A+B1", s4CacheBytes: 4 << 20, disableValueCache: false, useMechACond: true},
		{name: "Comb-AW+B1", s4CacheBytes: 4 << 20, disableValueCache: false, useMechAWatch: true},
	}

	// Run each workload across all applicable variants and assert identical outputs.
	allResults := make([]benchMetrics, 0, len(variants)*5)

	// W1: Single-subscriber repeated refreshes (128 keys, 32 revisions, 2 keys changed/rev).
	if vs := filterVariants(variants); len(vs) > 0 {
		w1Results := runWorkloadAcrossVariants(t, "W1_SingleSubRefresh", seedPath, seedRoot, vs, func(t *testing.T, fx *encryptedFileWorldFixture, v benchVariant) benchMetrics {
			return benchW1SingleSubRefresh(t, fx, v)
		})
		allResults = append(allResults, w1Results...)
	}

	// W2: Multi-subscriber reads of shared objects (6 independent scoped subscribers, 128 shared keys, 16 rounds).
	if vs := filterVariants([]benchVariant{variants[0], variants[3], variants[4]}); len(vs) > 0 {
		w2Results := runWorkloadAcrossVariants(t, "W2_MultiSubShared", seedPath, seedRoot, vs, func(t *testing.T, fx *encryptedFileWorldFixture, v benchVariant) benchMetrics {
			return benchW2MultiSubShared(t, fx, v)
		})
		allResults = append(allResults, w2Results...)
	}

	// W3: Scattered one-shot reads (512 distinct random keys read once under tight 2 MiB budget).
	w3All := []benchVariant{
		{name: "Baseline", s4CacheBytes: 2 << 20, disableValueCache: true},
		{name: "MechB1", s4CacheBytes: 2 << 20, disableValueCache: false},
	}
	if vs := filterVariants(w3All); len(vs) > 0 {
		w3Results := runWorkloadAcrossVariants(t, "W3_ScatteredOneShot", seedPath, seedRoot, vs, func(t *testing.T, fx *encryptedFileWorldFixture, v benchVariant) benchMetrics {
			return benchW3Scattered(t, fx, v, numObjects)
		})
		allResults = append(allResults, w3Results...)
	}

	// W4: Cold start (fresh DB open, 128 keys cold read + 4 refreshes with 2 writes each).
	if vs := filterVariants([]benchVariant{variants[0], variants[1], variants[3], variants[4]}); len(vs) > 0 {
		w4Results := runWorkloadAcrossVariants(t, "W4_ColdStart", seedPath, seedRoot, vs, func(t *testing.T, fx *encryptedFileWorldFixture, v benchVariant) benchMetrics {
			return benchW4ColdStart(t, fx, v)
		})
		allResults = append(allResults, w4Results...)
	}

	// W5: Reconnect / Unknown gap recovery mid-stream.
	if vs := filterVariants([]benchVariant{variants[0], variants[1], variants[2], variants[4], variants[5]}); len(vs) > 0 {
		w5Results := runWorkloadAcrossVariants(t, "W5_ReconnectUnknown", seedPath, seedRoot, vs, func(t *testing.T, fx *encryptedFileWorldFixture, v benchVariant) benchMetrics {
			return benchW5ReconnectUnknown(t, fx, v)
		})
		allResults = append(allResults, w5Results...)
	}

	// Print one clean machine- and human-readable raw table.
	fmt.Println("\n=== CHANGE 2 RAW THUMPER BENCHMARK TABLE ===")
	fmt.Printf("%-20s %-16s %6s %8s %9s %9s %8s %8s %8s %9s %9s %8s %7s %16s\n",
		"Workload", "Variant", "Ops", "Bodies", "ChkB/Bdy", "ValRd", "BlkRd", "CPUus/op", "p99us", "AllocKB/op", "Ops/s", "RSS_MiB", "HWM_MiB", "Digest")
	for _, r := range allResults {
		chkBytes := float64(r.checkedBlockBytes + r.checkedValueBytes)
		chkPerBody := 0.0
		if r.returnedBodies > 0 {
			chkPerBody = chkBytes / float64(r.returnedBodies)
		}
		fmt.Printf("%-20s %-16s %6d %8d %9.1f %9d %8d %8.1f %8.1f %9.1f %9.1f %8.1f %7.1f %016x\n",
			r.workload, r.variant, r.ops, r.returnedBodies, chkPerBody,
			r.checkedValueReads, r.checkedBlockReads, r.cpuUsPerOp, r.p99Us,
			float64(r.allocBytesPerOp)/1024.0, r.opsPerSec, r.rssMiB, r.hwmMiB, r.outputDigest)
	}
	fmt.Println("=== END BENCHMARK TABLE ===")
}

// runWorkloadAcrossVariants executes fn on a clean copy of seedPath for every
// variant and verifies byte-for-byte identical outputs and final roots.
func runWorkloadAcrossVariants(
	t *testing.T,
	workload string,
	seedPath string,
	seedRoot *bucket.ObjectRef,
	variants []benchVariant,
	fn func(t *testing.T, fx *encryptedFileWorldFixture, v benchVariant) benchMetrics,
) []benchMetrics {
	t.Helper()
	out := make([]benchMetrics, 0, len(variants))
	var wantDigest uint64
	var wantRoot string
	for i, v := range variants {
		workPath := filepath.Join(t.TempDir(), fmt.Sprintf("%s-%s.s4wave", workload, v.name))
		copyFile(t, seedPath, workPath)
		fx := newEncryptedFileWorldFixture(t, workPath, s4db.Options{
			CacheBytes:        v.s4CacheBytes,
			DisableValueCache: v.disableValueCache,
		}, seedRoot)
		m := fn(t, fx, v)
		m.workload = workload
		m.variant = v.name
		rootRef, err := fx.currentRootRef(context.Background())
		if err != nil {
			fx.close()
			t.Fatal(err)
		}
		m.finalRootHex = fmt.Sprintf("%x", rootRef.GetRootRef().GetHash().GetHash())
		fx.close()

		if i == 0 {
			wantDigest = m.outputDigest
			wantRoot = m.finalRootHex
		} else {
			if m.outputDigest != wantDigest {
				t.Fatalf("%s/%s output digest mismatch: got %x, want %x", workload, v.name, m.outputDigest, wantDigest)
			}
			if m.finalRootHex != wantRoot {
				t.Fatalf("%s/%s final root mismatch: got %s, want %s", workload, v.name, m.finalRootHex, wantRoot)
			}
		}
		out = append(out, m)
	}
	return out
}

// benchW1SingleSubRefresh simulates WatchWorldState / useWorldQuery: one
// subscriber reading 128 keys across 32 revisions where 2 keys change each rev.
func benchW1SingleSubRefresh(t *testing.T, fx *encryptedFileWorldFixture, v benchVariant) benchMetrics {
	ctx := context.Background()
	keys := make([]string, 128)
	for i := range keys {
		keys[i] = fmt.Sprintf("items/group%d/obj-%04d", i%4, i)
	}

	// Warm initial snapshot before timing the 32 refresh revisions.
	cursor := world.NewObjectBodyCursor(fx.engine, 4<<20)
	if v.useMechACond {
		tx, err := fx.engine.NewTransaction(ctx, false)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := cursor.ReadState(ctx, tx, keys); err != nil {
			tx.Discard()
			t.Fatal(err)
		}
		tx.Discard()
	}

	const rounds = 32
	if v.useMechAWatch {
		return benchW1WatchMode(t, fx, keys, rounds)
	}

	// Measure 32 revisions where 2 keys change per revision and the subscriber refreshes all 128.
	runtime.GC()
	var memBefore, memAfter runtime.MemStats
	runtime.ReadMemStats(&memBefore)
	s4Before := fx.db.HandleReadStats()
	cpuBefore := procCPUUs()
	wallStart := time.Now()

	latencies := make([]int64, 0, rounds)
	var digest uint64
	var totalBodies, totalBodyBytes uint64
	readCtx, rc := block.WithReadCounter(ctx)

	for r := range rounds {
		// Commit 2 changed objects (outside timed read latency, matching equal final roots).
		k1 := keys[(r*2)%len(keys)]
		k2 := keys[(r*2+1)%len(keys)]
		writeObjectBody(ctx, t, fx.engine, k1, makeRealisticBody((r*2)%len(keys), r+1))
		writeObjectBody(ctx, t, fx.engine, k2, makeRealisticBody((r*2+1)%len(keys), r+1))

		opStart := time.Now()
		tx, err := fx.engine.NewTransaction(readCtx, false)
		if err != nil {
			t.Fatal(err)
		}
		var bodies []*world.ObjectBody
		if v.useMechACond {
			bodies, err = cursor.ReadState(readCtx, tx, keys)
		} else {
			bodies, err = world.GetObjectBodiesBatch(readCtx, tx, keys)
		}
		tx.Discard()
		if err != nil {
			t.Fatal(err)
		}
		latencies = append(latencies, time.Since(opStart).Nanoseconds())

		digest = hashBodies(digest, bodies)
		for _, b := range bodies {
			if b.Exists {
				totalBodies++
				totalBodyBytes += uint64(len(b.Body))
			}
		}
	}

	wallDur := time.Since(wallStart)
	cpuUs := procCPUUs() - cpuBefore
	s4After := fx.db.HandleReadStats()
	runtime.ReadMemStats(&memAfter)
	rcSnap := rc.Snapshot()
	rss, hwm := procMemoryMiB()
	return benchMetrics{
		ops:               rounds,
		returnedBodies:    totalBodies,
		returnedBodyBytes: totalBodyBytes,
		checkedBlockReads: s4After.CheckedBlockReads - s4Before.CheckedBlockReads,
		checkedBlockBytes: s4After.CheckedBlockBytes - s4Before.CheckedBlockBytes,
		checkedValueReads: s4After.CheckedValueReads - s4Before.CheckedValueReads,
		checkedValueBytes: s4After.CheckedValueBytes - s4Before.CheckedValueBytes,
		valueCacheHits:    s4After.ValueCacheHits - s4Before.ValueCacheHits,
		valueCacheMisses:  s4After.ValueCacheMisses - s4Before.ValueCacheMisses,
		blockCounterReads: rcSnap.BlockReadCount,
		blockCounterBytes: rcSnap.BlockReadBytes,
		cpuUsPerOp:        cpuUs / float64(rounds),
		p50Us:             percentileUs(latencies, 50),
		p99Us:             percentileUs(latencies, 99),
		wallMs:            float64(wallDur.Microseconds()) / 1000.0,
		opsPerSec:         float64(rounds) / wallDur.Seconds(),
		allocBytesPerOp:   (memAfter.TotalAlloc - memBefore.TotalAlloc) / uint64(rounds),
		allocObjsPerOp:    (memAfter.Mallocs - memBefore.Mallocs) / uint64(rounds),
		rssMiB:            rss,
		hwmMiB:            hwm,
		outputDigest:      digest,
	}
}

// benchW1WatchMode runs W1 through ObjectBodyCursor.Watch (WatchChanges incremental sync).
func benchW1WatchMode(t *testing.T, fx *encryptedFileWorldFixture, keys []string, rounds int) benchMetrics {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cursor := world.NewObjectBodyCursor(fx.engine, 4<<20)

	type delivery struct {
		bodies []*world.ObjectBody
		at     time.Time
	}
	ch := make(chan delivery, rounds+4)
	errCh := make(chan error, 1)
	readCtx, rc := block.WithReadCounter(ctx)
	go func() {
		errCh <- cursor.Watch(readCtx, keys, func(_ uint64, bodies []*world.ObjectBody) error {
			ch <- delivery{bodies: bodies, at: time.Now()}
			return nil
		})
	}()

	// Consume the initial snapshot before starting timed measurements.
	select {
	case <-ch:
	case err := <-errCh:
		t.Fatalf("Watch init failed: %v", err)
	}

	runtime.GC()
	var memBefore, memAfter runtime.MemStats
	runtime.ReadMemStats(&memBefore)
	s4Before := fx.db.HandleReadStats()
	cpuBefore := procCPUUs()
	wallStart := time.Now()

	latencies := make([]int64, 0, rounds)
	var digest uint64
	var totalBodies, totalBodyBytes uint64

	for r := range rounds {
		// Commit both changed keys in one transaction to match one revision step.
		idx1 := (r * 2) % len(keys)
		idx2 := (r*2 + 1) % len(keys)
		writeObjectBody(ctx, t, fx.engine, keys[idx1], makeRealisticBody(idx1, r+1))
		// Wait for first commit delivery so watch tracks both commits cleanly.
		select {
		case <-ch:
		case err := <-errCh:
			t.Fatalf("Watch failed mid-round %d (1): %v", r, err)
		}
		writeObjectBody(ctx, t, fx.engine, keys[idx2], makeRealisticBody(idx2, r+1))
		opStart := time.Now()
		var d delivery
		select {
		case d = <-ch:
		case err := <-errCh:
			t.Fatalf("Watch failed mid-round %d (2): %v", r, err)
		}
		latencies = append(latencies, max(int64(0), d.at.Sub(opStart).Nanoseconds()))
		digest = hashBodies(digest, d.bodies)
		for _, b := range d.bodies {
			if b.Exists {
				totalBodies++
				totalBodyBytes += uint64(len(b.Body))
			}
		}
	}

	cancel()
	<-errCh

	wallDur := time.Since(wallStart)
	cpuUs := procCPUUs() - cpuBefore
	s4After := fx.db.HandleReadStats()
	runtime.ReadMemStats(&memAfter)
	rcSnap := rc.Snapshot()
	rss, hwm := procMemoryMiB()
	return benchMetrics{
		ops:               rounds,
		returnedBodies:    totalBodies,
		returnedBodyBytes: totalBodyBytes,
		checkedBlockReads: s4After.CheckedBlockReads - s4Before.CheckedBlockReads,
		checkedBlockBytes: s4After.CheckedBlockBytes - s4Before.CheckedBlockBytes,
		checkedValueReads: s4After.CheckedValueReads - s4Before.CheckedValueReads,
		checkedValueBytes: s4After.CheckedValueBytes - s4Before.CheckedValueBytes,
		valueCacheHits:    s4After.ValueCacheHits - s4Before.ValueCacheHits,
		valueCacheMisses:  s4After.ValueCacheMisses - s4Before.ValueCacheMisses,
		blockCounterReads: rcSnap.BlockReadCount,
		blockCounterBytes: rcSnap.BlockReadBytes,
		cpuUsPerOp:        cpuUs / float64(rounds),
		p50Us:             percentileUs(latencies, 50),
		p99Us:             percentileUs(latencies, 99),
		wallMs:            float64(wallDur.Microseconds()) / 1000.0,
		opsPerSec:         float64(rounds) / wallDur.Seconds(),
		allocBytesPerOp:   (memAfter.TotalAlloc - memBefore.TotalAlloc) / uint64(rounds),
		allocObjsPerOp:    (memAfter.Mallocs - memBefore.Mallocs) / uint64(rounds),
		rssMiB:            rss,
		hwmMiB:            hwm,
		outputDigest:      digest,
	}
}

// benchW2MultiSubShared simulates 6 independent scoped subscribers reading
// overlapping sets of 128 shared objects across 16 rounds.
func benchW2MultiSubShared(t *testing.T, fx *encryptedFileWorldFixture, v benchVariant) benchMetrics {
	ctx := context.Background()
	const numSubs = 6
	const rounds = 16
	sharedKeys := make([]string, 128)
	for i := range sharedKeys {
		sharedKeys[i] = fmt.Sprintf("items/group%d/obj-%04d", i%4, i)
	}

	// Create 6 independent scopedReadEngine mounts + per-subscriber cursors.
	scopes := []*device_policy.WorldReadScope{{TypeId: "type/item", KeyPrefix: "items/"}}
	engines := make([]world.Engine, numSubs)
	cursors := make([]*world.ObjectBodyCursor, numSubs)
	for s := range numSubs {
		engines[s] = resource_world.NewReadScopedEngine(ctx, fx.engine, scopes)
		cursors[s] = world.NewObjectBodyCursor(engines[s], 4<<20)
	}

	runtime.GC()
	var memBefore, memAfter runtime.MemStats
	runtime.ReadMemStats(&memBefore)
	s4Before := fx.db.HandleReadStats()
	cpuBefore := procCPUUs()
	wallStart := time.Now()

	totalOps := numSubs * rounds
	latencies := make([]int64, 0, totalOps)
	var digest uint64
	var totalBodies, totalBodyBytes uint64
	readCtx, rc := block.WithReadCounter(ctx)

	for r := range rounds {
		// Mutate 2 shared objects every 4 rounds so subscribers observe real churn.
		if r > 0 && r%4 == 0 {
			idx := (r * 3) % len(sharedKeys)
			writeObjectBody(ctx, t, fx.engine, sharedKeys[idx], makeRealisticBody(idx, r+1))
		}
		for s := range numSubs {
			opStart := time.Now()
			tx, err := engines[s].NewTransaction(readCtx, false)
			if err != nil {
				t.Fatal(err)
			}
			var bodies []*world.ObjectBody
			if v.useMechACond {
				bodies, err = cursors[s].ReadState(readCtx, tx, sharedKeys)
			} else {
				bodies, err = world.GetObjectBodiesBatch(readCtx, tx, sharedKeys)
			}
			tx.Discard()
			if err != nil {
				t.Fatal(err)
			}
			latencies = append(latencies, time.Since(opStart).Nanoseconds())
			digest = hashBodies(digest, bodies)
			for _, b := range bodies {
				if b.Exists {
					totalBodies++
					totalBodyBytes += uint64(len(b.Body))
				}
			}
		}
	}

	wallDur := time.Since(wallStart)
	cpuUs := procCPUUs() - cpuBefore
	s4After := fx.db.HandleReadStats()
	runtime.ReadMemStats(&memAfter)
	rcSnap := rc.Snapshot()
	rss, hwm := procMemoryMiB()
	return benchMetrics{
		ops:               totalOps,
		returnedBodies:    totalBodies,
		returnedBodyBytes: totalBodyBytes,
		checkedBlockReads: s4After.CheckedBlockReads - s4Before.CheckedBlockReads,
		checkedBlockBytes: s4After.CheckedBlockBytes - s4Before.CheckedBlockBytes,
		checkedValueReads: s4After.CheckedValueReads - s4Before.CheckedValueReads,
		checkedValueBytes: s4After.CheckedValueBytes - s4Before.CheckedValueBytes,
		valueCacheHits:    s4After.ValueCacheHits - s4Before.ValueCacheHits,
		valueCacheMisses:  s4After.ValueCacheMisses - s4Before.ValueCacheMisses,
		blockCounterReads: rcSnap.BlockReadCount,
		blockCounterBytes: rcSnap.BlockReadBytes,
		cpuUsPerOp:        cpuUs / float64(totalOps),
		p50Us:             percentileUs(latencies, 50),
		p99Us:             percentileUs(latencies, 99),
		wallMs:            float64(wallDur.Microseconds()) / 1000.0,
		opsPerSec:         float64(totalOps) / wallDur.Seconds(),
		allocBytesPerOp:   (memAfter.TotalAlloc - memBefore.TotalAlloc) / uint64(totalOps),
		allocObjsPerOp:    (memAfter.Mallocs - memBefore.Mallocs) / uint64(totalOps),
		rssMiB:            rss,
		hwmMiB:            hwm,
		outputDigest:      digest,
	}
}

// benchW3Scattered reads 512 distinct pseudo-random objects once each (32 pages
// of 16 keys) under a tight 2 MiB budget to verify zero scattered regression.
func benchW3Scattered(t *testing.T, fx *encryptedFileWorldFixture, _ benchVariant, numObjects int) benchMetrics {
	ctx := context.Background()
	perm := rand.New(rand.NewPCG(77, 99)).Perm(numObjects)
	const pages, pageSize = 32, 16

	runtime.GC()
	var memBefore, memAfter runtime.MemStats
	runtime.ReadMemStats(&memBefore)
	s4Before := fx.db.HandleReadStats()
	cpuBefore := procCPUUs()
	wallStart := time.Now()

	latencies := make([]int64, 0, pages)
	var digest uint64
	var totalBodies, totalBodyBytes uint64
	readCtx, rc := block.WithReadCounter(ctx)

	for p := range pages {
		keys := make([]string, pageSize)
		for j := range pageSize {
			idx := perm[p*pageSize+j]
			keys[j] = fmt.Sprintf("items/group%d/obj-%04d", idx%4, idx)
		}
		opStart := time.Now()
		tx, err := fx.engine.NewTransaction(readCtx, false)
		if err != nil {
			t.Fatal(err)
		}
		bodies, err := world.GetObjectBodiesBatch(readCtx, tx, keys)
		tx.Discard()
		if err != nil {
			t.Fatal(err)
		}
		latencies = append(latencies, time.Since(opStart).Nanoseconds())
		digest = hashBodies(digest, bodies)
		for _, b := range bodies {
			if b.Exists {
				totalBodies++
				totalBodyBytes += uint64(len(b.Body))
			}
		}
	}

	wallDur := time.Since(wallStart)
	cpuUs := procCPUUs() - cpuBefore
	s4After := fx.db.HandleReadStats()
	runtime.ReadMemStats(&memAfter)
	rcSnap := rc.Snapshot()
	rss, hwm := procMemoryMiB()
	return benchMetrics{
		ops:               pages,
		returnedBodies:    totalBodies,
		returnedBodyBytes: totalBodyBytes,
		checkedBlockReads: s4After.CheckedBlockReads - s4Before.CheckedBlockReads,
		checkedBlockBytes: s4After.CheckedBlockBytes - s4Before.CheckedBlockBytes,
		checkedValueReads: s4After.CheckedValueReads - s4Before.CheckedValueReads,
		checkedValueBytes: s4After.CheckedValueBytes - s4Before.CheckedValueBytes,
		valueCacheHits:    s4After.ValueCacheHits - s4Before.ValueCacheHits,
		valueCacheMisses:  s4After.ValueCacheMisses - s4Before.ValueCacheMisses,
		blockCounterReads: rcSnap.BlockReadCount,
		blockCounterBytes: rcSnap.BlockReadBytes,
		cpuUsPerOp:        cpuUs / float64(pages),
		p50Us:             percentileUs(latencies, 50),
		p99Us:             percentileUs(latencies, 99),
		wallMs:            float64(wallDur.Microseconds()) / 1000.0,
		opsPerSec:         float64(pages) / wallDur.Seconds(),
		allocBytesPerOp:   (memAfter.TotalAlloc - memBefore.TotalAlloc) / uint64(pages),
		allocObjsPerOp:    (memAfter.Mallocs - memBefore.Mallocs) / uint64(pages),
		rssMiB:            rss,
		hwmMiB:            hwm,
		outputDigest:      digest,
	}
}

// benchW4ColdStart measures a cold first read of 128 objects followed by 4
// warm refreshes after 2 writes each.
func benchW4ColdStart(t *testing.T, fx *encryptedFileWorldFixture, v benchVariant) benchMetrics {
	ctx := context.Background()
	keys := make([]string, 128)
	for i := range keys {
		keys[i] = fmt.Sprintf("items/group%d/obj-%04d", i%4, i+256)
	}
	cursor := world.NewObjectBodyCursor(fx.engine, 4<<20)

	runtime.GC()
	var memBefore, memAfter runtime.MemStats
	runtime.ReadMemStats(&memBefore)
	s4Before := fx.db.HandleReadStats()
	cpuBefore := procCPUUs()
	wallStart := time.Now()

	const steps = 5
	latencies := make([]int64, 0, steps)
	var digest uint64
	var totalBodies, totalBodyBytes uint64
	readCtx, rc := block.WithReadCounter(ctx)

	for step := range steps {
		if step > 0 {
			writeObjectBody(ctx, t, fx.engine, keys[step*2], makeRealisticBody(step*2+256, step))
			writeObjectBody(ctx, t, fx.engine, keys[step*2+1], makeRealisticBody(step*2+257, step))
		}
		opStart := time.Now()
		tx, err := fx.engine.NewTransaction(readCtx, false)
		if err != nil {
			t.Fatal(err)
		}
		var bodies []*world.ObjectBody
		if v.useMechACond {
			bodies, err = cursor.ReadState(readCtx, tx, keys)
		} else {
			bodies, err = world.GetObjectBodiesBatch(readCtx, tx, keys)
		}
		tx.Discard()
		if err != nil {
			t.Fatal(err)
		}
		latencies = append(latencies, time.Since(opStart).Nanoseconds())
		digest = hashBodies(digest, bodies)
		for _, b := range bodies {
			if b.Exists {
				totalBodies++
				totalBodyBytes += uint64(len(b.Body))
			}
		}
	}

	wallDur := time.Since(wallStart)
	cpuUs := procCPUUs() - cpuBefore
	s4After := fx.db.HandleReadStats()
	runtime.ReadMemStats(&memAfter)
	rcSnap := rc.Snapshot()
	rss, hwm := procMemoryMiB()
	return benchMetrics{
		ops:               steps,
		returnedBodies:    totalBodies,
		returnedBodyBytes: totalBodyBytes,
		checkedBlockReads: s4After.CheckedBlockReads - s4Before.CheckedBlockReads,
		checkedBlockBytes: s4After.CheckedBlockBytes - s4Before.CheckedBlockBytes,
		checkedValueReads: s4After.CheckedValueReads - s4Before.CheckedValueReads,
		checkedValueBytes: s4After.CheckedValueBytes - s4Before.CheckedValueBytes,
		valueCacheHits:    s4After.ValueCacheHits - s4Before.ValueCacheHits,
		valueCacheMisses:  s4After.ValueCacheMisses - s4Before.ValueCacheMisses,
		blockCounterReads: rcSnap.BlockReadCount,
		blockCounterBytes: rcSnap.BlockReadBytes,
		cpuUsPerOp:        cpuUs / float64(steps),
		p50Us:             percentileUs(latencies, 50),
		p99Us:             percentileUs(latencies, 99),
		wallMs:            float64(wallDur.Microseconds()) / 1000.0,
		opsPerSec:         float64(steps) / wallDur.Seconds(),
		allocBytesPerOp:   (memAfter.TotalAlloc - memBefore.TotalAlloc) / uint64(steps),
		allocObjsPerOp:    (memAfter.Mallocs - memBefore.Mallocs) / uint64(steps),
		rssMiB:            rss,
		hwmMiB:            hwm,
		outputDigest:      digest,
	}
}

// benchW5ReconnectUnknown exercises mid-stream Unknown/reconnect resets across
// 16 rounds (forcing a full authorized rebuild every 4th round).
func benchW5ReconnectUnknown(t *testing.T, fx *encryptedFileWorldFixture, v benchVariant) benchMetrics {
	ctx := context.Background()
	keys := make([]string, 128)
	for i := range keys {
		keys[i] = fmt.Sprintf("items/group%d/obj-%04d", i%4, i+512)
	}
	const rounds = 16

	// For Watch mode, use unknownGapEngine injecting Unknown every 4th round.
	if v.useMechAWatch {
		gapEng := &unknownGapEngine{Engine: fx.engine}
		wctx, cancel := context.WithCancel(ctx)
		defer cancel()
		cursor := world.NewObjectBodyCursor(gapEng, 4<<20)
		ch := make(chan []*world.ObjectBody, rounds+4)
		errCh := make(chan error, 1)
		readCtx, rc := block.WithReadCounter(wctx)
		go func() {
			errCh <- cursor.Watch(readCtx, keys, func(_ uint64, bodies []*world.ObjectBody) error {
				ch <- bodies
				return nil
			})
		}()
		select {
		case <-ch:
		case err := <-errCh:
			t.Fatalf("W5 Watch init: %v", err)
		}

		runtime.GC()
		var memBefore, memAfter runtime.MemStats
		runtime.ReadMemStats(&memBefore)
		s4Before := fx.db.HandleReadStats()
		cpuBefore := procCPUUs()
		wallStart := time.Now()
		latencies := make([]int64, 0, rounds)
		var digest uint64
		var totalBodies, totalBodyBytes uint64

		for r := range rounds {
			if r%4 == 0 {
				gapEng.injectUnknown.Store(true)
			}
			writeObjectBody(ctx, t, fx.engine, keys[r%len(keys)], makeRealisticBody(r%len(keys)+512, r+1))
			opStart := time.Now()
			var bodies []*world.ObjectBody
			select {
			case bodies = <-ch:
			case err := <-errCh:
				t.Fatalf("W5 Watch round %d: %v", r, err)
			}
			latencies = append(latencies, time.Since(opStart).Nanoseconds())
			digest = hashBodies(digest, bodies)
			for _, b := range bodies {
				if b.Exists {
					totalBodies++
					totalBodyBytes += uint64(len(b.Body))
				}
			}
		}
		cancel()
		<-errCh

		wallDur := time.Since(wallStart)
		cpuUs := procCPUUs() - cpuBefore
		s4After := fx.db.HandleReadStats()
		runtime.ReadMemStats(&memAfter)
		rcSnap := rc.Snapshot()
		rss, hwm := procMemoryMiB()
		return benchMetrics{
			ops:               rounds,
			returnedBodies:    totalBodies,
			returnedBodyBytes: totalBodyBytes,
			checkedBlockReads: s4After.CheckedBlockReads - s4Before.CheckedBlockReads,
			checkedBlockBytes: s4After.CheckedBlockBytes - s4Before.CheckedBlockBytes,
			checkedValueReads: s4After.CheckedValueReads - s4Before.CheckedValueReads,
			checkedValueBytes: s4After.CheckedValueBytes - s4Before.CheckedValueBytes,
			valueCacheHits:    s4After.ValueCacheHits - s4Before.ValueCacheHits,
			valueCacheMisses:  s4After.ValueCacheMisses - s4Before.ValueCacheMisses,
			blockCounterReads: rcSnap.BlockReadCount,
			blockCounterBytes: rcSnap.BlockReadBytes,
			cpuUsPerOp:        cpuUs / float64(rounds),
			p50Us:             percentileUs(latencies, 50),
			p99Us:             percentileUs(latencies, 99),
			wallMs:            float64(wallDur.Microseconds()) / 1000.0,
			opsPerSec:         float64(rounds) / wallDur.Seconds(),
			allocBytesPerOp:   (memAfter.TotalAlloc - memBefore.TotalAlloc) / uint64(rounds),
			allocObjsPerOp:    (memAfter.Mallocs - memBefore.Mallocs) / uint64(rounds),
			rssMiB:            rss,
			hwmMiB:            hwm,
			outputDigest:      digest,
		}
	}

	// Non-watch modes: reset cursor every 4th round to simulate reconnects.
	cursor := world.NewObjectBodyCursor(fx.engine, 4<<20)
	runtime.GC()
	var memBefore, memAfter runtime.MemStats
	runtime.ReadMemStats(&memBefore)
	s4Before := fx.db.HandleReadStats()
	cpuBefore := procCPUUs()
	wallStart := time.Now()
	latencies := make([]int64, 0, rounds)
	var digest uint64
	var totalBodies, totalBodyBytes uint64
	readCtx, rc := block.WithReadCounter(ctx)

	for r := range rounds {
		if r%4 == 0 {
			cursor.Reset()
		}
		writeObjectBody(ctx, t, fx.engine, keys[r%len(keys)], makeRealisticBody(r%len(keys)+512, r+1))
		opStart := time.Now()
		tx, err := fx.engine.NewTransaction(readCtx, false)
		if err != nil {
			t.Fatal(err)
		}
		var bodies []*world.ObjectBody
		if v.useMechACond {
			bodies, err = cursor.ReadState(readCtx, tx, keys)
		} else {
			bodies, err = world.GetObjectBodiesBatch(readCtx, tx, keys)
		}
		tx.Discard()
		if err != nil {
			t.Fatal(err)
		}
		latencies = append(latencies, time.Since(opStart).Nanoseconds())
		digest = hashBodies(digest, bodies)
		for _, b := range bodies {
			if b.Exists {
				totalBodies++
				totalBodyBytes += uint64(len(b.Body))
			}
		}
	}

	wallDur := time.Since(wallStart)
	cpuUs := procCPUUs() - cpuBefore
	s4After := fx.db.HandleReadStats()
	runtime.ReadMemStats(&memAfter)
	rcSnap := rc.Snapshot()
	rss, hwm := procMemoryMiB()
	return benchMetrics{
		ops:               rounds,
		returnedBodies:    totalBodies,
		returnedBodyBytes: totalBodyBytes,
		checkedBlockReads: s4After.CheckedBlockReads - s4Before.CheckedBlockReads,
		checkedBlockBytes: s4After.CheckedBlockBytes - s4Before.CheckedBlockBytes,
		checkedValueReads: s4After.CheckedValueReads - s4Before.CheckedValueReads,
		checkedValueBytes: s4After.CheckedValueBytes - s4Before.CheckedValueBytes,
		valueCacheHits:    s4After.ValueCacheHits - s4Before.ValueCacheHits,
		valueCacheMisses:  s4After.ValueCacheMisses - s4Before.ValueCacheMisses,
		blockCounterReads: rcSnap.BlockReadCount,
		blockCounterBytes: rcSnap.BlockReadBytes,
		cpuUsPerOp:        cpuUs / float64(rounds),
		p50Us:             percentileUs(latencies, 50),
		p99Us:             percentileUs(latencies, 99),
		wallMs:            float64(wallDur.Microseconds()) / 1000.0,
		opsPerSec:         float64(rounds) / wallDur.Seconds(),
		allocBytesPerOp:   (memAfter.TotalAlloc - memBefore.TotalAlloc) / uint64(rounds),
		allocObjsPerOp:    (memAfter.Mallocs - memBefore.Mallocs) / uint64(rounds),
		rssMiB:            rss,
		hwmMiB:            hwm,
		outputDigest:      digest,
	}
}

// runReuseTelemetryBreakdown exercises WorldStateResource.GetObjectBodiesBatch
// through both single-subscriber repeated refreshes and multi-subscriber shared
// reads, printing the bounded ObjectBodyReuseTracker breakdown.
func runReuseTelemetryBreakdown(t *testing.T, seedPath string, seedRoot *bucket.ObjectRef) {
	t.Helper()
	ctx := context.Background()
	le := logrus.NewEntry(logrus.New())
	workPath := filepath.Join(t.TempDir(), "telemetry.s4wave")
	copyFile(t, seedPath, workPath)
	fx := newEncryptedFileWorldFixture(t, workPath, s4db.Options{CacheBytes: 4 << 20, DisableValueCache: true}, seedRoot)
	defer fx.close()

	keys := make([]string, 64)
	for i := range keys {
		keys[i] = fmt.Sprintf("items/group%d/obj-%04d", i%4, i)
	}

	// Case A: Single-subscriber repeated polls across 8 revisions (2 objects mutated per rev).
	trackerSingle := resource_world.NewObjectBodyReuseTracker(4096)
	mountSingle := resource_world.NewMount(le, nil, nil,
		resource_world.WithSpaceID("bench-space"),
		resource_world.WithObjectBodyReuseTracker(trackerSingle),
	)
	wsResSingle := mountSingle.NewWorldStateResource(world.NewEngineWorldState(fx.engine, false))
	for r := range 8 {
		if r > 0 {
			writeObjectBody(ctx, t, fx.engine, keys[(r*2)%len(keys)], makeRealisticBody((r*2)%len(keys), r))
			writeObjectBody(ctx, t, fx.engine, keys[(r*2+1)%len(keys)], makeRealisticBody((r*2+1)%len(keys), r))
		}
		strm := &benchStream{ctx: ctx}
		if err := wsResSingle.GetObjectBodiesBatch(&s4wave_world.GetObjectBodiesBatchRequest{ObjectKeys: keys}, strm); err != nil {
			t.Fatal(err)
		}
	}
	wsResSingle.Close()
	snapSingle := trackerSingle.Snapshot()

	// Case B: 6 distinct subscribers (each its own mount + scopedReadEngine) reading the same 64 keys once each.
	trackerMulti := resource_world.NewObjectBodyReuseTracker(4096)
	scopes := []*device_policy.WorldReadScope{{TypeId: "type/item", KeyPrefix: "items/"}}
	var wg sync.WaitGroup
	errCh := make(chan error, 6)
	for range 6 {
		wg.Go(func() {
			scoped := resource_world.NewReadScopedEngine(ctx, fx.engine, scopes)
			mount := resource_world.NewMount(le, nil, nil,
				resource_world.WithSpaceID("bench-space"),
				resource_world.WithReadOnlyScope(),
				resource_world.WithObjectBodyReuseTracker(trackerMulti),
			)
			tx, err := scoped.NewTransaction(ctx, false)
			if err != nil {
				errCh <- err
				return
			}
			defer tx.Discard()
			res := mount.NewWorldStateResource(tx)
			defer res.Close()
			strm := &benchStream{ctx: ctx}
			if err := res.GetObjectBodiesBatch(&s4wave_world.GetObjectBodiesBatchRequest{ObjectKeys: keys}, strm); err != nil {
				errCh <- err
			}
		})
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}
	snapMulti := trackerMulti.Snapshot()

	fmt.Println("\n=== OBJECT BODY REUSE TELEMETRY BREAKDOWN (BENCHMARK, NOT LIVE) ===")
	fmt.Printf("SingleSub(1 sub x 8 revs x 64 keys, 2 mut/rev): returned=%d (%d B) sameSubSameSnap=%d sameSubCrossSnap=%d (%d B) crossSubRev=%d crossSubBytes=%d (%d B)\n",
		snapSingle.ReturnedBodies, snapSingle.ReturnedBodyBytes,
		snapSingle.SameSubscriberSameSnapshotRepeats, snapSingle.SameSubscriberCrossSnapshotRepeats, snapSingle.SameSubscriberUnchangedBytes,
		snapSingle.CrossSubscriberSameRevRepeats, snapSingle.CrossSubscriberSameBytesRepeats, snapSingle.CrossSubscriberSharedBytes)
	fmt.Printf("MultiSub (6 subs x 1 rev x 64 shared keys):     returned=%d (%d B) sameSubSameSnap=%d sameSubCrossSnap=%d (%d B) crossSubRev=%d crossSubBytes=%d (%d B)\n",
		snapMulti.ReturnedBodies, snapMulti.ReturnedBodyBytes,
		snapMulti.SameSubscriberSameSnapshotRepeats, snapMulti.SameSubscriberCrossSnapshotRepeats, snapMulti.SameSubscriberUnchangedBytes,
		snapMulti.CrossSubscriberSameRevRepeats, snapMulti.CrossSubscriberSameBytesRepeats, snapMulti.CrossSubscriberSharedBytes)
}
