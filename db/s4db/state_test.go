package s4db

import (
	"slices"
	"testing"
)

// TestFlushKeepsReplayChunks replays a log whose flush records follow links,
// and checks that a flush leaves the chunks its superblock replays from as
// log chunks and makes only the chunks before its replay point pending.
func TestFlushKeepsReplayChunks(t *testing.T) {
	// Start from an empty file's superblock: the log in chunk 2.
	m := newManifest()
	m.table.set(1, chunkEntry{kind: chunkManifest, owner: 1})
	m.table.set(2, chunkEntry{kind: chunkLog})
	sb := superblock{logPos: chunkStart(2), logEnd: chunkStart(3), memPos: chunkStart(2), memEnd: chunkStart(3)}
	st := newState(sb, m, 1<<20)
	apply := func(r *record) {
		r.size = 100
		st.apply(r, 1<<20)
	}

	// A commit, a link into chunk 3, a commit there, then a flush through
	// the first commit: chunk 2 holds the records the flush replays.
	apply(&record{seq: 1, kind: kindCommit})
	replay := st.point()
	apply(&record{seq: 2, kind: kindLink, next: 3, span: 1})
	apply(&record{seq: 3, kind: kindCommit})
	apply(&record{seq: 4, kind: kindFlush, through: 1, replay: replay, runs: []runMeta{{id: 16, chunks: []uint64{10}}}, mchunks: []uint64{11}})
	if k := st.m.table.get(2).kind; k != chunkLog {
		t.Fatalf("chunk 2 is kind %d after the flush, want log", k)
	}
	if !slices.Equal(st.logChunks, []uint64{2, 3}) {
		t.Fatalf("log chunks %v, want [2 3]", st.logChunks)
	}
	if got := st.superblock(); got.through != 1 || got.memPos != replay.pos {
		t.Fatalf("superblock through %d memPos %d, want 1 and %d", got.through, got.memPos, replay.pos)
	}

	// A link into chunk 4 and a flush through the commit in chunk 3, applied
	// to a copy of the published state: chunk 2 is pending from the flush,
	// chunks 3 and 4 stay, and the published state still reads chunk 2 as log.
	published := st
	st = st.derive()
	replay = st.point()
	apply(&record{seq: 5, kind: kindLink, next: 4, span: 1})
	apply(&record{seq: 6, kind: kindFlush, through: 3, replay: replay, runs: []runMeta{{id: 96, chunks: []uint64{12}}}, mchunks: []uint64{13}})
	if e := st.m.table.get(2); e.kind != chunkPending || e.seq != 6 {
		t.Fatalf("chunk 2 is %+v after the second flush, want pending at 6", e)
	}
	for _, c := range []uint64{3, 4} {
		if k := st.m.table.get(c).kind; k != chunkLog {
			t.Fatalf("chunk %d is kind %d, want log", c, k)
		}
	}
	if !slices.Equal(st.logChunks, []uint64{3, 4}) {
		t.Fatalf("log chunks %v, want [3 4]", st.logChunks)
	}
	if k := published.m.table.get(2).kind; k != chunkLog {
		t.Fatalf("published chunk 2 is kind %d after the copy's flush, want log", k)
	}

	// A copy truncated inside a page and grown again reads free past the
	// cut, and the table it copied keeps its entries.
	src := st.m.table.clone()
	src.set(chunkPageLen+1, chunkEntry{kind: chunkRun, owner: 7})
	cut := src.clone()
	cut.truncate(4)
	cut.set(chunkPageLen+2, chunkEntry{kind: chunkValue})
	if e, f := cut.get(4), cut.get(chunkPageLen+1); e.kind != chunkFree || f.kind != chunkFree {
		t.Fatalf("regrown chunks are %+v and %+v, want free", e, f)
	}
	if e := src.get(chunkPageLen + 1); e.kind != chunkRun || src.get(4).kind != chunkLog {
		t.Fatalf("source changed: chunk %d is %+v, chunk 4 kind %d", chunkPageLen+1, e, src.get(4).kind)
	}
}

// TestOpenListsReplayExtent opens a superblock whose replay point lies in the
// first chunk of a three-chunk log extent, and checks that a flush whose replay
// point has left the extent makes all three chunks pending.
func TestOpenListsReplayExtent(t *testing.T) {
	m := newManifest()
	m.table.mark([]uint64{2, 3, 4}, chunkEntry{kind: chunkLog})
	st := newState(superblock{memPos: chunkStart(2) + 100, memEnd: chunkStart(5)}, m, 1<<20)
	if !slices.Equal(st.logChunks, []uint64{2, 3, 4}) {
		t.Fatalf("log chunks %v, want [2 3 4]", st.logChunks)
	}

	// Continue in chunk 5 and flush from there.
	st.apply(&record{seq: 1, kind: kindLink, next: 5, span: 1, size: 100}, 1<<20)
	st.apply(&record{seq: 2, kind: kindFlush, through: 1, replay: st.point(), size: 100}, 1<<20)
	for _, c := range []uint64{2, 3, 4} {
		if e := st.m.table.get(c); e.kind != chunkPending || e.seq != 2 {
			t.Fatalf("chunk %d is %+v, want pending at 2", c, e)
		}
	}
	if !slices.Equal(st.logChunks, []uint64{5}) {
		t.Fatalf("log chunks %v, want [5]", st.logChunks)
	}
}

