//go:build darwin || linux || windows

package s4db

import (
	"bytes"
	"context"
	"fmt"
	"maps"
	"math"
	"path/filepath"
	"testing"
	"time"
)

// waitTailShrink waits until db's file shrinks to at most maxChunks chunks and
// has no pending or reserved chunks, or fails after a timeout.
func waitTailShrink(t *testing.T, db *DB, maxChunks uint64) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		st := db.cur.Load()
		if st.tableEnd() <= maxChunks && !st.hasPending() {
			return
		}
		if time.Now().After(deadline) {
			top := st.tableEnd() - 1
			t.Fatalf("file did not shrink to <=%d chunks: end=%d topKind=%d free=%d pending=%d mchunks=%v logChunks=%v spare=%d posChunk=%d",
				maxChunks, st.tableEnd(), st.chunk(top).kind, st.m.table.count(chunkFree),
				st.m.table.count(chunkPending), st.m.mchunks, st.logChunks, st.spare, chunkOf(st.pos))
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestRelocateTailManifest verifies that when a manifest chunk pins the end of
// the file above free chunks (as happens after large deletions flush a new
// manifest at the tail), the scheduler relocates the manifest into low free
// chunks and truncates the file without requiring new foreground writes.
func TestRelocateTailManifest(t *testing.T) {
	// Write enough large values to grow the file well past the initial chunks,
	// then delete almost all keys so most chunks become free.
	path := filepath.Join(t.TempDir(), "tail-manifest.s4wave")
	opts := Options{CacheBytes: 64 << 10, memtable: 128 << 10}
	db := openTest(t, path, opts)
	ctx := context.Background()
	m := make(model)
	val := bytes.Repeat([]byte("a"), 32<<10)
	for i := range 200 {
		k := fmt.Appendf(nil, "k-%04d", i)
		tx, err := db.NewTransaction(ctx, true)
		if err != nil {
			t.Fatal(err)
		}
		if err := tx.Set(ctx, k, val); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		m[string(k)] = bytes.Clone(val)
	}
	for i := range 195 {
		k := fmt.Appendf(nil, "k-%04d", i)
		tx, err := db.NewTransaction(ctx, true)
		if err != nil {
			t.Fatal(err)
		}
		if err := tx.Delete(ctx, k); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		delete(m, string(k))
	}

	// Stop the scheduler, pin a replacement manifest at a high chunk above
	// free space, then restart the scheduler and verify it shrinks the file
	// automatically.
	db.sched.stop()
	st := db.cur.Load()
	high := st.tableEnd() + 8
	mneed := st.manifestNeed()
	mchunks := make([]uint64, mneed)
	for i := range mchunks {
		mchunks[i] = high + uint64(i)
	}
	var next *state
	if err := db.w.locked(ctx, func() error {
		var err error
		next, err = db.w.appendRecord(ctx, &record{kind: kindMerge, mchunks: mchunks})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.publishManifest(next, mchunks); err != nil {
		t.Fatal(err)
	}
	if got := db.cur.Load(); got.chunk(got.tableEnd()-1).kind != chunkManifest {
		t.Fatalf("expected manifest at tail, got kind %d at %d", got.chunk(got.tableEnd()-1).kind, got.tableEnd()-1)
	}

	// Reopen so a fresh scheduler runs against the manifest-pinned file.
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db = openTest(t, path, opts)
	defer db.Close()
	waitTailShrink(t, db, high-1)

	// Reopen again and confirm every remaining key survives intact.
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db = openTest(t, path, opts)
	defer db.Close()
	if got := contents(t, db); !maps.EqualFunc(got, m, bytes.Equal) {
		t.Fatalf("reopened contents differ: %d keys, want %d", len(got), len(m))
	}
}

// TestRelocateTailLog verifies that when active, standby, or historical log
// chunks sit at the tail of the file above free chunks, the scheduler rolls
// and retires them so the file shrinks and reopens cleanly.
func TestRelocateTailLog(t *testing.T) {
	// Create a file with a few keys and plenty of free chunks below a high
	// log chunk.
	path := filepath.Join(t.TempDir(), "tail-log.s4wave")
	opts := Options{CacheBytes: 64 << 10, memtable: 128 << 10}
	db := openTest(t, path, opts)
	ctx := context.Background()
	m := make(model)
	val := bytes.Repeat([]byte("b"), 32<<10)
	for i := range 160 {
		k := fmt.Appendf(nil, "k-%04d", i)
		tx, err := db.NewTransaction(ctx, true)
		if err != nil {
			t.Fatal(err)
		}
		if err := tx.Set(ctx, k, val); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		m[string(k)] = bytes.Clone(val)
	}
	for i := range 155 {
		k := fmt.Appendf(nil, "k-%04d", i)
		tx, err := db.NewTransaction(ctx, true)
		if err != nil {
			t.Fatal(err)
		}
		if err := tx.Delete(ctx, k); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		delete(m, string(k))
	}
	waitTailShrink(t, db, 12)

	// Stop the scheduler and link the active log onto a high chunk (creating
	// free chunks below it), with a second high chunk as standby.
	db.sched.stop()
	base := db.cur.Load()
	highPos := base.tableEnd() + 12
	highSpare := highPos + 1
	if err := db.w.locked(ctx, func() error {
		base := db.cur.Load()
		next := base.derive()
		if err := db.w.backLog(highPos, 1); err != nil {
			return err
		}
		if err := db.w.backLog(highSpare, 1); err != nil {
			return err
		}
		durable, _ := db.flush.marks()
		l := &record{kind: kindLink, next: highPos, span: 1}
		l.follow(base, nil, db.id, durable, highSpare)
		link := l.encode(base.crc)
		if err := db.w.writeAt(link, base.pos, true); err != nil {
			return err
		}
		next.apply(l, db.budget)
		return db.publish(ctx, next)
	}); err != nil {
		t.Fatal(err)
	}
	if got := db.cur.Load(); got.chunk(got.tableEnd()-1).kind != chunkLog || got.spare != highSpare || chunkOf(got.pos) != highPos {
		t.Fatalf("expected log tail setup: end=%d spare=%d posChunk=%d", got.tableEnd(), got.spare, chunkOf(got.pos))
	}

	// Reopen and verify the scheduler moves both standby and active log chunks
	// off the tail, flushes to retire them, and shrinks the file.
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db = openTest(t, path, opts)
	defer db.Close()
	waitTailShrink(t, db, highPos-1)

	// Reopen again to verify log replay and superblock recovery after tail
	// relocation.
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db = openTest(t, path, opts)
	defer db.Close()
	if got := contents(t, db); !maps.EqualFunc(got, m, bytes.Equal) {
		t.Fatalf("reopened contents differ: %d keys, want %d", len(got), len(m))
	}
}

// TestPickTopRunFragmentedNoLivelock verifies that pickMerge declines a tail
// run evacuation when free space below topChunk is too fragmented to hold the
// merged output, manifest, and log headroom (preventing ping-pong livelock
// with relocateManifestStep), and that bottom-level tail evacuations preserve
// the run's level instead of growing toward uint8 wraparound.
func TestPickTopRunFragmentedNoLivelock(t *testing.T) {
	// Build a manifest with a bottom-level run at chunk 30 and only fragmented
	// 2-chunk holes below it (smaller than need+mneed+headroom).
	m := newManifest()
	for c := uint64(1); c < 30; c++ {
		m.table.set(c, chunkEntry{kind: chunkValue})
	}
	m.table.set(1, chunkEntry{kind: chunkManifest, owner: 1})
	m.mchunks = []uint64{1}
	m.table.set(10, chunkEntry{kind: chunkFree})
	m.table.set(11, chunkEntry{kind: chunkFree})
	m.table.set(15, chunkEntry{kind: chunkFree})
	m.table.set(16, chunkEntry{kind: chunkFree})
	m.runs = []runMeta{{id: 16, level: 2, chunks: []uint64{30}, smallest: []byte("a"), largest: []byte("z")}}
	m.table.set(30, chunkEntry{kind: chunkRun, owner: 16})
	if _, ok := pickMerge(m, false); ok {
		t.Fatal("pickMerge must not choose a fragmented tail run that would extend the file")
	}

	// Open a contiguous free range below chunk 30 large enough for run +
	// manifest + headroom, and verify pickMerge chooses it at the same bottom
	// level (level 2, not level 3).
	for c := uint64(10); c < 20; c++ {
		m.table.set(c, chunkEntry{kind: chunkFree})
	}
	pick, ok := pickMerge(m, false)
	if !ok {
		t.Fatal("pickMerge should choose the tail run once contiguous free space fits below it")
	}
	if pick.topChunk != 30 {
		t.Fatalf("pick.topChunk = %d, want 30", pick.topChunk)
	}
	if pick.level != 2 {
		t.Fatalf("bottom-level tail evacuation bumped level to %d, want 2", pick.level)
	}
	if !pick.bottom {
		t.Fatal("expected pick.bottom = true for bottom-level tail evacuation")
	}

	// Verify MaxUint8 never wraps to level 0 or pulls level-0 runs into inputs.
	m.runs = []runMeta{
		{id: 32, level: 0, chunks: []uint64{2}, smallest: []byte("a"), largest: []byte("z")},
		{id: 16, level: math.MaxUint8, chunks: []uint64{30}, smallest: []byte("a"), largest: []byte("z")},
	}
	pick, ok = pickMerge(m, false)
	if !ok || pick.level != math.MaxUint8 || len(pick.inputs) != 1 || pick.inputs[0].id != 16 {
		t.Fatalf("MaxUint8 topRun pick = %+v (ok=%v), want single input id=16 at level 255", pick, ok)
	}
}

// TestPickTopRunScatteredAndSingleLevel verifies that a level >= 1 tail run
// relocates alone at its own level (without pulling in overlapping runs below
// it) into scattered run chunks plus contiguous manifest chunks strictly below
// topChunk.
func TestPickTopRunScatteredAndSingleLevel(t *testing.T) {
	// Build a manifest where a 4-chunk level-1 tail run overlaps a large
	// level-2 run, and free chunks below it are fragmented into one 2-chunk
	// hole (for mneed=2 contiguous) plus scattered 1-chunk holes (total 10 =
	// runNeed(5) + mneed(2) + headroom(3), far smaller than any contiguous
	// runNeed+mneed=7 run or the overlapping level-2 run).
	m := newManifest()
	for c := uint64(1); c < 50; c++ {
		m.table.set(c, chunkEntry{kind: chunkValue})
	}
	m.table.set(1, chunkEntry{kind: chunkManifest, owner: 1})
	m.mchunks = []uint64{1}
	freeChunks := []uint64{4, 5, 8, 10, 12, 14, 16, 18, 20, 22}
	for _, c := range freeChunks {
		m.table.set(c, chunkEntry{kind: chunkFree})
	}
	l2Chunks := make([]uint64, 10)
	for i := range l2Chunks {
		l2Chunks[i] = uint64(25 + i)
		m.table.set(l2Chunks[i], chunkEntry{kind: chunkRun, owner: 16})
	}
	l1Chunks := []uint64{46, 47, 48, 49}
	for _, c := range l1Chunks {
		m.table.set(c, chunkEntry{kind: chunkRun, owner: 32})
	}
	m.runs = []runMeta{
		{id: 32, level: 1, chunks: l1Chunks, smallest: []byte("a"), largest: []byte("z")},
		{id: 16, level: 2, chunks: l2Chunks, smallest: []byte("a"), largest: []byte("z")},
	}
	m.indexLevels()

	// pickMerge must choose only the level-1 tail run at level 1 (not merging
	// the overlapping level-2 run) and plan scattered run + contiguous manifest
	// chunks strictly below chunk 49.
	pick, ok := pickMerge(m, false)
	if !ok {
		t.Fatal("pickMerge failed on fragmented free space that fits scattered run + contiguous manifest")
	}
	if pick.topChunk != 49 || pick.level != 1 || pick.bottom || len(pick.inputs) != 1 || pick.inputs[0].id != 32 {
		t.Fatalf("unexpected pick: %+v", pick)
	}
	runNeed := mergeRunNeed(pick.inputs)
	mneed := m.manifestNeed()
	planned, ok := m.table.planRunAndManifest(runNeed, mneed, pick.topChunk, tailLogHeadroom)
	if !ok || uint64(len(planned)) != runNeed+mneed {
		t.Fatalf("planRunAndManifest(%d, %d, 49, %d) = %v (ok=%v)", runNeed, mneed, tailLogHeadroom, planned, ok)
	}
	seen := make(map[uint64]bool, len(planned))
	for _, c := range planned {
		if c >= pick.topChunk || m.table.get(c).kind != chunkFree || seen[c] {
			t.Fatalf("invalid planned chunk %d in %v", c, planned)
		}
		seen[c] = true
	}
}

// TestTailValueBatchShrinkAndPendingSkip verifies that multi-chunk value tails
// evacuate and truncate rapidly in batches (without waiting quietMark per
// chunk) and that chunkTable.nextReleasable skips zero-pending directories and
// pages across set, clone, useValue, and truncate.
func TestTailValueBatchShrinkAndPendingSkip(t *testing.T) {
	// Exercise nextReleasable across multiple pages and directories, including
	// CoW clone isolation and truncate cleanup.
	tbl := newChunkTable()
	hi1 := uint64(chunkDirSpan + 5*chunkPageLen + 17)
	hi2 := hi1 + 2*chunkPageLen + 3
	tbl.set(hi1, chunkEntry{kind: chunkPending, owner: chunkValue, seq: 10})
	tbl.set(hi2, chunkEntry{kind: chunkReserved, owner: 7})
	cloned := tbl.clone()
	if got, ok := tbl.nextReleasable(0); !ok || got != hi1 {
		t.Fatalf("nextReleasable(0) = (%d, %v), want (%d, true)", got, ok, hi1)
	}
	if got, ok := tbl.nextReleasable(hi1 + 1); !ok || got != hi2 {
		t.Fatalf("nextReleasable(%d) = (%d, %v), want (%d, true)", hi1+1, got, ok, hi2)
	}
	if _, ok := tbl.nextReleasable(hi2 + 1); ok {
		t.Fatal("expected no releasable chunk past hi2")
	}
	cloned.set(hi1, chunkEntry{kind: chunkFree})
	cloned.truncate(hi2)
	if _, ok := cloned.nextReleasable(0); ok {
		t.Fatal("cloned table should have no releasable chunks after clearing hi1 and truncating hi2")
	}
	if got, ok := tbl.nextReleasable(0); !ok || got != hi1 {
		t.Fatalf("original table pending counts corrupted by clone: (%d, %v)", got, ok)
	}

	// Write ~10 MiB of values, delete the first half (creating free chunks
	// underneath a multi-chunk tail of live values), and verify the file
	// shrinks rapidly while preserving every live key across reopen.
	path := filepath.Join(t.TempDir(), "tail-values.s4wave")
	opts := Options{CacheBytes: 64 << 10, memtable: 128 << 10}
	db := openTest(t, path, opts)
	ctx := context.Background()
	m := make(model)
	val := bytes.Repeat([]byte("v"), 64<<10)
	for i := range 160 {
		k := fmt.Appendf(nil, "v-%04d", i)
		tx, err := db.NewTransaction(ctx, true)
		if err != nil {
			t.Fatal(err)
		}
		if err := tx.Set(ctx, k, val); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		m[string(k)] = bytes.Clone(val)
	}
	peakEnd := db.cur.Load().tableEnd()
	for i := range 96 {
		k := fmt.Appendf(nil, "v-%04d", i)
		tx, err := db.NewTransaction(ctx, true)
		if err != nil {
			t.Fatal(err)
		}
		if err := tx.Delete(ctx, k); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		delete(m, string(k))
	}
	start := time.Now()
	waitTailShrink(t, db, peakEnd-4)
	if dur := time.Since(start); dur > 5*time.Second {
		t.Fatalf("batched tail value shrink took too long: %s", dur)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db = openTest(t, path, opts)
	defer db.Close()
	if got := contents(t, db); !maps.EqualFunc(got, m, bytes.Equal) {
		t.Fatalf("reopened contents differ: %d keys, want %d", len(got), len(m))
	}
}
