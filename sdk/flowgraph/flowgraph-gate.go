package s4wave_flowgraph

import (
	"context"
	"strings"

	timestamp "github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
	s4wave_world "github.com/s4wave/spacewave/sdk/world"
)

// NewFlowgraphGateBlock constructs the stored gate body.
func NewFlowgraphGateBlock() block.Block {
	return &FlowgraphGate{}
}

// LookupFlowgraphGateBody reads a FlowgraphGate body from ws.
func LookupFlowgraphGateBody(ctx context.Context, ws world.WorldState, key string) (*FlowgraphGate, error) {
	return world.LookupObjectBody[FlowgraphGate](ctx, ws, key)
}

// UpsertFlowgraphGate writes gate at key inside ws only when key is absent or
// open/reason changed, returning true when a World write occurred.
func UpsertFlowgraphGate(ctx context.Context, ws world.WorldState, key string, gate *FlowgraphGate) (bool, error) {
	// Require a valid gate key and body before inspecting World state.
	cleanKey := strings.TrimSpace(key)
	if cleanKey == "" {
		return false, errors.New("flowgraph gate object key is required")
	}
	if gate == nil {
		return false, errors.New("flowgraph gate cannot be nil")
	}

	// Create the gate when absent, recording its type ID in the same transaction.
	obj, found, err := ws.GetObject(ctx, cleanKey)
	defer world.ReleaseObjectState(obj)
	if err != nil {
		return false, err
	}
	next := gate.CloneVT()
	if next.GetUpdatedAt().SizeVT() == 0 {
		next.UpdatedAt = timestamp.Now()
	}
	if !found {
		created, _, createErr := world.CreateWorldObject(ctx, ws, cleanKey, func(cursor *block.Cursor) error {
			cursor.SetBlock(next, true)
			return nil
		})
		world.ReleaseObjectState(created)
		if createErr != nil {
			return false, createErr
		}
		if err := world_types.SetObjectType(ctx, ws, cleanKey, FlowgraphGateTypeID); err != nil {
			return false, err
		}
		return true, nil
	}

	// Verify the existing object type and skip writing when open and reason match.
	if err := world_types.CheckObjectType(ctx, ws, cleanKey, FlowgraphGateTypeID); err != nil {
		return false, err
	}
	existing, err := s4wave_world.ReadWorldBlock[FlowgraphGate](ctx, obj)
	if err != nil {
		return false, err
	}
	if existing.GetOpen() == next.GetOpen() && existing.GetReason() == next.GetReason() {
		return false, nil
	}
	_, _, err = world.AccessObjectState(ctx, obj, true, func(cursor *block.Cursor) error {
		cursor.SetBlock(next, true)
		return nil
	})
	return err == nil, err
}

// _ is a type assertion.
var _ block.Block = (*FlowgraphGate)(nil)
