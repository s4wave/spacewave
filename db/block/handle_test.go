package block

import (
	"math"
	"testing"
)

func TestRefHandleTableDenseAndSparse(t *testing.T) {
	// Exercise dense get, set, overwrite, and delete bookkeeping.
	var tbl refHandleTable
	r0 := &refHandle{id: 0}
	r2 := &refHandle{id: 2}
	rSparse := &refHandle{id: denseRefCap + 5}

	tbl.set(0, r0)
	tbl.set(2, r2)
	tbl.set(denseRefCap+5, rSparse)
	if tbl.len() != 3 {
		t.Fatalf("len = %d, want 3", tbl.len())
	}
	if tbl.get(0) != r0 || tbl.get(1) != nil || tbl.get(2) != r2 || tbl.get(denseRefCap+5) != rSparse {
		t.Fatalf("unexpected get results")
	}

	// Overwriting an existing ID keeps the entry count unchanged.
	r0b := &refHandle{id: 0}
	tbl.set(0, r0b)
	if tbl.len() != 3 || tbl.get(0) != r0b {
		t.Fatalf("overwrite broke count or value: len=%d", tbl.len())
	}

	// Deleting present and absent IDs updates count accurately.
	tbl.delete(1)
	tbl.delete(2)
	tbl.delete(denseRefCap + 5)
	if tbl.len() != 1 || tbl.get(2) != nil || tbl.get(denseRefCap+5) != nil {
		t.Fatalf("delete broke state: len=%d", tbl.len())
	}

	// Clearing resets both dense and sparse storage.
	tbl.clear()
	if tbl.len() != 0 || tbl.get(0) != nil {
		t.Fatalf("clear left entries: len=%d", tbl.len())
	}
}

func TestRefHandleTableMove(t *testing.T) {
	// Build a dense table and shift an entry backward (to < from).
	var tbl refHandleTable
	h := make([]*refHandle, 5)
	for i := range h {
		h[i] = &refHandle{id: uint32(i)} //nolint:gosec
		tbl.set(uint32(i), h[i])         //nolint:gosec
	}

	tbl.move(4, 1)
	wantBack := []*refHandle{h[0], h[4], h[1], h[2], h[3]}
	for i, want := range wantBack {
		got := tbl.get(uint32(i)) //nolint:gosec
		if got != want || got.id != uint32(i) {
			t.Fatalf("after backward move, slot %d = %v (id=%d), want %v", i, got, got.id, want)
		}
	}

	// Shift an entry forward (from < to).
	tbl.move(1, 4)
	for i, want := range h {
		got := tbl.get(uint32(i)) //nolint:gosec
		if got != want || got.id != uint32(i) {
			t.Fatalf("after forward move, slot %d = %v (id=%d), want %v", i, got, got.id, want)
		}
	}

	// Shift across the denseRefCap boundary between dense and sparse storage.
	var boundary refHandleTable
	lo := uint32(denseRefCap - 2)
	mid := uint32(denseRefCap - 1)
	hi := uint32(denseRefCap)
	rLo := &refHandle{id: lo}
	rMid := &refHandle{id: mid}
	rHi := &refHandle{id: hi}
	boundary.set(lo, rLo)
	boundary.set(mid, rMid)
	boundary.set(hi, rHi)

	boundary.move(hi, lo)
	if boundary.len() != 3 || boundary.get(lo) != rHi || rHi.id != lo || boundary.get(mid) != rLo || rLo.id != mid || boundary.get(hi) != rMid || rMid.id != hi {
		t.Fatalf("cross-boundary move backward failed: len=%d", boundary.len())
	}

	boundary.move(lo, hi)
	if boundary.len() != 3 || boundary.get(lo) != rLo || rLo.id != lo || boundary.get(mid) != rMid || rMid.id != mid || boundary.get(hi) != rHi || rHi.id != hi {
		t.Fatalf("cross-boundary move forward failed: len=%d", boundary.len())
	}
}

