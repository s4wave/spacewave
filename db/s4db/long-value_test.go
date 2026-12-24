//go:build darwin || linux || windows

package s4db

import (
	"bytes"
	"context"
	"fmt"
	"maps"
	"math/rand/v2"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// longOpts returns options for a small file whose cleaner moves long values.
func longOpts() Options {
	return Options{CacheBytes: 64 << 10, memtable: 128 << 10, MoveLongValues: true}
}

// setKeys commits vals in one transaction, deleting the keys whose value is
// nil, and records them in m.
func setKeys(t *testing.T, db *DB, m model, vals model) {
	t.Helper()
	ctx := context.Background()
	tx, err := db.NewTransaction(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range vals {
		if v == nil {
			err = tx.Delete(ctx, []byte(k))
			delete(m, k)
		} else {
			err = tx.Set(ctx, []byte(k), v)
			m[k] = v
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

// fillBelowLong writes n values that each take a chunk of their own, then one
// long value after them, and returns the long value's first chunk.
func fillBelowLong(t *testing.T, db *DB, m model, n, size int) uint64 {
	t.Helper()
	r := rand.New(rand.NewPCG(3, 4))
	for i := range n {
		setKeys(t, db, m, model{fmt.Sprintf("s/%03d", i): randomBytes(r, 700<<10)})
	}
	setKeys(t, db, m, model{"long": randomBytes(r, size)})
	return longRef(t, db).off / chunkSize
}

// longRef returns the reference of key "long" in the published state.
func longRef(t *testing.T, db *DB) ref {
	t.Helper()
	v, found, err := db.sched.lookupOne(db.cur.Load(), []byte("long"))
	if err != nil || !found || !v.isRef() {
		t.Fatalf("long value has no reference: found %v, %v", found, err)
	}
	return v.ref
}

// reopenCheck closes db, reopens it and checks its contents and chunk tally.
func reopenCheck(t *testing.T, db *DB, path string, m model) {
	t.Helper()
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db = openTest(t, path, longOpts())
	defer db.Close()
	checkTally(t, db.cur.Load().m.table)
	if got := contents(t, db); !maps.EqualFunc(got, m, bytes.Equal) {
		t.Fatalf("reopened contents differ: %d keys, want %d", len(got), len(m))
	}
}

// TestMoveLongValue puts a long value at the end of a file above free chunks
// and checks that the cleaner moves it down whole and the file shrinks, that a
// snapshot opened before the move still reads the value, and that without the
// option the value stays.
func TestMoveLongValue(t *testing.T) {
	for _, size := range []int{chunkSize, chunkSize + 200<<10, 2<<20 + 257122, 5 << 20} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			// Free the chunks below the long value while a snapshot reads.
			ctx := context.Background()
			path := filepath.Join(t.TempDir(), "long.s4wave")
			db := openTest(t, path, longOpts())
			m := make(model)
			first := fillBelowLong(t, db, m, 24, size)
			old, err := db.NewTransaction(ctx, false)
			if err != nil {
				t.Fatal(err)
			}
			dels := make(model)
			for i := range 23 {
				dels[fmt.Sprintf("s/%03d", i)] = nil
			}
			setKeys(t, db, m, dels)

			// The snapshot pins the freed chunks, so nothing moves until
			// it ends, and it reads the long value it saw.
			got, found, err := old.Get(ctx, []byte("long"))
			if err != nil || !found || !bytes.Equal(got, m["long"]) {
				t.Fatalf("snapshot read the long value wrong: found %v, %v", found, err)
			}
			old.Discard()
			waitTailShrink(t, db, first)
			if c := longRef(t, db).off / chunkSize; c >= first {
				t.Fatalf("long value at chunk %d, was at %d", c, first)
			}
			reopenCheck(t, db, path, m)
		})
	}

	// Without the option the value keeps its chunks and the file its length.
	opts := longOpts()
	opts.MoveLongValues = false
	path := filepath.Join(t.TempDir(), "off.s4wave")
	db := openTest(t, path, opts)
	m := make(model)
	first := fillBelowLong(t, db, m, 8, 3<<20)
	dels := make(model)
	for i := range 8 {
		dels[fmt.Sprintf("s/%03d", i)] = nil
	}
	setKeys(t, db, m, dels)
	time.Sleep(3 * quietMark)
	if c := longRef(t, db).off / chunkSize; c != first {
		t.Fatalf("long value moved to chunk %d from %d with the option off", c, first)
	}
	reopenCheck(t, db, path, m)
}

// strandLong writes a file at path whose last value is a long value above free
// chunks that can hold it, with the option off so the value stays, and returns
// the open file, the value's first chunk and the contents.
func strandLong(t *testing.T, path string, size int) (*DB, uint64, model) {
	t.Helper()
	opts := longOpts()
	opts.MoveLongValues = false
	db := openTest(t, path, opts)
	m := make(model)
	first := fillBelowLong(t, db, m, 8, size)
	dels := make(model)
	for i := range 7 {
		dels[fmt.Sprintf("s/%03d", i)] = nil
	}
	setKeys(t, db, m, dels)
	deadline := time.Now().Add(30 * time.Second)
	for st := db.cur.Load(); st.hasPending() || !st.m.table.hasFreeRunBelow(5, first); st = db.cur.Load() {
		if time.Now().After(deadline) {
			t.Fatal("the deleted values' chunks never freed")
		}
		time.Sleep(10 * time.Millisecond)
	}
	return db, first, m
}

// TestMoveLongValueSnapshot opens a snapshot before the cleaner moves a long
// value and checks that the snapshot still reads the old bytes after the move
// and that the file shrinks past them only once the snapshot ends.
func TestMoveLongValueSnapshot(t *testing.T) {
	// Open the snapshot while no scheduler runs, then start one that moves.
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "snap.s4wave")
	db, first, m := strandLong(t, path, 3<<20)
	db.sched.stop()
	old, err := db.NewTransaction(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	db.opts.MoveLongValues = true
	db.sched = startScheduler(db)
	deadline := time.Now().Add(30 * time.Second)
	for longRef(t, db).off/chunkSize >= first {
		if time.Now().After(deadline) {
			t.Fatal("the long value never moved")
		}
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(2 * quietMark)
	if end := db.cur.Load().tableEnd(); end <= first {
		t.Fatalf("file ends at chunk %d while a snapshot reads chunk %d", end, first)
	}
	got, found, err := old.Get(ctx, []byte("long"))
	if err != nil || !found || !bytes.Equal(got, m["long"]) {
		t.Fatalf("snapshot read the moved value wrong: found %v, %v", found, err)
	}

	// End the snapshot, and the file shrinks past the old chunks.
	old.Discard()
	waitTailShrink(t, db, first)
	reopenCheck(t, db, path, m)
}

// TestMoveLongValueKilled kills the writer at each write it makes while it
// moves a long value and shrinks the file, tearing that write at several
// points, and checks that a reopen reads every value and finishes the move.
func TestMoveLongValueKilled(t *testing.T) {
	// Keep the bytes of a file whose long value can move.
	dir := t.TempDir()
	src := filepath.Join(dir, "src.s4wave")
	db, first, m := strandLong(t, src, 3<<20)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	file, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}

	// Kill at each write until a run finishes without reaching the kill.
	for at := 1; ; at++ {
		reached := false
		for _, cut := range []int{0, 1, 9, 100, 500, 760} {
			path := filepath.Join(dir, fmt.Sprintf("kill-%d-%d.s4wave", at, cut))
			if err := os.WriteFile(path, file, 0o600); err != nil {
				t.Fatal(err)
			}
			db, ks, err := openKilled(t, path, longOpts(), at, cut)
			if err != nil && !ks.dead() {
				t.Fatalf("open: %v", err)
			}
			if db != nil {
				deadline := time.Now().Add(10 * time.Second)
				for !ks.dead() && (db.cur.Load().tableEnd() > first || db.cur.Load().hasPending()) {
					if time.Now().After(deadline) {
						t.Fatalf("kill at write %d: the file neither shrank nor died", at)
					}
					time.Sleep(time.Millisecond)
				}
				_ = db.Close()
			}
			if !ks.dead() {
				break
			}
			reached = true

			// Reopen, let the move finish, and check every value.
			db = openTest(t, path, longOpts())
			if got := contents(t, db); !maps.EqualFunc(got, m, bytes.Equal) {
				t.Fatalf("kill at write %d cut %d: contents differ", at, cut)
			}
			waitTailShrink(t, db, first)
			reopenCheck(t, db, path, m)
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

// TestMoveLongValueFragmented leaves only single free chunks below a long value
// and checks that the cleaner neither moves it nor grows the file, then frees a
// run and checks that it moves.
func TestMoveLongValueFragmented(t *testing.T) {
	// Delete every other value.
	path := filepath.Join(t.TempDir(), "fragment.s4wave")
	db := openTest(t, path, longOpts())
	m := make(model)
	first := fillBelowLong(t, db, m, 24, 3<<20)
	end := db.cur.Load().tableEnd()
	dels := make(model)
	for i := 0; i < 24; i += 2 {
		dels[fmt.Sprintf("s/%03d", i)] = nil
	}
	setKeys(t, db, m, dels)
	time.Sleep(3 * quietMark)
	if c := longRef(t, db).off / chunkSize; c != first {
		t.Fatalf("long value moved to chunk %d from %d with no run to hold it", c, first)
	}
	if got := db.cur.Load().tableEnd(); got > end {
		t.Fatalf("file grew from %d to %d chunks", end, got)
	}

	// Delete the rest, which joins the free chunks.
	dels = make(model)
	for i := 1; i < 24; i += 2 {
		dels[fmt.Sprintf("s/%03d", i)] = nil
	}
	setKeys(t, db, m, dels)
	waitTailShrink(t, db, first)
	reopenCheck(t, db, path, m)
}

// TestMoveLongValueRandom commits random short and long values and deletes
// while the cleaner runs, reopening between rounds, and checks every value.
func TestMoveLongValueRandom(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "random.s4wave")
	r := rand.New(rand.NewPCG(11, 12))
	m := make(model)
	for range 6 {
		db := openTest(t, path, longOpts())
		for range 40 {
			vals := make(model)
			for range 1 + r.IntN(3) {
				k := fmt.Sprintf("k/%02d", r.IntN(40))
				switch r.IntN(4) {
				case 0:
					vals[k] = randomBytes(r, chunkSize+r.IntN(3<<20))
				case 1:
					vals[k] = randomBytes(r, 1+r.IntN(900<<10))
				default:
					vals[k] = nil
				}
			}
			setKeys(t, db, m, vals)
			if r.IntN(8) == 0 {
				time.Sleep(20 * time.Millisecond)
			}
		}
		m.check(t, db)
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
	}

	// A quiet file settles with its table and contents whole.
	db := openTest(t, path, longOpts())
	time.Sleep(3 * quietMark)
	s, err := db.Stats(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("live %d dead %d free %d file %d", s.LiveBytes, s.DeadBytes, s.FreeBytes, s.FileBytes)
	reopenCheck(t, db, path, m)
}
