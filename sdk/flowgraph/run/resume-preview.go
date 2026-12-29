package flowgraph_run

import (
	"cmp"
	"context"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/world"
	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
)

// resumeStepExecState summarizes whether one Step has completed or in-flight activations.
type resumeStepExecState struct {
	// completed reports whether the Step has at least one routed activation output.
	completed bool
	// inFlight reports whether the Step has an unfinished activation.
	inFlight bool
}

// resumeNodeInvalidation classifies how a resume plan treats one Step's prior
// outputs and queued arrivals.
type resumeNodeInvalidation uint8

const (
	// resumeNodeKeep leaves the Step's prior outputs and arrivals alone.
	resumeNodeKeep resumeNodeInvalidation = iota
	// resumeNodeReuseCapture preserves a capture Step's prior capture and drops re-triggers.
	resumeNodeReuseCapture
	// resumeNodeNewCapture re-runs a capture Step and invalidates its downstream dependents.
	resumeNodeNewCapture
	// resumeNodeReplaced re-runs a replaced Step and invalidates its downstream dependents.
	resumeNodeReplaced
	// resumeNodeHeldReplaced queues a replaced Step's reused inputs while holding execution for approval.
	resumeNodeHeldReplaced
)

// resumePlan holds the computed preview and per-Step decisions shared by
// PreviewResume and ResumeRunWithOptions.
type resumePlan struct {
	// preview is the external preview response.
	preview *s4wave_flowgraph.PreviewFlowgraphRunResumeResponse
	// stepByID indexes preview.Steps by Step node ID.
	stepByID map[string]*s4wave_flowgraph.FlowgraphResumeStepPreview
	// heldKeys maps each HELD Step node ID to its ready arrival keys.
	heldKeys map[string][]string
	// heldGateKey maps each gate-held Step node ID to its closed gate object key.
	heldGateKey map[string]string
	// unapproved lists effectful Steps that would rerun without approval.
	unapproved []*s4wave_flowgraph.FlowgraphResumeStepPreview
	// nodeStates classifies every Step whose capture choice or replacement
	// alters arrival retention, re-triggering, or downstream staleness.
	nodeStates map[string]resumeNodeInvalidation
	// staleCapturesByNode maps each dependent Step node ID to the sorted capture
	// Step node IDs whose NEW_CAPTURE choice marked it stale.
	staleCapturesByNode map[string][]string
	// staleByNode maps each dependent Step node ID to the sorted upstream Step
	// node IDs (new captures or replaced Steps) that marked it stale.
	staleByNode map[string][]string
	// noop is true when a non-standing running run has no paused branches or new captures.
	noop bool
}

// resolveResumeTarget loads the exact target graph snapshot selected by
// targetRevision or preparedRevisionID, refusing with *RevisionUnavailableError
// if the reviewed revision was superseded, missing, or withdrawn.
func resolveResumeTarget(
	ctx context.Context,
	ws world.WorldState,
	flowgraphKey string,
	targetRevision uint64,
	preparedRevisionID string,
) (*s4wave_flowgraph.FlowgraphSnapshot, uint64, string, error) {
	// Read the active live Flowgraph revision first so every error reports it.
	preparedID := strings.TrimSpace(preparedRevisionID)
	if targetRevision != 0 && preparedID != "" {
		return nil, 0, "", errors.New("target_revision and prepared_revision_id cannot both be set")
	}
	live, err := s4wave_flowgraph.ReadFlowgraph(ctx, ws, flowgraphKey)
	if err != nil {
		return nil, 0, "", err
	}
	activeRev := live.GetRevision()

	// Resolve an explicit prepared revision without mutating the live graph.
	if preparedID != "" {
		rev, readErr := s4wave_flowgraph.ReadPreparedRevision(ctx, ws, flowgraphKey, preparedID)
		if errors.Is(readErr, world.ErrObjectNotFound) {
			return nil, activeRev, "", &s4wave_flowgraph.RevisionUnavailableError{
				PreparedRevisionID: preparedID,
				ActiveRevision:     activeRev,
				Reason:             "prepared revision not found",
			}
		}
		if readErr != nil {
			return nil, activeRev, "", readErr
		}
		if rev.GetWithdrawn() {
			return nil, activeRev, "", &s4wave_flowgraph.RevisionUnavailableError{
				PreparedRevisionID: preparedID,
				ActiveRevision:     activeRev,
				Reason:             "prepared revision was withdrawn",
			}
		}
		snap := &s4wave_flowgraph.FlowgraphSnapshot{
			State:      rev.GetState().CloneVT(),
			Placements: rev.GetPlacements(),
			Revision:   rev.GetBaseRevision(),
		}
		return snap, activeRev, preparedID, nil
	}

	// Enforce exact live revision matching so a newer revision never runs silently.
	if targetRevision != 0 && activeRev != targetRevision {
		return nil, activeRev, "", &s4wave_flowgraph.RevisionUnavailableError{
			RequestedRevision: targetRevision,
			ActiveRevision:    activeRev,
			Reason:            "flowgraph moved past the reviewed revision",
		}
	}
	return live, activeRev, "", nil
}

// PreviewResume compares a run's pinned Flowgraph revision with the
// Flowgraph's current (or explicitly selected) revision and lists the Steps
// that would rerun, be reused, be dropped, stay held, or continue in flight
// without mutating state.
func PreviewResume(
	ctx context.Context,
	ws world.WorldState,
	req *s4wave_flowgraph.PreviewFlowgraphRunResumeRequest,
) (*s4wave_flowgraph.PreviewFlowgraphRunResumeResponse, error) {
	// Read the run, its pinned graph, and the exact target graph snapshot.
	obj, run, pinnedGraph, err := readRun(ctx, ws, req.GetRunKey())
	defer world.ReleaseObjectState(obj)
	if err != nil {
		return nil, err
	}
	targetSnapshot, activeRev, selectedPreparedID, err := resolveResumeTarget(
		ctx,
		ws,
		run.GetFlowgraphKey(),
		req.GetTargetRevision(),
		req.GetPreparedRevisionId(),
	)
	if err != nil {
		return nil, err
	}

	// Compute the shared resume plan without modifying any World state.
	plan, err := planResume(ctx, ws, run, pinnedGraph, targetSnapshot, req.GetEffectDecisions(), req.GetExtraVisits(), req.GetCaptureDecisions())
	if err != nil {
		return nil, err
	}
	plan.preview.PreparedRevisionId = selectedPreparedID
	plan.preview.ActiveRevision = activeRev
	return plan.preview, nil
}

