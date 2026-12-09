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
	if _, ok := pickMerge(m); ok {
		t.Fatal("pickMerge must not choose a fragmented tail run that would extend the file")
	}

	// Open a contiguous free range below chunk 30 large enough for run +
	// manifest + headroom, and verify pickMerge chooses it at the same bottom
	// level (level 2, not level 3).
	for c := uint64(10); c < 20; c++ {
		m.table.set(c, chunkEntry{kind: chunkFree})
	}
	pick, ok := pickMerge(m)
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
	pick, ok = pickMerge(m)
	if !ok || pick.level != math.MaxUint8 || len(pick.inputs) != 1 || pick.inputs[0].id != 16 {
		t.Fatalf("MaxUint8 topRun pick = %+v (ok=%v), want single input id=16 at level 255", pick, ok)
	}
}
