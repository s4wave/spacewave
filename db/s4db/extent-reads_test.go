//go:build darwin || linux

package s4db

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sync/errgroup"
)

// extentKey identifies one verified storage extent by (db, run, offset, length).
type extentKey struct {
	// db numbers the s4db handle.
	db uint64
	// run is the immutable run ID owning the extent, or 0 for non-run reads.
	run uint64
	// off is the byte offset of the extent inside the database file.
	off uint64
	// n is the extent byte length.
	n uint32
}

// extentTraceSummary aggregates extent-level read amplification metrics over a run.
type extentTraceSummary struct {
	// totalReads counts all ReadAt calls observed on the traced storage.
	totalReads uint64
	// totalBytes counts all bytes read via ReadAt on the traced storage.
	totalBytes uint64
	// dataReads counts ReadAt calls targeting run data blocks (not footers, filters, or indexes).
	dataReads uint64
	// dataBytes counts bytes read by dataReads.
	dataBytes uint64
	// metaReads counts ReadAt calls targeting run footers, filters, or index partitions.
	metaReads uint64
	// distinctPerBatchSum sums distinct data extents touched within each batch.
	distinctPerBatchSum uint64
	// distinctAcrossBatches counts distinct data extents touched across all batches.
	distinctAcrossBatches uint64
	// parallelDupReads counts data reads whose extent was already in-flight in another goroutine.
	parallelDupReads uint64
	// sameBatchSeqDupReads counts non-parallel repeat reads of the same extent within one batch.
	sameBatchSeqDupReads uint64
	// crossBatchDupReads counts reads of an extent already read in a prior batch.
	crossBatchDupReads uint64
	// reuseDistBuckets counts cross-batch repeats by batch-distance bucket:
	// [0]=1, [1]=2..4, [2]=5..16, [3]=17..64, [4]=65..256, [5]=257+.
	reuseDistBuckets [6]uint64
}

// tracingStorage wraps a storage implementation to classify every ReadAt by
// exact (db, run, offset, length) and detect parallel vs sequential duplicates.
type tracingStorage struct {
	// storage embeds the underlying storage for all non-ReadAt methods.
	storage
	// dbID is the s4db handle number attached to recorded extents.
	dbID uint64
	// chunkToRun maps each run chunk index to its immutable run ID.
	chunkToRun map[uint64]uint64
	// metaExtents marks known footer, filter, and index partition extents.
	metaExtents map[extentKey]struct{}
	// mtx guards all mutable tracking maps and batch state below.
	mtx sync.Mutex
	// enabled gates recording so fixture setup and verification stay excluded.
	enabled bool
	// readDelay optionally injects per-ReadAt latency to trigger lookupSlow fan-out.
	readDelay time.Duration
	// batchID is the 1-based index of the active batch.
	batchID int
	// inFlight tracks concurrent active ReadAt calls per extent.
	inFlight map[extentKey]int
	// batchSeen tracks data extents read during the current batch.
	batchSeen map[extentKey]int
	// lastBatch records the most recent batchID that read each data extent.
	lastBatch map[extentKey]int
	// summary accumulates all counters across batches.
	summary extentTraceSummary
}

// newTracingStorage builds a tracingStorage indexed by the current runs of db.
func newTracingStorage(db *DB) *tracingStorage {
	// Snapshot the active manifest to map chunks to runs and identify metadata extents.
	st, stripe := db.acquire()
	chunkToRun := make(map[uint64]uint64)
	metaExtents := make(map[extentKey]struct{})
	for _, rm := range st.m.runs {
		for _, c := range rm.chunks {
			chunkToRun[c] = rm.id
		}
		metaExtents[extentKey{db: db.runs.db, run: rm.id, off: rm.footer.off, n: rm.footer.n}] = struct{}{}
		if rr, err := db.runs.reader(rm); err == nil {
			for _, p := range rr.footer.parts {
				metaExtents[extentKey{db: db.runs.db, run: rm.id, off: p.filter.off, n: p.filter.n}] = struct{}{}
				metaExtents[extentKey{db: db.runs.db, run: rm.id, off: p.index.off, n: p.index.n}] = struct{}{}
			}
		}
	}
	db.release(st, stripe)

	return &tracingStorage{
		storage:     db.runs.s,
		dbID:        db.runs.db,
		chunkToRun:  chunkToRun,
		metaExtents: metaExtents,
		inFlight:    make(map[extentKey]int),
		batchSeen:   make(map[extentKey]int),
		lastBatch:   make(map[extentKey]int),
	}
}

// beginBatch starts accounting for a new batch and closes the prior batch's distinct tally.
func (ts *tracingStorage) beginBatch() {
	ts.mtx.Lock()
	if ts.batchID > 0 {
		ts.summary.distinctPerBatchSum += uint64(len(ts.batchSeen))
		clear(ts.batchSeen)
	}
	ts.batchID++
	ts.enabled = true
	ts.mtx.Unlock()
}

// finish stops recording and returns the final extentTraceSummary.
func (ts *tracingStorage) finish() extentTraceSummary {
	ts.mtx.Lock()
	defer ts.mtx.Unlock()
	if ts.batchID > 0 && len(ts.batchSeen) > 0 {
		ts.summary.distinctPerBatchSum += uint64(len(ts.batchSeen))
		clear(ts.batchSeen)
	}
	ts.enabled = false
	ts.summary.distinctAcrossBatches = uint64(len(ts.lastBatch))
	return ts.summary
}

// reset clears all counters and maps for a fresh measurement pass.
func (ts *tracingStorage) reset() {
	ts.mtx.Lock()
	ts.enabled = false
	ts.batchID = 0
	clear(ts.inFlight)
	clear(ts.batchSeen)
	clear(ts.lastBatch)
	ts.summary = extentTraceSummary{}
	ts.mtx.Unlock()
}

