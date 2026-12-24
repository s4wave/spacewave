//go:build darwin || linux || windows

package s4db

import (
	"bytes"
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

// strayLog returns the log chunks of db's table that its log does not use.
func strayLog(db *DB) []uint64 {
	st := db.cur.Load()
	var stray []uint64
	for c, e := range st.m.table.all() {
		if c >= firstChunk && e.kind == chunkLog && c != st.spare && !slices.Contains(st.logChunks, c) {
			stray = append(stray, c)
		}
	}
	return stray
}

// setMany commits n small keys under prefix in one transaction. Its record is
// far smaller than the bound that sizes its log extent.
func setMany(t *testing.T, db *DB, m model, prefix string, n int) {
	t.Helper()
	vals := make(model, n)
	for i := range n {
		vals[fmt.Sprintf("%s%05d", prefix, i)] = []byte{byte(i)}
	}
	setKeys(t, db, m, vals)
}

// splitExtent writes a file at path whose replay point lies before the last
// chunk of a log extent, closes it, and returns its contents.
func splitExtent(t *testing.T, path string, opts Options) model {
	t.Helper()
	m := make(model)
	for range 20 {
		// Commit a record whose bound spans chunks. When a flush lands decides
		// where the replay point is.
		db := openTest(t, path, opts)
		setMany(t, db, m, "a", 80_000)
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}

		// Keep the file once an open replays from inside an extent.
		db = openTest(t, path, Options{ReadOnly: true})
		replay := db.cur.Load().replay
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
		if chunkStart(chunkOf(replay.pos)+1) < replay.end {
			return m
		}
	}
	t.Fatal("no close left the replay point before the last chunk of its extent")
	return nil
}

// rollLog commits until the log has left the extent it is in and a flush has
// moved the replay point past it.
func rollLog(t *testing.T, db *DB, m model) {
	t.Helper()
	left := db.cur.Load().end
	var after uint64
	deadline := time.Now().Add(30 * time.Second)
	for i := 0; after == 0 || db.cur.Load().flushed < after; i++ {
		if time.Now().After(deadline) {
			t.Fatal("no flush moved the replay point past the extent")
		}
		setMany(t, db, m, fmt.Sprintf("r%d/", i%4), 20_000)
		if st := db.cur.Load(); after == 0 && st.end != left {
			after = st.seq
		}
	}
}

// TestLogExtentRetiredAfterReopen reopens a file whose replay point lies before
// the last chunk of a log extent, and checks that the whole extent is freed once
// the log leaves it.
func TestLogExtentRetiredAfterReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "extent.s4wave")
	opts := Options{memtable: 128 << 10}
	m := splitExtent(t, path, opts)
	db := openTest(t, path, opts)
	rollLog(t, db, m)
	if stray := strayLog(db); len(stray) != 0 {
		t.Fatalf("log chunks %v stayed behind", stray)
	}
	reopenCheck(t, db, path, m)
}

