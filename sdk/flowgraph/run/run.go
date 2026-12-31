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

// ResumeRun continues a paused run on the Flowgraph's current revision without
// extra visits or effect approvals. Visit counts are kept across resumes, and
// any effectful Step that would rerun causes ResumeRun to return an
// *EffectApprovalRequiredError without changing the run. Call it in a write
// transaction.
func ResumeRun(ctx context.Context, ws world.WorldState, runKey string) error {
	return ResumeRunWithOptions(ctx, ws, runKey, nil)
}

// ResumeRunWithOptions continues a paused run (or moves a standing run) onto
// the Flowgraph's current revision under explicit per-Step effect decisions
// and additional visit grants. Visit counts are preserved across resumes: a
// Step at its visit bound stays held unless extra visits are granted or the
// target graph raises its bound. An effectful Step that would rerun without an
// explicit APPROVE_RERUN or KEEP_PAUSED decision causes ResumeRunWithOptions to
// return an *EffectApprovalRequiredError before mutating state. Call it in a
// write transaction.
func ResumeRunWithOptions(
	ctx context.Context,
	ws world.WorldState,
	runKey string,
	req *s4wave_flowgraph.ResumeFlowgraphRunRequest,
) error {
	// Read the run and short-circuit idempotently when selection_id was already accepted.
	obj, run, pinnedGraph, err := readRun(ctx, ws, runKey)
	if err != nil {
		world.ReleaseObjectState(obj)
		return err
	}
	selectionID := strings.TrimSpace(req.GetSelectionId())
	if selectionID != "" {
		if existing := run.GetAcceptedSelections()[selectionID]; existing != nil {
			world.ReleaseObjectState(obj)
			if existing.GetPreparedRevisionId() != strings.TrimSpace(req.GetPreparedRevisionId()) ||
				(req.GetTargetRevision() != 0 && existing.GetTargetRevision() != req.GetTargetRevision()) {
				return errors.Errorf("selection_id %q was already accepted for a different revision", selectionID)
			}
			return nil
		}
	}

	// Resolve the exact reviewed revision (live or prepared) and plan the resume.
	snapshot, _, selectedPreparedID, err := resolveResumeTarget(
		ctx,
		ws,
		run.GetFlowgraphKey(),
		req.GetTargetRevision(),
		req.GetPreparedRevisionId(),
	)
	if err != nil {
		world.ReleaseObjectState(obj)
		return err
	}
	plan, err := planResume(ctx, ws, run, pinnedGraph, snapshot, req.GetEffectDecisions(), req.GetExtraVisits(), req.GetCaptureDecisions())
	if err != nil {
		world.ReleaseObjectState(obj)
		return err
	}
	if len(plan.unapproved) != 0 {
		world.ReleaseObjectState(obj)
		return &EffectApprovalRequiredError{Steps: plan.unapproved}
	}
	if plan.noop && selectionID == "" && selectedPreparedID == "" {
		world.ReleaseObjectState(obj)
		return nil
	}

	// Move a standing run onto the resolved target graph first, then reload it so
	// paused-branch handling, extra visits, and selection receipts layer cleanly.
	if run.GetStanding() {
		flowgraphKey := run.GetFlowgraphKey()
		world.ReleaseObjectState(obj)
		if _, err := repinStandingRunToSnapshot(ctx, ws, flowgraphKey, snapshot, selectedPreparedID); err != nil {
			return err
		}
		obj, run, _, err = readRun(ctx, ws, runKey)
		if err != nil {
			world.ReleaseObjectState(obj)
			return err
		}
		if selectionID == "" &&
			run.GetState() == s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_RUNNING &&
			len(run.GetPausedBranches()) == 0 &&
			len(req.GetExtraVisits()) == 0 &&
			len(plan.preview.HeldNodeIDs()) == 0 &&
			len(plan.nodeStates) == 0 &&
			!run.GetPause().IsActive() {
			world.ReleaseObjectState(obj)
			return nil
		}
	}
	defer world.ReleaseObjectState(obj)

	// Keep visit counts across the resume and apply explicit extra-visit grants.
	graph := snapshot.GetState()
	next := run.CloneVT()
	for _, nodeID := range slices.Sorted(maps.Keys(req.GetExtraVisits())) {
		extra := req.GetExtraVisits()[nodeID]
		if extra == 0 || graph.GetNodes()[nodeID].GetTypeId() != s4wave_flowgraph.StepNodeTypeID {
			continue
		}
		if next.Visits == nil {
			next.Visits = make(map[string]*s4wave_flowgraph.FlowgraphVisits)
		}
		visits := next.Visits[nodeID]
		if visits == nil {
			visits = &s4wave_flowgraph.FlowgraphVisits{}
			next.Visits[nodeID] = visits
		}
		addExtraVisits(visits, extra)
	}

	// Retain held branches, add every ready arrival key of newly held Steps
	// (deduplicated by node and key), preserve closed gate keys only when held
	// by a closed gate, and drop unaccepted arrivals.
	keptBranches := make([]*s4wave_flowgraph.FlowgraphPausedBranch, 0, len(next.GetPausedBranches()))
	heldSeen := make(map[pausedBranchKey]bool)
	keptNode := make(map[string]bool)
	for _, branch := range next.GetPausedBranches() {
		nodeID := branch.GetNodeId()
		stepPreview := plan.stepByID[nodeID]
		if stepPreview.GetAction() != s4wave_flowgraph.FlowgraphResumeStepAction_FLOWGRAPH_RESUME_STEP_ACTION_HELD {
			continue
		}
		updated := branch.CloneVT()
		if stepPreview.GetReason() != "" {
			updated.Reason = stepPreview.GetReason()
		}
		if stepPreview.GetReceipt() != s4wave_flowgraph.FlowgraphReceiptState_FLOWGRAPH_RECEIPT_STATE_UNSPECIFIED {
			updated.Receipt = stepPreview.GetReceipt()
		}
		updated.GateObjectKey = plan.heldGateKey[nodeID]
		key := pausedBranchKey{nodeID: nodeID, key: updated.GetKey()}
		if heldSeen[key] {
			continue
		}
		keptBranches = append(keptBranches, updated)
		heldSeen[key] = true
		keptNode[nodeID] = true
	}
	for _, stepPreview := range plan.preview.GetSteps() {
		if stepPreview.GetAction() != s4wave_flowgraph.FlowgraphResumeStepAction_FLOWGRAPH_RESUME_STEP_ACTION_HELD {
			continue
		}
		nodeID := stepPreview.GetNodeId()
		keys := plan.heldKeys[nodeID]
		if len(keys) == 0 && !keptNode[nodeID] {
			keys = []string{""}
		}
		for _, arrivalKey := range keys {
			pk := pausedBranchKey{nodeID: nodeID, key: arrivalKey}
			if heldSeen[pk] {
				continue
			}
			keptBranches = append(keptBranches, &s4wave_flowgraph.FlowgraphPausedBranch{
				NodeId:        nodeID,
				Key:           arrivalKey,
				Reason:        stepPreview.GetReason(),
				GateObjectKey: plan.heldGateKey[nodeID],
				Receipt:       stepPreview.GetReceipt(),
			})
			heldSeen[pk] = true
		}
	}

	// Update paused branches, clear any active owner pause, and apply capture choices.
	next.PausedBranches = keptBranches
	next.Pause = nil
	if err := applyCaptureResume(ctx, ws, next, graph, plan); err != nil {
		return err
	}

	// Transition to RUNNING when work can proceed or no held branch remains;
	// otherwise stay PAUSED on the remaining held branches without flickering.
	hasRerun := len(plan.preview.RerunNodeIDs()) != 0
	hasInFlight := false
	for _, act := range next.GetActivations() {
		if !act.GetDone() {
			hasInFlight = true
			break
		}
	}
	if hasRerun || hasInFlight || len(keptBranches) == 0 || next.GetStanding() {
		next.State = s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_RUNNING
		if len(keptBranches) != 0 {
			next.PausedNode, next.PauseReason = keptBranches[0].GetNodeId(), keptBranches[0].GetReason()
		} else {
			next.PausedNode, next.PauseReason = "", ""
		}
	} else {
		next.State = s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_PAUSED
		next.PausedNode, next.PauseReason = keptBranches[0].GetNodeId(), keptBranches[0].GetReason()
	}

	// Record the selected prepared revision and durable idempotency receipt.
	next.SelectedPreparedRevisionId = selectedPreparedID
	if selectionID != "" {
		if next.AcceptedSelections == nil {
			next.AcceptedSelections = make(map[string]*s4wave_flowgraph.FlowgraphAcceptedSelection)
		}
		next.AcceptedSelections[selectionID] = &s4wave_flowgraph.FlowgraphAcceptedSelection{
			SelectionId:        selectionID,
			TargetRevision:     snapshot.GetRevision(),
			PreparedRevisionId: selectedPreparedID,
			AcceptedAt:         timestamp.Now(),
		}
	}

	// Write the run with the graph pinned at the selected revision.
	_, _, err = world.AccessObjectState(ctx, obj, true, func(cursor *block.Cursor) error {
		cursor.SetBlock(next, true)
		next.Placements = snapshot.GetPlacements()
		next.SetGraph(cursor, graph, snapshot.GetRevision())
		return nil
	})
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
	snapshot, err := s4wave_flowgraph.ReadFlowgraph(ctx, ws, flowgraphKey)
	if err != nil {
		return false, err
	}
	return repinStandingRunToSnapshot(ctx, ws, flowgraphKey, snapshot, "")
}

