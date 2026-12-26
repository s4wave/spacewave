package block

import (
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
