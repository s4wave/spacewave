package core_timelinerunner

import (
	"context"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
	s4wave_timeline_runner "github.com/s4wave/spacewave/sdk/timeline/runner"
)

// WorldCheckpointStore persists one timeline-runner node's RunCheckpoint as a
// typed protobuf block inside the controlling Space's World engine.
type WorldCheckpointStore struct {
	// engine is the World engine storing the checkpoint object.
	engine world.Engine
	// objectKey is the deterministic World key holding this runner's checkpoint.
	objectKey string
}

// NewWorldCheckpointStore constructs a World-backed CheckpointStore at objectKey.
func NewWorldCheckpointStore(engine world.Engine, objectKey string) *WorldCheckpointStore {
	return &WorldCheckpointStore{
		engine:    engine,
		objectKey: objectKey,
	}
}

// LoadCheckpoint reads the persisted RunCheckpoint from the World engine,
// returning nil without error when no checkpoint object exists yet.
func (s *WorldCheckpointStore) LoadCheckpoint(ctx context.Context) (*s4wave_timeline_runner.RunCheckpoint, error) {
	// Read the checkpoint object in one read-only World transaction.
	var cp *s4wave_timeline_runner.RunCheckpoint
	err := world.ExecTransaction(ctx, s.engine, false, func(ctx context.Context, ws world.WorldState) error {
		found, err := ws.HasObject(ctx, s.objectKey)
		if err != nil || !found {
			return err
		}
		_, _, err = world.AccessWorldObject(ctx, ws, s.objectKey, false, func(bcs *block.Cursor) error {
			decoded, err := block.UnmarshalBlock[s4wave_timeline_runner.RunCheckpoint](ctx, bcs)
			if err != nil {
				return err
			}
			cp = decoded
			return nil
		})
		return err
	})
	if err != nil {
		return nil, err
	}
	return cp, nil
}

// SaveCheckpoint writes cp into the World engine only when it differs from the
// stored checkpoint block.
func (s *WorldCheckpointStore) SaveCheckpoint(ctx context.Context, cp *s4wave_timeline_runner.RunCheckpoint) error {
	if cp == nil {
		return nil
	}
	return world.ExecTransaction(ctx, s.engine, true, func(ctx context.Context, ws world.WorldState) error {
		_, _, err := world.AccessWorldObject(ctx, ws, s.objectKey, true, func(bcs *block.Cursor) error {
			existing, err := block.UnmarshalBlock[s4wave_timeline_runner.RunCheckpoint](ctx, bcs)
			if err == nil && existing != nil && existing.EqualVT(cp) {
				return nil
			}
			bcs.SetBlock(cp.CloneVT(), true)
			return nil
		})
		return err
	})
}

// _ is a type assertion.
var _ s4wave_timeline_runner.CheckpointStore = (*WorldCheckpointStore)(nil)