// TestRetireStrayLog flushes a state whose table has log chunks that the log
// does not use, and checks that the flush makes only those pending: the header,
// the replay chunk, the active extent and the standby stay. Without the option
// the stray chunks stay too.
func TestRetireStrayLog(t *testing.T) {
	for _, retire := range []bool{true, false} {
		// Use log chunks 5 and 6, standby 7 and strays 3, 9 and 10.
		m := newManifest()
		m.table.mark([]uint64{3, 5, 9, 10}, chunkEntry{kind: chunkLog})
		st := newState(superblock{memPos: chunkStart(5), memEnd: chunkStart(6)}, m, 1<<20)
		st.retireStray = retire
		replay := st.point()
		st.apply(&record{seq: 1, kind: kindLink, next: 6, span: 1, spare: 7, size: 100}, 1<<20)
		st.apply(&record{seq: 2, kind: kindFlush, through: 1, replay: replay, spare: 7, size: 100}, 1<<20)

		// Only the strays may change.
		for c, e := range st.m.table.all() {
			stray := slices.Contains([]uint64{3, 9, 10}, c)
			used := slices.Contains([]uint64{0, 5, 6, 7}, c)
			switch {
			case stray && retire && (e.kind != chunkPending || e.owner != chunkLog || e.seq != 2):
				t.Fatalf("stray chunk %d is %+v, want pending at 2", c, e)
			case (used || stray && !retire) && e.kind != chunkLog:
				t.Fatalf("retire %v: chunk %d is %+v, want log", retire, c, e)
			}
		}
		checkTally(t, st.m.table)
	}
}

// TestPick checks the merge pick. A level 0 run at the top of the file never
// moves down alone: the pick takes the whole level, which keeps the newest
// version of every key above the older ones. Level 0 competes with the lower
// levels by how far each is over its target, so a steady stream of flushes
// does not starve them.
func TestPick(t *testing.T) {
	// Two level 0 runs with enough free space below the tail to evacuate, the
	// newer on top.
	m := newManifest()
	m.runs = []runMeta{
		{id: 16, level: 0, chunks: []uint64{9}, smallest: []byte("a"), largest: []byte("z")},
		{id: 32, level: 0, chunks: []uint64{11}, smallest: []byte("a"), largest: []byte("z")},
	}
	m.table.set(9, chunkEntry{kind: chunkRun, owner: 16})
	m.table.set(11, chunkEntry{kind: chunkRun, owner: 32})
	pick, ok := pickMerge(m, false)
	if !ok || len(pick.inputs) != 2 || pick.level != 1 {
		t.Fatalf("pick %+v ok %v, want both level 0 runs into level 1", pick, ok)
	}

	// The top run at the bottom level (level 1 with no deeper runs) rewrites in
	// place at level 1 instead of growing a new level.
	m.runs[1].level = 1
	pick, ok = pickMerge(m, false)
	if !ok || len(pick.inputs) != 1 || pick.inputs[0].id != 32 || pick.level != 1 {
		t.Fatalf("pick %+v ok %v, want run 32 rewritten in place at level 1", pick, ok)
	}

	// Level 0 over its trigger yields to a level 1 further over its target,
	// and takes its turn once it is the further over.
	m = newManifest()
	for i := range 6 {
		m.runs = append(m.runs, runMeta{id: uint64(16 * (i + 1)), level: 0, smallest: []byte("a"), largest: []byte("z")}) // #nosec G115 -- a small count.
	}
	m.runs = append(m.runs, runMeta{id: 1000, level: 1, chunks: make([]uint64, 3*runTarget*levelRatio/chunkSize), smallest: []byte("a"), largest: []byte("z")})
	pick, ok = pickMerge(m, false)
	if !ok || len(pick.inputs) != 1 || pick.inputs[0].id != 1000 || pick.level != 2 {
		t.Fatalf("pick %+v ok %v, want the level 1 run into level 2", pick, ok)
	}
	for i := range 8 {
		m.runs = append([]runMeta{{id: uint64(200 + 16*i), level: 0, smallest: []byte("a"), largest: []byte("z")}}, m.runs...) // #nosec G115 -- a small count.
	}
	pick, ok = pickMerge(m, false)
	if !ok || len(pick.inputs) != 15 || pick.level != 1 {
		t.Fatalf("pick %+v ok %v, want level 0 and level 1 into level 1", pick, ok)
	}

	// Range-aware bottom: a merge into level 1 whose key range does not overlap
	// any run in deeper levels drops tombstones (bottom=true), whereas overlap
	// in level 2 or 3 keeps tombstones (bottom=false).
	m = newManifest()
	for i := range 5 {
		m.runs = append(m.runs, runMeta{id: uint64(16 * (i + 1)), level: 0, smallest: []byte("a"), largest: []byte("c")}) // #nosec G115 -- a small count.
	}
	m.runs = append(m.runs, runMeta{id: 500, level: 2, smallest: []byte("m"), largest: []byte("z")})
	pick, ok = pickMerge(m, false)
	if !ok || pick.level != 1 || !pick.bottom {
		t.Fatalf("non-overlapping deeper run: pick %+v ok %v, want bottom=true", pick, ok)
	}
	m.runs = append(m.runs, runMeta{id: 600, level: 3, smallest: []byte("b"), largest: []byte("d")})
	pick, ok = pickMerge(m, false)
	if !ok || pick.level != 1 || pick.bottom {
		t.Fatalf("overlapping level 3 run: pick %+v ok %v, want bottom=false", pick, ok)
	}

	// Deep levels (12..17) must not overflow target and spuriously trigger merges.
	m = newManifest()
	for lvl := uint8(12); lvl <= 17; lvl++ {
		m.runs = append(m.runs, runMeta{id: 700 + uint64(lvl), level: lvl, chunks: []uint64{1}, smallest: []byte("a"), largest: []byte("z")})
	}
	if pick, ok = pickMerge(m, false); ok {
		t.Fatalf("deep level target overflow picked merge %+v, want none", pick)
	}
}
