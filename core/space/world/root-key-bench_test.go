package space_world

import (
	"encoding/binary"
	"strconv"
	"testing"

	"github.com/s4wave/spacewave/db/block"
)

// newBenchRefs returns n distinct block references.
func newBenchRefs(tb testing.TB, n int) []*block.BlockRef {
	tb.Helper()
	refs := make([]*block.BlockRef, n)
	for i := range refs {
		ref, err := block.BuildBlockRef(binary.BigEndian.AppendUint64(nil, uint64(i)), nil)
		if err != nil {
			tb.Fatal(err)
		}
		refs[i] = ref
	}
	return refs
}

// BenchmarkRootSetAdd records an admitted World in a history that holds many,
// which addRoot does under rootMtx on each admission.
func BenchmarkRootSetAdd(b *testing.B) {
	for _, roots := range []int{16, 256, 4096} {
		b.Run("roots="+strconv.Itoa(roots), func(b *testing.B) {
			// Replace the set with itself plus one root, then stamp the root.
			refs := newBenchRefs(b, roots+1)
			h := &rootSet{name: RootPending}
			h.set(refs[:roots], 1)
			b.ReportAllocs()
			for b.Loop() {
				h.set(refs, 1)
				h.touch(refs[roots])
			}
		})
	}
}

// BenchmarkCollapseRootMoves merges the queued moves of a write burst.
func BenchmarkCollapseRootMoves(b *testing.B) {
	for _, moves := range []int{16, 256} {
		b.Run("moves="+strconv.Itoa(moves), func(b *testing.B) {
			// Chain the moves on one name, each storing a block that
			// references the one before it.
			refs := newBenchRefs(b, moves+1)
			queued := make([]*queuedRootMove, moves)
			for i := range queued {
				queued[i] = &queuedRootMove{
					entries: []*block.PutBatchEntry{{Ref: refs[i+1], Refs: []*block.BlockRef{refs[i]}}},
					roots:   []block.NamedRoot{{Name: RootPending, Previous: refs[i], Ref: refs[i+1]}},
				}
			}
			b.ReportAllocs()
			for b.Loop() {
				if _, _, err := collapseRootMoves(queued); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// BenchmarkNewOpHold keys the payloads of one operation.
func BenchmarkNewOpHold(b *testing.B) {
	refs := newBenchRefs(b, 64)
	b.ReportAllocs()
	for b.Loop() {
		_ = newOpHold(refs, nil)
	}
}
