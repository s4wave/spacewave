package flowgraph_run

import (
	"context"
	"maps"
	"slices"
	"strings"

	timestamp "github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
	forge_cluster "github.com/s4wave/spacewave/forge/cluster"
	forge_job "github.com/s4wave/spacewave/forge/job"
	pass_tx "github.com/s4wave/spacewave/forge/pass/tx"
	forge_task "github.com/s4wave/spacewave/forge/task"
	task_tx "github.com/s4wave/spacewave/forge/task/tx"
	forge_value "github.com/s4wave/spacewave/forge/value"
	forge_worker "github.com/s4wave/spacewave/forge/worker"
	"github.com/s4wave/spacewave/net/peer"
	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
)

// JobKey returns the key of a run's Forge Job.
func JobKey(runKey string) string {
	return runKey + "/job"
}

// StandingRunKey returns the object key of a Flowgraph's standing run. It is
// derived from the Flowgraph key alone, so every Device finds the same run.
func StandingRunKey(flowgraphKey string) string {
	return flowgraphKey + "/standing-run"
}

// StartOption changes how StartRun creates a run.
type StartOption func(*startOptions)

// startOptions holds the options of one StartRun call.
type startOptions struct {
	// standing creates the graph's standing run.
	standing bool
	// initialArrivals seeds boundary arrivals for a nested composite child run.
	initialArrivals []*s4wave_flowgraph.FlowgraphArrival
	// parentCallback links a dynamically started child run to its parent activation.
	parentCallback *s4wave_flowgraph.FlowgraphParentCallback
}

// WithInitialArrivals seeds a new run with boundary arrivals delivered from a
// parent composite Step activation.
func WithInitialArrivals(arrivals ...*s4wave_flowgraph.FlowgraphArrival) StartOption {
	return func(o *startOptions) { o.initialArrivals = append(o.initialArrivals, arrivals...) }
}

// Standing makes StartRun create the Flowgraph's standing run: the one run
// its event sources feed. The run is never COMPLETE and keeps no done
// activation. A graph has at most one, under StandingRunKey, so StartRun
// requires that key and fails when the run exists. Use StandingRun to find or
// create it.
func Standing() StartOption {
	return func(o *startOptions) { o.standing = true }
}

// StandingRun returns the key of a Flowgraph's standing run, creating the run
// when it does not exist yet. Call it in a write transaction: Devices that
// race to create the run commit one transaction after another, and the later
// one replays and finds the run the first made. Only the creating call reads
// clusterKey and placement. It does not read the graph of an existing run: use
// RepinStandingRun to move the run onto the Flowgraph's current revision.
func StandingRun(
	ctx context.Context,
	ws world.WorldState,
	sender peer.ID,
	flowgraphKey, clusterKey string,
	placement *forge_worker.Placement,
) (string, error) {
	runKey, found, err := FindStandingRun(ctx, ws, flowgraphKey)
	if err != nil || found {
		return runKey, err
	}
	err = StartRun(ctx, ws, sender, runKey, flowgraphKey, clusterKey, placement, Standing())
	return runKey, err
}

// FindStandingRun looks up a Flowgraph's standing run. It returns the key the
// run has or would have, and whether the run exists. An object under that key
// that is not a standing run is an error.
func FindStandingRun(ctx context.Context, ws world.WorldState, flowgraphKey string) (string, bool, error) {
	// Report a missing run before reading it.
	runKey := StandingRunKey(flowgraphKey)
	found, err := ws.HasObject(ctx, runKey)
	if err != nil || !found {
		return runKey, false, err
	}
	obj, run, _, err := readRun(ctx, ws, runKey)
	world.ReleaseObjectState(obj)
	if err != nil {
		return runKey, false, err
	}
	if !run.GetStanding() || run.GetFlowgraphKey() != flowgraphKey {
		return runKey, false, errors.Errorf("object %q is not the standing run of flowgraph %q", runKey, flowgraphKey)
	}
	return runKey, true, nil
}

