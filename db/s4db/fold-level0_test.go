//go:build darwin || linux || windows

package s4db

import (
	"bytes"
	"encoding/binary"
	"maps"
	"math/rand/v2"
	"path/filepath"
	"slices"
	"testing"
)

// TestPickFold checks when level 0 merges within itself, and which of its runs
// a fold takes.
func TestPickFold(t *testing.T) {
	// layout returns a manifest with a level 0 run of each size in upper, in
	// chunks and newest first, over one level 1 run of lower chunks.
	layout := func(lower int, upper ...int) *manifest {
		m := newManifest()
		for i, n := range upper {
			m.runs = append(m.runs, runMeta{id: uint64(16 * (100 - i)), chunks: make([]uint64, n), smallest: []byte("a"), largest: []byte("z")}) // #nosec G115 -- a small count.
		}
		if lower != 0 {
			m.runs = append(m.runs, runMeta{id: 1, level: 1, chunks: make([]uint64, lower), smallest: []byte("a"), largest: []byte("z")})
		}
		return m
	}
	const full = runTarget / chunkSize
	for _, tc := range []struct {
		name string
		m    *manifest
		// level is the output level and inputs the runs taken.
		level  uint8
		inputs int
	}{
		{"even runs fold together", layout(200, 4, 4, 4, 4, 4), 0, 5},
		{"a large older run stays", layout(200, 4, 4, 4, 4, 40), 0, 4},
		{"a run twice the newer ones joins", layout(200, 4, 8, 24, 1, 1), 0, 5},
		{"a fold takes at least two", layout(200, 1, 30, 1, 1, 1), 0, 5},
		{"a small level 1 is worth rewriting", layout(19, 4, 4, 4, 4, 4), 1, 6},
		{"no level 1", layout(0, 4, 4, 4, 4, 4), 1, 5},
		{"a full run moves down", layout(200, 4, 4, 4, 4, full-16), 1, 6},
	} {
		// Fold, keeping the tombstones that hide keys in the runs left behind.
		pick, ok := pickMerge(tc.m, true)
		if !ok || pick.level != tc.level || len(pick.inputs) != tc.inputs {
			t.Errorf("%s: picked %d runs into level %d ok %v, want %d into %d", tc.name, len(pick.inputs), pick.level, ok, tc.inputs, tc.level)
			continue
		}
		if tc.level == 0 && pick.bottom {
			t.Errorf("%s: a fold drops tombstones", tc.name)
		}

		// Without folding, the level always moves down whole.
		if pick, ok := pickMerge(tc.m, false); !ok || pick.level != 1 {
			t.Errorf("%s: without folding picked level %d ok %v, want 1", tc.name, pick.level, ok)
		}
	}
}

// TestFoldWrites flushes small runs over a full level 1 and applies every merge
// the picker asks for, by size alone. Folding settles after each flush within a
// few merges, and writes less than half of what merging down each time does.
func TestFoldWrites(t *testing.T) {
	const flushChunks, lowerChunks, flushes = 4, 192, 400
	run := func(fold bool) int {
		// Start from a level 1 that merges rewrite without growing, as when
		// every flush overwrites keys it holds.
		m := newManifest()
		lower := runMeta{id: 1, level: 1, chunks: make([]uint64, lowerChunks), smallest: []byte("a"), largest: []byte("z")}
		m.runs = []runMeta{lower}
		var written int
		for id := uint64(2); id < 2+flushes; id++ {
			// Flush one run on top of level 0.
			m.runs = append([]runMeta{{id: 100 * id, chunks: make([]uint64, flushChunks), smallest: []byte("a"), largest: []byte("z")}}, m.runs...)
			for merges := uint64(1); ; merges++ {
				pick, ok := pickMerge(m, fold)
				if !ok {
					break
				}
				if merges > 4 {
					t.Fatalf("fold %v: still merging after %d merges: %d runs", fold, merges, len(m.runs))
				}

				// Replace the newest runs with their fold, or the whole of
				// both levels with level 1.
				var size int
				for _, r := range pick.inputs {
					size += len(r.chunks)
				}
				written += size
				if pick.level == 1 {
					m.runs = []runMeta{lower}
					continue
				}
				folded := pick.inputs[0]
				folded.id, folded.chunks = 100*id+merges, make([]uint64, size)
				m.runs = append([]runMeta{folded}, m.runs[len(pick.inputs):]...)
			}
		}
		return written
	}

	// Compare what each wrote for the same flushes.
	plain, folded := run(false), run(true)
	t.Logf("%d chunks flushed: merges wrote %d without folding, %d with", flushChunks*flushes, plain, folded)
	if folded*2 > plain {
		t.Fatalf("folding wrote %d chunks against %d without, want at most half", folded, plain)
	}
}

