package flowgraph_run

import (
	"context"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/s4wave/spacewave/db/world"
	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
)

// Control applies PauseRun, CancelRun, PreviewResume, ResumeRun, and ReadValue
// for a Flowgraph Resource.
type Control struct{}

// PauseRun pauses a running or paused run at a safe point.
func (Control) PauseRun(
	ctx context.Context,
	ws world.WorldState,
	request *s4wave_flowgraph.PauseFlowgraphRunRequest,
) (*s4wave_flowgraph.PauseFlowgraphRunResponse, error) {
	return PauseRunWithOptions(ctx, ws, request)
}

// CancelRun ends a running or paused run.
func (Control) CancelRun(ctx context.Context, ws world.WorldState, runKey string) error {
	return CancelRun(ctx, ws, runKey)
}

// PreviewResume compares a run's pinned graph with the current graph.
func (Control) PreviewResume(
	ctx context.Context,
	ws world.WorldState,
	request *s4wave_flowgraph.PreviewFlowgraphRunResumeRequest,
) (*s4wave_flowgraph.PreviewFlowgraphRunResumeResponse, error) {
	return PreviewResume(ctx, ws, request)
}

// ResumeRun continues a paused run under explicit effect and visit choices.
func (Control) ResumeRun(
	ctx context.Context,
	ws world.WorldState,
	request *s4wave_flowgraph.ResumeFlowgraphRunRequest,
) error {
	return ResumeRunWithOptions(ctx, ws, request.GetRunKey(), request)
}

// ReadValue implements s4wave_flowgraph.RunControl.
func (Control) ReadValue(ctx context.Context, ws world.WorldState, runKey, connectionID string) (*s4wave_flowgraph.WatchFlowgraphValueResponse, error) {
	return ReadValue(ctx, ws, runKey, connectionID)
}

// PreviewRuleOnRecording implements s4wave_flowgraph.RunControl.
func (Control) PreviewRuleOnRecording(
	ctx context.Context,
	ws world.WorldState,
	b bus.Bus,
	engineID, flowgraphKey string,
	request *s4wave_flowgraph.PreviewFlowgraphRuleOnRecordingRequest,
) (*s4wave_flowgraph.PreviewFlowgraphRuleOnRecordingResponse, error) {
	return PreviewRuleOnRecording(ctx, ws, b, engineID, flowgraphKey, request)
}

// _ is a type assertion.
var _ s4wave_flowgraph.RunControl = Control{}