// StartRun creates a run of a Flowgraph's current revision. The run gets a new
// Job assigned to the Cluster, and each Step without connected inputs gets a
// start arrival. The run records its start time and is listed under the
// Flowgraph by a RunOfPredicate edge. Call it in a write transaction. The run controller for runKey
// starts the Steps.
func StartRun(
	ctx context.Context,
	ws world.WorldState,
	sender peer.ID,
	runKey, flowgraphKey, clusterKey string,
	placement *forge_worker.Placement,
	opts ...StartOption,
) error {
	// Require the standing run's derived key.
	var options startOptions
	for _, opt := range opts {
		opt(&options)
	}
	if options.standing && runKey != StandingRunKey(flowgraphKey) {
		return errors.Errorf("standing run key %q, want %q", runKey, StandingRunKey(flowgraphKey))
	}

	// Read the Flowgraph revision the run pins.
	snapshot, err := s4wave_flowgraph.ReadFlowgraph(ctx, ws, flowgraphKey)
	if err != nil {
		return err
	}
	graph := snapshot.GetState()

	// Create the empty Job and assign it to the Cluster.
	jobKey := JobKey(runKey)
	startedAt := timestamp.Now()
	obj, _, err := forge_job.CreateJobWithTasks(ctx, ws, sender, jobKey, nil, "", placement, startedAt)
	world.ReleaseObjectState(obj)
	if err != nil {
		return err
	}
	if _, _, err := forge_cluster.AssignJobToCluster(ctx, ws, clusterKey, jobKey, sender); err != nil {
		return err
	}

	// Queue initial boundary arrivals and a start arrival for each source Step.
	run := &s4wave_flowgraph.FlowgraphRun{
		FlowgraphKey:   flowgraphKey,
		JobKey:         jobKey,
		ClusterKey:     clusterKey,
		State:          s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_RUNNING,
		Standing:       options.standing,
		Placements:     snapshot.GetPlacements(),
		Arrivals:       options.initialArrivals,
		ParentCallback: options.parentCallback,
		StartedAt:      startedAt,
	}
	for _, id := range slices.Sorted(maps.Keys(graph.GetNodes())) {
		node := graph.GetNodes()[id]
		if node.GetTypeId() != s4wave_flowgraph.StepNodeTypeID || len(inputPorts(graph, id)) != 0 {
			continue
		}
		if len(options.initialArrivals) > 0 && hasDeclaredInputPorts(node) {
			continue
		}
		run.Arrivals = append(run.Arrivals, &s4wave_flowgraph.FlowgraphArrival{NodeId: id})
	}

	// Store the run with its pinned graph.
	obj, _, err = world.CreateWorldObject(ctx, ws, runKey, func(cursor *block.Cursor) error {
		cursor.SetBlock(run, true)
		run.SetGraph(cursor, graph, snapshot.GetRevision())
		return nil
	})
	world.ReleaseObjectState(obj)
	if err != nil {
		return err
	}
	if err := world_types.SetObjectType(ctx, ws, runKey, s4wave_flowgraph.FlowgraphRunTypeID); err != nil {
		return err
	}

	// List the run under its Flowgraph, ordered by start.
	return ws.SetGraphQuad(ctx, s4wave_flowgraph.RunIndexQuad(runKey, flowgraphKey, startedAt))
}

