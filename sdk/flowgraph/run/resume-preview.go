package flowgraph_run

import (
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
	// noop is true when a non-standing running run has no paused branches.
	noop bool
}

// PreviewResume compares a run's pinned Flowgraph revision with the
// Flowgraph's current revision and lists the Steps that would rerun, be
// reused, be dropped, stay held, or continue in flight without mutating state.
func PreviewResume(
	ctx context.Context,
	ws world.WorldState,
	req *s4wave_flowgraph.PreviewFlowgraphRunResumeRequest,
) (*s4wave_flowgraph.PreviewFlowgraphRunResumeResponse, error) {
	// Read the run, its pinned graph, and the Flowgraph's current revision.
	obj, run, pinnedGraph, err := readRun(ctx, ws, req.GetRunKey())
	defer world.ReleaseObjectState(obj)
	if err != nil {
		return nil, err
	}
	targetSnapshot, err := s4wave_flowgraph.ReadFlowgraph(ctx, ws, run.GetFlowgraphKey())
	if err != nil {
		return nil, err
	}

	// Compute the shared resume plan without modifying any World state.
	plan, err := planResume(ctx, ws, run, pinnedGraph, targetSnapshot, req.GetEffectDecisions(), req.GetExtraVisits())
	if err != nil {
		return nil, err
	}
	return plan.preview, nil
}