// planResume computes the deterministic per-Step actions for resuming run from
// pinnedGraph onto targetSnapshot under effectDecisions, extraVisits, and
// captureDecisions.
func planResume(
	ctx context.Context,
	ws world.WorldState,
	run *s4wave_flowgraph.FlowgraphRun,
	pinnedGraph *s4wave_flowgraph.Flowgraph,
	targetSnapshot *s4wave_flowgraph.FlowgraphSnapshot,
	effectDecisions map[string]s4wave_flowgraph.FlowgraphEffectDecision,
	extraVisits map[string]uint32,
	captureDecisions map[string]s4wave_flowgraph.FlowgraphCaptureDecision,
) (*resumePlan, error) {
	// Validate the run's lifecycle state and every supplied effect and capture decision.
	targetGraph := targetSnapshot.GetState()
	newCaptures, reuseCaptures, err := validateCaptureDecisions(run, pinnedGraph, targetGraph, captureDecisions)
	if err != nil {
		return nil, err
	}
	switch run.GetState() {
	case s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_PAUSED,
		s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_RUNNING:
	default:
		return nil, errors.Errorf("cannot resume a run in state %s", run.GetState())
	}
	for nodeID, decision := range effectDecisions {
		switch decision {
		case s4wave_flowgraph.FlowgraphEffectDecision_FLOWGRAPH_EFFECT_DECISION_UNSPECIFIED,
			s4wave_flowgraph.FlowgraphEffectDecision_FLOWGRAPH_EFFECT_DECISION_APPROVE_RERUN,
			s4wave_flowgraph.FlowgraphEffectDecision_FLOWGRAPH_EFFECT_DECISION_KEEP_PAUSED:
		default:
			return nil, errors.Errorf("invalid effect decision %v for step %q", decision, nodeID)
		}
	}

	// Index each Step's completed, settled, and in-flight activation state.
	candidates := collectResumeStepIDs(run, pinnedGraph, targetGraph)
	stepState := make(map[string]resumeStepExecState)
	activeKeys := make(map[string]map[string]bool)
	for _, act := range run.GetActivations() {
		id := act.GetNodeId()
		st := stepState[id]
		if !act.GetDone() {
			st.inFlight = true
			stepState[id] = st
			if activeKeys[id] == nil {
				activeKeys[id] = make(map[string]bool)
			}
			activeKeys[id][act.GetKey()] = true
			continue
		}
		if act.GetOutput() != "" {
			st.completed = true
			stepState[id] = st
		}
	}
	for id, settled := range run.GetSettled() {
		if settled.GetDone() && settled.GetOutput() != "" {
			st := stepState[id]
			st.completed = true
			stepState[id] = st
		}
	}

	// Group paused branches and partition queued arrivals against targetGraph.
	pausedByNode := make(map[string][]*s4wave_flowgraph.FlowgraphPausedBranch)
	for _, branch := range run.GetPausedBranches() {
		pausedByNode[branch.GetNodeId()] = append(pausedByNode[branch.GetNodeId()], branch)
	}
	acceptedByNode := make(map[string][]*s4wave_flowgraph.FlowgraphArrival)
	droppedByNode := make(map[string]uint32)
	for _, arrival := range run.GetArrivals() {
		id := arrival.GetNodeId()
		if accepts(targetGraph, arrival) {
			acceptedByNode[id] = append(acceptedByNode[id], arrival)
		} else {
			droppedByNode[id]++
		}
	}

	// Detect completed non-capture Steps whose definition or external semantics
	// changed between pinnedGraph and targetGraph so they recompute on reused inputs.
	replacedCandidates := make(map[string]bool)
	for _, id := range candidates {
		st := stepState[id]
		if !st.completed || st.inFlight {
			continue
		}
		pinnedNode := pinnedGraph.GetNodes()[id]
		targetNode := targetGraph.GetNodes()[id]
		if pinnedNode.GetTypeId() != s4wave_flowgraph.StepNodeTypeID ||
			targetNode.GetTypeId() != s4wave_flowgraph.StepNodeTypeID {
			continue
		}
		if pinnedNode.GetStep().IsCapture() || targetNode.GetStep().IsCapture() || existingCaptureForStep(run, id) != nil {
			continue
		}
		pinnedEff, err := resolveStepEffectiveEffect(ctx, ws, pinnedNode.GetStep(), nil)
		if err != nil {
			return nil, err
		}
		targetEff, err := resolveStepEffectiveEffect(ctx, ws, targetNode.GetStep(), nil)
		if err != nil {
			return nil, err
		}
		semChanged, err := stepExternalSemanticsChanged(ctx, ws, pinnedNode, targetNode, pinnedEff, targetEff)
		if err != nil {
			return nil, err
		}
		if stepDefinitionChanged(pinnedNode, targetNode) || semChanged {
			replacedCandidates[id] = true
		}
	}
	noop := run.GetState() == s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_RUNNING &&
		!run.GetStanding() &&
		len(run.GetPausedBranches()) == 0 &&
		len(newCaptures) == 0 &&
		len(replacedCandidates) == 0

	// Determine which NEW_CAPTURE Steps will actually rerun on resume.
	activeNewCaptures := make(map[string]bool, len(newCaptures))
	for _, capID := range slices.Sorted(maps.Keys(newCaptures)) {
		st := stepState[capID]
		capPreview, _, _, err := classifyResumeStep(
			ctx, ws, run, pinnedGraph, targetGraph, capID, noop,
			st.completed, st.inFlight, activeKeys[capID],
			pausedByNode[capID], acceptedByNode[capID], droppedByNode[capID],
			effectDecisions[capID], extraVisits[capID],
			s4wave_flowgraph.FlowgraphCaptureDecision_FLOWGRAPH_CAPTURE_DECISION_NEW_CAPTURE,
			false, nil, nil,
		)
		if err != nil {
			return nil, err
		}
		if capPreview.GetAction() == s4wave_flowgraph.FlowgraphResumeStepAction_FLOWGRAPH_RESUME_STEP_ACTION_RERUN {
			activeNewCaptures[capID] = true
		}
	}

	// Determine which replaced Steps will rerun versus stay held for approval.
	activeReplacedSteps := make(map[string]bool, len(replacedCandidates))
	heldReplacedSteps := make(map[string]bool)
	for _, repID := range slices.Sorted(maps.Keys(replacedCandidates)) {
		st := stepState[repID]
		repPreview, _, _, err := classifyResumeStep(
			ctx, ws, run, pinnedGraph, targetGraph, repID, noop,
			st.completed, st.inFlight, activeKeys[repID],
			pausedByNode[repID], acceptedByNode[repID], droppedByNode[repID],
			effectDecisions[repID], extraVisits[repID],
			captureDecisions[repID],
			true, nil, nil,
		)
		if err != nil {
			return nil, err
		}
		switch repPreview.GetAction() {
		case s4wave_flowgraph.FlowgraphResumeStepAction_FLOWGRAPH_RESUME_STEP_ACTION_RERUN:
			activeReplacedSteps[repID] = true
		case s4wave_flowgraph.FlowgraphResumeStepAction_FLOWGRAPH_RESUME_STEP_ACTION_HELD:
			heldReplacedSteps[repID] = true
		}
	}

	// Build one unified invalidation state map for arrival and join updates.
	nodeStates := make(map[string]resumeNodeInvalidation, len(reuseCaptures)+len(activeNewCaptures)+len(activeReplacedSteps)+len(heldReplacedSteps))
	for id := range reuseCaptures {
		nodeStates[id] = resumeNodeReuseCapture
	}
	for id := range activeNewCaptures {
		nodeStates[id] = resumeNodeNewCapture
	}
	for id := range activeReplacedSteps {
		nodeStates[id] = resumeNodeReplaced
	}
	for id := range heldReplacedSteps {
		nodeStates[id] = resumeNodeHeldReplaced
	}

	// Collect downstream dependents marked stale by active new captures and replaced Steps.
	invalidationRoots := make(map[string]bool, len(activeNewCaptures)+len(activeReplacedSteps))
	maps.Copy(invalidationRoots, activeNewCaptures)
	maps.Copy(invalidationRoots, activeReplacedSteps)
	staleCapturesByNode := collectStaleDependents(targetGraph, activeNewCaptures)
	staleByNode := collectStaleDependents(targetGraph, invalidationRoots)

	// Filter queued arrivals targeting reused captures or emitted by invalidated
	// upstream Steps so PreviewResume matches applyCaptureResume exactly.
	for id, arrivals := range acceptedByNode {
		kept := arrivals[:0]
		for _, arrival := range arrivals {
			if arrivalDroppedByInvalidation(arrival, nodeStates, staleByNode) {
				droppedByNode[id]++
				continue
			}
			kept = append(kept, arrival)
		}
		if len(kept) == 0 {
			delete(acceptedByNode, id)
		} else {
			acceptedByNode[id] = kept
		}
	}

	// Classify each candidate Step in deterministic node ID order.
	plan := &resumePlan{
		preview: &s4wave_flowgraph.PreviewFlowgraphRunResumeResponse{
			PinnedRevision: run.GetFlowgraphRevision(),
			TargetRevision: targetSnapshot.GetRevision(),
			Pause:          run.GetPause().CloneVT(),
		},
		stepByID:            make(map[string]*s4wave_flowgraph.FlowgraphResumeStepPreview, len(candidates)),
		heldKeys:            make(map[string][]string),
		heldGateKey:         make(map[string]string),
		nodeStates:          nodeStates,
		staleCapturesByNode: staleCapturesByNode,
		staleByNode:         staleByNode,
		noop:                noop,
	}
	for _, id := range candidates {
		st := stepState[id]
		stepPreview, readyKeys, gateKey, err := classifyResumeStep(
			ctx,
			ws,
			run,
			pinnedGraph,
			targetGraph,
			id,
			noop,
			st.completed,
			st.inFlight,
			activeKeys[id],
			pausedByNode[id],
			acceptedByNode[id],
			droppedByNode[id],
			effectDecisions[id],
			extraVisits[id],
			captureDecisions[id],
			replacedCandidates[id],
			staleCapturesByNode[id],
			staleByNode[id],
		)
		if err != nil {
			return nil, err
		}
		if stepPreview == nil {
			continue
		}
		plan.preview.Steps = append(plan.preview.Steps, stepPreview)
		plan.stepByID[id] = stepPreview
		if stepPreview.GetAction() == s4wave_flowgraph.FlowgraphResumeStepAction_FLOWGRAPH_RESUME_STEP_ACTION_HELD {
			if len(readyKeys) != 0 {
				plan.heldKeys[id] = readyKeys
			}
			if gateKey != "" {
				plan.heldGateKey[id] = gateKey
			}
		}
		if stepPreview.GetNeedsEffectApproval() {
			plan.preview.RequiresEffectApproval = true
			plan.unapproved = append(plan.unapproved, stepPreview)
		}
	}
	return plan, nil
}