// ResumeRun continues a paused run on the Flowgraph's current revision: the
// pinned one when the owner has not edited the graph, or the newer one. The
// Step the run paused at gets fresh bound counters, and arrivals the current
// graph no longer accepts are dropped. A standing run never ends, so resuming
// one first moves it onto the current graph as RepinStandingRun does, whether
// or not it is paused. Call it in a write transaction.
func ResumeRun(ctx context.Context, ws world.WorldState, runKey string) error {
	// Move a standing run onto the edited graph.
	if err := followGraph(ctx, ws, runKey); err != nil {
		return err
	}

	// Read the run. Only a paused run, or a paused branch, has more to resume.
	obj, run, _, err := readRun(ctx, ws, runKey)
	defer world.ReleaseObjectState(obj)
	if err != nil {
		return err
	}
	switch run.GetState() {
	case s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_PAUSED:
	case s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_RUNNING:
		if len(run.GetPausedBranches()) == 0 {
			return nil
		}
	default:
		return errors.Errorf("cannot resume a run in state %s", run.GetState())
	}

	// Read the Flowgraph revision the run continues on.
	snapshot, err := s4wave_flowgraph.ReadFlowgraph(ctx, ws, run.GetFlowgraphKey())
	if err != nil {
		return err
	}
	graph := snapshot.GetState()

	// Reset each paused Step's bound counters and keep accepted arrivals.
	next := run.CloneVT()
	if pausedNode := next.GetPausedNode(); pausedNode != "" {
		delete(next.Visits, pausedNode)
	}
	for _, branch := range next.GetPausedBranches() {
		delete(next.Visits, branch.GetNodeId())
	}
	next.State = s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_RUNNING
	next.PausedNode, next.PauseReason = "", ""
	next.PausedBranches = nil
	next.Arrivals = slices.DeleteFunc(next.Arrivals, func(arrival *s4wave_flowgraph.FlowgraphArrival) bool {
		return !accepts(graph, arrival)
	})

	// Write the run with the graph pinned at the current revision.
	_, _, err = world.AccessObjectState(ctx, obj, true, func(cursor *block.Cursor) error {
		cursor.SetBlock(next, true)
		next.Placements = snapshot.GetPlacements()
		next.SetGraph(cursor, graph, snapshot.GetRevision())
		return nil
	})
	return err
}

// followGraph moves runKey onto its Flowgraph's current revision when it is a
// standing run, and leaves any other run as it is.
func followGraph(ctx context.Context, ws world.WorldState, runKey string) error {
	// Leave a run that ends on the graph it started with.
	obj, run, _, err := readRun(ctx, ws, runKey)
	defer world.ReleaseObjectState(obj)
	if err != nil || !run.GetStanding() {
		return err
	}
	_, err = RepinStandingRun(ctx, ws, run.GetFlowgraphKey())
	return err
}

