package refwalk

import (
	"testing"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/net/hash"
)

// TestMemVisitedFastAndSlowKeys verifies that MemVisited tracks standard
// 32-byte block refs via the zero-allocation inline key map and falls back
// cleanly for non-32-byte and nil refs.
func TestMemVisitedFastAndSlowKeys(t *testing.T) {
	// Build a standard 32-byte ref, a 20-byte SHA1 ref, and an empty ref.
	ctx := t.Context()
	v := NewMemVisited()
	digest32 := make([]byte, 32)
	digest32[0] = 0x42
	fastRef := &block.BlockRef{Hash: &hash.Hash{HashType: hash.HashType_HashType_BLAKE3, Hash: digest32}}
	digest20 := make([]byte, 20)
	digest20[0] = 0x24
	slowRef := &block.BlockRef{Hash: &hash.Hash{HashType: hash.HashType_HashType_SHA1, Hash: digest20}}
	nilRef := (*block.BlockRef)(nil)

	// Record scanned and typed visits across fast and slow keys.
	if err := v.Finish(ctx, VisitKey{Ref: fastRef, Type: ""}); err != nil {
		t.Fatal(err)
	}
	if err := v.Finish(ctx, VisitKey{Ref: slowRef, Type: ""}); err != nil {
		t.Fatal(err)
	}
	if err := v.Finish(ctx, VisitKey{Ref: nilRef, Type: "typed"}); err != nil {
		t.Fatal(err)
	}
	if got := v.ScannedOnly(); got != 2 {
		t.Fatalf("ScannedOnly = %d, want 2", got)
	}
	if err := v.Finish(ctx, VisitKey{Ref: fastRef, Type: "typed"}); err != nil {
		t.Fatal(err)
	}
	if got := v.ScannedOnly(); got != 1 {
		t.Fatalf("ScannedOnly after typed visit = %d, want 1", got)
	}

	// Verify Finished and Seen agree across all three refs.
	done, err := v.Finished(ctx, []VisitKey{
		{Ref: fastRef, Type: "typed"},
		{Ref: slowRef, Type: ""},
		{Ref: slowRef, Type: "typed"},
		{Ref: nilRef, Type: "typed"},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []bool{true, true, false, true}
	for i := range want {
		if done[i] != want[i] {
			t.Fatalf("done[%d] = %v, want %v", i, done[i], want[i])
		}
	}
	if typed, scanned := v.Seen(fastRef); !typed || !scanned {
		t.Fatalf("fastRef Seen = (%v, %v), want (true, true)", typed, scanned)
	}

	// Verify 32-byte lookup performs zero heap allocations.
	allocs := testing.AllocsPerRun(100, func() {
		_, _ = v.Seen(fastRef)
	})
	if allocs != 0 {
		t.Fatalf("Seen(fastRef) allocs = %v, want 0", allocs)
	}
}