// TestSharedHandleReparenting preserves unrelated incoming references when a
// source switches between shared targets.
func TestSharedHandleReparenting(t *testing.T) {
	// Give one target many parents with small outgoing reference sets.
	_, root := NewTransaction(nil, nil, nil, nil)
	target := root.FollowRef(1, nil)
	parents := make([]*Cursor, 16)
	for i := range parents {
		parents[i] = root.FollowRef(uint32(i+2), nil)
		parents[i].SetRef(1, target)
	}
	if got := len(target.Parents()); got != len(parents)+1 {
		t.Fatalf("shared target has %d parents, want %d", got, len(parents)+1)
	}

	// Move one source while retaining the other incoming relationships.
	other := root.FollowRef(100, nil)
	parents[0].SetRef(1, other)
	if got := len(target.Parents()); got != len(parents) {
		t.Fatalf("old target has %d parents after reparenting, want %d", got, len(parents))
	}
	if got := len(other.Parents()); got != 2 {
		t.Fatalf("new target has %d parents, want 2", got)
	}
	for _, parent := range target.Parents() {
		if parent.pos == parents[0].pos {
			t.Fatal("old target retained the moved parent")
		}
	}

	// Repeating the assignment must not duplicate the incoming edge.
	parents[0].SetRef(1, other)
	if got := len(other.Parents()); got != 2 {
		t.Fatalf("repeated assignment left %d parents, want 2", got)
	}
}

// TestRefHandleTableSparseHighID ensures a single high field ID stays in the
// sparse map instead of allocating a 65536-slot dense slice.
func TestRefHandleTableSparseHighID(t *testing.T) {
	var tbl refHandleTable
	rh := &refHandle{id: 65535}
	tbl.set(65535, rh)
	if len(tbl.dense) != 0 || cap(tbl.dense) != 0 {
		t.Fatalf("dense slice grew for single high ID: len=%d cap=%d", len(tbl.dense), cap(tbl.dense))
	}
	if got := tbl.get(65535); got != rh {
		t.Fatalf("get(65535) = %v, want %v", got, rh)
	}
	if tbl.count != 1 {
		t.Fatalf("count = %d, want 1", tbl.count)
	}

	// Visiting must yield only the single sparse entry.
	seen := 0
	tbl.forEach(func(id uint32, got *refHandle) bool {
		if id != 65535 || got != rh {
			t.Fatalf("forEach yielded (%d, %v), want (65535, %v)", id, got, rh)
		}
		seen++
		return true
	})
	if seen != 1 {
		t.Fatalf("forEach visited %d entries, want 1", seen)
	}

	// Deleting clears the sparse entry cleanly.
	tbl.delete(65535)
	if tbl.count != 0 || tbl.get(65535) != nil {
		t.Fatalf("after delete: count=%d get=%v", tbl.count, tbl.get(65535))
	}
}

// TestRefHandleTableHighUint32 verifies unsigned bounds checks for IDs >= 1<<31
// so 32-bit builds cannot convert them to negative slice indices.
func TestRefHandleTableHighUint32(t *testing.T) {
	var tbl refHandleTable
	h1 := &refHandle{id: 1 << 31}
	h2 := &refHandle{id: math.MaxUint32}
	tbl.set(1<<31, h1)
	tbl.set(math.MaxUint32, h2)

	if len(tbl.dense) != 0 {
		t.Fatalf("dense grew for high uint32 IDs: len=%d", len(tbl.dense))
	}
	if got := tbl.get(1 << 31); got != h1 {
		t.Fatalf("get(1<<31) = %v, want %v", got, h1)
	}
	if got := tbl.get(math.MaxUint32); got != h2 {
		t.Fatalf("get(MaxUint32) = %v, want %v", got, h2)
	}
	if tbl.count != 2 {
		t.Fatalf("count = %d, want 2", tbl.count)
	}

	tbl.delete(1 << 31)
	tbl.delete(math.MaxUint32)
	if tbl.count != 0 || tbl.get(1<<31) != nil || tbl.get(math.MaxUint32) != nil {
		t.Fatalf("after delete: count=%d", tbl.count)
	}
}

// TestRefHandleTableSparseToDenseMigration ensures growing dense over an
// existing sparse ID migrates it cleanly without duplicating count or entries.
func TestRefHandleTableSparseToDenseMigration(t *testing.T) {
	var tbl refHandleTable
	target := &refHandle{id: 40}
	far := &refHandle{id: 50000}
	tbl.set(40, target)
	tbl.set(50000, far)
	if _, ok := tbl.sparse[40]; !ok {
		t.Fatal("expected id 40 to start in sparse map")
	}

	// Fill 0..39 so dense grows past 40 and migrates id 40 into dense.
	for i := uint32(0); i < 40; i++ {
		tbl.set(i, &refHandle{id: i})
	}
	tbl.set(41, &refHandle{id: 41})

	if _, ok := tbl.sparse[40]; ok {
		t.Fatal("id 40 remained in sparse map after dense grew past it")
	}
	if got := tbl.get(40); got != target {
		t.Fatalf("get(40) = %v, want %v", got, target)
	}
	if got := tbl.get(50000); got != far {
		t.Fatalf("get(50000) = %v, want %v", got, far)
	}
	if tbl.count != 43 {
		t.Fatalf("count = %d, want 43", tbl.count)
	}
}