// ReadAt forwards the read to the underlying storage while recording extent identity,
// parallel in-flight collisions, same-batch repeats, and cross-batch reuse distance.
func (ts *tracingStorage) ReadAt(p []byte, off int64) (int, error) {
	// Identify the extent before issuing the underlying ReadAt.
	uoff := uint64(off)
	runID, isRunChunk := ts.chunkToRun[chunkOf(uoff)]
	ek := extentKey{db: ts.dbID, run: runID, off: uoff, n: uint32(len(p))}
	_, isMeta := ts.metaExtents[ek]
	isData := isRunChunk && !isMeta

	// Record entry state and detect concurrent in-flight duplicates.
	ts.mtx.Lock()
	active := ts.enabled
	delay := ts.readDelay
	if active {
		ts.summary.totalReads++
		ts.summary.totalBytes += uint64(len(p))
		if isMeta {
			ts.summary.metaReads++
		} else if isData {
			ts.summary.dataReads++
			ts.summary.dataBytes += uint64(len(p))
			if ts.inFlight[ek] > 0 {
				ts.summary.parallelDupReads++
			} else if ts.batchSeen[ek] > 0 {
				ts.summary.sameBatchSeqDupReads++
			} else if prev, ok := ts.lastBatch[ek]; ok && prev < ts.batchID {
				ts.summary.crossBatchDupReads++
				dist := ts.batchID - prev
				switch {
				case dist == 1:
					ts.summary.reuseDistBuckets[0]++
				case dist <= 4:
					ts.summary.reuseDistBuckets[1]++
				case dist <= 16:
					ts.summary.reuseDistBuckets[2]++
				case dist <= 64:
					ts.summary.reuseDistBuckets[3]++
				case dist <= 256:
					ts.summary.reuseDistBuckets[4]++
				default:
					ts.summary.reuseDistBuckets[5]++
				}
			}
			ts.inFlight[ek]++
			ts.batchSeen[ek]++
			ts.lastBatch[ek] = ts.batchID
		}
	}
	ts.mtx.Unlock()

	// Perform the actual storage read outside the mutex.
	if active && isData && delay > 0 {
		time.Sleep(delay)
	}
	n, err := ts.storage.ReadAt(p, off)

	// Decrement the in-flight counter once the read finishes.
	if active && isData {
		ts.mtx.Lock()
		ts.inFlight[ek]--
		if ts.inFlight[ek] == 0 {
			delete(ts.inFlight, ek)
		}
		ts.mtx.Unlock()
	}
	return n, err
}

// extentGroupOpts configures the test-only shadow extent-grouped lookup prototype.
type extentGroupOpts struct {
	// maxWorkers caps concurrent distinct-extent reads (<= 1 runs inline).
	maxWorkers int
	// admitFirstTouch admits missed extents into bgCache on first touch instead of
	// waiting for the second-touch ghost filter.
	admitFirstTouch bool
}

// lookupEachGrouped is a test-only shadow prototype of extent-grouped batch lookup.
// It resolves memtable hits and cached run filters/indexes first, groups pending
// keys by exact (db, run, offset, length) extent, reads each distinct extent once
// per round, and advances Bloom false positives to the next candidate run in
// lookupOrder.
func (db *DB) lookupEachGrouped(
	st *state,
	keys [][]byte,
	order []int,
	cache bool,
	bgCache *bgBlockCache,
	opts extentGroupOpts,
	fn func(i int, v value, found bool) error,
) error {
	// Answer memtable hits immediately and collect run-bound keys.
	count := len(order)
	if order == nil {
		count = len(keys)
	}
	type pendingKey struct {
		// origIdx is the caller's index in keys.
		origIdx int
		// hash is the cached xxhash64 filter hash for keys[origIdx].
		hash uint64
		// levelIdx is the next level slice index in levels to probe.
		levelIdx int
		// runIdx is the next run index inside levels[levelIdx] to probe.
		runIdx int
	}
	pending := make([]pendingKey, 0, count)
	for n := range count {
		i := n
		if order != nil {
			i = order[n]
		}
		e, ok := st.unflushed(keys[i])
		if ok {
			if err := fn(i, e.val, e.val.kind != valueDeleted); err != nil {
				return err
			}
			continue
		}
		pending = append(pending, pendingKey{
			origIdx: i,
			hash:    keyHash(keys[i]),
		})
	}
	if len(pending) == 0 {
		return nil
	}

	// Process rounds until every key is either found or exhausts all candidate runs.
	levels := st.m.levelSlices()
	type extentGroup struct {
		// key identifies the distinct (db, run, off, n) extent.
		key extentKey
		// rr is the owning runReader.
		rr *runReader
		// at is the extent ref.
		at ref
		// members indexes pending entries that share this extent.
		members []int
	}
	for len(pending) > 0 {
		// Resolve each pending key to its next candidate (runReader, extent ref)
		// using only run ranges, cached Bloom filters, and cached fence indexes.
		groupIdx := make(map[extentKey]int, len(pending))
		groups := make([]extentGroup, 0, len(pending))
		for pkIdx := range pending {
			pk := &pending[pkIdx]
			k := keys[pk.origIdx]
			var chosenRR *runReader
			var chosenAt ref
			foundCandidate := false
			for pk.levelIdx < len(levels) && !foundCandidate {
				lv := levels[pk.levelIdx]
				if lv[0].level != 0 {
					// Lower levels have non-overlapping runs: bisect once.
					if pk.runIdx == 0 {
						j := sort.Search(len(lv), func(j int) bool { return bytes.Compare(lv[j].largest, k) >= 0 })
						if j < len(lv) {
							m := &lv[j]
							if bytes.Compare(k, m.smallest) >= 0 && bytes.Compare(k, m.largest) <= 0 {
								rr, at, ok, err := db.resolveRunExtent(m, k, pk.hash)
								if err != nil {
									return err
								}
								if ok {
									chosenRR, chosenAt, foundCandidate = rr, at, true
								}
							}
						}
					}
					pk.levelIdx++
					pk.runIdx = 0
					continue
				}

				// Level 0 runs may overlap: scan remaining runs newest first.
				for pk.runIdx < len(lv) {
					m := &lv[pk.runIdx]
					pk.runIdx++
					if bytes.Compare(k, m.smallest) < 0 || bytes.Compare(k, m.largest) > 0 {
						continue
					}
					rr, at, ok, err := db.resolveRunExtent(m, k, pk.hash)
					if err != nil {
						return err
					}
					if ok {
						chosenRR, chosenAt, foundCandidate = rr, at, true
						break
					}
				}
				if !foundCandidate {
					pk.levelIdx++
					pk.runIdx = 0
				}
			}
			if !foundCandidate {
				// Key is absent from every remaining run.
				if err := fn(pk.origIdx, value{}, false); err != nil {
					return err
				}
				continue
			}

			// Add this key to the unique group for its (db, run, off, n) extent.
			ek := extentKey{db: db.runs.db, run: chosenRR.meta.id, off: chosenAt.off, n: chosenAt.n}
			gi, exists := groupIdx[ek]
			if !exists {
				gi = len(groups)
				groupIdx[ek] = gi
				groups = append(groups, extentGroup{key: ek, rr: chosenRR, at: chosenAt})
			}
			groups[gi].members = append(groups[gi].members, pkIdx)
		}
		if len(groups) == 0 {
			return nil
		}

		// Read each distinct extent once and search all member keys against it.
		// Keys that miss due to a Bloom false positive stay in nextPending.
		nextMask := make([]bool, len(pending))
		readGroup := func(g *extentGroup, sc *getScratch) error {
			var bb []byte
			var err error
			if cache {
				bb, err = g.rr.block(g.at, nil)
			} else if opts.admitFirstTouch && bgCache != nil {
				bb, err = g.rr.pointBlockFirstTouch(g.at, sc)
			} else {
				bb, err = g.rr.pointBlock(g.at, sc)
			}
			if err != nil {
				return err
			}
			blk, err := decodeBlock(bb)
			if err != nil {
				return err
			}
			for _, pkIdx := range g.members {
				origIdx := pending[pkIdx].origIdx
				v, ok := blk.find(keys[origIdx])
				if ok {
					if err := fn(origIdx, v, v.kind != valueDeleted); err != nil {
						return err
					}
				} else {
					nextMask[pkIdx] = true
				}
			}
			return nil
		}

		workers := opts.maxWorkers
		if workers <= 1 || len(groups) <= 1 {
			var sc *getScratch
			if !cache {
				sc = borrowScratch()
				sc.bgCache = bgCache
				defer returnScratch(sc)
			}
			for i := range groups {
				if err := readGroup(&groups[i], sc); err != nil {
					return err
				}
			}
		} else {
			// Run inline until a slow extent read occurs, then overlap distinct
			// extents across up to workers goroutines with zero extent duplication.
			var next atomic.Int64
			var eg errgroup.Group
			spawned := false
			var runWorker func(inline bool) error
			runWorker = func(inline bool) error {
				var sc *getScratch
				if !cache {
					sc = borrowScratch()
					sc.bgCache = bgCache
					defer returnScratch(sc)
				}
				for {
					idx := int(next.Add(1) - 1)
					if idx >= len(groups) {
						return nil
					}
					start := time.Now()
					if err := readGroup(&groups[idx], sc); err != nil {
						return err
					}
					if inline && !spawned && len(groups)-idx > 2 && time.Since(start) >= lookupSlow {
						spawned = true
						for range min(workers, len(groups)-idx-1) - 1 {
							eg.Go(func() error { return runWorker(false) })
						}
					}
				}
			}
			err := runWorker(true)
			if werr := eg.Wait(); err == nil {
				err = werr
			}
			if err != nil {
				return err
			}
		}

		// Compact pending to only the keys that missed (Bloom false positives).
		nextPending := pending[:0]
		for pkIdx, keep := range nextMask {
			if keep {
				nextPending = append(nextPending, pending[pkIdx])
			}
		}
		pending = nextPending
	}
	return nil
}

