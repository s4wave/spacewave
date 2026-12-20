package block_store_fillcache

import (
	"bytes"
	"testing"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/packfile"
	"github.com/s4wave/spacewave/db/packfile/packahead"
)

// evictedValue encodes the block under ref as a packahead pack holds it.
func evictedValue(t *testing.T, src *packs, ref *block.BlockRef, read bool) packahead.EvictedValue {
	t.Helper()
	stored, err := src.GetStoredBlock(t.Context(), ref)
	if err != nil || stored == nil {
		t.Fatalf("read %v: %v", ref, err)
	}
	value, err := block.EncodeBlockObject(stored.Data, stored.Refs, stored.RefsSource.Recorded())
	if err != nil {
		t.Fatal(err)
	}
	return packahead.EvictedValue{Block: packahead.Block{Key: packfile.BlockKey(ref.GetHash()), Value: value}, Read: read}
}

// TestTakeEvicted hands the cache the values of an evicted pack: the view
// serves each at once with its bytes, and a value the cache holds is not
// appended again.
func TestTakeEvicted(t *testing.T) {
	// Fill one block by a read, then hand off it and two more.
	ctx := t.Context()
	c := openTest(t, t.TempDir(), 1<<30)
	src, refs := testBlocks(t, 3)
	fillRead(t, c, src, refs[0])
	values := []packahead.EvictedValue{
		evictedValue(t, src, refs[0], false),
		evictedValue(t, src, refs[1], true),
		evictedValue(t, src, refs[2], false),
	}
	if err := c.TakeEvicted(ctx, values); err != nil {
		t.Fatal(err)
	}

	// The view serves every block without waiting for the writer.
	for _, ref := range refs {
		got, err := c.View().GetStoredBlock(ctx, ref)
		if err != nil || got == nil {
			t.Fatalf("view missed %v: %v", ref, err)
		}
		want, _ := src.GetStoredBlock(ctx, ref)
		if !bytes.Equal(got.Data, want.Data) {
			t.Fatalf("view served the wrong bytes for %v", ref)
		}
	}

	// Only the two blocks the cache lacked were appended.
	if counts := c.Counts(); counts.Taken != 2 {
		t.Fatalf("took %d blocks, want 2", counts.Taken)
	}

	// Handing off a held value again appends nothing.
	if err := c.TakeEvicted(ctx, values[1:2]); err != nil {
		t.Fatal(err)
	}
	if counts := c.Counts(); counts.Taken != 2 {
		t.Fatalf("a held value was appended again: took %d", counts.Taken)
	}
}
