package flowgraph_run

import (
	"context"
	"strings"

	"github.com/aperturerobotics/cayley/quad"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
	forge_job "github.com/s4wave/spacewave/forge/job"
	"github.com/s4wave/spacewave/net/peer"
	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
)

// PredActiveChildRun links a parent FlowgraphRun to an unsettled child run
// started through StartChildRun so standing-run Task pruning pins references
// held by active dynamic child runs until deliverParentCallback settles them.
const PredActiveChildRun = quad.IRI("flowgraph/active-child-run")

// newActiveChildRunQuad creates the quad linking parentRunKey to childRunKey.
func newActiveChildRunQuad(parentRunKey, childRunKey string) world.GraphQuad {
	return world.NewGraphQuadWithKeys(parentRunKey, PredActiveChildRun.String(), childRunKey, "")
}

// ChildOutcomeComplete is the FlowgraphEvent port delivered to a parent
// activation when a dynamically started child FlowgraphRun completes.
const ChildOutcomeComplete = "complete"

// ChildOutcomePaused is the FlowgraphEvent port delivered to a parent
// activation when a dynamically started child FlowgraphRun pauses on failure.
const ChildOutcomePaused = "paused"

// ChildOutcomeCancelled is the FlowgraphEvent port delivered to a parent
// activation when a dynamically started child FlowgraphRun is cancelled.
const ChildOutcomeCancelled = "cancelled"

// WithParentCallback links a dynamically started child run to the parent Step
// activation that receives its terminal outcome as a live input.
func WithParentCallback(cb *s4wave_flowgraph.FlowgraphParentCallback) StartOption {
	return func(o *startOptions) { o.parentCallback = cb }
}

// StartChildRun creates and advances a nested child FlowgraphRun linked to an
// existing parent Step activation. When the child run reaches a terminal state
// (COMPLETE, PAUSED by a failure, or CANCELLED), advance or CancelRun delivers
// its outcome into the parent activation's live-input inbox (or parent arrivals
// if the activation already ended) in the same World transaction. A parent run
// that ended itself, or no longer has the Step, gets nothing.
func StartChildRun(
	ctx context.Context,
	ws world.WorldState,
	sender peer.ID,
	childRunKey, childGraphKey, parentRunKey, parentTaskKey, parentPort string,
	initialArrivals ...*s4wave_flowgraph.FlowgraphArrival,
) error {
	// Reject excessive nesting depth before reading the parent run.
	if strings.Count(parentRunKey, "/child/") >= maxCompositeDepth {
		return errors.New("child flowgraph run exceeded maximum nesting depth")
	}

	// Read the parent run to locate the caller activation and inherited cluster/placement.
	parentObj, parentRun, _, err := readRun(ctx, ws, parentRunKey)
	defer world.ReleaseObjectState(parentObj)
	if err != nil {
		return err
	}
	var parentAct *s4wave_flowgraph.FlowgraphActivation
	for _, act := range parentRun.GetActivations() {
		if act.GetTaskKey() == parentTaskKey {
			parentAct = act
			break
		}
	}
	if parentAct == nil {
		return errors.Errorf("parent activation %q not found in run %q", parentTaskKey, parentRunKey)
	}
	job, err := forge_job.LookupJobBody(ctx, ws, parentRun.GetJobKey())
	if err != nil {
		return err
	}

	// Create the child run with its parent callback and advance it once.
	cb := &s4wave_flowgraph.FlowgraphParentCallback{
		ParentRunKey:  parentRunKey,
		ParentTaskKey: parentTaskKey,
		ParentNodeId:  parentAct.GetNodeId(),
		ParentPort:    parentPort,
		ParentKey:     parentAct.GetKey(),
	}
	if err := StartRun(
		ctx,
		ws,
		sender,
		childRunKey,
		childGraphKey,
		parentRun.GetClusterKey(),
		job.GetPlacement(),
		WithInitialArrivals(initialArrivals...),
		WithParentCallback(cb),
	); err != nil {
		return err
	}
	if err := ws.SetGraphQuad(ctx, newActiveChildRunQuad(parentRunKey, childRunKey)); err != nil {
		return err
	}
	_, err = advance(ctx, ws, childRunKey)
	return err
}