// classifyResumeStep determines the preview record for one Step node ID, its
// ready arrival keys, and its closed gate object key when held solely by a
// closed gate. It returns nil when the Step never ran and has no pending work.
func classifyResumeStep(
	ctx context.Context,
	ws world.WorldState,
	run *s4wave_flowgraph.FlowgraphRun,
	pinnedGraph *s4wave_flowgraph.Flowgraph,
	targetGraph *s4wave_flowgraph.Flowgraph,
	id string,
	noop bool,
	hasCompleted bool,
	hasInFlight bool,
	activeKeys map[string]bool,
	pausedBranches []*s4wave_flowgraph.FlowgraphPausedBranch,
	acceptedArrivals []*s4wave_flowgraph.FlowgraphArrival,
	droppedArrivals uint32,
	decision s4wave_flowgraph.FlowgraphEffectDecision,
	reqExtra uint32,
	captureDecision s4wave_flowgraph.FlowgraphCaptureDecision,
	retriggerReplaced bool,
	staleCaptureSources []string,
	staleSources []string,
) (*s4wave_flowgraph.FlowgraphResumeStepPreview, []string, string, error) {
	// Resolve the Step's pinned and target node definitions.
	newCapture := captureDecision == s4wave_flowgraph.FlowgraphCaptureDecision_FLOWGRAPH_CAPTURE_DECISION_NEW_CAPTURE
	reuseCapture := captureDecision == s4wave_flowgraph.FlowgraphCaptureDecision_FLOWGRAPH_CAPTURE_DECISION_REUSE
	pinnedNode := pinnedGraph.GetNodes()[id]
	targetNode := targetGraph.GetNodes()[id]
	wasStep := pinnedNode.GetTypeId() == s4wave_flowgraph.StepNodeTypeID
	isStep := targetNode.GetTypeId() == s4wave_flowgraph.StepNodeTypeID

	// Resolve effective side effects across pinned and target revisions, including subgraphs.
	pinnedEffect, err := resolveStepEffectiveEffect(ctx, ws, pinnedNode.GetStep(), nil)
	if err != nil {
		return nil, nil, "", err
	}
	targetEffect, err := resolveStepEffectiveEffect(ctx, ws, targetNode.GetStep(), nil)
	if err != nil {
		return nil, nil, "", err
	}
	effect := mergeFlowgraphEffects(pinnedEffect, targetEffect)

	// Detect Step replacement and external acknowledgment or idempotency contract changes.
	replaced := wasStep && isStep && stepDefinitionChanged(pinnedNode, targetNode)
	semanticsChanged, err := stepExternalSemanticsChanged(ctx, ws, pinnedNode, targetNode, pinnedEffect, targetEffect)
	if err != nil {
		return nil, nil, "", err
	}
	if semanticsChanged && effect == nil {
		effect = &s4wave_flowgraph.FlowgraphEffect{
			Kinds:   []s4wave_flowgraph.FlowgraphEffectKind{s4wave_flowgraph.FlowgraphEffectKind_FLOWGRAPH_EFFECT_KIND_EXTERNAL},
			Summary: "external acknowledgment semantics changed",
		}
	}

	// Combine capture provenance, staleness, unknown-receipt guards, and preserved visits.
	capture := mergedStepCapture(pinnedNode.GetStep(), targetNode.GetStep())
	existingCapture := existingCaptureForStep(run, id)
	stale := len(staleSources) > 0 || run.GetStaleNodes()[id] != ""
	receipt := stepReceiptState(run, id, pausedBranches, effect != nil)
	if effect == nil && receipt == s4wave_flowgraph.FlowgraphReceiptState_FLOWGRAPH_RECEIPT_STATE_UNKNOWN {
		effect = &s4wave_flowgraph.FlowgraphEffect{
			Kinds: []s4wave_flowgraph.FlowgraphEffectKind{s4wave_flowgraph.FlowgraphEffectKind_FLOWGRAPH_EFFECT_KIND_EXTERNAL},
		}
	}
	visits := run.GetVisits()[id]
	curVisits := visits.GetCount()

	// Report a Step removed from the target graph as DROPPED.
	if !isStep {
		if !wasStep && !hasCompleted && !hasInFlight && len(pausedBranches) == 0 && droppedArrivals == 0 && visits == nil && existingCapture == nil {
			return nil, nil, "", nil
		}
		return &s4wave_flowgraph.FlowgraphResumeStepPreview{
			NodeId:             id,
			Action:             s4wave_flowgraph.FlowgraphResumeStepAction_FLOWGRAPH_RESUME_STEP_ACTION_DROPPED,
			Reason:             "step removed from target graph",
			Effect:             effect,
			Receipt:            receipt,
			CurrentVisits:      curVisits,
			DroppedArrivals:    droppedArrivals,
			Capture:            capture,
			ExistingCapture:    existingCapture.CloneVT(),
			Stale:              stale,
			StaleDueToCaptures: slices.Clone(staleCaptureSources),
			StaleDueToNodes:    slices.Clone(staleSources),
			Replaced:           replaced,
			SemanticsChanged:   semanticsChanged,
		}, nil, "", nil
	}

	// Compute the Step's effective visit limit under the target graph and request.
	targetStep := targetNode.GetStep()
	effectiveMax := effectiveVisitLimit(targetStep, visits, reqExtra)

	// Build the Step's effective waiting arrivals, including synthetic arrivals
	// for a new standing source or a capture Step explicitly taking a new capture.
	virtualArrivals := acceptedArrivals
	newStandingSource := run.GetStanding() &&
		len(inputPorts(targetGraph, id)) == 0 &&
		(!wasStep || len(inputPorts(pinnedGraph, id)) != 0)
	if newStandingSource {
		virtualArrivals = append(slices.Clone(acceptedArrivals), &s4wave_flowgraph.FlowgraphArrival{NodeId: id})
	}
	var readyKeys []string
	if !noop && !reuseCapture {
		readyKeys = readyArrivalKeys(targetGraph, id, targetStep, virtualArrivals, activeKeys)
		if (newCapture || retriggerReplaced) && len(readyKeys) == 0 {
			synth := captureRetriggerArrivals(run, targetGraph, id)
			if len(synth) != 0 {
				readyKeys = readyArrivalKeys(targetGraph, id, targetStep, append(slices.Clone(virtualArrivals), synth...), activeKeys)
			}
		}
	}

	// Mark downstream dependents of a NEW_CAPTURE as needing recomputation once
	// the fresh capture arrives, applying the same bound, effect, and gate checks.
	staleRerun := len(staleSources) > 0 && len(readyKeys) == 0 && !hasInFlight
	if len(readyKeys) != 0 || staleRerun {
		effectiveKeys := readyKeys
		if len(effectiveKeys) == 0 {
			effectiveKeys = []string{""}
		}
		entry := &s4wave_flowgraph.FlowgraphResumeStepPreview{
			NodeId:             id,
			Effect:             effect,
			Receipt:            receipt,
			CurrentVisits:      curVisits,
			EffectiveMaxVisits: clampUint32(effectiveMax),
			DroppedArrivals:    droppedArrivals,
			Capture:            capture,
			ExistingCapture:    existingCapture.CloneVT(),
			Stale:              stale,
			StaleDueToCaptures: slices.Clone(staleCaptureSources),
			StaleDueToNodes:    slices.Clone(staleSources),
			Replaced:           replaced,
			SemanticsChanged:   semanticsChanged,
		}
		if reason, visitBlocked := stepBlockReason(targetStep, visits, reqExtra); reason != "" {
			entry.Action = s4wave_flowgraph.FlowgraphResumeStepAction_FLOWGRAPH_RESUME_STEP_ACTION_HELD
			entry.Reason = reason
			entry.NeedsExtraVisits = visitBlocked
			return entry, effectiveKeys, "", nil
		}
		if effect != nil && decision == s4wave_flowgraph.FlowgraphEffectDecision_FLOWGRAPH_EFFECT_DECISION_KEEP_PAUSED {
			entry.Action = s4wave_flowgraph.FlowgraphResumeStepAction_FLOWGRAPH_RESUME_STEP_ACTION_HELD
			entry.Reason = "effectful step kept paused"
			return entry, effectiveKeys, "", nil
		}
		if gateKey := strings.TrimSpace(targetStep.GetGateObjectKey()); gateKey != "" {
			snap, err := lookupGateSnapshot(ctx, ws, gateKey)
			if err != nil {
				return nil, nil, "", err
			}
			if !snap.open {
				entry.Action = s4wave_flowgraph.FlowgraphResumeStepAction_FLOWGRAPH_RESUME_STEP_ACTION_HELD
				entry.Reason = snap.reason
				return entry, effectiveKeys, gateKey, nil
			}
		}
		entry.Action = s4wave_flowgraph.FlowgraphResumeStepAction_FLOWGRAPH_RESUME_STEP_ACTION_RERUN
		switch {
		case newCapture:
			entry.Reason = "new capture requested"
		case semanticsChanged:
			entry.Reason = "external acknowledgment semantics changed"
		case retriggerReplaced:
			entry.Reason = "step definition changed"
		case len(staleCaptureSources) > 0:
			entry.Reason = "stale: new capture requested on " + strings.Join(staleCaptureSources, ", ")
		case len(staleSources) > 0:
			entry.Reason = "stale: upstream step changed (" + strings.Join(staleSources, ", ") + ")"
		case len(pausedBranches) != 0:
			entry.Reason = pausedBranches[0].GetReason()
		case newStandingSource:
			entry.Reason = "new source step in target graph"
		default:
			entry.Reason = "ready arrivals waiting"
		}
		if effect != nil && decision != s4wave_flowgraph.FlowgraphEffectDecision_FLOWGRAPH_EFFECT_DECISION_APPROVE_RERUN {
			entry.NeedsEffectApproval = true
		}
		return entry, effectiveKeys, "", nil
	}

	// Classify non-ready Steps: in-flight, reused, dropped pending arrivals, or held.
	switch {
	case hasInFlight:
		return &s4wave_flowgraph.FlowgraphResumeStepPreview{
			NodeId:             id,
			Action:             s4wave_flowgraph.FlowgraphResumeStepAction_FLOWGRAPH_RESUME_STEP_ACTION_IN_FLIGHT,
			Reason:             "activation currently running",
			Effect:             effect,
			Receipt:            receipt,
			CurrentVisits:      curVisits,
			EffectiveMaxVisits: clampUint32(effectiveMax),
			DroppedArrivals:    droppedArrivals,
			Capture:            capture,
			ExistingCapture:    existingCapture.CloneVT(),
			Stale:              stale,
			StaleDueToCaptures: slices.Clone(staleCaptureSources),
			StaleDueToNodes:    slices.Clone(staleSources),
			Replaced:           replaced,
			SemanticsChanged:   semanticsChanged,
		}, nil, "", nil
	case hasCompleted || reuseCapture:
		reason := "prior output reused"
		if existingCapture != nil {
			reason = "prior capture reused"
		}
		return &s4wave_flowgraph.FlowgraphResumeStepPreview{
			NodeId:             id,
			Action:             s4wave_flowgraph.FlowgraphResumeStepAction_FLOWGRAPH_RESUME_STEP_ACTION_REUSED,
			Reason:             reason,
			Effect:             effect,
			Receipt:            receipt,
			CurrentVisits:      curVisits,
			EffectiveMaxVisits: clampUint32(effectiveMax),
			DroppedArrivals:    droppedArrivals,
			Capture:            capture,
			ExistingCapture:    existingCapture.CloneVT(),
			Stale:              stale,
			StaleDueToCaptures: slices.Clone(staleCaptureSources),
			StaleDueToNodes:    slices.Clone(staleSources),
			Replaced:           replaced,
			SemanticsChanged:   semanticsChanged,
		}, nil, "", nil
	case droppedArrivals > 0:
		return &s4wave_flowgraph.FlowgraphResumeStepPreview{
			NodeId:             id,
			Action:             s4wave_flowgraph.FlowgraphResumeStepAction_FLOWGRAPH_RESUME_STEP_ACTION_DROPPED,
			Reason:             "waiting arrivals no longer accepted by target graph",
			Effect:             effect,
			Receipt:            receipt,
			CurrentVisits:      curVisits,
			EffectiveMaxVisits: clampUint32(effectiveMax),
			DroppedArrivals:    droppedArrivals,
			Capture:            capture,
			ExistingCapture:    existingCapture.CloneVT(),
			Stale:              stale,
			StaleDueToCaptures: slices.Clone(staleCaptureSources),
			StaleDueToNodes:    slices.Clone(staleSources),
			Replaced:           replaced,
			SemanticsChanged:   semanticsChanged,
		}, nil, "", nil
	case len(pausedBranches) > 0:
		return &s4wave_flowgraph.FlowgraphResumeStepPreview{
			NodeId:             id,
			Action:             s4wave_flowgraph.FlowgraphResumeStepAction_FLOWGRAPH_RESUME_STEP_ACTION_HELD,
			Reason:             pausedBranches[0].GetReason(),
			Effect:             effect,
			Receipt:            receipt,
			CurrentVisits:      curVisits,
			EffectiveMaxVisits: clampUint32(effectiveMax),
			DroppedArrivals:    droppedArrivals,
			Capture:            capture,
			ExistingCapture:    existingCapture.CloneVT(),
			Stale:              stale,
			StaleDueToCaptures: slices.Clone(staleCaptureSources),
			StaleDueToNodes:    slices.Clone(staleSources),
			Replaced:           replaced,
			SemanticsChanged:   semanticsChanged,
		}, nil, "", nil
	default:
		return nil, nil, "", nil
	}
}