// planResume computes the deterministic per-Step actions for resuming run from
// pinnedGraph onto targetSnapshot under effectDecisions and extraVisits.
func planResume(
	ctx context.Context,
	ws world.WorldState,
	run *s4wave_flowgraph.FlowgraphRun,
	pinnedGraph *s4wave_flowgraph.Flowgraph,
	targetSnapshot *s4wave_flowgraph.FlowgraphSnapshot,
	effectDecisions map[string]s4wave_flowgraph.FlowgraphEffectDecision,
	extraVisits map[string]uint32,
) (*resumePlan, error) {
	// Validate the run's lifecycle state and every supplied effect decision.
	var noop bool
	switch run.GetState() {
	case s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_PAUSED:
	case s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_RUNNING:
		if !run.GetStanding() && len(run.GetPausedBranches()) == 0 {
			noop = true
		}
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

	// Index the run's completed, settled, and in-flight activations per Step.
	targetGraph := targetSnapshot.GetState()
	candidates := collectResumeStepIDs(run, pinnedGraph, targetGraph)
	hasCompleted := make(map[string]bool)
	hasInFlight := make(map[string]bool)
	activeKeys := make(map[string]map[string]bool)
	for _, act := range run.GetActivations() {
		id := act.GetNodeId()
		if !act.GetDone() {
			hasInFlight[id] = true
			if activeKeys[id] == nil {
				activeKeys[id] = make(map[string]bool)
			}
			activeKeys[id][act.GetKey()] = true
			continue
		}
		if act.GetOutput() != "" {
			hasCompleted[id] = true
		}
	}
	for id, settled := range run.GetSettled() {
		if settled.GetDone() && settled.GetOutput() != "" {
			hasCompleted[id] = true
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

	// Classify each candidate Step in deterministic node ID order.
	plan := &resumePlan{
		preview: &s4wave_flowgraph.PreviewFlowgraphRunResumeResponse{
			PinnedRevision: run.GetFlowgraphRevision(),
			TargetRevision: targetSnapshot.GetRevision(),
		},
		stepByID:    make(map[string]*s4wave_flowgraph.FlowgraphResumeStepPreview, len(candidates)),
		heldKeys:    make(map[string][]string),
		heldGateKey: make(map[string]string),
		noop:        noop,
	}
	for _, id := range candidates {
		stepPreview, readyKeys, gateKey, err := classifyResumeStep(
			ctx,
			ws,
			run,
			pinnedGraph,
			targetGraph,
			id,
			noop,
			hasCompleted[id],
			hasInFlight[id],
			activeKeys[id],
			pausedByNode[id],
			acceptedByNode[id],
			droppedByNode[id],
			effectDecisions[id],
			extraVisits[id],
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
) (*s4wave_flowgraph.FlowgraphResumeStepPreview, []string, string, error) {
	// Resolve the Step's pinned and target node definitions.
	pinnedNode := pinnedGraph.GetNodes()[id]
	targetNode := targetGraph.GetNodes()[id]
	wasStep := pinnedNode.GetTypeId() == s4wave_flowgraph.StepNodeTypeID
	isStep := targetNode.GetTypeId() == s4wave_flowgraph.StepNodeTypeID

	// Combine effect declarations, receipt state, and preserved visit counts.
	effect := mergedStepEffect(pinnedNode.GetStep(), targetNode.GetStep())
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
		if !wasStep && !hasCompleted && !hasInFlight && len(pausedBranches) == 0 && droppedArrivals == 0 && visits == nil {
			return nil, nil, "", nil
		}
		return &s4wave_flowgraph.FlowgraphResumeStepPreview{
			NodeId:          id,
			Action:          s4wave_flowgraph.FlowgraphResumeStepAction_FLOWGRAPH_RESUME_STEP_ACTION_DROPPED,
			Reason:          "step removed from target graph",
			Effect:          effect,
			Receipt:         receipt,
			CurrentVisits:   curVisits,
			DroppedArrivals: droppedArrivals,
		}, nil, "", nil
	}

	// Compute the Step's effective visit limit under the target graph and request.
	targetStep := targetNode.GetStep()
	effectiveMax := effectiveVisitLimit(targetStep, visits, reqExtra)

	// Build the Step's effective waiting arrivals, including a synthetic start
	// arrival for a source Step newly added to a standing run.
	virtualArrivals := acceptedArrivals
	newStandingSource := run.GetStanding() &&
		len(inputPorts(targetGraph, id)) == 0 &&
		(!wasStep || len(inputPorts(pinnedGraph, id)) != 0)
	if newStandingSource {
		virtualArrivals = append(slices.Clone(acceptedArrivals), &s4wave_flowgraph.FlowgraphArrival{NodeId: id})
	}
	var readyKeys []string
	if !noop {
		readyKeys = readyArrivalKeys(targetGraph, id, targetStep, virtualArrivals, activeKeys)
	}

	// Classify ready Steps into HELD (bound/keep-paused/gate) or RERUN.
	// Check KEEP_PAUSED before closed gates so opening a gate never releases
	// an effectful Step the caller explicitly kept paused.
	if len(readyKeys) != 0 {
		entry := &s4wave_flowgraph.FlowgraphResumeStepPreview{
			NodeId:             id,
			Effect:             effect,
			Receipt:            receipt,
			CurrentVisits:      curVisits,
			EffectiveMaxVisits: clampUint32(effectiveMax),
			DroppedArrivals:    droppedArrivals,
		}
		if reason, visitBlocked := stepBlockReason(targetStep, visits, reqExtra); reason != "" {
			entry.Action = s4wave_flowgraph.FlowgraphResumeStepAction_FLOWGRAPH_RESUME_STEP_ACTION_HELD
			entry.Reason = reason
			entry.NeedsExtraVisits = visitBlocked
			return entry, readyKeys, "", nil
		}
		if effect != nil && decision == s4wave_flowgraph.FlowgraphEffectDecision_FLOWGRAPH_EFFECT_DECISION_KEEP_PAUSED {
			entry.Action = s4wave_flowgraph.FlowgraphResumeStepAction_FLOWGRAPH_RESUME_STEP_ACTION_HELD
			entry.Reason = "effectful step kept paused"
			return entry, readyKeys, "", nil
		}
		if gateKey := strings.TrimSpace(targetStep.GetGateObjectKey()); gateKey != "" {
			snap, err := lookupGateSnapshot(ctx, ws, gateKey)
			if err != nil {
				return nil, nil, "", err
			}
			if !snap.open {
				entry.Action = s4wave_flowgraph.FlowgraphResumeStepAction_FLOWGRAPH_RESUME_STEP_ACTION_HELD
				entry.Reason = snap.reason
				return entry, readyKeys, gateKey, nil
			}
		}
		entry.Action = s4wave_flowgraph.FlowgraphResumeStepAction_FLOWGRAPH_RESUME_STEP_ACTION_RERUN
		switch {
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
		return entry, readyKeys, "", nil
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
		}, nil, "", nil
	case hasCompleted:
		return &s4wave_flowgraph.FlowgraphResumeStepPreview{
			NodeId:             id,
			Action:             s4wave_flowgraph.FlowgraphResumeStepAction_FLOWGRAPH_RESUME_STEP_ACTION_REUSED,
			Reason:             "prior output reused",
			Effect:             effect,
			Receipt:            receipt,
			CurrentVisits:      curVisits,
			EffectiveMaxVisits: clampUint32(effectiveMax),
			DroppedArrivals:    droppedArrivals,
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

// mergedStepEffect combines effect declarations from pinned and target Step
// revisions so removing an effect flag in an edit cannot mask an effectful
// attempt that already ran.
func mergedStepEffect(pinned, target *s4wave_flowgraph.FlowgraphStep) *s4wave_flowgraph.FlowgraphEffect {
	// Return immediately when at most one revision declares an effect.
	pe, te := pinned.EffectiveEffect(), target.EffectiveEffect()
	if pe == nil {
		return te
	}
	if te == nil {
		return pe
	}

	// Merge effect kinds from both revisions into canonical enum order.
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
	summary := te.GetSummary()
	if summary == "" {
		summary = pe.GetSummary()
	}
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

	// Track the latest completed activation's receipt per arrival key.
	byKey := make(map[string]s4wave_flowgraph.FlowgraphReceiptState)
	for _, act := range run.GetActivations() {
		if act.GetNodeId() != nodeID || !act.GetDone() {
			continue
		}
		state := act.GetReceipt()
		if state == s4wave_flowgraph.FlowgraphReceiptState_FLOWGRAPH_RECEIPT_STATE_UNSPECIFIED {
			if act.GetOutput() != "" {
				state = s4wave_flowgraph.FlowgraphReceiptState_FLOWGRAPH_RECEIPT_STATE_CONFIRMED
			} else if effectful {
				state = s4wave_flowgraph.FlowgraphReceiptState_FLOWGRAPH_RECEIPT_STATE_UNKNOWN
			}
		}
		if state != s4wave_flowgraph.FlowgraphReceiptState_FLOWGRAPH_RECEIPT_STATE_UNSPECIFIED {
			byKey[act.GetKey()] = state
		}
	}
	if settled := run.GetSettled()[nodeID]; settled != nil && settled.GetDone() && settled.GetOutput() != "" {
		if _, exists := byKey[settled.GetKey()]; !exists {
			byKey[settled.GetKey()] = s4wave_flowgraph.FlowgraphReceiptState_FLOWGRAPH_RECEIPT_STATE_CONFIRMED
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
