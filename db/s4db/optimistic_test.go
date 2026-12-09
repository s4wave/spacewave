//go:build darwin || linux || windows

package s4db

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/kvtx"
)

// TestOptimisticCommit walks optimistic write transactions through the
// cases Commit decides: a body reading while another writer commits without
// waiting, a commit into a scanned prefix forcing a rerun, a commit into the
// range a stopped scan visited, forward or back, forcing one while a commit
// past it does not, and under RangesEnv off any commit into the prefix
// forcing one, a disjoint commit passing validation, a deferred write
// reading at the commit without a conflict, repeated conflicts falling back
// to the writer lock, and a failed body releasing nothing it never took.
func TestOptimisticCommit(t *testing.T) {
	ctx := context.Background()
	db := openTest(t, filepath.Join(t.TempDir(), "optimistic.s4wave"), Options{})
	defer db.Close()
	open := func(ctx context.Context) (kvtx.Tx, error) { return db.NewTransaction(ctx, true) }
	set := func(key string, n int) {
		t.Helper()
		err := kvtx.RunTransaction(ctx, true, open, func(ctx context.Context, tx kvtx.Tx) error {
			return tx.Set(ctx, []byte(key), []byte(strconv.Itoa(n)))
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	get := func(tx kvtx.Tx, key string) int {
		v, _, err := tx.Get(ctx, []byte(key))
		if err != nil {
			t.Error(err)
		}
		n, _ := strconv.Atoi(string(v))
		return n
	}
	read := func(key string) int {
		tx, err := db.NewTransaction(ctx, false)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Discard()
		return get(tx, key)
	}
	set("q/1", 1)
	set("q/2", 1)

	// run runs body optimistically in the background, letting each
	// attempt read and then wait for between before it commits.
	type result struct {
		attempts int
		err      error
	}
	run := func(body func(ctx context.Context, tx kvtx.Tx, attempt int) error, between func(attempt int)) result {
		reading, resume := make(chan int), make(chan struct{})
		done := make(chan result, 1)
		go func() {
			attempts := 0
			err := kvtx.RunOptimisticTransaction(ctx, open, func(ctx context.Context, tx kvtx.Tx) error {
				attempts++
				if err := body(ctx, tx, attempts); err != nil {
					return err
				}
				reading <- attempts
				<-resume
				return nil
			}, func(error) bool { return false })
			done <- result{attempts, err}
		}()
		for {
			select {
			case attempt := <-reading:
				between(attempt)
				resume <- struct{}{}
			case r := <-done:
				return r
			}
		}
	}

	// A scan of q/ waits for no writer, and a commit inserting into q/
	// while it reads forces one rerun that sees the new key.
	scan := func(ctx context.Context, tx kvtx.Tx, attempt int) error {
		sum := 0
		err := tx.ScanPrefix(ctx, []byte("q/"), func(_, v []byte) error {
			n, _ := strconv.Atoi(string(v))
			sum += n
			return nil
		})
		if err != nil {
			return err
		}
		return tx.Set(ctx, []byte("sum"), []byte(strconv.Itoa(sum)))
	}
	r := run(scan, func(attempt int) {
		if attempt == 1 {
			set("other", 1)
			set("q/3", 1)
		}
	})
	if r.err != nil || r.attempts != 2 || read("sum") != 3 {
		t.Fatalf("scan: %d attempts, sum %d, err %v; want 2 attempts, sum 3", r.attempts, read("sum"), r.err)
	}

	// A scan that stops reads from its seek key through the key it stands
	// on, present or not, so a commit there forces a rerun and one outside
	// it does not. Each case runs a fresh scan, which stands on the key the
	// case before it wrote when that lies in its range.
	stop := func(seek string, reverse bool) func(context.Context, kvtx.Tx, int) error {
		return func(ctx context.Context, tx kvtx.Tx, attempt int) error {
			it := tx.Iterate(ctx, []byte("q/"), true, reverse)
			defer it.Close()
			if err := it.Seek([]byte(seek)); err != nil {
				return err
			}
			if !it.Valid() {
				return errors.New("scan found no key")
			}
			v, err := it.Value()
			if err != nil {
				return err
			}
			return tx.Set(ctx, []byte("stop"), v)
		}
	}
	for _, c := range []struct {
		seek    string
		reverse bool
		write   string
		reruns  bool
	}{
		{"q/15", false, "q/14", false},
		{"q/15", false, "q/3", false},
		{"q/15", false, "q/2", true},
		{"q/15", false, "q/16", true},
		{"q/15", false, "q/15", true},
		{"q/25", true, "q/21", true},
		{"q/25", true, "q/26", false},
		{"q/25", true, "q/1", false},
		{"q/25", true, "q/25", true},
		{"r", true, "q5", false},
		{"r", true, "q/3", true},
	} {
		r = run(stop(c.seek, c.reverse), func(attempt int) {
			if attempt == 1 {
				set(c.write, 1)
			}
		})
		want := 1
		if c.reruns {
			want = 2
		}
		if r.err != nil || r.attempts != want {
			t.Fatalf("stopped scan at %s (reverse %v), write %s: %d attempts, err %v; want %d", c.seek, c.reverse, c.write, r.attempts, r.err, want)
		}
	}

	// Under RangesEnv off a scan reads its whole prefix again.
	t.Setenv(RangesEnv, "off")
	r = run(stop("q/15", false), func(attempt int) {
		if attempt == 1 {
			set("q/3", 2)
		}
	})
	if r.err != nil || r.attempts != 2 {
		t.Fatalf("ranges off: %d attempts, err %v; want 2", r.attempts, r.err)
	}
	t.Setenv(RangesEnv, "")

	// A commit to a key the body did not read passes validation.
	bump := func(key string) func(context.Context, kvtx.Tx, int) error {
		return func(ctx context.Context, tx kvtx.Tx, attempt int) error {
			return tx.Set(ctx, []byte(key), []byte(strconv.Itoa(get(tx, key)+1)))
		}
	}
	r = run(bump("a"), func(int) { set("b", 1) })
	if r.err != nil || r.attempts != 1 || read("a") != 1 {
		t.Fatalf("disjoint: %d attempts, a %d, err %v; want 1 attempt, a 1", r.attempts, read("a"), r.err)
	}

	// A write deferred to the commit reads the key there, so a commit to it
	// while the body reads forces no rerun, and both writes count.
	add := func(ctx context.Context, tx kvtx.Tx, attempt int) error {
		return kvtx.AtCommit(ctx, tx, func(ctx context.Context, tx kvtx.Tx) error {
			return tx.Set(ctx, []byte("n"), []byte(strconv.Itoa(get(tx, "n")+1)))
		})
	}
	r = run(add, func(int) { set("n", 5) })
	if r.err != nil || r.attempts != 1 || read("n") != 6 {
		t.Fatalf("deferred: %d attempts, n %d, err %v; want 1 attempt, n 6", r.attempts, read("n"), r.err)
	}

	// A body conflicting on every optimistic attempt runs the last one
	// holding the writer lock, and its write counts every commit before.
	locked := false
	r = run(bump("a"), func(attempt int) {
		available := db.w.admission.tryLock()
		if !available {
			locked = true
			return
		}
		db.w.admission.unlock()
		set("a", 10*attempt)
	})
	if r.err != nil || r.attempts != 3 || !locked || read("a") != 21 {
		t.Fatalf("fallback: %d attempts, locked %v, a %d, err %v; want 3 attempts, locked, a 21", r.attempts, locked, read("a"), r.err)
	}

	// A failed body discards an attempt that never took the lock, and
	// writers go on.
	errBody := errors.New("body failed")
	r = run(func(context.Context, kvtx.Tx, int) error { return errBody }, func(int) {})
	if !errors.Is(r.err, errBody) || r.attempts != 1 {
		t.Fatalf("failed body: %d attempts, err %v", r.attempts, r.err)
	}
	set("c", 1)
	if read("c") != 1 {
		t.Fatal("a writer after a failed optimistic body lost its write")
	}
}

// TestOptimisticFlushConflict flushes the memtable while an optimistic body
// reads. A flush that changed no key the body read passes validation, since
// the kept memtable still holds every change after the snapshot; a change of
// the key before the flush, which dropped its entry, still conflicts, as do
// two flushes past the snapshot and, under RangesEnv off, any flush.
func TestOptimisticFlushConflict(t *testing.T) {
	ctx := context.Background()
	db := openTest(t, filepath.Join(t.TempDir(), "flush.s4wave"), Options{CacheBytes: 4 << 20, memtable: 64 << 10})
	defer db.Close()
	open := func(ctx context.Context) (kvtx.Tx, error) { return db.NewTransaction(ctx, true) }
	set := func(key string, v []byte) {
		t.Helper()
		err := kvtx.RunTransaction(ctx, true, open, func(ctx context.Context, tx kvtx.Tx) error {
			return tx.Set(ctx, []byte(key), v)
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	set("a", []byte("1"))
	set("q/1", []byte("1"))
	set("q/3", []byte("1"))
	set("q/5", []byte("1"))

	// flushOver writes n other keys and waits for the background flush to
	// pass seq, checking that the flush kept the memtable it replaced as
	// keep says, and returns the commit it flushed through.
	flushOver := func(seq uint64, n int, keep bool) uint64 {
		t.Helper()
		err := kvtx.RunTransaction(ctx, true, open, func(ctx context.Context, tx kvtx.Tx) error {
			for i := range n {
				if err := tx.Set(ctx, []byte("z/"+strconv.Itoa(i)), []byte("1")); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		deadline := time.Now().Add(20 * time.Second)
		for db.cur.Load().flushed <= seq {
			if time.Now().After(deadline) {
				t.Fatal("no flush passed the snapshot")
			}
			time.Sleep(5 * time.Millisecond)
		}
		st := db.cur.Load()
		if kept := st.kept != nil; kept != keep {
			t.Fatalf("flush through %d kept the memtable: %v; want %v", st.flushed, kept, keep)
		}
		return st.flushed
	}

	// flushPast passes the budget but stays within the stall point, so the
	// flush keeps the memtable it replaces when ranges are on, and dropPast
	// passes the stall point, so the flush keeps none.
	flushPast := func(seq uint64) uint64 { return flushOver(seq, 1200, rangesOn()) }
	dropPast := func(seq uint64) uint64 { return flushOver(seq, 4096, false) }

	// run reads a, or with scan set scans q/1 through q/5 in two seeks
	// whose ranges share q/3 until a case writes q/2 or q/4, and writes b
	// optimistically, letting the first attempt call between with its
	// snapshot before it commits, and returns the attempts it took.
	run := func(scan bool, between func(snap uint64)) int {
		attempts := 0
		err := kvtx.RunOptimisticTransaction(ctx, open, func(ctx context.Context, tx kvtx.Tx) error {
			attempts++
			if _, _, err := tx.Get(ctx, []byte("a")); err != nil {
				return err
			}
			if scan {
				it := tx.Iterate(ctx, []byte("q/"), true, false)
				defer it.Close()
				if err := it.Seek([]byte("q/1")); err != nil {
					return err
				}
				it.Next()
				if err := it.Seek([]byte("q/3")); err != nil {
					return err
				}
				it.Next()
			}
			if attempts == 1 {
				between(tx.(*Tx).st.seq)
			}
			return tx.Set(ctx, []byte("b"), []byte("1"))
		}, func(error) bool { return false })
		if err != nil {
			t.Fatal(err)
		}
		return attempts
	}
	for _, c := range []struct {
		name    string
		off     bool
		scan    bool
		between func(snap uint64)
		want    int
	}{
		{"flush", false, false, func(snap uint64) { flushPast(snap) }, 1},
		{"read key flushed", false, false, func(snap uint64) { set("a", []byte("2")); flushPast(snap) }, 2},
		{"second range flushed", false, true, func(snap uint64) { set("q/4", []byte("1")); flushPast(snap) }, 2},
		{"first range flushed", false, true, func(snap uint64) { set("q/2", []byte("1")); flushPast(snap) }, 2},
		{"outside range flushed", false, true, func(snap uint64) { set("q/6", []byte("1")); flushPast(snap) }, 1},
		{"oversized memtable flushed", false, true, func(snap uint64) { set("q/6", []byte("2")); dropPast(snap) }, 2},
		{"two flushes", false, false, func(snap uint64) { flushPast(flushPast(snap)) }, 2},
		{"ranges off", true, false, func(snap uint64) { flushPast(snap) }, 2},
	} {
		if c.off {
			t.Setenv(RangesEnv, "off")
		}
		if n := run(c.scan, c.between); n != c.want {
			t.Fatalf("%s: %d attempts; want %d", c.name, n, c.want)
		}
	}
}

// TestOptimisticKnownMetadataAndPrune checks that write transactions reuse
// remembered snapshot metadata on Commit without corrupting chunk live-byte
// accounting or key counts, and prune cached metadata when a concurrent commit
// or cleaner value move updates a blind-written key between snap and base.
func TestOptimisticKnownMetadataAndPrune(t *testing.T) {
	// Seed large values (stored as chunkValue references) and flush to runs.
	ctx := context.Background()
	db := openTest(t, filepath.Join(t.TempDir(), "known.s4wave"), Options{CacheBytes: 4 << 20, memtable: 32 << 10})
	defer db.Close()
	large := func(b byte) []byte { return bytes.Repeat([]byte{b}, inlineMax+512) }
	open := func(ctx context.Context) (kvtx.Tx, error) { return db.NewTransaction(ctx, true) }
	mustSet := func(key string, v []byte) {
		t.Helper()
		if err := kvtx.RunTransaction(ctx, true, open, func(ctx context.Context, tx kvtx.Tx) error {
			return tx.Set(ctx, []byte(key), v)
		}); err != nil {
			t.Fatal(err)
		}
	}
	mustSet("k1", large('a'))
	mustSet("k2", large('b'))
	mustSet("blind", large('c'))
	if err := db.sched.flushStep(ctx); err != nil {
		t.Fatal(err)
	}

	// Background optimistic read-modify-write populates t.known from GetBatch
	// and reuses it on Commit without re-reading runs under the writer lock.
	bgCtx := block.WithBackground(ctx)
	if err := kvtx.RunOptimisticTransaction(bgCtx, open, func(ctx context.Context, rawTx kvtx.Tx) error {
		tx := rawTx.(*Tx)
		vals, found, err := tx.GetBatch(ctx, [][]byte{[]byte("k1"), []byte("k2"), []byte("absent")})
		if err != nil || !found[0] || !found[1] || found[2] || !bytes.Equal(vals[0], large('a')) {
			t.Fatalf("GetBatch = found:%v err:%v", found, err)
		}
		if len(tx.known) != 3 {
			t.Fatalf("tx.known = %d entries, want 3", len(tx.known))
		}
		if err := tx.Set(ctx, []byte("k1"), large('A')); err != nil {
			return err
		}
		if err := tx.Set(ctx, []byte("absent"), large('N')); err != nil {
			return err
		}
		return tx.Delete(ctx, []byte("k2"))
	}, func(error) bool { return false }); err != nil {
		t.Fatal(err)
	}
	checkTally(t, db.cur.Load().m.table)

	// Blind-write optimistic tx: resolveChanges caches "blind" at snap, then
	// a concurrent cleaner move relocates "blind" before lockValidated runs.
	// pruneKnown must drop the stale ref so Commit frees the moved ref.
	if err := kvtx.RunOptimisticTransaction(bgCtx, open, func(ctx context.Context, rawTx kvtx.Tx) error {
		tx2 := rawTx.(*Tx)
		if err := tx2.Set(ctx, []byte("blind"), large('Z')); err != nil {
			return err
		}
		tx2.resolveChanges()
		oldKnown, ok := tx2.known["blind"]
		if !ok || !oldKnown.found || !oldKnown.val.isRef() {
			t.Fatalf("resolveChanges did not cache ref for blind: %+v, ok=%v", oldKnown, ok)
		}

		// Simulate a cleaner move of "blind" to a new chunk reference.
		return db.w.locked(ctx, func() error {
			return db.w.commit(ctx, db.cur.Load(), []tentry{{
				key:    []byte("blind"),
				data:   large('c'),
				expect: oldKnown.val.ref.off,
			}}, true, nil)
		})
	}, func(error) bool { return false }); err != nil {
		t.Fatal(err)
	}
	checkTally(t, db.cur.Load().m.table)

	// Delete every remaining key and verify zero live value bytes remain.
	for _, k := range []string{"k1", "absent", "blind"} {
		if err := kvtx.RunTransaction(ctx, true, open, func(ctx context.Context, tx kvtx.Tx) error {
			return tx.Delete(ctx, []byte(k))
		}); err != nil {
			t.Fatal(err)
		}
	}
	st := db.cur.Load()
	checkTally(t, st.m.table)
	if st.m.count != 0 {
		t.Fatalf("final count = %d, want 0", st.m.count)
	}
	for c := uint64(0); c < st.m.table.end(); c++ {
		e := st.m.table.get(c)
		if e.kind == chunkValue && e.live != 0 {
			t.Fatalf("value chunk %d still has %d live bytes after deleting all keys", c, e.live)
		}
	}
}
