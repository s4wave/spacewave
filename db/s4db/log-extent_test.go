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

// setKilled commits one value to a database whose storage may die. The dead
// storage reports no failure to the writers that wait for a flush, so the wait
// is bounded here.
func setKilled(ctx context.Context, db *DB, key string, val []byte) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	tx, err := db.NewTransaction(ctx, true)
	if err != nil {
		return err
	}
	defer tx.Discard()
	if err := tx.Set(ctx, []byte(key), val); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// TestRetireStrayLogKilled kills the writer at each write it makes while it
// frees stray log chunks, tearing that write at several points, and checks that
// a reopen reads every value and frees the chunks.
func TestRetireStrayLogKilled(t *testing.T) {
	// Keep the bytes of a file that holds stray log chunks.
	dir := t.TempDir()
	src := filepath.Join(dir, "src.s4wave")
	opts := Options{memtable: 128 << 10}
	_, m := strandLogExtent(t, src, opts)
	opts.RetireStrayLog = true
	file, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}

	// Kill at each write until a run finishes without reaching the kill. The
	// commit in flight may or may not have reached the file.
	ctx := context.Background()
	for at := 1; ; at++ {
		reached := false
		for _, cut := range []int{0, 1, 9, 500} {
			path := filepath.Join(dir, fmt.Sprintf("kill-%d-%d.s4wave", at, cut))
			if err := os.WriteFile(path, file, 0o600); err != nil {
				t.Fatal(err)
			}
			db, ks, err := openKilled(t, path, opts, at, cut)
			if err != nil && !ks.dead() {
				t.Fatalf("open: %v", err)
			}
			acked := maps.Clone(m)
			var inFlight string
			if db != nil {
				for i := 0; i < 8 && !ks.dead(); i++ {
					inFlight = fmt.Sprintf("kill/%d", i)
					val := bytes.Repeat([]byte{byte(i)}, 30<<10)
					if err := setKilled(ctx, db, inFlight, val); err != nil {
						break
					}
					acked[inFlight], inFlight = val, ""
				}
				_ = db.Close()
			}
			if !ks.dead() {
				break
			}
			reached = true

			// Reopen: every earlier value reads, and a flush leaves no stray.
			db = openTest(t, path, opts)
			got := contents(t, db)
			for k, v := range m {
				if !bytes.Equal(got[k], v) {
					t.Fatalf("kill at write %d cut %d: %q differs", at, cut, k)
				}
			}
			for k := range got {
				if _, ok := acked[k]; !ok && k != inFlight {
					t.Fatalf("kill at write %d cut %d: unexpected %q", at, cut, k)
				}
			}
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