// RepinStandingRun moves a Flowgraph's standing run onto the Flowgraph's
// current revision, so an edit to the graph reaches a run that never ends. It
// returns whether it wrote the run: a run already on the current graph and
// placements is left as it is. It fails when the Flowgraph has no standing
// run. Call it in a write transaction.
//
// Like ResumeRun it drops the arrivals the new graph no longer accepts. It
// also drops, for each Step or event-source node the new graph removes or
// rebinds, what the run holds for it: the Step's visits and paused branches,
// its unfinished activation, whose Task or child run is cancelled as
// CancelRun does so it never routes into the new graph, and an event source's
// cursor. The cursors of event sources that stay bound to the same object are
// kept, so each event is still delivered once. A Step with no inputs that the
// old graph lacked gets a start arrival, as StartRun gives each source Step.
// The run controller reads the pinned graph on every run update, so its event
// source watchers follow the new graph at once. Unfinished activations of
// Steps that stay finish and route along the new graph's connections.
func RepinStandingRun(ctx context.Context, ws world.WorldState, flowgraphKey string) (bool, error) {
	// Read the standing run once and verify it belongs to flowgraphKey.
	runKey := StandingRunKey(flowgraphKey)
	found, err := ws.HasObject(ctx, runKey)
	if err != nil {
		return false, err
	}
	if !found {
		return false, errors.Wrapf(world.ErrObjectNotFound, "flowgraph %q has no standing run", flowgraphKey)
	}
	obj, run, previous, err := readRun(ctx, ws, runKey)
	defer world.ReleaseObjectState(obj)
	if err != nil {
		return false, err
	}
	if !run.GetStanding() || run.GetFlowgraphKey() != flowgraphKey {
		return false, errors.Errorf("object %q is not the standing run of flowgraph %q", runKey, flowgraphKey)
	}

	// Read the Flowgraph's current revision.
	snapshot, err := s4wave_flowgraph.ReadFlowgraph(ctx, ws, flowgraphKey)
	if err != nil {
		return false, err
	}
	graph := snapshot.GetState()

	// Leave a run already on this graph and these placements as it is.
	if run.GetFlowgraphRevision() == snapshot.GetRevision() &&
		maps.EqualFunc(run.GetPlacements(), snapshot.GetPlacements(), (*s4wave_flowgraph.FlowgraphPlacements).EqualVT) && previous.EqualVT(graph) {
		return false, nil
	}

	// Drop what the run holds for nodes the new graph removes or rebinds.
	next := run.CloneVT()
	gone := func(id string) bool { return graph.GetNodes()[id].GetTypeId() != s4wave_flowgraph.StepNodeTypeID }
	for id := range next.GetVisits() {
		if gone(id) {
			delete(next.Visits, id)
		}
	}
	for id := range next.GetSettled() {
		if gone(id) {
			delete(next.Settled, id)
		}
	}
	for id := range next.GetCursor() {
		node, was := graph.GetNodes()[id], previous.GetNodes()[id]
		if node == nil || node.GetObjectKey() != was.GetObjectKey() || node.GetTypeId() != was.GetTypeId() {
			delete(next.Cursor, id)
		}
	}
	next.PausedBranches = slices.DeleteFunc(next.PausedBranches, func(branch *s4wave_flowgraph.FlowgraphPausedBranch) bool {
		step := graph.GetNodes()[branch.GetNodeId()].GetStep()
		was := previous.GetNodes()[branch.GetNodeId()].GetStep()
		return gone(branch.GetNodeId()) ||
			was.GetKeyed() != step.GetKeyed() || (!step.GetKeyed() && branch.GetKey() != "") ||
			(branch.GetGateObjectKey() != "" && branch.GetGateObjectKey() != strings.TrimSpace(step.GetGateObjectKey()))
	})
	if next.GetState() == s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_PAUSED {
		if branches := next.GetPausedBranches(); len(branches) != 0 {
			next.PausedNode, next.PauseReason = branches[0].GetNodeId(), branches[0].GetReason()
		} else {
			next.State = s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_RUNNING
			next.PausedNode, next.PauseReason = "", ""
		}
	} else if next.GetPausedNode() != "" && gone(next.GetPausedNode()) {
		next.PausedNode, next.PauseReason = "", ""
	}
	next.Arrivals = slices.DeleteFunc(next.Arrivals, func(arrival *s4wave_flowgraph.FlowgraphArrival) bool {
		return !accepts(graph, arrival)
	})

	// End the unfinished activations of removed nodes without routing them.
	for _, activation := range next.GetActivations() {
		if activation.GetDone() {
			continue
		}
		if !gone(activation.GetNodeId()) {
			activation.Inbox = slices.DeleteFunc(activation.Inbox, func(input *s4wave_flowgraph.FlowgraphLiveInput) bool {
				return !accepts(graph, input.GetArrival())
			})
			continue
		}
		if childKey := activation.GetChildRunKey(); childKey != "" {
			if err := cancelChildRun(ctx, ws, childKey); err != nil {
				return false, err
			}
		} else if err := cancelTask(ctx, ws, activation.GetTaskKey()); err != nil {
			return false, err
		}
		activation.Done = true
	}

	// Start each Step with no inputs that the old graph did not have.
	for _, id := range slices.Sorted(maps.Keys(graph.GetNodes())) {
		node := graph.GetNodes()[id]
		if node.GetTypeId() != s4wave_flowgraph.StepNodeTypeID || len(inputPorts(graph, id)) != 0 {
			continue
		}
		if was := previous.GetNodes()[id]; was.GetTypeId() == s4wave_flowgraph.StepNodeTypeID && len(inputPorts(previous, id)) == 0 {
			continue
		}
		next.Arrivals = append(next.Arrivals, &s4wave_flowgraph.FlowgraphArrival{NodeId: id})
	}

	// Write the run with the graph pinned at the current revision.
	_, _, err = world.AccessObjectState(ctx, obj, true, func(cursor *block.Cursor) error {
		cursor.SetBlock(next, true)
		next.Placements = snapshot.GetPlacements()
		next.SetGraph(cursor, graph, snapshot.GetRevision())
		return nil
	})
	return err == nil, err
}