// TestFoldLevel0 overwrites and deletes keys over a level 1 larger than level 0,
// so the merger folds level 0 instead of merging it down. The file holds what the
// model does after the folds, after a reopen without folding, and once the runs
// they made have merged down.
func TestFoldLevel0(t *testing.T) {
	// Load every key without folding, which leaves nearly all of them in level 1.
	const keys = 60000
	path := filepath.Join(t.TempDir(), "fold.s4wave")
	opts := Options{CacheBytes: 256 << 10, memtable: 256 << 10}
	db := openTest(t, path, opts)
	r := rand.New(rand.NewPCG(7, 8))
	m := make(model)
	commit := func(n int, next func(i int) int) {
		t.Helper()
		tx, err := db.NewTransaction(t.Context(), true)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Discard()
		for i := range n {
			key := binary.BigEndian.AppendUint32(nil, uint32(next(i))) // #nosec G115 -- below keys.
			if r.IntN(4) == 0 {
				err = tx.Delete(t.Context(), key)
				delete(m, string(key))
			} else {
				val := make([]byte, 400)
				binary.BigEndian.PutUint64(val, r.Uint64())
				err = tx.Set(t.Context(), key, val)
				m[string(key)] = val
			}
			if err != nil {
				t.Fatal(err)
			}
		}
		if err := tx.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	for start := 0; start < keys; start += 1000 {
		commit(1000, func(i int) int { return start + i })
	}
	waitSettled(t, db)
	reopen := func(fold bool) {
		t.Helper()
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
		opts.FoldLevel0 = fold
		db = openTest(t, path, opts)
		if got := contents(t, db); !maps.EqualFunc(got, m, bytes.Equal) {
			t.Fatalf("fold %v: reopened contents differ: %d keys, want %d", fold, len(got), len(m))
		}
	}

	// change commits random keys, settling after each commit, until done holds
	// for the folded runs of level 0. A flush there holds at most two commits,
	// so a run of three is a fold's.
	const batch = 900
	change := func(what string, done func(folded []uint64) bool) {
		t.Helper()
		for range 60 {
			commit(batch, func(int) int { return r.IntN(keys) })
			waitSettled(t, db)
			var folded []uint64
			for _, run := range db.cur.Load().m.level(0) {
				if run.count >= 3*batch {
					folded = append(folded, run.id)
				}
			}
			if done(folded) {
				return
			}
		}
		t.Fatalf("no %s in 60 commits: levels %v", what, db.cur.Load().runLevels())
	}

	// Fold until one fold replaces the output of another.
	reopen(true)
	defer func() { _ = db.Close() }()
	var first []uint64
	change("fold", func(folded []uint64) bool {
		first = folded
		return len(folded) != 0
	})
	m.check(t, db)
	change("second fold", func(folded []uint64) bool {
		return len(folded) != 0 && !slices.Contains(folded, first[0])
	})
	m.check(t, db)

	// Without folding, the next merge takes the folded runs down.
	reopen(false)
	change("merge into level 1", func(folded []uint64) bool { return len(folded) == 0 })
	m.check(t, db)
}

// TestPickTopRunFolds checks that moving a small level 0 off the end of the
// file folds it below the end instead of rewriting level 1.
func TestPickTopRunFolds(t *testing.T) {
	// Put the newest of five small runs in the last chunk, over a large level 1
	// and free chunks.
	m := newManifest()
	m.runs = []runMeta{{id: 1, level: 1, smallest: []byte("a"), largest: []byte("z")}}
	c := uint64(firstChunk)
	for range 200 {
		m.table.set(c, chunkEntry{kind: chunkRun, owner: 1})
		m.runs[0].chunks = append(m.runs[0].chunks, c)
		c++
	}
	for range 300 {
		m.table.set(c, chunkEntry{kind: chunkFree})
		c++
	}
	for i := range uint64(5) {
		id := 16 * (i + 1)
		m.table.set(c, chunkEntry{kind: chunkRun, owner: id})
		m.runs = append([]runMeta{{id: id, chunks: []uint64{c}, smallest: []byte("a"), largest: []byte("z")}}, m.runs...)
		c++
	}

	// Folding takes all of level 0 and nothing else. Without it, level 1 joins.
	for _, tc := range []struct {
		fold   bool
		level  uint8
		inputs int
	}{{true, 0, 5}, {false, 1, 6}} {
		pick, ok := pickMerge(m, tc.fold)
		if !ok || pick.topChunk != c-1 || pick.level != tc.level || len(pick.inputs) != tc.inputs || pick.bottom != !tc.fold {
			t.Errorf("fold %v: picked %d runs into level %d above chunk %d, bottom %v, ok %v", tc.fold, len(pick.inputs), pick.level, pick.topChunk, pick.bottom, ok)
		}
	}
}

// TestPickTopRunFoldsSubsetOfLevel0 verifies that tail evacuation with folding
// uses pickFold's doubling bound instead of rewriting a large older level 0 run
// when a small newest flush lands at the tail chunk.
func TestPickTopRunFoldsSubsetOfLevel0(t *testing.T) {
	m := &manifest{table: newChunkTable()}
	c := uint64(firstChunk)

	// One large L1 run so foldsLevel0 returns true.
	l1 := runMeta{id: 1, level: 1, smallest: []byte("a"), largest: []byte("z")}
	for range 200 {
		m.table.set(c, chunkEntry{kind: chunkRun, owner: 1})
		l1.chunks = append(l1.chunks, c)
		c++
	}

	// One large folded L0 run (20 chunks).
	oldL0 := runMeta{id: 16, level: 0, smallest: []byte("a"), largest: []byte("z")}
	for range 20 {
		m.table.set(c, chunkEntry{kind: chunkRun, owner: 16})
		oldL0.chunks = append(oldL0.chunks, c)
		c++
	}

	// Free space strictly below the tail chunk.
	for range 100 {
		m.table.set(c, chunkEntry{kind: chunkFree})
		c++
	}

	// One small 1-chunk newest L0 flush at the tail chunk.
	newL0 := runMeta{id: 32, level: 0, chunks: []uint64{c}, smallest: []byte("a"), largest: []byte("z")}
	m.table.set(c, chunkEntry{kind: chunkRun, owner: 32})
	c++

	m.runs = []runMeta{newL0, oldL0, l1}
	pick, ok := pickMerge(m, true)
	if !ok {
		t.Fatal("expected tail-evacuation merge")
	}
	if pick.level != 0 || pick.topChunk != c-1 {
		t.Fatalf("picked level %d topChunk %d, want level 0 topChunk %d", pick.level, pick.topChunk, c-1)
	}
	if len(pick.inputs) != 1 || pick.inputs[0].id != newL0.id {
		t.Fatalf("picked %d inputs (%v), want only newest L0 run %d", len(pick.inputs), pick.inputs, newL0.id)
	}
}