// pointBlockFirstTouch mirrors pointBlock but admits misses into sc.bgCache on
// the first touch (bypassing the second-touch ghost filter) for shadow testing.
func (rr *runReader) pointBlockFirstTouch(at ref, sc *getScratch) ([]byte, error) {
	if sc == nil {
		return rr.block(at, nil)
	}
	if sc.reader == rr && sc.at == at {
		bgReadCounters.consecHits.Add(1)
		return sc.last, nil
	}
	sc.releaseBGEntry()
	sc.reader, sc.last = nil, nil
	fgKey := cacheKey{db: rr.src.db, run: rr.meta.id, off: at.off}
	if b := rr.src.cache.get(fgKey); b != nil {
		bgReadCounters.fgCacheHits.Add(1)
		sc.reader, sc.at, sc.last = rr, at, b
		return b, nil
	}
	bgKey := bgBlockKey{db: rr.src.db, run: rr.meta.id, at: at}
	entry, buf, admit := sc.bgCache.lookupOrNoteFirstTouch(bgKey, int64(at.n))
	if entry != nil {
		sc.bgEntry = entry
		sc.reader, sc.at, sc.last = rr, at, entry.data
		return entry.data, nil
	}
	if admit {
		b, err := rr.src.readChecked(at, buf)
		if err != nil {
			sc.bgCache.recycleBuf(buf)
			return nil, err
		}
		bgReadCounters.blockReads.Add(1)
		bgReadCounters.blockBytes.Add(uint64(len(b)))
		if e := sc.bgCache.putPinned(bgKey, b); e != nil {
			sc.bgEntry = e
			sc.reader, sc.at, sc.last = rr, at, e.data
			return e.data, nil
		}
		sc.reader, sc.at, sc.last = rr, at, b
		return b, nil
	}
	b, err := rr.src.readChecked(at, sc.block)
	if err != nil {
		return nil, err
	}
	bgReadCounters.blockReads.Add(1)
	bgReadCounters.blockBytes.Add(uint64(len(b)))
	sc.block = b
	sc.reader, sc.at, sc.last = rr, at, b
	return b, nil
}

// lookupOrNoteFirstTouch is a test-only helper on bgBlockCache that admits any
// missed extent within budget/4 on its first touch instead of requiring a ghost hit.
func (c *bgBlockCache) lookupOrNoteFirstTouch(k bgBlockKey, n int64) (entry *bgCacheEntry, buf []byte, admit bool) {
	if c == nil {
		return nil, nil, false
	}
	c.mtx.Lock()
	defer c.mtx.Unlock()
	if c.released {
		return nil, nil, false
	}
	if c.entries != nil {
		if e := c.entries[k]; e != nil {
			e.hit = true
			e.refs++
			bgReadCounters.bgCacheHits.Add(1)
			return e, nil, false
		}
	}
	bgReadCounters.bgCacheMisses.Add(1)
	if n <= 0 || n > c.budget/4 {
		return nil, nil, false
	}
	return nil, c.takeBufLocked(int(n)), true
}