// CancelRun ends a running or paused run for its owner. Each activation not
// yet routed is ended without routing its output, even when its Task has
// already succeeded: the Task's unfinished Passes are asked to cancel and an
// unfinished Task completes as canceled, which no Worker restarts. The run
// drops its waiting inputs and becomes CANCELLED, after which it routes no
// output, writes no object sink and starts no Step. Cancelling a cancelled run
// does nothing. A complete run has nothing to cancel, and a standing run, which
// its graph's event sources feed, is refused. Call it in a write transaction.
func CancelRun(ctx context.Context, ws world.WorldState, runKey string) error {
	// Read the run. Only a running or paused run cancels.
	obj, run, _, err := readRun(ctx, ws, runKey)
	defer world.ReleaseObjectState(obj)
	if err != nil {
		return err
	}
	switch {
	case run.GetState() == s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_CANCELLED:
		return nil
	case run.GetStanding():
		return errors.New("cannot cancel a standing run")
	case run.GetState() != s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_RUNNING &&
		run.GetState() != s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_PAUSED:
		return errors.Errorf("cannot cancel a run in state %s", run.GetState())
	}

	// End each unrouted activation's Task or nested composite child run.
	next := run.CloneVT()
	for _, activation := range next.GetActivations() {
		if activation.GetDone() {
			continue
		}
		if childKey := activation.GetChildRunKey(); childKey != "" {
			if err := cancelChildRun(ctx, ws, childKey); err != nil {
				return err
			}
		} else if err := cancelTask(ctx, ws, activation.GetTaskKey()); err != nil {
			return err
		}
		activation.Done = true
	}

	// Write the cancelled run with no waiting inputs and notify any parent callback.
	next.State = s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_CANCELLED
	next.SettledAt = timestamp.Now()
	next.Arrivals = nil
	if err := deliverParentCallback(ctx, ws, runKey, next); err != nil {
		return err
	}
	_, _, err = world.AccessObjectState(ctx, obj, true, func(cursor *block.Cursor) error {
		cursor.SetBlock(next, true)
		return nil
	})
	return err
}

// cancelChildRun cancels a child run, leaving one that already settled.
func cancelChildRun(ctx context.Context, ws world.WorldState, childKey string) error {
	// Read the child run.
	obj, child, _, err := readRun(ctx, ws, childKey)
	world.ReleaseObjectState(obj)
	if err != nil {
		return err
	}

	// Leave a complete run its result, and cancel any other run.
	if child.GetState() == s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_COMPLETE {
		return nil
	}
	return CancelRun(ctx, ws, childKey)
}

// cancelTask asks the unfinished current Pass of a Task to cancel, so its
// Executions drain, completes an unfinished Task as canceled, and retires
// worker demand for the Task. A complete Task keeps its result.
func cancelTask(ctx context.Context, ws world.WorldState, taskKey string) error {
	// Retire an already-complete Task without altering its result.
	task, err := forge_task.LookupTaskBody(ctx, ws, taskKey)
	if err != nil {
		return err
	}
	if task.IsComplete() {
		return forge_task.RetireTask(ctx, ws, taskKey, "")
	}

	// Cancel the Task's current Pass, the only one that can be unfinished,
	// then complete and retire the Task.
	reason := errors.New("flowgraph run cancelled")
	pass, passKey, err := forge_task.LookupCurrentTaskPass(ctx, ws, taskKey, task)
	if err != nil {
		return err
	}
	if pass != nil && !pass.IsComplete() {
		op := pass_tx.NewTxCancel(passKey, forge_value.NewResultWithCanceled(reason))
		if _, _, err := ws.ApplyWorldOp(ctx, op, ""); err != nil {
			return err
		}
	}
	if _, _, err := ws.ApplyWorldOp(ctx, task_tx.NewTxComplete(taskKey, forge_value.NewResultWithCanceled(reason)), ""); err != nil {
		return err
	}
	return forge_task.RetireTask(ctx, ws, taskKey, "")
}

// accepts reports whether an arrival reaches a Step input of the graph.
func accepts(graph *s4wave_flowgraph.Flowgraph, arrival *s4wave_flowgraph.FlowgraphArrival) bool {
	if graph.GetNodes()[arrival.GetNodeId()].GetTypeId() != s4wave_flowgraph.StepNodeTypeID {
		return false
	}
	ports := inputPorts(graph, arrival.GetNodeId())
	if arrival.GetPort() == "" {
		return len(ports) == 0
	}
	return slices.Contains(ports, arrival.GetPort())
}