// collectResumeStepIDs returns the sorted union of Step node IDs referenced by
// pinnedGraph, targetGraph, and run.
func collectResumeStepIDs(
	run *s4wave_flowgraph.FlowgraphRun,
	pinnedGraph *s4wave_flowgraph.Flowgraph,
	targetGraph *s4wave_flowgraph.Flowgraph,
) []string {
	// Include every Step declared in either the pinned or target graph.
	ids := make(map[string]struct{})
	for id, node := range pinnedGraph.GetNodes() {
		if node.GetTypeId() == s4wave_flowgraph.StepNodeTypeID {
			ids[id] = struct{}{}
		}
	}
	for id, node := range targetGraph.GetNodes() {
		if node.GetTypeId() == s4wave_flowgraph.StepNodeTypeID {
			ids[id] = struct{}{}
		}
	}

	// Include every Step referenced by the run's activations, arrivals, pauses, or visits.
	for _, act := range run.GetActivations() {
		ids[act.GetNodeId()] = struct{}{}
	}
	for id := range run.GetSettled() {
		ids[id] = struct{}{}
	}
	for _, arrival := range run.GetArrivals() {
		ids[arrival.GetNodeId()] = struct{}{}
	}
	for _, branch := range run.GetPausedBranches() {
		ids[branch.GetNodeId()] = struct{}{}
	}
	for id := range run.GetVisits() {
		ids[id] = struct{}{}
	}
	return slices.Sorted(maps.Keys(ids))
}

