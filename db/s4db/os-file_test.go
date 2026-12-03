//go:build darwin || linux || windows

package s4db

import (
	"bytes"
	"context"
	"errors"
	"maps"
	"math/rand/v2"
	"os"
	"path/filepath"
	"testing"

	"github.com/s4wave/spacewave/db/kvtx"
	kvtest "github.com/s4wave/spacewave/db/kvtx/kvtest"
)

// openTest opens the database at path, failing the test on error.
func openTest(t *testing.T, path string, opts Options) *DB {
	t.Helper()
	db, err := Open(path, opts)
	if err != nil {
		t.Fatal(err)
	}
	return db
}

// TestOpenForeignFile checks that a writable open leaves a small file another
// program wrote untouched, and recreates a file of zeros.
func TestOpenForeignFile(t *testing.T) {
	// A foreign first page, as a bolt Volume file has, and a zero first page
	// before foreign bytes, as a bolt file whose first meta page was lost has.
	for _, at := range []int{16, pageSize + 16} {
		foreign := filepath.Join(t.TempDir(), "foreign")
		want := make([]byte, 64*pageSize)
		want[at] = 0xed
		if err := os.WriteFile(foreign, want, 0o600); err != nil {
			t.Fatal(err)
		}
		if db, err := Open(foreign, Options{}); !errors.Is(err, ErrNotDatabase) {
			if db != nil {
				_ = db.Close()
			}
			t.Fatalf("open of a foreign file with a byte at %d: %v, want ErrNotDatabase", at, err)
		}
		got, err := os.ReadFile(foreign)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, want) {
			t.Fatalf("open rewrote a foreign file with a byte at %d", at)
		}
	}

	// A file of zeros, as a crash leaves after creation's first write.
	zeros := filepath.Join(t.TempDir(), "zeros")
	if err := os.WriteFile(zeros, make([]byte, 2*pageSize), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := openTest(t, zeros, Options{}).Close(); err != nil {
		t.Fatal(err)
	}
}

// TestKvtx runs the shared store conformance suite.
func TestKvtx(t *testing.T) {
	db := openTest(t, filepath.Join(t.TempDir(), "kv.s4wave"), Options{})
	defer db.Close()
	if err := kvtest.TestAll(context.Background(), db); err != nil {
		t.Fatal(err)
	}

	// A read whose context ended fails, as a capped upkeep attempt relies
	// on to stop.
	ended, cancel := context.WithCancel(t.Context())
	cancel()
	tx, err := db.NewTransaction(t.Context(), false)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Discard()
	_, _, getErr := tx.Get(ended, []byte("k"))
	_, existsErr := tx.Exists(ended, []byte("k"))
	it := tx.Iterate(ended, nil, true, false)
	defer it.Close()
	if getErr == nil || existsErr == nil || it.Next() || it.Err() == nil {
		t.Fatalf("reads under an ended context: get %v, exists %v, iterate %v", getErr, existsErr, it.Err())
	}

	// A write transaction opened with bound reads fails each read once its
	// bound ends, whatever context the read carries, as a held upkeep
	// attempt relies on to stop.
	bound, end := context.WithCancel(t.Context())
	wtx, err := db.NewTransaction(kvtx.WithBoundReads(bound), true)
	if err != nil {
		t.Fatal(err)
	}
	defer wtx.Discard()
	live := wtx.Iterate(t.Context(), nil, true, false)
	defer live.Close()
	if _, _, err := wtx.Get(t.Context(), []byte("k")); err != nil {
		t.Fatalf("read under a live bound: %v", err)
	}
	end()
	_, _, getErr = wtx.Get(t.Context(), []byte("k"))
	_, existsErr = wtx.Exists(t.Context(), []byte("k"))
	_, _, batchErr := wtx.(*Tx).GetBatch(t.Context(), [][]byte{[]byte("k")})
	scanErr := wtx.ScanPrefixKeys(t.Context(), nil, func([]byte) error { return nil })
	if getErr == nil || existsErr == nil || batchErr == nil || scanErr == nil || live.Next() || live.Err() == nil {
		t.Fatalf("reads past the bound: get %v, exists %v, batch %v, scan %v, iterate %v", getErr, existsErr, batchErr, scanErr, live.Err())
	}
}

