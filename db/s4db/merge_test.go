//go:build darwin || linux || windows

package s4db

import (
	"bytes"
	"context"
	"maps"
	"math/rand/v2"
	"path/filepath"
	"testing"
	"time"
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
		_, due := pickMerge(db.cur.Load().m)
		if !due && s.Chunks.Reserved == 0 {
			return s
		}
		if time.Now().After(deadline) {
			t.Fatalf("background work did not settle: %+v", s.Chunks)
		}
		time.Sleep(5 * time.Millisecond)
	}
}
