package world

import (
	"context"
	"fmt"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/bucket"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
)

// ErrStageRetired is returned for a write through a stage whose storage no
// longer takes writes under the transform the stage opened with, such as after
// the World moved to a new block key. The caller opens a new stage and builds
// again. It is a supersession.
var ErrStageRetired = fmt.Errorf("world stage retired: %w", ErrSuperseded)

// NewCheckedStage returns stage with check called before it builds a cursor and
// before every write through one, however long before the cursor was built and
// whichever bucket it followed a ref into. Nothing check refuses is written.
// Open cursors still read, and the owner still releases roots and the stage.
func NewCheckedStage(stage WorldStage, check func(context.Context) error) WorldStage {
	return &checkedStage{WorldStage: stage, check: check}
}

// StageRetired reports whether stage takes no more writes because its engine or
// its transform was replaced, so an owner that keeps one stage for many builds
// opens another before the next build. Cost: one storage cursor and no block.
func StageRetired(ctx context.Context, stage WorldStage) (bool, error) {
	cursor, err := stage.BuildStorageCursor(ctx)
	if err == nil {
		cursor.Release()
		return false, nil
	}
	if IsSuperseded(err) {
		return true, nil
	}
	return false, err
}

// checkedStage is the stage NewCheckedStage returns.
type checkedStage struct {
	// WorldStage is the checked stage.
	WorldStage
	// check returns why the stage may not write now, or nil.
	check func(context.Context) error
}

// BuildStorageCursor builds a checked cursor on the stage.
func (s *checkedStage) BuildStorageCursor(ctx context.Context) (*bucket_lookup.Cursor, error) {
	// Refuse a retired stage before it hands out storage.
	if err := s.check(ctx); err != nil {
		return nil, err
	}

	// Build the cursor and check its writes.
	cursor, err := s.WorldStage.BuildStorageCursor(ctx)
	if err != nil {
		return nil, err
	}
	if err := s.checkCursor(ctx, cursor); err != nil {
		cursor.Release()
		return nil, err
	}
	return cursor, nil
}

// AccessWorldState calls cb with a checked cursor on the stage.
func (s *checkedStage) AccessWorldState(ctx context.Context, ref *bucket.ObjectRef, cb func(*bucket_lookup.Cursor) error) error {
	if err := s.check(ctx); err != nil {
		return err
	}
	return s.WorldStage.AccessWorldState(ctx, ref, func(cursor *bucket_lookup.Cursor) error {
		if err := s.checkCursor(ctx, cursor); err != nil {
			return err
		}
		return cb(cursor)
	})
}

// checkCursor checks every write of cursor in each bucket it reaches.
func (s *checkedStage) checkCursor(ctx context.Context, cursor *bucket_lookup.Cursor) error {
	return cursor.WrapTransactionStore(ctx, func(_ context.Context, store block.StoreOps) (block.StoreOps, error) {
		return &guardedStore{store: store, check: s.check, puts: true}, nil
	})
}

// _ is a type assertion
var _ WorldStage = (*checkedStage)(nil)