// deliverParentCallback atomically delivers a settled child run's terminal
// outcome into its parent activation's live-input inbox (or parent arrivals
// when the parent activation already ended) and marks childRun.ParentDelivered.
// A parent that can no longer consume the outcome keeps no trace of it.
func deliverParentCallback(ctx context.Context, ws world.WorldState, childRunKey string, childRun *s4wave_flowgraph.FlowgraphRun) error {
	// Skip runs without a pending parent callback or not yet in a terminal state.
	cb := childRun.GetParentCallback()
	if cb == nil || childRun.GetParentDelivered() {
		return nil
	}
	var outcomePort string
	switch childRun.GetState() {
	case s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_COMPLETE:
		outcomePort = ChildOutcomeComplete
	case s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_CANCELLED:
		outcomePort = ChildOutcomeCancelled
	case s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_PAUSED:
		if waitsToContinue(childRun) {
			return nil
		}
		outcomePort = ChildOutcomePaused
	default:
		return nil
	}

	// Read the parent run. If it was deleted, ended, or lost the Step to an
	// edit, clear the child link and mark delivered.
	parentObj, parentRun, parentGraph, err := readRun(ctx, ws, cb.GetParentRunKey())
	defer world.ReleaseObjectState(parentObj)
	if err != nil && !errors.Is(err, world.ErrObjectNotFound) {
		return err
	}
	parentLive := parentRun.GetState() == s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_RUNNING ||
		parentRun.GetState() == s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_PAUSED
	if err != nil || !parentLive || parentGraph.GetNodes()[cb.GetParentNodeId()].GetTypeId() != s4wave_flowgraph.StepNodeTypeID {
		if err := ws.DeleteGraphQuad(ctx, newActiveChildRunQuad(cb.GetParentRunKey(), childRunKey)); err != nil {
			return err
		}
		childRun.ParentDelivered = true
		return nil
	}

	// Append the child outcome to the running parent activation's inbox or to
	// parent arrivals if that activation has already ended.
	arrival := &s4wave_flowgraph.FlowgraphArrival{
		NodeId: cb.GetParentNodeId(),
		Port:   cb.GetParentPort(),
		Key:    cb.GetParentKey(),
		Source: &s4wave_flowgraph.FlowgraphArrival_Event{
			Event: &s4wave_flowgraph.FlowgraphEvent{
				ObjectKey: childRunKey,
				EventId:   childRunKey,
				Port:      outcomePort,
			},
		},
	}
	nextParent := parentRun.CloneVT()
	deliveredLive := false
	for _, act := range nextParent.GetActivations() {
		if !act.GetDone() && act.GetTaskKey() == cb.GetParentTaskKey() {
			act.LastInputSeq++
			act.Inbox = append(act.Inbox, &s4wave_flowgraph.FlowgraphLiveInput{
				Seq:     act.GetLastInputSeq(),
				Arrival: arrival,
			})
			deliveredLive = true
			break
		}
	}
	if !deliveredLive {
		nextParent.Arrivals = append(nextParent.Arrivals, arrival)
	}

	// Commit the parent update, clear the active child edge, and mark delivered.
	_, _, err = world.AccessObjectState(ctx, parentObj, true, func(cursor *block.Cursor) error {
		cursor.SetBlock(nextParent, true)
		return nil
	})
	if err != nil {
		return err
	}
	if err := ws.DeleteGraphQuad(ctx, newActiveChildRunQuad(cb.GetParentRunKey(), childRunKey)); err != nil {
		return err
	}
	childRun.ParentDelivered = true
	return nil
}
