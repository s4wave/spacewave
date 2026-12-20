package refwalk

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"testing"
	"unsafe"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/net/hash"
)

func TestMemVisitedCompactExactness(t *testing.T) {
	// Verify visitedSlot stays compact at 34 bytes with no padding.
	if sz := unsafe.Sizeof(visitedSlot{}); sz != 34 {
		t.Fatalf("visitedSlot size = %d, want 34", sz)
	}

	// Populate across growth boundaries (> 65536 slots) and two hash types.
	ctx := context.Background()
	m := NewMemVisited()
	const count = 80000
	refs := make([]*block.BlockRef, count)
	for i := range count {
		var buf [8]byte
		binary.LittleEndian.PutUint64(buf[:], uint64(i))
		sum := sha256.Sum256(buf[:])
		ht := hash.HashType_HashType_SHA256
		if i%5 == 0 {
			ht = hash.HashType_HashType_BLAKE3
		}
		refs[i] = &block.BlockRef{Hash: hash.NewHash(ht, sum[:])}
		if err := m.Finish(ctx, VisitKey{Ref: refs[i]}); err != nil {
			t.Fatalf("Finish scan %d: %v", i, err)
		}
		if i%2 == 0 {
			if err := m.Finish(ctx, VisitKey{Ref: refs[i], Type: "typeA"}); err != nil {
				t.Fatalf("Finish typed %d: %v", i, err)
			}
		}
	}

	// Check every inserted key and ScannedOnly count.
	if got := m.ScannedOnly(); got != count/2 {
		t.Fatalf("ScannedOnly = %d, want %d", got, count/2)
	}
	for i, ref := range refs {
		typed, scanned := m.Seen(ref)
		if !scanned || typed != (i%2 == 0) {
			t.Fatalf("Seen(%d) = (typed=%v, scanned=%v), want (typed=%v, scanned=true)", i, typed, scanned, i%2 == 0)
		}
	}

	// Verify > 16 type names overflow cleanly into the wide map and update ScannedOnly.
	overflowRef := refs[1] // currently scanned-only
	for i := range 20 {
		if err := m.Finish(ctx, VisitKey{Ref: overflowRef, Type: fmt.Sprintf("extraType%02d", i)}); err != nil {
			t.Fatalf("Finish extraType%02d: %v", i, err)
		}
	}
	typed, scanned := m.Seen(overflowRef)
	if !typed || !scanned {
		t.Fatalf("overflowRef Seen = (typed=%v, scanned=%v), want (true, true)", typed, scanned)
	}
	if got := m.ScannedOnly(); got != count/2-1 {
		t.Fatalf("ScannedOnly after wide typed finish = %d, want %d", got, count/2-1)
	}

	// Verify Finished batch reports true for recorded types and false for unseen ones.
	got, err := m.Finished(ctx, []VisitKey{
		{Ref: overflowRef, Type: "extraType19"},
		{Ref: overflowRef, Type: "unseenType"},
		{Ref: refs[3], Type: ""},
		{Ref: refs[3], Type: "typeA"},
	})
	if err != nil {
		t.Fatalf("Finished: %v", err)
	}
	want := []bool{true, false, true, false}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("Finished[%d] = %v, want %v", i, got[i], want[i])
		}
	}
}