// TestModel commits random batches of small and large values, checks every
// key and scan against the model after each round, and reopens the file to
// check that the log replays to the same contents.
func TestModel(t *testing.T) {
	// Open the file and commit random rounds.
	path := filepath.Join(t.TempDir(), "model.s4wave")
	opts := Options{CacheBytes: 64 << 20}
	db := openTest(t, path, opts)
	r := rand.New(rand.NewPCG(1, 2))
	m := make(model)
	for round := range 6 {
		for range 25 {
			randomCommit(t, r, db, m, 3000)
		}
		m.check(t, db)

		// Reopen and check the replayed contents.
		if err := db.Close(); err != nil {
			t.Fatalf("round %d: close: %v", round, err)
		}
		db = openTest(t, path, opts)
		m.check(t, db)
		if got := contents(t, db); !maps.EqualFunc(got, m, bytes.Equal) {
			t.Fatalf("round %d: reopened contents differ: %d keys, want %d", round, len(got), len(m))
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
}

// TestStats checks that the table's live and dead bytes follow the values
// written and replaced.
func TestStats(t *testing.T) {
	// Open a file counting family a apart.
	ctx := context.Background()
	db := openTest(t, filepath.Join(t.TempDir(), "stats.s4wave"), Options{Families: [][]byte{[]byte("a/")}})
	defer db.Close()

	// Write two large values, then replace one.
	v := bytes.Repeat([]byte("x"), 4096)
	for _, k := range []string{"a/1", "b/1", "a/1"} {
		tx, err := db.NewTransaction(ctx, true)
		if err != nil {
			t.Fatal(err)
		}
		if err := tx.Set(ctx, []byte(k), v); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}

	// Two entries live, one dead, headers included. Three values written
	// and one freed in family a.
	s, err := db.Stats(ctx)
	if err != nil {
		t.Fatal(err)
	}
	entry := int64(valueEntryHeaderLen(3, 4096) + 4096)
	if s.KeyCount != 2 || s.LiveBytes != 2*entry || s.DeadBytes != entry {
		t.Fatalf("stats keys %d live %d dead %d", s.KeyCount, s.LiveBytes, s.DeadBytes)
	}
	if s.Families[0] != (Flow{Written: 2 * 4096, Freed: 4096}) || s.Families[1] != (Flow{Written: 4096}) {
		t.Fatalf("flows %+v", s.Families)
	}
	if len(s.Slots) != 1 || !s.Slots[0].Own {
		t.Fatalf("slots %+v", s.Slots)
	}
}

// TestWriteSuperFollowsPublisher checks monotonic generations and refusal of
// an older publication inside the sole writable handle.
func TestWriteSuperFollowsPublisher(t *testing.T) {
	// Publish a generation at a higher seq through the sole publisher.
	db := openTest(t, filepath.Join(t.TempDir(), "super.s4wave"), Options{})
	defer db.Close()
	planted := db.super
	planted.gen, planted.seq = db.super.gen+1, 50
	if err := db.writeSuper(planted); err != nil {
		t.Fatal(err)
	}

	// An older superblock is not written.
	older := planted
	older.seq = 40
	if err := db.writeSuper(older); err != nil {
		t.Fatal(err)
	}
	order, err := db.readSupers()
	if err != nil || order[0].gen != planted.gen || order[0].seq != 50 {
		t.Fatalf("after an older write: %+v, %v", order, err)
	}

	// A newer superblock follows the generation and becomes this handle's.
	newer := planted
	newer.seq = 60
	if err := db.writeSuper(newer); err != nil {
		t.Fatal(err)
	}
	if order, err = db.readSupers(); err != nil || order[0].gen != planted.gen+1 || order[0].seq != 60 || order[1].gen != planted.gen {
		t.Fatalf("after a newer write: %+v, %v", order, err)
	}
	if db.super.gen != planted.gen+1 {
		t.Fatalf("db.super gen %d, want %d", db.super.gen, planted.gen+1)
	}
}
