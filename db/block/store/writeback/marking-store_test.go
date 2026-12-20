package block_store_writeback

import (
	"context"
	"slices"
	"testing"

	"github.com/s4wave/spacewave/db/block"
)

// countingBatchStore counts the batch writes and existence probes that reach
// the store below a MarkingStore.
type countingBatchStore struct {
	block.StoreOps
	puts, probes int
}

// PutBlockBatch counts the batch and forwards it.
func (s *countingBatchStore) PutBlockBatch(ctx context.Context, entries []*block.PutBatchEntry) ([]bool, error) {
	s.puts++
	return s.StoreOps.PutBlockBatch(ctx, entries)
}

// GetBlockExistsBatch counts the probe and forwards it.
func (s *countingBatchStore) GetBlockExistsBatch(ctx context.Context, refs []*block.BlockRef) ([]bool, error) {
	s.probes++
	return s.StoreOps.GetBlockExistsBatch(ctx, refs)
}

// TestMarkingStoreBatchMarksEveryBlock checks that a batch reaches the store
// below as one write without an existence probe, and that every block is
// marked in order, including one already stored, so repeating a batch whose
// marking failed repairs its markers.
func TestMarkingStoreBatchMarksEveryBlock(t *testing.T) {
	ctx := context.Background()
	inner := &countingBatchStore{StoreOps: newUntrackedBlockStore()}
	var marked []string
	store := NewMarkingStore(inner, func(_ context.Context, marks []Mark) error {
		for _, mark := range marks {
			marked = append(marked, mark.Hash.MarshalString())
		}
		return nil
	})

	// Store one block below the marking store, then batch it with a new one.
	existing, _, err := inner.PutBlock(ctx, []byte("existing"), nil)
	if err != nil {
		t.Fatalf("seed existing block: %v", err)
	}
	fresh, err := block.BuildBlockRef([]byte("fresh"), nil)
	if err != nil {
		t.Fatalf("BuildBlockRef: %v", err)
	}
	if _, err := store.PutBlockBatch(ctx, []*block.PutBatchEntry{
		{Ref: existing, Data: []byte("existing")},
		{Ref: fresh, Data: []byte("fresh")},
	}); err != nil {
		t.Fatalf("PutBlockBatch: %v", err)
	}
	if inner.puts != 1 || inner.probes != 0 {
		t.Fatalf("batch made %d writes and %d probes, want 1 and 0", inner.puts, inner.probes)
	}
	want := []string{existing.GetHash().MarshalString(), fresh.GetHash().MarshalString()}
	if !slices.Equal(marked, want) {
		t.Fatalf("marked %v, want %v", marked, want)
	}

	// An explicit probe still reaches the store below.
	if _, err := store.GetBlockExistsBatch(ctx, []*block.BlockRef{fresh}); err != nil {
		t.Fatalf("GetBlockExistsBatch: %v", err)
	}
	if inner.probes != 1 {
		t.Fatalf("explicit probe reached the store %d times, want 1", inner.probes)
	}
}