// lookupEachSingleWorker runs lookupEachWith's exact per-key logic on one inline
// goroutine so benchmarks can disentangle parallel worker misses from single-worker
// second-touch and scratch behavior.
func (db *DB) lookupEachSingleWorker(
	st *state,
	keys [][]byte,
	order []int,
	cache bool,
	bgCache *bgBlockCache,
	fn func(i int, v value, found bool) error,
) error {
	count := len(order)
	if order == nil {
		count = len(keys)
	}
	var sc *getScratch
	if !cache {
		sc = borrowScratch()
		sc.bgCache = bgCache
		defer returnScratch(sc)
	}
	for n := range count {
		i := n
		if order != nil {
			i = order[n]
		}
		if e, ok := st.unflushed(keys[i]); ok {
			if err := fn(i, e.val, e.val.kind != valueDeleted); err != nil {
				return err
			}
			continue
		}
		v, found, err := db.lookupRuns(st, keys[i], sc)
		if err != nil {
			return err
		}
		if err := fn(i, v, found); err != nil {
			return err
		}
	}
	return nil
}

// TestExtentGroupingParity verifies that lookupEachGrouped produces identical
// results to lookupEachWith across multi-level runs, tombstones, missing keys,
// and shared extents while eliminating parallel duplicate extent reads.
func TestExtentGroupingParity(t *testing.T) {
	// Build a multi-run database with inline values, external values, and tombstones.
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "extent-parity.s4wave")
	dbBuild, err := Open(path, Options{
		CacheBytes:                   256 << 10,
		memtable:                     64 << 10,
		BackgroundSnapshotCacheBytes: 256 << 10,
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	allKeys := make([][]byte, 0, 2400)
	for round := range 4 {
		tx, err := dbBuild.NewTransaction(ctx, true)
		if err != nil {
			t.Fatalf("NewTransaction round %d: %v", round, err)
		}
		for i := range 600 {
			id := round*500 + i
			h := sha256.Sum256([]byte(fmt.Sprintf("key-%06d", id)))
			k := append([]byte{'b'}, h[:]...)
			if round == 3 && i%5 == 0 {
				if err := tx.Delete(ctx, k); err != nil {
					t.Fatalf("Delete: %v", err)
				}
			} else {
				val := bytes.Repeat([]byte{byte(id)}, 48+(id%600))
				if err := tx.Set(ctx, k, val); err != nil {
					t.Fatalf("Set: %v", err)
				}
			}
			allKeys = append(allKeys, k)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("Commit round %d: %v", round, err)
		}
	}
	// Add missing keys to exercise Bloom filters and false positives.
	for i := range 200 {
		h := sha256.Sum256([]byte(fmt.Sprintf("missing-%06d", i)))
		allKeys = append(allKeys, append([]byte{'b'}, h[:]...))
	}
	if err := dbBuild.Close(); err != nil {
		t.Fatalf("Close after build: %v", err)
	}

	// Reopen read-only with a small cache and wrap runs.s with tracingStorage.
	db, err := Open(path, Options{
		ReadOnly:                     true,
		CacheBytes:                   256 << 10,
		BackgroundSnapshotCacheBytes: 256 << 10,
	})
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer func() { _ = db.Close() }()
	ts := newTracingStorage(db)
	db.runs.s = ts

	// Sort keys as GetBatch does and compare lookupEachWith vs lookupEachGrouped.
	order := make([]int, len(allKeys))
	for i := range order {
		order[i] = i
	}
	slices.SortFunc(order, func(i, j int) int { return bytes.Compare(allKeys[i], allKeys[j]) })

	st, stripe := db.acquire()
	defer db.release(st, stripe)

	wantFound := make([]bool, len(allKeys))
	wantVals := make([][]byte, len(allKeys))
	bgBase := newBGBlockCache(256 << 10)
	defer bgBase.clear()
	if err := db.lookupEachWith(st, allKeys, order, false, bgBase, func(i int, v value, found bool) error {
		wantFound[i] = found
		if found {
			b, rerr := db.readValueWith(v, false, true)
			if rerr != nil {
				return rerr
			}
			if !v.isRef() {
				b = bytes.Clone(b)
			}
			wantVals[i] = b
		}
		return nil
	}); err != nil {
		t.Fatalf("lookupEachWith: %v", err)
	}

	for _, tc := range []struct {
		name               string
		opts               extentGroupOpts
		cacheBytes         int64
		expectZeroBatchDup bool
	}{
		// Under second-touch admission (admitFirstTouch: false), round-1 reads
		// stay in the ghost filter, so Bloom false positives that fall through
		// to round 2 re-read the earlier run's extents (amplified by the low-9-bit
		// LCG in run-filter.go giving a ~22.3% FP rate at 10 bits/key).
		{name: "grouped-inline", opts: extentGroupOpts{maxWorkers: 1}, cacheBytes: 256 << 10, expectZeroBatchDup: false},
		// With first-touch admission and a cache holding the batch's working set,
		// cross-round Bloom false positives hit bgCache with zero duplicate reads.
		{name: "grouped-parallel-1st-touch", opts: extentGroupOpts{maxWorkers: 8, admitFirstTouch: true}, cacheBytes: 1 << 20, expectZeroBatchDup: true},
	} {
		ts.reset()
		ts.beginBatch()
		gotFound := make([]bool, len(allKeys))
		gotVals := make([][]byte, len(allKeys))
		bgGrp := newBGBlockCache(tc.cacheBytes)
		err := db.lookupEachGrouped(st, allKeys, order, false, bgGrp, tc.opts, func(i int, v value, found bool) error {
			gotFound[i] = found
			if found {
				b, rerr := db.readValueWith(v, false, true)
				if rerr != nil {
					return rerr
				}
				if !v.isRef() {
					b = bytes.Clone(b)
				}
				gotVals[i] = b
			}
			return nil
		})
		bgGrp.clear()
		sum := ts.finish()
		if err != nil {
			t.Fatalf("%s: lookupEachGrouped: %v", tc.name, err)
		}
		if sum.parallelDupReads != 0 {
			t.Fatalf("%s: parallelDupReads=%d, want 0", tc.name, sum.parallelDupReads)
		}
		if tc.expectZeroBatchDup && sum.sameBatchSeqDupReads != 0 {
			t.Fatalf("%s: sameBatchSeqDupReads=%d, want 0", tc.name, sum.sameBatchSeqDupReads)
		}
		for i := range allKeys {
			if gotFound[i] != wantFound[i] || !bytes.Equal(gotVals[i], wantVals[i]) {
				t.Fatalf("%s: mismatch at key %d: got found=%v len=%d, want found=%v len=%d",
					tc.name, i, gotFound[i], len(gotVals[i]), wantFound[i], len(wantVals[i]))
			}
		}
	}
}

// tracedBatchRecord is one recorded Stage 2 batch replayed by TestExtentReadsBench.
type tracedBatchRecord struct {
	// caller labels the Stage 2 caller (e.g. MarkedBatch, GetStoredBlockBatch).
	caller string
	// op is "get" or "exists".
	op string
	// txID identifies the logical transaction in the original Stage 2 run.
	txID uint64
	// keys holds the raw s4db keys looked up in this batch.
	keys [][]byte
}

// loadTraceBatches reads a binary batch trace written by Stage 2 rootwalk tests.
func loadTraceBatches(path string) ([]tracedBatchRecord, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	r := bufio.NewReaderSize(f, 256<<10)
	var out []tracedBatchRecord
	var hdr [16]byte
	for {
		_, err := io.ReadFull(r, hdr[:])
		if err == io.EOF {
			return out, nil
		}
		if err != nil {
			return nil, err
		}
		txID := binary.LittleEndian.Uint64(hdr[0:8])
		callerLen := int(binary.LittleEndian.Uint16(hdr[8:10]))
		opLen := int(binary.LittleEndian.Uint16(hdr[10:12]))
		keyCount := int(binary.LittleEndian.Uint32(hdr[12:16]))
		callerBuf := make([]byte, callerLen)
		if _, err := io.ReadFull(r, callerBuf); err != nil {
			return nil, err
		}
		opBuf := make([]byte, opLen)
		if _, err := io.ReadFull(r, opBuf); err != nil {
			return nil, err
		}
		keys := make([][]byte, keyCount)
		var lenBuf [4]byte
		for i := range keyCount {
			if _, err := io.ReadFull(r, lenBuf[:]); err != nil {
				return nil, err
			}
			kl := int(binary.LittleEndian.Uint32(lenBuf[:]))
			kb := make([]byte, kl)
			if _, err := io.ReadFull(r, kb); err != nil {
				return nil, err
			}
			keys[i] = kb
		}
		out = append(out, tracedBatchRecord{
			caller: string(callerBuf),
			op:     string(opBuf),
			txID:   txID,
			keys:   keys,
		})
	}
}

// procIOSnapshot holds rchar and read_bytes from Linux /proc/self/io.
type procIOSnapshot struct {
	// supported reports whether /proc/self/io was readable.
	supported bool
	// rchar is logical bytes passed to read syscalls.
	rchar uint64
	// readBytes is storage-layer bytes fetched from block devices.
	readBytes uint64
}

// readProcIOSnapshot reads /proc/self/io on Linux.
func readProcIOSnapshot() procIOSnapshot {
	raw, err := os.ReadFile("/proc/self/io")
	if err != nil {
		return procIOSnapshot{}
	}
	st := procIOSnapshot{supported: true}
	for line := range strings.SplitSeq(string(raw), "\n") {
		parts := strings.SplitN(line, ":", 2)
		if len(parts) != 2 {
			continue
		}
		v, err := strconv.ParseUint(strings.TrimSpace(parts[1]), 10, 64)
		if err != nil {
			continue
		}
		switch strings.TrimSpace(parts[0]) {
		case "rchar":
			st.rchar = v
		case "read_bytes":
			st.readBytes = v
		}
	}
	return st
}

// procCPUDuration returns total user+sys CPU time of the current process.
func procCPUDuration() time.Duration {
	var ru syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &ru); err != nil {
		return 0
	}
	return time.Duration(ru.Utime.Nano() + ru.Stime.Nano())
}