// mergeFlowgraphEffects combines two normalized FlowgraphEffect records into
// canonical enum order so removing an effect flag cannot mask an effectful Step.
func mergeFlowgraphEffects(pe, te *s4wave_flowgraph.FlowgraphEffect) *s4wave_flowgraph.FlowgraphEffect {
	// Return immediately when at most one side declares an effect.
	if pe == nil {
		return te.CloneVT()
	}
	if te == nil {
		return pe.CloneVT()
	}

	// Merge effect kinds from both declarations into canonical enum order.
	var kinds [4]bool
	for _, k := range pe.GetKinds() {
		if k > 0 && int(k) < len(kinds) {
			kinds[k] = true
		}
	}
	for _, k := range te.GetKinds() {
		if k > 0 && int(k) < len(kinds) {
			kinds[k] = true
		}
	}

	// Prefer the target summary and emit the deduplicated effect kinds.
	summary := cmp.Or(te.GetSummary(), pe.GetSummary())
	out := &s4wave_flowgraph.FlowgraphEffect{Summary: summary}
	for _, kind := range []s4wave_flowgraph.FlowgraphEffectKind{
		s4wave_flowgraph.FlowgraphEffectKind_FLOWGRAPH_EFFECT_KIND_MODEL,
		s4wave_flowgraph.FlowgraphEffectKind_FLOWGRAPH_EFFECT_KIND_SPEND,
		s4wave_flowgraph.FlowgraphEffectKind_FLOWGRAPH_EFFECT_KIND_EXTERNAL,
	} {
		if kinds[kind] {
			out.Kinds = append(out.Kinds, kind)
		}
	}
	return out
}

