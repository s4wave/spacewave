package flowgraph_run

import (
	"cmp"
	"context"
	"maps"
	"slices"
	"strings"

	timestamp "github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
)

// PauseRun pauses a running or paused run at a safe point using mode and
// reason. FINISH_IN_FLIGHT (the default when mode is UNSPECIFIED) lets running
// activations finish and route their outputs without starting new Steps;
// CANCEL_IN_FLIGHT cancels running activations immediately and requeues their
// inputs. The durable pause state and safe point survive controller and daemon
// restarts. Call it in a write transaction.
func PauseRun(
	ctx context.Context,
	ws world.WorldState,
	runKey string,
	mode s4wave_flowgraph.FlowgraphPauseMode,
	reason string,
) (*s4wave_flowgraph.PauseFlowgraphRunResponse, error) {
	return PauseRunWithOptions(ctx, ws, &s4wave_flowgraph.PauseFlowgraphRunRequest{
		RunKey: runKey,
		Mode:   mode,
		Reason: reason,
	})
}

// PauseRunWithOptions pauses a running or paused run according to req,
// persisting the owner pause and its safe point on the run object so the pause
// survives restarts. Call it in a write transaction.
func PauseRunWithOptions(
	ctx context.Context,
	ws world.WorldState,
	req *s4wave_flowgraph.PauseFlowgraphRunRequest,
) (*s4wave_flowgraph.PauseFlowgraphRunResponse, error) {
	// Normalize and validate the requested pause mode.
	mode := req.GetMode()
	switch mode {
	case s4wave_flowgraph.FlowgraphPauseMode_FLOWGRAPH_PAUSE_MODE_UNSPECIFIED:
		mode = s4wave_flowgraph.FlowgraphPauseMode_FLOWGRAPH_PAUSE_MODE_FINISH_IN_FLIGHT
	case s4wave_flowgraph.FlowgraphPauseMode_FLOWGRAPH_PAUSE_MODE_FINISH_IN_FLIGHT,
		s4wave_flowgraph.FlowgraphPauseMode_FLOWGRAPH_PAUSE_MODE_CANCEL_IN_FLIGHT:
	default:
		return nil, errors.Errorf("invalid pause mode %v", mode)
	}

	// Read the run and verify it is in a pausable lifecycle state.
	obj, run, pinnedGraph, err := readRun(ctx, ws, req.GetRunKey())
	defer world.ReleaseObjectState(obj)
	if err != nil {
		return nil, err
	}
	switch run.GetState() {
	case s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_RUNNING,
		s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_PAUSED:
	default:
		return nil, errors.Errorf("cannot pause a run in state %s", run.GetState())
	}

	// Clone the run and cancel in-flight activations when CANCEL_IN_FLIGHT was chosen.
	next := run.CloneVT()
	canceledSet := make(map[string]bool)
	for _, id := range next.GetPause().GetCanceledNodeIds() {
		canceledSet[id] = true
	}
	if mode == s4wave_flowgraph.FlowgraphPauseMode_FLOWGRAPH_PAUSE_MODE_CANCEL_IN_FLIGHT {
		if err := cancelInFlightForPause(ctx, ws, next, pinnedGraph, canceledSet); err != nil {
			return nil, err
		}
	}

	// Build the durable pause state and safe point summary.
	reason := strings.TrimSpace(req.GetReason())
	if reason == "" {
		reason = next.GetPause().GetReason()
	}
	pause := buildRunPause(next, mode, reason, slices.Sorted(maps.Keys(canceledSet)), next.GetPause())
	next.State = s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_PAUSED
	next.Pause = pause
	next.PauseReason = cmp.Or(pause.GetReason(), pause.GetSafePoint())

	// Persist the paused run so the pause and safe point survive restarts.
	_, _, err = world.AccessObjectState(ctx, obj, true, func(cursor *block.Cursor) error {
		cursor.SetBlock(next, true)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &s4wave_flowgraph.PauseFlowgraphRunResponse{Pause: pause.CloneVT()}, nil
}

// cancelInFlightForPause cancels every unfinished activation of run, marks
// effectful canceled activations with an unknown receipt, counts what canceled
// child runs had spent, and requeues their inputs and unacknowledged live inbox
// arrivals so Resume can run them later.
func cancelInFlightForPause(
	ctx context.Context,
	ws world.WorldState,
	run *s4wave_flowgraph.FlowgraphRun,
	graph *s4wave_flowgraph.Flowgraph,
	canceledSet map[string]bool,
) error {
	for _, activation := range run.GetActivations() {
		if activation.GetDone() {
			continue
		}
		if childKey := activation.GetChildRunKey(); childKey != "" {
			spend, err := cancelChildRun(ctx, ws, childKey)
			if err != nil {
				return err
			}
			countSpend(run, activation.GetNodeId(), spend)
		} else if err := cancelTask(ctx, ws, activation.GetTaskKey()); err != nil {
			return err
		}
		activation.Done = true
		canceledSet[activation.GetNodeId()] = true
		if graph.GetNodes()[activation.GetNodeId()].GetStep().IsEffectful() {
			activation.Receipt = s4wave_flowgraph.FlowgraphReceiptState_FLOWGRAPH_RECEIPT_STATE_UNKNOWN
		}
		run.Arrivals = append(run.Arrivals, activation.GetInputs()...)
		for _, live := range activation.GetInbox() {
			if arrival := live.GetArrival(); arrival.GetNodeId() != "" {
				run.Arrivals = append(run.Arrivals, arrival)
			}
		}
		activation.Inbox = nil
	}
	return nil
}

// refreshRunPause recomputes an active owner pause's safe-point progress after
// advance routes in-flight activations, preserving the original mode, reason,
// request timestamp, and canceled Step IDs.
func refreshRunPause(run *s4wave_flowgraph.FlowgraphRun) *s4wave_flowgraph.FlowgraphRunPause {
	existing := run.GetPause()
	if existing == nil {
		return nil
	}
	return buildRunPause(
		run,
		existing.GetMode(),
		existing.GetReason(),
		existing.GetCanceledNodeIds(),
		existing,
	)
}

// buildRunPause summarizes the durable safe-point boundary for run.
func buildRunPause(
	run *s4wave_flowgraph.FlowgraphRun,
	mode s4wave_flowgraph.FlowgraphPauseMode,
	reason string,
	canceled []string,
	existing *s4wave_flowgraph.FlowgraphRunPause,
) *s4wave_flowgraph.FlowgraphRunPause {
	// Collect in-flight and completed Step node IDs from activations and settled state.
	inFlightSet := make(map[string]bool)
	completedSet := make(map[string]bool)
	for _, act := range run.GetActivations() {
		if !act.GetDone() {
			inFlightSet[act.GetNodeId()] = true
			continue
		}
		if act.GetOutput() != "" {
			completedSet[act.GetNodeId()] = true
		}
	}
	for id, settled := range run.GetSettled() {
		if settled.GetOutput() != "" {
			completedSet[id] = true
		}
	}

	// Collect waiting Step node IDs and sort every boundary list deterministically.
	waitingSet := make(map[string]bool)
	for _, arrival := range run.GetArrivals() {
		if id := arrival.GetNodeId(); id != "" {
			waitingSet[id] = true
		}
	}
	inFlight := slices.Sorted(maps.Keys(inFlightSet))
	completed := slices.Sorted(maps.Keys(completedSet))
	waiting := slices.Sorted(maps.Keys(waitingSet))
	canceledSorted := slices.Clone(canceled)
	slices.Sort(canceledSorted)
	canceledSorted = slices.Compact(canceledSorted)

	// Record request and safe-point arrival timestamps without resetting prior values.
	now := timestamp.Now()
	requestedAt := existing.GetRequestedAt()
	if requestedAt == nil {
		requestedAt = now
	}
	safePointReached := len(inFlight) == 0
	var reachedAt *timestamp.Timestamp
	if safePointReached {
		reachedAt = existing.GetSafePointReachedAt()
		if reachedAt == nil {
			reachedAt = now
		}
	}
	return &s4wave_flowgraph.FlowgraphRunPause{
		Mode:               mode,
		Reason:             reason,
		RequestedAt:        requestedAt,
		SafePointReached:   safePointReached,
		SafePointReachedAt: reachedAt,
		SafePoint:          formatSafePoint(safePointReached, inFlight, canceledSorted, completed, waiting),
		InFlightNodeIds:    inFlight,
		CanceledNodeIds:    canceledSorted,
		CompletedNodeIds:   completed,
		WaitingNodeIds:     waiting,
	}
}

// formatSafePoint builds the human-readable safe-point summary for a paused run.
func formatSafePoint(reached bool, inFlight, canceled, completed, waiting []string) string {
	// Report draining Steps while activations remain in flight.
	if !reached {
		return "waiting for in-flight steps to finish: " + strings.Join(inFlight, ", ")
	}

	// Describe the reached safe-point boundary using canceled, completed, and next Steps.
	var parts []string
	if len(canceled) != 0 {
		parts = append(parts, "canceled in-flight: "+strings.Join(canceled, ", "))
	}
	if len(completed) != 0 {
		parts = append(parts, "completed: "+strings.Join(completed, ", "))
	}
	if len(waiting) != 0 {
		parts = append(parts, "next: "+strings.Join(waiting, ", "))
	}
	if len(parts) == 0 {
		return "at safe point (no waiting steps)"
	}
	return "at safe point (" + strings.Join(parts, "; ") + ")"
}