// TestExtentReadsBench measures distinct (db, run, offset, length) extents per
// batch and across batches, disentangles parallel vs sequential misses, and
// compares current lookupEachWith against shadow extent grouping at equal progress.
// Run on thumper with S4DB_EXTENT_BENCH=1 (and optional S4DB_STAGE2_TRACE_DIR).
func TestExtentReadsBench(t *testing.T) {
	if os.Getenv("S4DB_EXTENT_BENCH") == "" {
		t.Skip("set S4DB_EXTENT_BENCH=1 to run S4DB extent-reads benchmark")
	}

	// Load an exported real Stage 2 fixture + trace if provided; otherwise build a
	// synthetic multi-run Stage-2-shaped database and batch stream.
	var dbPath string
	var batches []tracedBatchRecord
	if traceDir := os.Getenv("S4DB_STAGE2_TRACE_DIR"); traceDir != "" {
		dbPath = filepath.Join(traceDir, "fixture.s4wave")
		var err error
		batches, err = loadTraceBatches(filepath.Join(traceDir, "batches.bin"))
		if err != nil {
			t.Fatalf("loadTraceBatches: %v", err)
		}
	} else {
		dbPath, batches = buildSyntheticExtentBench(t)
	}

	// Flatten all keys for equal-progress grouping sweeps and compute total lookups.
	var totalKeys int
	callerKeys := make(map[string]int)
	callerBatches := make(map[string]int)
	for _, b := range batches {
		totalKeys += len(b.keys)
		callerKeys[b.caller] += len(b.keys)
		callerBatches[b.caller]++
	}
	t.Logf("TRACE db=%s batches=%d totalKeys=%d", dbPath, len(batches), totalKeys)
	for c, n := range callerBatches {
		t.Logf("CALLER name=%s batches=%d keys=%d avgBatch=%.1f", c, n, callerKeys[c], float64(callerKeys[c])/float64(max(1, n)))
	}

	// Build foreground probe keys from the first 256 keys of the trace.
	fgKeys := make([][]byte, 0, 256)
	for _, b := range batches {
		for _, k := range b.keys {
			fgKeys = append(fgKeys, k)
			if len(fgKeys) >= 256 {
				break
			}
		}
		if len(fgKeys) >= 256 {
			break
		}
	}

	// Define the benchmark matrix at equal total key progress.
	type benchCase struct {
		name            string
		mode            string // "current", "current-1w", "grouped"
		txMode          string // "trace" (exact recorded txIDs), "pinned" (one shared tx), "per-batch" (fresh tx per batch)
		groupBatchSize  int    // 0 = replay exact recorded batches; >0 = regroup keys into chunks of this size
		bgCacheBytes    int
		admitFirstTouch bool
		coldPageCache   bool
		readDelay       time.Duration
		maxBatches      int // 0 = all batches
		withFG          bool
	}
	cases := []benchCase{
		{name: "current-trace-tx-warm", mode: "current", txMode: "trace", bgCacheBytes: 4 << 20, withFG: true},
		{name: "current-pinned-tx-warm", mode: "current", txMode: "pinned", bgCacheBytes: 4 << 20, withFG: true},
		{name: "current-per-batch-tx-warm", mode: "current", txMode: "per-batch", bgCacheBytes: 4 << 20, withFG: true},
		{name: "current-pinned-1w-warm", mode: "current-1w", txMode: "pinned", bgCacheBytes: 4 << 20, withFG: true},
		{name: "grouped-trace-tx-warm", mode: "grouped", txMode: "trace", bgCacheBytes: 4 << 20, withFG: true},
		{name: "grouped-pinned-tx-warm", mode: "grouped", txMode: "pinned", bgCacheBytes: 4 << 20, withFG: true},
		{name: "grouped-pinned-1sttouch-warm", mode: "grouped", txMode: "pinned", bgCacheBytes: 4 << 20, admitFirstTouch: true, withFG: true},
		{name: "grouped-pinned-bg8m-warm", mode: "grouped", txMode: "pinned", bgCacheBytes: 8 << 20, admitFirstTouch: true, withFG: true},
		{name: "grouped-pinned-bg16m-warm", mode: "grouped", txMode: "pinned", bgCacheBytes: 16 << 20, admitFirstTouch: true, withFG: true},
		{name: "grouped-pinned-bg32m-warm", mode: "grouped", txMode: "pinned", bgCacheBytes: 32 << 20, admitFirstTouch: true, withFG: true},
		{name: "grouped-b256-warm", mode: "grouped", txMode: "pinned", groupBatchSize: 256, bgCacheBytes: 4 << 20, withFG: true},
		{name: "grouped-b512-warm", mode: "grouped", txMode: "pinned", groupBatchSize: 512, bgCacheBytes: 4 << 20, withFG: true},
		{name: "grouped-b1024-warm", mode: "grouped", txMode: "pinned", groupBatchSize: 1024, bgCacheBytes: 4 << 20, withFG: true},
		{name: "grouped-b4096-warm", mode: "grouped", txMode: "pinned", groupBatchSize: 4096, bgCacheBytes: 4 << 20, withFG: true},
		{name: "current-trace-tx-cold", mode: "current", txMode: "trace", bgCacheBytes: 4 << 20, coldPageCache: true, withFG: true},
		{name: "current-pinned-tx-cold", mode: "current", txMode: "pinned", bgCacheBytes: 4 << 20, coldPageCache: true, withFG: true},
		{name: "grouped-pinned-tx-cold", mode: "grouped", txMode: "pinned", bgCacheBytes: 4 << 20, coldPageCache: true, withFG: true},
		{name: "grouped-b1024-cold", mode: "grouped", txMode: "pinned", groupBatchSize: 1024, bgCacheBytes: 4 << 20, coldPageCache: true, withFG: true},
		{name: "current-b256-slow150us", mode: "current", txMode: "pinned", groupBatchSize: 256, bgCacheBytes: 4 << 20, readDelay: 150 * time.Microsecond, maxBatches: 40, withFG: true},
		{name: "grouped-b256-slow150us", mode: "grouped", txMode: "pinned", groupBatchSize: 256, bgCacheBytes: 4 << 20, readDelay: 150 * time.Microsecond, maxBatches: 40, withFG: true},
		{name: "current-b1024-slow150us", mode: "current", txMode: "pinned", groupBatchSize: 1024, bgCacheBytes: 4 << 20, readDelay: 150 * time.Microsecond, maxBatches: 10, withFG: true},
		{name: "grouped-b1024-slow150us", mode: "grouped", txMode: "pinned", groupBatchSize: 1024, bgCacheBytes: 4 << 20, readDelay: 150 * time.Microsecond, maxBatches: 10, withFG: true},
	}

	var refFoundCount uint64
	var refKeyDigest [32]byte
	for _, tc := range cases {
		// Open a fresh read-only handle with a small foreground cache (4 MiB) matching small devices.
		db, err := Open(dbPath, Options{
			ReadOnly:                     true,
			CacheBytes:                   4 << 20,
			BackgroundSnapshotCacheBytes: tc.bgCacheBytes,
		})
		if err != nil {
			t.Fatalf("%s: Open: %v", tc.name, err)
		}
		ts := newTracingStorage(db)
		ts.readDelay = tc.readDelay
		db.runs.s = ts

		// Pre-warm run footers, filters, and index partitions outside the timed window
		// so measurements isolate data-block extent reads, then optionally evict page cache.
		st, stripe := db.acquire()
		for _, rm := range st.m.runs {
			if rr, err := db.runs.reader(rm); err == nil {
				for _, p := range rr.footer.parts {
					_, _ = rr.metaBlock(p.filter, nil)
					_, _ = rr.metaBlock(p.index, nil)
				}
			}
		}
		if tc.coldPageCache {
			_ = ts.evict()
		}

		// Optionally run a concurrent foreground point reader during the pass.
		fgCtx, fgCancel := context.WithCancel(t.Context())
		var fgLat []time.Duration
		var fgWg sync.WaitGroup
		if tc.withFG && len(fgKeys) > 0 {
			fgWg.Go(func() {
				for i := 0; fgCtx.Err() == nil; i++ {
					t0 := time.Now()
					_, _, err := db.lookup(st, fgKeys[i%len(fgKeys)])
					if err == nil {
						fgLat = append(fgLat, time.Since(t0))
					}
				}
			})
		}

		// Build the batch list for this case (exact recorded batches or regrouped chunks).
		runBatches := batches
		if tc.groupBatchSize > 0 {
			runBatches = regroupBatches(batches, tc.groupBatchSize)
		}
		if tc.maxBatches > 0 && len(runBatches) > tc.maxBatches {
			runBatches = runBatches[:tc.maxBatches]
		}
		var caseKeys int
		for _, b := range runBatches {
			caseKeys += len(b.keys)
		}

		// Snapshot counters before running the pass.
		runtime.GC()
		var msBefore, msAfter runtime.MemStats
		runtime.ReadMemStats(&msBefore)
		bgBefore := ProcessBGReadStats()
		ioBefore := readProcIOSnapshot()
		cpuBefore := procCPUDuration()
		wallStart := time.Now()

		// Replay all batches at equal key progress.
		var foundCount atomic.Uint64
		var digestXOR [4]atomic.Uint64
		var pinnedBG *bgBlockCache
		traceBGs := make(map[uint64]*bgBlockCache)
		if tc.txMode == "pinned" {
			pinnedBG = newBGBlockCache(int64(tc.bgCacheBytes))
		}
		for _, b := range runBatches {
			order := make([]int, len(b.keys))
			for i := range order {
				order[i] = i
			}
			slices.SortFunc(order, func(i, j int) int { return bytes.Compare(b.keys[i], b.keys[j]) })

			var bgc *bgBlockCache
			switch tc.txMode {
			case "pinned":
				bgc = pinnedBG
			case "per-batch":
				bgc = newBGBlockCache(int64(tc.bgCacheBytes))
			case "trace":
				if b.txID == 0 {
					bgc = newBGBlockCache(int64(tc.bgCacheBytes))
				} else {
					bgc = traceBGs[b.txID]
					if bgc == nil {
						bgc = newBGBlockCache(int64(tc.bgCacheBytes))
						traceBGs[b.txID] = bgc
					}
				}
			}
			ts.beginBatch()
			cb := func(i int, v value, found bool) error {
				if found {
					foundCount.Add(1)
					h := sha256.Sum256(b.keys[i])
					digestXOR[0].Add(binary.LittleEndian.Uint64(h[0:8]))
					digestXOR[1].Add(binary.LittleEndian.Uint64(h[8:16]))
					digestXOR[2].Add(binary.LittleEndian.Uint64(h[16:24]))
					digestXOR[3].Add(binary.LittleEndian.Uint64(h[24:32]))
				}
				return nil
			}
			var runErr error
			switch tc.mode {
			case "current":
				runErr = db.lookupEachWith(st, b.keys, order, false, bgc, cb)
			case "current-1w":
				runErr = db.lookupEachSingleWorker(st, b.keys, order, false, bgc, cb)
			case "grouped":
				runErr = db.lookupEachGrouped(st, b.keys, order, false, bgc, extentGroupOpts{
					maxWorkers:      lookupInFlight,
					admitFirstTouch: tc.admitFirstTouch,
				}, cb)
			}
			if (tc.txMode == "per-batch" || (tc.txMode == "trace" && b.txID == 0)) && bgc != nil {
				bgc.clear()
			}
			if runErr != nil {
				t.Fatalf("%s: batch lookup error: %v", tc.name, runErr)
			}
		}
		if pinnedBG != nil {
			pinnedBG.clear()
		}
		for _, bgc := range traceBGs {
			bgc.clear()
		}

		// Stop foreground reader and collect post-run metrics.
		sum := ts.finish()
		fgCancel()
		fgWg.Wait()
		wall := time.Since(wallStart)
		cpu := procCPUDuration() - cpuBefore
		ioAfter := readProcIOSnapshot()
		bgAfter := ProcessBGReadStats()
		runtime.ReadMemStats(&msAfter)
		db.release(st, stripe)
		_ = db.Close()

		// Verify exact key-presence parity across every full-progress case.
		var gotDigest [32]byte
		binary.LittleEndian.PutUint64(gotDigest[0:8], digestXOR[0].Load())
		binary.LittleEndian.PutUint64(gotDigest[8:16], digestXOR[1].Load())
		binary.LittleEndian.PutUint64(gotDigest[16:24], digestXOR[2].Load())
		binary.LittleEndian.PutUint64(gotDigest[24:32], digestXOR[3].Load())
		if tc.maxBatches == 0 {
			if refFoundCount == 0 {
				refFoundCount = foundCount.Load()
				refKeyDigest = gotDigest
			} else if foundCount.Load() != refFoundCount || gotDigest != refKeyDigest {
				t.Fatalf("%s: parity mismatch: found=%d want=%d", tc.name, foundCount.Load(), refFoundCount)
			}
		}

		// Compute foreground latency percentiles.
		var fgP50Us, fgP99Us float64
		if len(fgLat) > 0 {
			slices.Sort(fgLat)
			fgP50Us = float64(fgLat[len(fgLat)/2].Nanoseconds()) / 1000.0
			fgP99Us = float64(fgLat[min(len(fgLat)-1, int(float64(len(fgLat))*0.99))].Nanoseconds()) / 1000.0
		}
		rchar := ioAfter.rchar - ioBefore.rchar
		readBytes := ioAfter.readBytes - ioBefore.readBytes

		t.Logf("CASE=%s batches=%d keys=%d found=%d dataReads=%d distinctPerBatchSum=%d distinctAcross=%d parDup=%d seqBatchDup=%d crossBatchDup=%d reuseHist=%v consec=%d fgHit=%d bgHit=%d bgMiss=%d bgBlkReads=%d bgBlkMiB=%.2f rcharMiB=%.2f physMiB=%.2f wallMs=%.1f cpuMs=%.1f allocMiB=%.2f mallocs=%d fgOps=%d fgP50Us=%.1f fgP99Us=%.1f",
			tc.name, len(runBatches), caseKeys, foundCount.Load(),
			sum.dataReads, sum.distinctPerBatchSum, sum.distinctAcrossBatches,
			sum.parallelDupReads, sum.sameBatchSeqDupReads, sum.crossBatchDupReads,
			sum.reuseDistBuckets,
			bgAfter.ConsecHits-bgBefore.ConsecHits,
			bgAfter.FGCacheHits-bgBefore.FGCacheHits,
			bgAfter.BGCacheHits-bgBefore.BGCacheHits,
			bgAfter.BGCacheMisses-bgBefore.BGCacheMisses,
			bgAfter.BlockReads-bgBefore.BlockReads,
			float64(bgAfter.BlockBytes-bgBefore.BlockBytes)/(1<<20),
			float64(rchar)/(1<<20),
			float64(readBytes)/(1<<20),
			float64(wall.Microseconds())/1000.0,
			float64(cpu.Microseconds())/1000.0,
			float64(msAfter.TotalAlloc-msBefore.TotalAlloc)/(1<<20),
			msAfter.Mallocs-msBefore.Mallocs,
			len(fgLat), fgP50Us, fgP99Us,
		)
	}
}

