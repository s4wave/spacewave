package block

import (
	"strconv"
	"testing"

	"github.com/s4wave/spacewave/net/hash"
)

// TestPendingStoreForgetAcrossWalks runs a deferred forget whose slices
// straddle a second walk: the walk starts before the first slice and ends
// before the second, and its own deferred forget runs last. The landed tree
// P over X sits with P last in the first slice and X first in the second, so
// a slice that checked X once the walk ended would find P still referencing
// it, and nothing would revisit X once P left. Both must leave memory.
func TestPendingStoreForgetAcrossWalks(t *testing.T) {
	ps := NewPendingStore(newCountStore(hash.HashType_HashType_SHA256), 1<<20)

	// Keep dropSlice-1 fillers, X, and P over X.
	entry := func(name string, refs ...*BlockRef) *PutBatchEntry {
		t.Helper()
		data := []byte("forget across walks " + name)
		ref, err := BuildBlockRef(data, nil)
		if err != nil {
			t.Fatal(err)
		}
		return &PutBatchEntry{Ref: ref, Data: data, Refs: refs, RefsKnown: true}
	}
	entries := make([]*PutBatchEntry, 0, dropSlice+1)
	for i := range dropSlice - 1 {
		entries = append(entries, entry("F"+strconv.Itoa(i)))
	}
	x := entry("X")
	p := entry("P", x.Ref)
	entries = append(entries, x, p)
	if _, err := ps.PutBlockBatch(t.Context(), entries); err != nil {
		t.Fatal(err)
	}

	// A landing stored them all and deferred them parents first while a walk
	// ran: the fillers and P fill the first slice, X starts the second.
	keys := make([]pendingKey, 0, len(entries))
	for _, e := range entries[:dropSlice-1] {
		keys = append(keys, pendingKeyOf(e.Ref))
	}
	keys = append(keys, pendingKeyOf(p.Ref), pendingKeyOf(x.Ref))
	ps.mtx.Lock()
	for _, key := range keys {
		ps.stored[key] = struct{}{}
	}

	// The first walk ended with keys deferred. A second walk starts before
	// the first slice and ends before the second.
	ps.walking++
	rest := ps.forgetSliceLocked(keys)
	deferred := ps.endWalkLocked()
	for len(rest) != 0 {
		rest = ps.forgetSliceLocked(rest)
	}
	ps.mtx.Unlock()

	// The second walk's deferred forget runs last.
	ps.forgetDeferred(deferred)
	if n := ps.KeptBytes(); n != 0 {
		t.Fatalf("forget across walks kept %d bytes, want 0", n)
	}
	if ps.lookup(x.Ref) != nil {
		t.Fatal("the landed child X stayed kept after its parent left")
	}
}
