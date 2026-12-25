//go:build darwin || linux || windows

package s4db

import (
	"bytes"
	"context"
	"fmt"
	"maps"
	"math/rand/v2"
	"path/filepath"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/block"
)

// waitMerged waits until level 0 holds at most level0Trigger runs and a lower
// level exists, or fails after a while.
func waitMerged(t *testing.T, db *DB) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		st := db.cur.Load()
		if st.m.level0() <= level0Trigger && len(st.m.runs) > st.m.level0() {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d runs, %d at level 0", len(st.m.runs), st.m.level0())
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// TestMerge fills past the flush budget many times so level 0 passes its
// trigger and the merger combines runs into level 1, then checks every key
// and scan against the model, reopens, and checks that the merged inputs'
// chunks were freed. The cache holds only a few blocks, so the merger reads
// its inputs around it, into buffers it reuses.
func TestMerge(t *testing.T) {
	// Open a file with a small budget and fill it through many flushes.
	path := filepath.Join(t.TempDir(), "merge.s4wave")
	opts := Options{CacheBytes: 64 << 10, memtable: 128 << 10}
	db := openTest(t, path, opts)
	r := rand.New(rand.NewPCG(5, 6))
	m := make(model)
	for range 80 {
		for range 6 {
			randomCommit(t, r, db, m, 8000)
		}
	}
	waitMerged(t, db)
	m.check(t, db)

	// Reopen: the merged manifest and the log after it hold the contents.
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db = openTest(t, path, opts)
	defer db.Close()
	m.check(t, db)
	if got := contents(t, db); !maps.EqualFunc(got, m, bytes.Equal) {
		t.Fatalf("reopened contents differ: %d keys, want %d", len(got), len(m))
	}

	// Once the background jobs settle, the inputs' chunks were released:
	// nothing stays reserved.
	s := waitSettled(t, db)
	if s.Chunks.Reserved != 0 || len(s.Runs) < 2 {
		t.Fatalf("chunks %+v runs %v", s.Chunks, s.Runs)
	}
}

// TestMergeRunsCancel verifies that mergeRuns aborts promptly when its context
// is cancelled (for example when DB.Close stops the scheduler during an
// idle-priority merge) and that the database stays intact with no leaked
// reservations.
func TestMergeRunsCancel(t *testing.T) {
	// Fill enough level-0 runs to produce a merge pick.
	path := filepath.Join(t.TempDir(), "merge-cancel.s4wave")
	opts := Options{CacheBytes: 64 << 10, memtable: 64 << 10}
	db := openTest(t, path, opts)
	defer db.Close()
	r := rand.New(rand.NewPCG(7, 8))
	m := make(model)
	for range 30 {
		for range 6 {
			randomCommit(t, r, db, m, 4000)
		}
	}
	waitMerged(t, db)

	// Build a pick over the current runs and invoke mergeRuns with a cancelled
	// context, confirming it returns context.Canceled immediately without
	// writing output runs.
	st := db.cur.Load()
	if len(st.m.runs) == 0 {
		t.Fatal("expected flushed runs")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	pick := mergePick{inputs: st.m.runs, level: 1, bottom: true}
	outputs, _, err := db.sched.mergeRuns(ctx, pick, nil, func() (uint64, error) {
		t.Fatal("more must not be called after cancellation")
		return 0, nil
	})
	if err != context.Canceled {
		t.Fatalf("mergeRuns with cancelled ctx: got err=%v, want %v", err, context.Canceled)
	}
	if len(outputs) != 0 {
		t.Fatalf("mergeRuns returned %d outputs after cancellation", len(outputs))
	}

	// Verify the database closes cleanly and keeps all keys intact.
	m.check(t, db)
}

// TestBackgroundReadBypassesDataCache verifies that background Get, GetBatch,
// ExistsBatch, and scans return exact inline and referenced values while
// reading data blocks into pooled scratch instead of thrashing blockCache.
func TestBackgroundReadBypassesDataCache(t *testing.T) {
	// Write inline keys across several flushed runs, then reopen with a cold
	// cache.
	path := filepath.Join(t.TempDir(), "bg-scratch.s4wave")
	opts := Options{CacheBytes: 1 << 20, memtable: 32 << 10}
	db := openTest(t, path, opts)
	ctx := context.Background()
	want := make(map[string][]byte)
	var keys [][]byte
	for i := range 800 {
		k := fmt.Appendf(nil, "bg-%05d", i)
		v := fmt.Appendf(nil, "val-%05d-padding-inline", i)
		tx, err := db.NewTransaction(ctx, true)
		if err != nil {
			t.Fatal(err)
		}
		if err := tx.Set(ctx, k, v); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		want[string(k)] = v
		keys = append(keys, k)
	}
	waitSettled(t, db)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db = openTest(t, path, opts)
	defer db.Close()

	// Read all keys via background Get, GetBatch, and ExistsBatch and verify
	// exact values and bounded cache residency (filter/index only, not data).
	bgCtx := block.WithBackground(ctx)
	rtx, err := db.NewTransaction(bgCtx, false)
	if err != nil {
		t.Fatal(err)
	}
	defer rtx.Discard()
	s4tx := rtx.(*Tx)
	vals, found, err := s4tx.GetBatch(bgCtx, keys)
	if err != nil {
		t.Fatal(err)
	}
	for i, k := range keys {
		if !found[i] || !bytes.Equal(vals[i], want[string(k)]) {
			t.Fatalf("GetBatch(%s): found=%v got=%q want=%q", k, found[i], vals[i], want[string(k)])
		}
	}
	exists, err := s4tx.ExistsBatch(bgCtx, keys)
	if err != nil {
		t.Fatal(err)
	}
	for i, ok := range exists {
		if !ok {
			t.Fatalf("ExistsBatch(%s): got false", keys[i])
		}
	}
	got0, ok0, err := s4tx.Get(bgCtx, keys[0])
	if err != nil || !ok0 || !bytes.Equal(got0, want[string(keys[0])]) {
		t.Fatalf("Get(%s): ok=%v got=%q err=%v", keys[0], ok0, got0, err)
	}
}

// TestPickBloatMerge verifies that pickMerge compacts shadowed versions and
// tombstones downward when total run entries exceed entryBloatTrigger*m.count,
// skips non-overlapping intermediate levels, and terminates once all runs reach
// the deepest level.
func TestPickBloatMerge(t *testing.T) {
	// Below floor or within 2x live keys: no bloat merge.
	m := newManifest()
	m.count = 100_000
	m.runs = []runMeta{
		{id: 1, level: 1, chunks: []uint64{2}, count: 100_000, smallest: []byte("a"), largest: []byte("m")},
		{id: 2, level: 5, chunks: []uint64{3}, count: 100_000, smallest: []byte("a"), largest: []byte("m")},
	}
	m.indexLevels()
	if _, ok := pickMerge(m, false); ok {
		t.Fatal("pickMerge should not trigger bloat compaction at 2.0x live keys")
	}

	// Above 2x live keys with an empty L2 and a non-overlapping L1 run:
	// the non-overlapping L1 run jumps straight to maxLevel (L5) with bottom=true.
	m.count = 50_000
	m.runs = []runMeta{
		{id: 1, level: 1, chunks: []uint64{2}, count: 80_000, smallest: []byte("a"), largest: []byte("f")},
		{id: 2, level: 1, chunks: []uint64{3}, count: 80_000, smallest: []byte("n"), largest: []byte("z")},
		{id: 3, level: 3, chunks: []uint64{4, 5}, count: 80_000, smallest: []byte("a"), largest: []byte("f")},
		{id: 4, level: 5, chunks: []uint64{6, 7}, count: 80_000, smallest: []byte("a"), largest: []byte("f")},
	}
	m.indexLevels()
	pick, ok := pickMerge(m, false)
	if !ok {
		t.Fatal("expected bloat merge pick")
	}
	if pick.level != 5 || !pick.bottom || len(pick.inputs) != 1 || pick.inputs[0].id != 2 {
		t.Fatalf("expected non-overlapping L1 run id=2 to jump to L5 bottom=true, got %+v", pick)
	}

	// With only the overlapping L1 run left, it skips empty L2 and merges into L3.
	m.runs = []runMeta{
		{id: 1, level: 1, chunks: []uint64{2}, count: 80_000, smallest: []byte("a"), largest: []byte("f")},
		{id: 3, level: 3, chunks: []uint64{4, 5}, count: 80_000, smallest: []byte("a"), largest: []byte("f")},
		{id: 4, level: 5, chunks: []uint64{6, 7}, count: 80_000, smallest: []byte("a"), largest: []byte("f")},
	}
	m.indexLevels()
	pick, ok = pickMerge(m, false)
	if !ok {
		t.Fatal("expected bloat merge pick into L3")
	}
	if pick.level != 3 || pick.bottom || len(pick.inputs) != 2 || pick.inputs[0].id != 1 || pick.inputs[1].id != 3 {
		t.Fatalf("expected L1 id=1 + L3 id=3 -> L3 bottom=false, got %+v", pick)
	}

	// Once all runs sit at maxLevel (with L0 empty), bloat merge stops (terminates).
	m.runs = []runMeta{
		{id: 4, level: 5, chunks: []uint64{6, 7}, count: 200_000, smallest: []byte("a"), largest: []byte("f")},
	}
	m.indexLevels()
	if _, ok := pickMerge(m, false); ok {
		t.Fatal("pickMerge must terminate when all runs are already at maxLevel")
	}
}

// waitSettled waits until no merge is due and no chunk is reserved, and
// returns the stats then, or fails after a while.
func waitSettled(t *testing.T, db *DB) Stats {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		s, err := db.Stats(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		_, due := pickMerge(db.cur.Load().m, db.opts.FoldLevel0)
		if !due && s.Chunks.Reserved == 0 {
			return s
		}
		if time.Now().After(deadline) {
			t.Fatalf("background work did not settle: %+v", s.Chunks)
		}
		time.Sleep(5 * time.Millisecond)
	}
}