// repinStandingRunToSnapshot moves flowgraphKey's standing run onto snapshot
// and records selectedPreparedID on the run.
func repinStandingRunToSnapshot(
	ctx context.Context,
	ws world.WorldState,
	flowgraphKey string,
	snapshot *s4wave_flowgraph.FlowgraphSnapshot,
	selectedPreparedID string,
) (bool, error) {
	// Confirm the standing run object exists for flowgraphKey.
	runKey := StandingRunKey(flowgraphKey)
	found, err := ws.HasObject(ctx, runKey)
	if err != nil {
		return false, err
	}
	if !found {
		return false, errors.Wrapf(world.ErrObjectNotFound, "flowgraph %q has no standing run", flowgraphKey)
	}

	// Read the standing run and verify ownership before comparing snapshots.
	obj, run, previous, err := readRun(ctx, ws, runKey)
	defer world.ReleaseObjectState(obj)
	if err != nil {
		return false, err
	}
	if !run.GetStanding() || run.GetFlowgraphKey() != flowgraphKey {
		return false, errors.Errorf("object %q is not the standing run of flowgraph %q", runKey, flowgraphKey)
	}
	graph := snapshot.GetState()

	// Leave a run already on this graph, placements, and prepared selection as it is.
	if run.GetFlowgraphRevision() == snapshot.GetRevision() &&
		run.GetSelectedPreparedRevisionId() == selectedPreparedID &&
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
			if _, err := cancelChildRun(ctx, ws, childKey); err != nil {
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

	// Write the run with the graph pinned at the target snapshot.
	next.SelectedPreparedRevisionId = selectedPreparedID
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
			spend, err := cancelChildRun(ctx, ws, childKey)
			if err != nil {
				return err
			}
			countSpend(next, activation.GetNodeId(), spend)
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

// cancelChildRun cancels a child run, leaving one that already completed, and
// returns what the run had spent.
func cancelChildRun(ctx context.Context, ws world.WorldState, childKey string) (uint64, error) {
	// Read the child run.
	obj, child, err := readRunBody(ctx, ws, childKey)
	world.ReleaseObjectState(obj)
	if err != nil {
		return 0, err
	}

	// Leave a complete run its result.
	if child.GetState() == s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_COMPLETE {
		return totalSpend(child), nil
	}

	// Cancel any other run, which adds what its own child runs had spent.
	if err := CancelRun(ctx, ws, childKey); err != nil {
		return 0, err
	}
	obj, child, err = readRunBody(ctx, ws, childKey)
	world.ReleaseObjectState(obj)
	return totalSpend(child), err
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

// applyCaptureResume queues fresh capture triggers, records stale dependents
// in run.StaleNodes, and re-supplies reused sibling outputs into stale joins.
func applyCaptureResume(
	ctx context.Context,
	ws world.WorldState,
	run *s4wave_flowgraph.FlowgraphRun,
	graph *s4wave_flowgraph.Flowgraph,
	plan *resumePlan,
) error {
	// Drop arrivals unaccepted by targetGraph, targeting reused captures, or
	// emitted by captures, replaced Steps, and invalidated dependents.
	run.Arrivals = slices.DeleteFunc(run.Arrivals, func(arrival *s4wave_flowgraph.FlowgraphArrival) bool {
		return !accepts(graph, arrival) || arrivalDroppedByInvalidation(arrival, plan.nodeStates, plan.staleByNode)
	})

	// Queue fresh arrivals for each new capture and replaced Step using reused valid inputs.
	for _, nodeID := range slices.Sorted(maps.Keys(plan.nodeStates)) {
		switch plan.nodeStates[nodeID] {
		case resumeNodeNewCapture, resumeNodeReplaced, resumeNodeHeldReplaced:
		case resumeNodeKeep, resumeNodeReuseCapture:
			continue
		default:
			continue
		}
		step := graph.GetNodes()[nodeID].GetStep()
		existing := make([]*s4wave_flowgraph.FlowgraphArrival, 0)
		for _, arrival := range run.GetArrivals() {
			if arrival.GetNodeId() == nodeID {
				existing = append(existing, arrival)
			}
		}
		if len(readyArrivalKeys(graph, nodeID, step, existing, nil)) == 0 {
			run.Arrivals = append(run.Arrivals, captureRetriggerArrivals(run, graph, nodeID)...)
		}
	}
	if len(plan.staleByNode) == 0 {
		return nil
	}

	// Index each non-stale Step's latest confirmed activation for join re-supply.
	latestConfirmed := make(map[string]*s4wave_flowgraph.FlowgraphActivation)
	for _, act := range run.GetActivations() {
		if act.GetDone() && act.GetOutput() != "" {
			latestConfirmed[act.GetNodeId()] = act
		}
	}
	for id, settled := range run.GetSettled() {
		if settled.GetDone() && settled.GetOutput() != "" {
			latestConfirmed[id] = settled
		}
	}

	// Mark every dependent stale and re-supply reused sibling inputs on joins.
	if run.StaleNodes == nil {
		run.StaleNodes = make(map[string]string, len(plan.staleByNode))
	}
	for _, depID := range slices.Sorted(maps.Keys(plan.staleByNode)) {
		sources := plan.staleByNode[depID]
		if capSources := plan.staleCapturesByNode[depID]; len(capSources) == len(sources) {
			run.StaleNodes[depID] = "stale: new capture on " + strings.Join(capSources, ", ")
		} else {
			run.StaleNodes[depID] = "stale: upstream changed (" + strings.Join(sources, ", ") + ")"
		}
		for _, connID := range slices.Sorted(maps.Keys(graph.GetConnections())) {
			conn := graph.GetConnections()[connID]
			if conn.GetInputNode() != depID {
				continue
			}
			upID := conn.GetOutputNode()
			switch plan.nodeStates[upID] {
			case resumeNodeNewCapture, resumeNodeReplaced:
				continue
			case resumeNodeKeep, resumeNodeReuseCapture, resumeNodeHeldReplaced:
			}
			if len(plan.staleByNode[upID]) > 0 {
				continue
			}
			act := latestConfirmed[upID]
			if act == nil || act.GetOutput() != conn.GetOutputPort() {
				continue
			}
			if hasWaitingArrivalOnPort(run, depID, conn.GetInputPort()) {
				continue
			}
			output, err := activationOutput(ctx, ws, act)
			if err != nil {
				return err
			}
			if output == nil {
				continue
			}
			arrival := newArrival(conn, act.GetKey())
			arrival.Source = &s4wave_flowgraph.FlowgraphArrival_TaskOutput{TaskOutput: output}
			run.Arrivals = append(run.Arrivals, arrival)
		}
	}
	return nil
}

// hasWaitingArrivalOnPort reports whether run already holds an arrival for
// (nodeID, port).
func hasWaitingArrivalOnPort(run *s4wave_flowgraph.FlowgraphRun, nodeID, port string) bool {
	for _, arrival := range run.GetArrivals() {
		if arrival.GetNodeId() == nodeID && arrival.GetPort() == port {
			return true
		}
	}
	return false
}
