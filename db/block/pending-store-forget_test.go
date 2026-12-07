package block

import (
	"slices"
	"strconv"
	"testing"

	"github.com/s4wave/spacewave/net/hash"
)

// TestPendingStoreForgetAcrossWalks runs a sliced forget whose slices
// straddle a walk: the walk starts before the first slice and ends before
// the second, and its own deferred forget runs last. The landed tree P over
// X sits with P last in the first slice and X first in the second, so a
// slice that checked X once the walk ended would find P still referencing
// it, and nothing would revisit X once P left. Both must leave memory, for
// the forget of a landing's drop and for the deferred forget of a walk that
// ended before it.
func TestPendingStoreForgetAcrossWalks(t *testing.T) {
	for _, tc := range []struct {
		name string
		// order returns the keys the forget takes, parents first, given the
		// fillers, P and X, after marking them stored as a landing does.
		order func(ps *PendingStore, fillers []pendingKey, p, x pendingKey) []pendingKey
	}{{
		// A landing's drop marks its keys, children before parents, and
		// forgets them reversed.
		name: "landing",
		order: func(ps *PendingStore, fillers []pendingKey, p, x pendingKey) []pendingKey {
			keys := append([]pendingKey{x, p}, fillers...)
			ps.markStored(keys)
			slices.Reverse(keys)
			return keys
		},
	}, {
		// An earlier walk's end deferred the landing's keys parents first.
		name: "deferred",
		order: func(ps *PendingStore, fillers []pendingKey, p, x pendingKey) []pendingKey {
			keys := append(slices.Clone(fillers), p, x)
			ps.markStored(keys)
			return keys
		},
	}} {
		t.Run(tc.name, func(t *testing.T) {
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
			fillers := make([]pendingKey, 0, dropSlice-1)
			for i := range dropSlice - 1 {
				e := entry("F" + strconv.Itoa(i))
				entries = append(entries, e)
				fillers = append(fillers, pendingKeyOf(e.Ref))
			}
			x := entry("X")
			p := entry("P", x.Ref)
			entries = append(entries, x, p)
			if _, err := ps.PutBlockBatch(t.Context(), entries); err != nil {
				t.Fatal(err)
			}
			keys := tc.order(ps, fillers, pendingKeyOf(p.Ref), pendingKeyOf(x.Ref))

			// A walk starts before the first slice and ends before the
			// second.
			ps.mtx.Lock()
			ps.walking++
			rest := ps.forgetSliceLocked(keys)
			deferred := ps.endWalkLocked()
			for len(rest) != 0 {
				rest = ps.forgetSliceLocked(rest)
			}
			ps.mtx.Unlock()

			// The walk's deferred forget runs last.
			ps.forgetDeferred(deferred)
			if n := ps.KeptBytes(); n != 0 {
				t.Fatalf("forget across walks kept %d bytes, want 0", n)
			}
			if ps.lookup(x.Ref) != nil {
				t.Fatal("the landed child X stayed kept after its parent left")
			}
		})
	}
}