// resolveStepEffectiveEffect returns step's effective side effect, recursively
// inspecting any composite child Flowgraph so effectful inner Steps cannot
// bypass fresh-authority checks on resume.
func resolveStepEffectiveEffect(
	ctx context.Context,
	ws world.WorldState,
	step *s4wave_flowgraph.FlowgraphStep,
	visited map[string]bool,
) (*s4wave_flowgraph.FlowgraphEffect, error) {
	// Start with any explicit, model, or spend effect on this Step.
	eff := step.EffectiveEffect()
	childKey := strings.TrimSpace(step.GetCompositeFlowgraphKey())
	if childKey == "" || visited[childKey] {
		return eff, nil
	}

	// Read the composite child graph; treat a missing child as non-fatal during preview.
	childSnap, err := s4wave_flowgraph.ReadFlowgraph(ctx, ws, childKey)
	if errors.Is(err, world.ErrObjectNotFound) {
		return eff, nil
	}
	if err != nil {
		return nil, err
	}
	nextVisited := maps.Clone(visited)
	if nextVisited == nil {
		nextVisited = make(map[string]bool, 1)
	}
	nextVisited[childKey] = true

	// Fold every inner Step's effective effect into the parent composite Step.
	childNodes := childSnap.GetState().GetNodes()
	for _, innerID := range slices.Sorted(maps.Keys(childNodes)) {
		innerEff, err := resolveStepEffectiveEffect(ctx, ws, childNodes[innerID].GetStep(), nextVisited)
		if err != nil {
			return nil, err
		}
		eff = mergeFlowgraphEffects(eff, innerEff)
	}
	return eff, nil
}

// stepDefinitionChanged reports whether a Step's executable target, composite
// subgraph reference, parameters, or declared effect changed between revisions.
func stepDefinitionChanged(pinnedNode, targetNode *s4wave_flowgraph.FlowgraphNode) bool {
	// Require Step definitions on both revisions before comparing executable fields.
	if pinnedNode == nil || targetNode == nil {
		return false
	}
	ps, ts := pinnedNode.GetStep(), targetNode.GetStep()
	if ps == nil || ts == nil {
		return false
	}

	// Compare composite subgraph key, Forge target, parameters, and declared effect.
	if strings.TrimSpace(ps.GetCompositeFlowgraphKey()) != strings.TrimSpace(ts.GetCompositeFlowgraphKey()) {
		return true
	}
	if !ps.GetTarget().EqualVT(ts.GetTarget()) {
		return true
	}
	if !maps.Equal(pinnedNode.GetParameters(), targetNode.GetParameters()) {
		return true
	}
	if !ps.GetEffect().EqualVT(ts.GetEffect()) {
		return true
	}
	return false
}

// stepExternalSemanticsChanged reports whether replacing pinnedNode with
// targetNode changed its external effect, acknowledgment, or idempotency
// contract (directly or inside a replaced composite subgraph).
func stepExternalSemanticsChanged(
	ctx context.Context,
	ws world.WorldState,
	pinnedNode, targetNode *s4wave_flowgraph.FlowgraphNode,
	pinnedEffect, targetEffect *s4wave_flowgraph.FlowgraphEffect,
) (bool, error) {
	// Ignore non-Steps or removed Steps.
	if pinnedNode.GetTypeId() != s4wave_flowgraph.StepNodeTypeID ||
		targetNode.GetTypeId() != s4wave_flowgraph.StepNodeTypeID {
		return false, nil
	}

	// Detect changed effective effects (added, removed, or re-categorized).
	if !pinnedEffect.EqualVT(targetEffect) {
		return true, nil
	}

	// Compare external acknowledgment and idempotency contracts across nodes and subgraphs.
	pinnedContract, err := collectNodeAckContractForResume(ctx, ws, pinnedNode, nil)
	if err != nil {
		return false, err
	}
	targetContract, err := collectNodeAckContractForResume(ctx, ws, targetNode, nil)
	if err != nil {
		return false, err
	}
	if pinnedContract != targetContract {
		return true, nil
	}

	// Replacing an effectful composite subgraph with a different subgraph always
	// requires fresh authority rather than treating the swap as equivalent.
	pinnedComp := strings.TrimSpace(pinnedNode.GetStep().GetCompositeFlowgraphKey())
	targetComp := strings.TrimSpace(targetNode.GetStep().GetCompositeFlowgraphKey())
	if pinnedComp != targetComp && (pinnedEffect != nil || targetEffect != nil) {
		return true, nil
	}
	return false, nil
}

// collectNodeAckContractForResume gathers the external ack contract for resume
// planning, tolerating a missing composite child graph while still failing on
// World read errors.
func collectNodeAckContractForResume(
	ctx context.Context,
	ws world.WorldState,
	node *s4wave_flowgraph.FlowgraphNode,
	visited map[string]bool,
) (nodeAckContract, error) {
	contract, err := collectNodeAckContract(ctx, ws, node, visited)
	if errors.Is(err, world.ErrObjectNotFound) {
		return contract, nil
	}
	return contract, err
}