// strandLogExtent writes a file at path that holds log chunks its log does not
// use, as versions that listed only the first chunk of an extent left them, and
// returns those chunks and the file's contents.
func strandLogExtent(t *testing.T, path string, opts Options) ([]uint64, model) {
	t.Helper()
	opts.RetireStrayLog = false
	m := splitExtent(t, path, opts)
	db := openTest(t, path, opts)

	// Forget the extent's later chunks while no job runs.
	db.sched.stop()
	st := db.cur.Load()
	st.logChunks = st.logChunks[:1]
	db.sched = startScheduler(db)
	rollLog(t, db, m)
	stray := strayLog(db)
	if len(stray) == 0 {
		t.Fatal("no log chunk stayed behind, so the test checks nothing")
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	return stray, m
}

// TestRetireStrayLogFrees opens a file that holds stray log chunks and checks
// that a flush frees them, but not while an older snapshot reads.
func TestRetireStrayLogFrees(t *testing.T) {
	// Without the option they stay.
	path := filepath.Join(t.TempDir(), "stray.s4wave")
	opts := Options{memtable: 128 << 10}
	stray, m := strandLogExtent(t, path, opts)
	db := openTest(t, path, opts)
	rollLog(t, db, m)
	if got := strayLog(db); !slices.Equal(got, stray) {
		t.Fatalf("stray log chunks %v without the option, want %v", got, stray)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	// With it, a snapshot opened before the flush keeps them pending.
	opts.RetireStrayLog = true
	db = openTest(t, path, opts)
	old, err := db.NewTransaction(context.Background(), false)
	if err != nil {
		t.Fatal(err)
	}
	rollLog(t, db, m)
	if got := strayLog(db); len(got) != 0 {
		t.Fatalf("stray log chunks %v after a flush", got)
	}
	time.Sleep(3 * quietMark)
	for _, c := range stray {
		if e := db.cur.Load().chunk(c); e.kind != chunkPending {
			t.Fatalf("chunk %d is %+v while a snapshot reads, want pending", c, e)
		}
	}

	// Ending the snapshot frees them.
	old.Discard()
	deadline := time.Now().Add(30 * time.Second)
	for slices.ContainsFunc(stray, func(c uint64) bool { return db.cur.Load().chunk(c).kind == chunkPending }) {
		if time.Now().After(deadline) {
			t.Fatal("the stray chunks never freed")
		}
		time.Sleep(10 * time.Millisecond)
	}
	reopenCheck(t, db, path, m)
}

// setKilled commits vals to a database whose storage may die. The dead storage
// reports no failure to the writers that wait for a flush, so the wait is
// bounded here.
func setKilled(ctx context.Context, db *DB, vals model) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	tx, err := db.NewTransaction(ctx, true)
	if err != nil {
		return err
	}
	defer tx.Discard()
	for key, val := range vals {
		if err := tx.Set(ctx, []byte(key), val); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// waitFreed waits until none of chunks holds log bytes or waits for a release,
// or the storage dies. It reports whether they are all free.
func waitFreed(t *testing.T, db *DB, ks *killStorage, chunks []uint64) bool {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		st := db.cur.Load()
		if !slices.ContainsFunc(chunks, func(c uint64) bool {
			return st.chunk(c).kind == chunkLog || st.chunk(c).kind == chunkPending
		}) {
			return true
		}
		if ks.dead() {
			return false
		}
		if time.Now().After(deadline) {
			t.Fatal("the stray chunks never freed")
		}
		time.Sleep(time.Millisecond)
	}
}

// TestRetireStrayLogKilled kills the writer at each write it makes while a flush
// retires stray log chunks and its superblock lets them go, tearing that write
// at several points. A reopen must read every acknowledged commit, and the
// commit in flight whole or not at all, and must free the chunks.
func TestRetireStrayLogKilled(t *testing.T) {
	// Keep the bytes of a file that holds stray log chunks.
	dir := t.TempDir()
	src := filepath.Join(dir, "src.s4wave")
	opts := Options{memtable: 128 << 10}
	stray, m := strandLogExtent(t, src, opts)
	opts.RetireStrayLog = true
	file, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}

	// Commit batches of small keys, which stay in the memtable and overflow it.
	const batches, batchKeys = 3, 2000
	batch := func(i int) model {
		vals := make(model, batchKeys)
		for k := range batchKeys {
			vals[fmt.Sprintf("kill/%d/%05d", i, k)] = bytes.Repeat([]byte{byte(i + 1)}, 32)
		}
		return vals
	}

	// Kill at each write until a run finishes without reaching the kill.
	ctx := context.Background()
	for at := 1; ; at++ {
		reached := false
		for _, cut := range []int{0, 1, 9} {
			path := filepath.Join(dir, fmt.Sprintf("kill-%d-%d.s4wave", at, cut))
			if err := os.WriteFile(path, file, 0o600); err != nil {
				t.Fatal(err)
			}
			db, ks, err := openKilled(t, path, opts, at, cut)
			if err != nil && !ks.dead() {
				t.Fatalf("open: %v", err)
			}

			// Commit until the kill, then let a flush free the stray chunks.
			acked := maps.Clone(m)
			var inFlight model
			freed := false
			if db != nil {
				for i := 0; i < batches && !ks.dead(); i++ {
					inFlight = batch(i)
					if err := setKilled(ctx, db, inFlight); err != nil {
						break
					}
					maps.Copy(acked, inFlight)
					inFlight = nil
				}
				freed = waitFreed(t, db, ks, stray)
				_ = db.Close()
			}
			if !ks.dead() {
				if !freed {
					t.Fatal("the run without a kill freed no stray chunk, so the kills test nothing")
				}
				break
			}
			reached = true

			// Reopen: every acknowledged value reads, and no part of a commit.
			db = openTest(t, path, opts)
			got := contents(t, db)
			for k, v := range acked {
				if !bytes.Equal(got[k], v) {
					t.Fatalf("kill at write %d cut %d: %q differs", at, cut, k)
				}
			}
			extra := len(got) - len(acked)
			if extra != 0 && extra != len(inFlight) {
				t.Fatalf("kill at write %d cut %d: %d of %d keys of the commit in flight", at, cut, extra, len(inFlight))
			}
			for k, v := range inFlight {
				if extra != 0 && !bytes.Equal(got[k], v) {
					t.Fatalf("kill at write %d cut %d: %q of the commit in flight differs", at, cut, k)
				}
			}

			// A flush after the reopen leaves no stray chunk.
			rollLog(t, db, got)
			if stray := strayLog(db); len(stray) != 0 {
				t.Fatalf("kill at write %d cut %d: stray log chunks %v", at, cut, stray)
			}
			reopenCheck(t, db, path, got)
			_ = os.Remove(path)
			if !ks.cutFound {
				break
			}
		}
		if !reached {
			t.Logf("killed %d writes", at-1)
			return
		}
	}
}