// regroupBatches packs the keys of batches into contiguous chunks of size n
// while preserving the exact total multiset of keys looked up.
func regroupBatches(batches []tracedBatchRecord, n int) []tracedBatchRecord {
	var out []tracedBatchRecord
	cur := make([][]byte, 0, n)
	for _, b := range batches {
		for _, k := range b.keys {
			cur = append(cur, k)
			if len(cur) == n {
				out = append(out, tracedBatchRecord{caller: "regrouped", op: "get", keys: cur})
				cur = make([][]byte, 0, n)
			}
		}
	}
	if len(cur) > 0 {
		out = append(out, tracedBatchRecord{caller: "regrouped", op: "get", keys: cur})
	}
	return out
}

// TestLookupEachSlowPathScaling is a two-size scaling test verifying that
// lookupEachWith eliminates parallel duplicate extent reads under slow storage
// at both 256-key and 1024-key batches while preserving exact key-value parity.
func TestLookupEachSlowPathScaling(t *testing.T) {
	ctx := t.Context()
	dbPath, batches := buildSyntheticExtentBench(t)
	allKeys := make([][]byte, 0, 1024)
	for _, b := range batches {
		allKeys = append(allKeys, b.keys...)
		if len(allKeys) >= 1024 {
			allKeys = allKeys[:1024]
			break
		}
	}

	for _, batchSize := range []int{256, 1024} {
		t.Run(fmt.Sprintf("n=%d", batchSize), func(t *testing.T) {
			db, err := Open(dbPath, Options{
				ReadOnly:                     true,
				CacheBytes:                   256 << 10,
				BackgroundSnapshotCacheBytes: 256 << 10,
			})
			if err != nil {
				t.Fatalf("Open: %v", err)
			}
			defer func() { _ = db.Close() }()
			ts := newTracingStorage(db)
			ts.readDelay = 150 * time.Microsecond
			db.runs.s = ts

			st, stripe := db.acquire()
			defer db.release(st, stripe)
			for _, rm := range st.m.runs {
				if rr, rerr := db.runs.reader(rm); rerr == nil {
					for _, p := range rr.footer.parts {
						_, _ = rr.metaBlock(p.filter, nil)
						_, _ = rr.metaBlock(p.index, nil)
					}
				}
			}

			keys := allKeys[:batchSize]
			order := make([]int, len(keys))
			for i := range order {
				order[i] = i
			}
			slices.SortFunc(order, func(i, j int) int { return bytes.Compare(keys[i], keys[j]) })

			wantFound := make([]bool, len(keys))
			wantVals := make([][]byte, len(keys))
			bgRef := newBGBlockCache(256 << 10)
			if err := db.lookupEachSingleWorker(st, keys, order, false, bgRef, func(i int, v value, found bool) error {
				wantFound[i] = found
				if found {
					b, rerr := db.readValueWith(v, false, true)
					if rerr != nil {
						return rerr
					}
					if !v.isRef() {
						b = bytes.Clone(b)
					}
					wantVals[i] = b
				}
				return nil
			}); err != nil {
				bgRef.clear()
				t.Fatalf("lookupEachSingleWorker: %v", err)
			}
			bgRef.clear()

			ts.reset()
			ts.beginBatch()
			gotFound := make([]bool, len(keys))
			gotVals := make([][]byte, len(keys))
			bgCur := newBGBlockCache(256 << 10)
			err = db.lookupEachWith(st, keys, order, false, bgCur, func(i int, v value, found bool) error {
				gotFound[i] = found
				if found {
					b, rerr := db.readValueWith(v, false, true)
					if rerr != nil {
						return rerr
					}
					if !v.isRef() {
						b = bytes.Clone(b)
					}
					gotVals[i] = b
				}
				return nil
			})
			bgCur.clear()
			sum := ts.finish()
			if err != nil {
				t.Fatalf("lookupEachWith: %v", err)
			}
			for i := range keys {
				if gotFound[i] != wantFound[i] || !bytes.Equal(gotVals[i], wantVals[i]) {
					t.Fatalf("key %d mismatch: got found=%v len=%d want found=%v len=%d",
						i, gotFound[i], len(gotVals[i]), wantFound[i], len(wantVals[i]))
				}
			}
			if sum.parallelDupReads != 0 {
				t.Fatalf("n=%d: parallelDupReads=%d (dataReads=%d distinct=%d), want 0",
					batchSize, sum.parallelDupReads, sum.dataReads, sum.distinctAcrossBatches)
			}
			_ = ctx
		})
	}
}

