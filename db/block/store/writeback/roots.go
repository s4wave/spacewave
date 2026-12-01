package block_store_writeback

import (
	"context"
	"slices"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/kvtx"
)

// SetRoots moves the roots on the inner store and marks the blocks it wrote,
// or, for a store that marks only cache fills, writes them unmarked: a
// publication carries no cache fill.
func (m *MarkingStore) SetRoots(ctx context.Context, entries []*block.PutBatchEntry, roots []block.NamedRoot) error {
	// Store a diverted publication unmarked.
	if m.fillsOnly {
		if err := m.StoreOps.SetRoots(ctx, entries, roots); err != nil {
			return err
		}
		m.invalidateTombstones(ctx, entries)
		return nil
	}

	// Mark in the storing transaction.
	if m.marker != nil {
		ctx, req := kvtx.WithBlockMarker(ctx, m.marker)
		if err := m.StoreOps.SetRoots(ctx, entries, roots); err != nil {
			return err
		}
		if !req.Applied() && slices.ContainsFunc(entries, isMarked) {
			return m.markEntriesUnapplied(ctx, entries)
		}
		m.invalidateTombstones(ctx, entries)
		return nil
	}

	if err := m.StoreOps.SetRoots(ctx, entries, roots); err != nil {
		return err
	}
	return m.markEntries(ctx, entries)
}

// OpenStage wraps a stage opened on the inner store, so staged writes are
// marked for upload like any other write.
func (m *MarkingStore) OpenStage(ctx context.Context) (block.StoreOps, func(), error) {
	store, release, err := block.OpenStage(ctx, m.StoreOps)
	if err != nil {
		return nil, nil, err
	}
	return &MarkingStore{ForwardRoots: block.ForwardRoots{StoreOps: store}, mark: m.mark, marker: m.marker, fillsOnly: m.fillsOnly}, release, nil
}

// _ is a type assertion
var (
	_ block.LeasedRoots = (*MarkingStore)(nil)
	_ block.RootProofs  = (*MarkingStore)(nil)
)