// stepReceiptState derives the latest relevant receipt state for nodeID. An
// effectful activation that ended without a confirmed output is treated as
// UNKNOWN (possibly already performed).
func stepReceiptState(
	run *s4wave_flowgraph.FlowgraphRun,
	nodeID string,
	pausedBranches []*s4wave_flowgraph.FlowgraphPausedBranch,
	effectful bool,
) s4wave_flowgraph.FlowgraphReceiptState {
	// Any paused branch with an unknown receipt immediately marks the Step unknown.
	for _, branch := range pausedBranches {
		if branch.GetReceipt() == s4wave_flowgraph.FlowgraphReceiptState_FLOWGRAPH_RECEIPT_STATE_UNKNOWN {
			return s4wave_flowgraph.FlowgraphReceiptState_FLOWGRAPH_RECEIPT_STATE_UNKNOWN
		}
	}

	// Track the latest completed activation's receipt per arrival key, including
	// standing-run activations moved into run.Settled.
	byKey := make(map[string]s4wave_flowgraph.FlowgraphReceiptState)
	for _, act := range run.GetActivations() {
		if act.GetNodeId() != nodeID || !act.GetDone() {
			continue
		}
		if state := activationReceiptState(act, effectful); state != s4wave_flowgraph.FlowgraphReceiptState_FLOWGRAPH_RECEIPT_STATE_UNSPECIFIED {
			byKey[act.GetKey()] = state
		}
	}
	if settled := run.GetSettled()[nodeID]; settled != nil && settled.GetDone() {
		if _, exists := byKey[settled.GetKey()]; !exists {
			if state := activationReceiptState(settled, effectful); state != s4wave_flowgraph.FlowgraphReceiptState_FLOWGRAPH_RECEIPT_STATE_UNSPECIFIED {
				byKey[settled.GetKey()] = state
			}
		}
	}

	// Report UNKNOWN if any key's latest activation is unknown, else CONFIRMED.
	var confirmed bool
	for _, state := range byKey {
		if state == s4wave_flowgraph.FlowgraphReceiptState_FLOWGRAPH_RECEIPT_STATE_UNKNOWN {
			return s4wave_flowgraph.FlowgraphReceiptState_FLOWGRAPH_RECEIPT_STATE_UNKNOWN
		}
		if state == s4wave_flowgraph.FlowgraphReceiptState_FLOWGRAPH_RECEIPT_STATE_CONFIRMED {
			confirmed = true
		}
	}
	if confirmed {
		return s4wave_flowgraph.FlowgraphReceiptState_FLOWGRAPH_RECEIPT_STATE_CONFIRMED
	}
	return s4wave_flowgraph.FlowgraphReceiptState_FLOWGRAPH_RECEIPT_STATE_UNSPECIFIED
}

// activationReceiptState returns act's explicit receipt state, inferring
// CONFIRMED when an output was routed or UNKNOWN when an effectful activation
// ended without a confirmed output.
func activationReceiptState(
	act *s4wave_flowgraph.FlowgraphActivation,
	effectful bool,
) s4wave_flowgraph.FlowgraphReceiptState {
	if state := act.GetReceipt(); state != s4wave_flowgraph.FlowgraphReceiptState_FLOWGRAPH_RECEIPT_STATE_UNSPECIFIED {
		return state
	}
	if act.GetOutput() != "" {
		return s4wave_flowgraph.FlowgraphReceiptState_FLOWGRAPH_RECEIPT_STATE_CONFIRMED
	}
	if effectful {
		return s4wave_flowgraph.FlowgraphReceiptState_FLOWGRAPH_RECEIPT_STATE_UNKNOWN
	}
	return s4wave_flowgraph.FlowgraphReceiptState_FLOWGRAPH_RECEIPT_STATE_UNSPECIFIED
}

// readyArrivalKeys returns every arrival key in arrival order that satisfies
// all required input ports of nodeID in targetGraph without an active
// in-flight activation, matching parkReadyBranchesForGate.
func readyArrivalKeys(
	targetGraph *s4wave_flowgraph.Flowgraph,
	nodeID string,
	step *s4wave_flowgraph.FlowgraphStep,
	arrivals []*s4wave_flowgraph.FlowgraphArrival,
	activeKeys map[string]bool,
) []string {
	// Resolve the required ports using the same rule as runner.ready.
	if len(arrivals) == 0 {
		return nil
	}
	ports := inputPorts(targetGraph, nodeID)
	if len(ports) == 0 {
		hasStart := false
		for _, arrival := range arrivals {
			if arrival.GetPort() == "" {
				hasStart = true
				break
			}
		}
		if !hasStart {
			if declared := declaredInputPorts(targetGraph.GetNodes()[nodeID]); len(declared) > 0 {
				ports = declared
			}
		}
		if len(ports) == 0 {
			ports = []string{""}
		}
	}

	// Group available ports by arrival key (empty key for unkeyed Steps) in arrival order.
	var order []string
	seen := make(map[string]map[string]bool)
	for _, arrival := range arrivals {
		var key string
		if step.GetKeyed() {
			key = arrival.GetKey()
			if activeKeys[key] {
				continue
			}
		}
		byPort := seen[key]
		if byPort == nil {
			byPort = make(map[string]bool, len(ports))
			seen[key] = byPort
			order = append(order, key)
		}
		byPort[arrival.GetPort()] = true
	}

	// Collect every key whose arrivals cover all required ports.
	var ready []string
	for _, key := range order {
		complete := true
		for _, port := range ports {
			if !seen[key][port] {
				complete = false
				break
			}
		}
		if complete {
			ready = append(ready, key)
		}
	}
	return ready
}

// effectiveVisitLimit computes the Step's visit limit including persisted and
// requested extra visits, or zero when max_visits is unlimited.
func effectiveVisitLimit(
	step *s4wave_flowgraph.FlowgraphStep,
	visits *s4wave_flowgraph.FlowgraphVisits,
	reqExtra uint32,
) uint64 {
	limit := step.GetBound().GetMaxVisits()
	if limit == 0 {
		return 0
	}
	return uint64(limit) + uint64(visits.GetExtraVisits()) + uint64(reqExtra)
}

// stepBlockReason checks target validity and visit/spend bounds for step under
// visits plus reqExtra. It returns the pause reason and whether the visit bound
// caused the block.
func stepBlockReason(
	step *s4wave_flowgraph.FlowgraphStep,
	visits *s4wave_flowgraph.FlowgraphVisits,
	reqExtra uint32,
) (string, bool) {
	// Require an executable Target unless this Step runs a composite Flowgraph.
	if step.GetCompositeFlowgraphKey() == "" {
		if step.GetTarget().SizeVT() == 0 {
			return "step has no target", false
		}
		if err := step.GetTarget().Validate(); err != nil {
			return "step target: " + err.Error(), false
		}
	}

	// Pause at the Step's visit or spend bound.
	if limit := effectiveVisitLimit(step, visits, reqExtra); limit != 0 && uint64(visits.GetCount()) >= limit {
		return "step reached its bound of " + strconv.FormatUint(limit, 10) + " visits", true
	}
	if limit := step.GetBound().GetMaxSpend(); limit != 0 && visits.GetSpend() >= limit {
		return "step reached its bound of " + strconv.FormatUint(limit, 10) + " spend", false
	}
	return "", false
}

// addExtraVisits adds extra to visits.ExtraVisits with uint32 saturation.
func addExtraVisits(visits *s4wave_flowgraph.FlowgraphVisits, extra uint32) {
	sum := uint64(visits.GetExtraVisits()) + uint64(extra)
	visits.ExtraVisits = clampUint32(sum)
}

// clampUint32 clamps v to math.MaxUint32.
func clampUint32(v uint64) uint32 {
	if v > math.MaxUint32 {
		return math.MaxUint32
	}
	return uint32(v)
}