// buildSyntheticExtentBench builds a multi-run database and batch trace when no
// external Stage 2 trace directory is supplied.
func buildSyntheticExtentBench(t *testing.T) (string, []tracedBatchRecord) {
	t.Helper()
	ctx := t.Context()
	dbPath := filepath.Join(t.TempDir(), "synthetic-extent.s4wave")
	db, err := Open(dbPath, Options{
		CacheBytes: 4 << 20,
		memtable:   512 << 10,
	})
	if err != nil {
		t.Fatalf("Open synthetic: %v", err)
	}
	const numKeys = 24000
	keys := make([][]byte, 0, numKeys)
	for round := range 8 {
		tx, err := db.NewTransaction(ctx, true)
		if err != nil {
			t.Fatalf("NewTransaction: %v", err)
		}
		for i := range numKeys / 8 {
			id := round*(numKeys/8) + i
			h := sha256.Sum256([]byte(fmt.Sprintf("syn-block-%07d", id)))
			k := append([]byte{'b'}, h[:]...)
			val := bytes.Repeat([]byte{byte(id)}, 128+(id%256))
			if err := tx.Set(ctx, k, val); err != nil {
				t.Fatalf("Set: %v", err)
			}
			keys = append(keys, k)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("Commit: %v", err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatalf("Close synthetic: %v", err)
	}
	batches := make([]tracedBatchRecord, 0, numKeys/64)
	for i := 0; i < len(keys); i += 64 {
		hi := min(i+64, len(keys))
		batches = append(batches, tracedBatchRecord{caller: "synthetic", op: "get", keys: keys[i:hi]})
	}
	return dbPath, batches
}
