package world_test

import (
	"context"
	"testing"

	"github.com/aperturerobotics/starpc/srpc"
	"github.com/s4wave/spacewave/db/block"
	block_mock "github.com/s4wave/spacewave/db/block/mock"
	"github.com/s4wave/spacewave/db/world"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
)

// retiringEngine refuses the first staged build with the error SRPC delivers.
type retiringEngine struct {
	world.Engine
	// opens counts stages acquired for the update.
	opens int
}

// StageWorldState retires only the first stage, before it builds a cursor.
func (e *retiringEngine) StageWorldState(ctx context.Context) (world.WorldStage, error) {
	stage, err := e.Engine.StageWorldState(ctx)
	if err != nil {
		return nil, err
	}
	e.opens++
	if e.opens == 1 {
		return world.NewCheckedStage(stage, func(context.Context) error {
			return srpc.NewRemoteError("retired", srpc.ErrorCodesOf(world.ErrStageRetired)...)
		}), nil
	}
	return stage, nil
}

// TestRemoteStageRetry publishes the update through a fresh stage after SRPC
// reports only the supersession code of a retired stage.
func TestRemoteStageRetry(t *testing.T) {
	// Seed an object before the engine starts retiring stages.
	ctx := t.Context()
	tb, err := world_testbed.Default(ctx, world_testbed.WithWorldVerbose(false))
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Release()
	obj, _, err := world.CreateWorldObject(ctx, tb.WorldState, "example/retry", func(c *block.Cursor) error { c.SetBlock(block_mock.NewExample("old"), true); return nil })
	world.ReleaseObjectState(obj)
	if err != nil {
		t.Fatal(err)
	}

	// The engine must reopen rather than returning the wire error.
	engine := &retiringEngine{Engine: tb.Engine}
	ws := world.NewEngineWorldState(engine, true)
	_, _, err = world.AccessWorldObject(ctx, ws, "example/retry", true, func(c *block.Cursor) error { c.SetBlock(block_mock.NewExample("new"), true); return nil })
	if err != nil || engine.opens != 2 {
		t.Fatalf("opened %d stages, want two: %v", engine.opens, err)
	}
	got, err := world.LookupObjectBody[block_mock.Example](ctx, ws, "example/retry")
	if err != nil || got.GetMsg() != "new" {
		t.Fatalf("read %q after retry: %v", got.GetMsg(), err)
	}
}
