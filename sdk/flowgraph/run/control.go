package flowgraph_run

import (
	"context"

	"github.com/s4wave/spacewave/db/world"
	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
)

// Control applies CancelRun and ResumeRun for a Flowgraph Resource.
type Control struct{}

// CancelRun ends a running or paused run.
func (Control) CancelRun(ctx context.Context, ws world.WorldState, runKey string) error {
	return CancelRun(ctx, ws, runKey)
}

// ResumeRun continues a paused run.
func (Control) ResumeRun(ctx context.Context, ws world.WorldState, runKey string) error {
	return ResumeRun(ctx, ws, runKey)
}

// ReadValue implements s4wave_flowgraph.RunControl.
func (Control) ReadValue(ctx context.Context, ws world.WorldState, runKey, connectionID string) (*s4wave_flowgraph.WatchFlowgraphValueResponse, error) {
	return ReadValue(ctx, ws, runKey, connectionID)
}

// _ is a type assertion.
var _ s4wave_flowgraph.RunControl = Control{}