// validateCaptureDecisions validates per-capture reuse vs new-capture choices
// and returns the sets of NEW_CAPTURE and explicit REUSE Step node IDs.
func validateCaptureDecisions(
	run *s4wave_flowgraph.FlowgraphRun,
	pinnedGraph *s4wave_flowgraph.Flowgraph,
	targetGraph *s4wave_flowgraph.Flowgraph,
	decisions map[string]s4wave_flowgraph.FlowgraphCaptureDecision,
) (map[string]bool, map[string]bool, error) {
	// Validate each per-capture choice in deterministic node ID order.
	newCaptures := make(map[string]bool)
	reuseCaptures := make(map[string]bool)
	for _, nodeID := range slices.Sorted(maps.Keys(decisions)) {
		decision := decisions[nodeID]
		switch decision {
		case s4wave_flowgraph.FlowgraphCaptureDecision_FLOWGRAPH_CAPTURE_DECISION_UNSPECIFIED:
			continue
		case s4wave_flowgraph.FlowgraphCaptureDecision_FLOWGRAPH_CAPTURE_DECISION_REUSE,
			s4wave_flowgraph.FlowgraphCaptureDecision_FLOWGRAPH_CAPTURE_DECISION_NEW_CAPTURE:
		default:
			return nil, nil, errors.Errorf("invalid capture decision %v for step %q", decision, nodeID)
		}

		// Require the named Step to be declared or recorded as a capture.
		pinnedStep := pinnedGraph.GetNodes()[nodeID].GetStep()
		targetNode := targetGraph.GetNodes()[nodeID]
		existing := existingCaptureForStep(run, nodeID)
		if !pinnedStep.IsCapture() && !targetNode.GetStep().IsCapture() && existing == nil {
			return nil, nil, errors.Errorf("step %q is not a capture step", nodeID)
		}
		if decision == s4wave_flowgraph.FlowgraphCaptureDecision_FLOWGRAPH_CAPTURE_DECISION_REUSE {
			if existing == nil {
				return nil, nil, errors.Errorf("capture step %q has no prior capture to reuse", nodeID)
			}
			reuseCaptures[nodeID] = true
			continue
		}
		if targetNode.GetTypeId() != s4wave_flowgraph.StepNodeTypeID {
			return nil, nil, errors.Errorf("cannot take a new capture for removed step %q", nodeID)
		}
		newCaptures[nodeID] = true
	}
	return newCaptures, reuseCaptures, nil
}

// mergedStepCapture returns the target capture declaration, falling back to
// the pinned capture declaration when absent.
func mergedStepCapture(pinned, target *s4wave_flowgraph.FlowgraphStep) *s4wave_flowgraph.FlowgraphCapture {
	if target.IsCapture() {
		return target.GetCapture().CloneVT()
	}
	if pinned.IsCapture() {
		return pinned.GetCapture().CloneVT()
	}
	return nil
}

// existingCaptureForStep returns the latest recorded capture provenance for
// nodeID from run.Captures or its activations, or nil when none exists.
func existingCaptureForStep(run *s4wave_flowgraph.FlowgraphRun, nodeID string) *s4wave_flowgraph.FlowgraphCaptureRecord {
	if rec := run.GetCaptures()[nodeID]; rec.IsRecorded() {
		return rec
	}
	if settled := run.GetSettled()[nodeID]; settled.GetCapture().IsRecorded() {
		return settled.GetCapture()
	}
	for _, act := range slices.Backward(run.GetActivations()) {
		if act.GetNodeId() == nodeID && act.GetCapture().IsRecorded() {
			return act.GetCapture()
		}
	}
	return nil
}

// collectStaleDependents walks downstream Step connections from each capture
// in newCaptures and returns each reachable dependent mapped to the sorted
// capture Step node IDs that invalidated it.
func collectStaleDependents(
	targetGraph *s4wave_flowgraph.Flowgraph,
	newCaptures map[string]bool,
) map[string][]string {
	// Walk outgoing Step connections from each active new capture.
	if len(newCaptures) == 0 {
		return nil
	}
	staleSets := make(map[string]map[string]bool)
	for _, capID := range slices.Sorted(maps.Keys(newCaptures)) {
		queue := []string{capID}
		visited := map[string]bool{capID: true}
		for len(queue) > 0 {
			cur := queue[0]
			queue = queue[1:]
			for _, conn := range outgoing(targetGraph, cur) {
				nextID := conn.GetInputNode()
				if visited[nextID] {
					continue
				}
				visited[nextID] = true
				if staleSets[nextID] == nil {
					staleSets[nextID] = make(map[string]bool)
				}
				staleSets[nextID][capID] = true
				queue = append(queue, nextID)
			}
		}
	}
	out := make(map[string][]string, len(staleSets))
	for depID, sources := range staleSets {
		out[depID] = slices.Sorted(maps.Keys(sources))
	}
	return out
}

// captureRetriggerArrivals returns the arrivals needed to re-trigger capture
// Step nodeID on targetGraph: a start arrival when it has no connected inputs,
// or the accepted cloned inputs of its latest activation otherwise.
func captureRetriggerArrivals(
	run *s4wave_flowgraph.FlowgraphRun,
	targetGraph *s4wave_flowgraph.Flowgraph,
	nodeID string,
) []*s4wave_flowgraph.FlowgraphArrival {
	if len(inputPorts(targetGraph, nodeID)) == 0 {
		return []*s4wave_flowgraph.FlowgraphArrival{{NodeId: nodeID}}
	}
	for _, act := range slices.Backward(run.GetActivations()) {
		if act.GetNodeId() != nodeID || len(act.GetInputs()) == 0 {
			continue
		}
		var out []*s4wave_flowgraph.FlowgraphArrival
		for _, in := range act.GetInputs() {
			if accepts(targetGraph, in) {
				out = append(out, in.CloneVT())
			}
		}
		if len(out) != 0 {
			return out
		}
	}
	return nil
}

// arrivalDroppedByInvalidation reports whether arrival must be dropped on
// resume because it targets a reused capture or came from an upstream Step
// invalidated by a new capture or Step replacement.
func arrivalDroppedByInvalidation(
	arrival *s4wave_flowgraph.FlowgraphArrival,
	nodeStates map[string]resumeNodeInvalidation,
	staleByNode map[string][]string,
) bool {
	// Drop arrivals aimed at captures the caller explicitly chose to reuse.
	if nodeStates[arrival.GetNodeId()] == resumeNodeReuseCapture {
		return true
	}

	// Drop arrivals emitted by new captures, replaced Steps, or stale dependents.
	from := arrival.GetFromNode()
	if from == "" {
		return false
	}
	switch nodeStates[from] {
	case resumeNodeNewCapture, resumeNodeReplaced:
		return true
	case resumeNodeKeep, resumeNodeReuseCapture, resumeNodeHeldReplaced:
		return len(staleByNode[from]) > 0
	default:
		return len(staleByNode[from]) > 0
	}
}
