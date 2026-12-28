package flowgraph_run

import (
	"bytes"
	"cmp"
	"context"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/world"
	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
)

// RuleActionSink receives live downstream actions emitted by an enabled rule.
// PreviewRuleOnRecording never calls any RuleActionSink.
type RuleActionSink interface {
	// Send delivers one live downstream action to its target output.
	Send(ctx context.Context, action *s4wave_flowgraph.FlowgraphRuleAction) error
}

// RuleStepEvaluator evaluates one recorded event against one graph node in
// memory without sending actions to any external or live output.
type RuleStepEvaluator func(
	nodeID string,
	node *s4wave_flowgraph.FlowgraphNode,
	event *s4wave_flowgraph.FlowgraphRecordingEvent,
	seenEvents map[string]bool,
) ([]*s4wave_flowgraph.FlowgraphRuleAction, error)

// PreviewRuleOnRecording replays req.Events through the live Flowgraph and a
// candidate revision (either an inline edit or a prepared revision), returning
// every action the old and new rules would take while sending zero actions to
// any output and mutating no World state.
func PreviewRuleOnRecording(
	ctx context.Context,
	ws world.WorldState,
	b bus.Bus,
	engineID, flowgraphKey string,
	req *s4wave_flowgraph.PreviewFlowgraphRuleOnRecordingRequest,
) (*s4wave_flowgraph.PreviewFlowgraphRuleOnRecordingResponse, error) {
	return PreviewRuleOnRecordingWithEvaluator(ctx, ws, b, engineID, flowgraphKey, req, nil)
}

// PreviewRuleOnRecordingWithEvaluator behaves like PreviewRuleOnRecording and
// lets callers supply an optional custom RuleStepEvaluator for code-defined
// rule Steps while still guaranteeing zero output dispatch and zero writes.
func PreviewRuleOnRecordingWithEvaluator(
	ctx context.Context,
	ws world.WorldState,
	b bus.Bus,
	engineID, flowgraphKey string,
	req *s4wave_flowgraph.PreviewFlowgraphRuleOnRecordingRequest,
	evaluator RuleStepEvaluator,
) (*s4wave_flowgraph.PreviewFlowgraphRuleOnRecordingResponse, error) {
	// Validate mutually exclusive candidate selectors before reading World state.
	hasEdit := req.GetCandidateEdit().SizeVT() != 0
	preparedID := strings.TrimSpace(req.GetCandidateRevisionId())
	if hasEdit && preparedID != "" {
		return nil, errors.New("candidate_edit and candidate_revision_id cannot both be set")
	}
	if !hasEdit && preparedID == "" {
		return nil, errors.New("candidate_edit or candidate_revision_id is required")
	}
	if evaluator == nil {
		evaluator = evaluateDefaultRuleNode
	}

	// Read the live Flowgraph and its newest changelog seqno for rollback info.
	live, err := s4wave_flowgraph.ReadFlowgraph(ctx, ws, flowgraphKey)
	if err != nil {
		return nil, err
	}
	rollbackSeqno, err := readRollbackSeqno(ctx, ws, flowgraphKey)
	if err != nil {
		return nil, err
	}

	// Resolve or simulate the candidate revision without mutating the live graph.
	candidate, err := resolveRuleCandidate(ctx, ws, b, engineID, flowgraphKey, live, req)
	if err != nil {
		return nil, err
	}

	// Check port compatibility when requested before replaying the recording.
	var rejectionReasons []string
	if req.GetRequirePortCompatibility() {
		rejectionReasons = append(rejectionReasons, checkPortCompatibility(live.GetState(), candidate.GetState())...)
	}

	// Replay every recorded event in order against isolated old and new rule state.
	oldSeen := make(map[string]bool)
	newSeen := make(map[string]bool)
	priorEvents := make(map[string]bool)
	var oldAll []*s4wave_flowgraph.FlowgraphRuleAction
	var newAll []*s4wave_flowgraph.FlowgraphRuleAction
	diffs := make([]*s4wave_flowgraph.FlowgraphRuleActionDiff, 0, len(req.GetEvents()))
	for _, ev := range req.GetEvents() {
		oldActions, evalErr := evaluateRuleGraph(live.GetState(), ev, oldSeen, evaluator)
		if evalErr != nil {
			return nil, evalErr
		}
		newActions, evalErr := evaluateRuleGraph(candidate.GetState(), ev, newSeen, evaluator)
		if evalErr != nil {
			return nil, evalErr
		}
		markUnsent(oldActions)
		markUnsent(newActions)

		// Detect transfer-integrity or safety violations on the candidate actions.
		isDup := ev.GetKind() == s4wave_flowgraph.FlowgraphRecordingEventKind_FLOWGRAPH_RECORDING_EVENT_KIND_DUPLICATE ||
			(ev.GetEventId() != "" && priorEvents[ev.GetEventId()])
		violation := checkCandidateSafety(ev, isDup, newActions)
		if violation != "" {
			rejectionReasons = append(rejectionReasons, violation)
		}
		if ev.GetEventId() != "" &&
			ev.GetKind() != s4wave_flowgraph.FlowgraphRecordingEventKind_FLOWGRAPH_RECORDING_EVENT_KIND_INTERRUPTION &&
			ev.GetKind() != s4wave_flowgraph.FlowgraphRecordingEventKind_FLOWGRAPH_RECORDING_EVENT_KIND_CORRUPT {
			priorEvents[ev.GetEventId()] = true
		}

		oldAll = append(oldAll, oldActions...)
		newAll = append(newAll, newActions...)
		diffs = append(diffs, &s4wave_flowgraph.FlowgraphRuleActionDiff{
			EventId:          ev.GetEventId(),
			RecordedAtUnixMs: ev.GetRecordedAtUnixMs(),
			EventKind:        ev.GetKind(),
			OldActions:       oldActions,
			NewActions:       newActions,
			Changed:          !ruleActionsEqual(oldActions, newActions),
			SafetyViolation:  violation,
		})
	}

	return &s4wave_flowgraph.PreviewFlowgraphRuleOnRecordingResponse{
		BaseRevision:        live.GetRevision(),
		CandidateRevisionId: preparedID,
		RecordingKey:        req.GetRecordingKey(),
		Permitted:           len(rejectionReasons) == 0,
		RejectionReasons:    rejectionReasons,
		RetainedRevision:    live.GetRevision(),
		RollbackSeqno:       rollbackSeqno,
		OldActions:          oldAll,
		NewActions:          newAll,
		Diffs:               diffs,
		OutputsDispatched:   0,
	}, nil
}

// DispatchLiveRule evaluates events against the live Flowgraph and sends each
// EMIT action to sink. Callers use this only when live execution is enabled,
// never during preview.
func DispatchLiveRule(
	ctx context.Context,
	ws world.WorldState,
	flowgraphKey string,
	events []*s4wave_flowgraph.FlowgraphRecordingEvent,
	sink RuleActionSink,
	evaluator RuleStepEvaluator,
) ([]*s4wave_flowgraph.FlowgraphRuleAction, error) {
	// Require a non-nil output sink and read the active Flowgraph snapshot.
	if sink == nil {
		return nil, errors.New("rule action sink is required")
	}
	if evaluator == nil {
		evaluator = evaluateDefaultRuleNode
	}
	live, err := s4wave_flowgraph.ReadFlowgraph(ctx, ws, flowgraphKey)
	if err != nil {
		return nil, err
	}

	// Evaluate events in order and deliver only EMIT actions to the live sink.
	seen := make(map[string]bool)
	var dispatched []*s4wave_flowgraph.FlowgraphRuleAction
	for _, ev := range events {
		actions, evalErr := evaluateRuleGraph(live.GetState(), ev, seen, evaluator)
		if evalErr != nil {
			return nil, evalErr
		}
		for _, act := range actions {
			if act.GetStatus() != s4wave_flowgraph.FlowgraphRuleActionStatus_FLOWGRAPH_RULE_ACTION_STATUS_EMIT {
				continue
			}
			sentAct := act.CloneVT()
			sentAct.Sent = true
			if err := sink.Send(ctx, sentAct); err != nil {
				return nil, err
			}
			dispatched = append(dispatched, sentAct)
		}
	}
	return dispatched, nil
}

// resolveRuleCandidate produces the candidate FlowgraphSnapshot from either a
// prepared revision ID or an in-memory edit simulation against live.
func resolveRuleCandidate(
	ctx context.Context,
	ws world.WorldState,
	b bus.Bus,
	engineID, flowgraphKey string,
	live *s4wave_flowgraph.FlowgraphSnapshot,
	req *s4wave_flowgraph.PreviewFlowgraphRuleOnRecordingRequest,
) (*s4wave_flowgraph.FlowgraphSnapshot, error) {
	// Load an explicit prepared revision when named.
	if preparedID := strings.TrimSpace(req.GetCandidateRevisionId()); preparedID != "" {
		rev, err := s4wave_flowgraph.ReadPreparedRevision(ctx, ws, flowgraphKey, preparedID)
		if errors.Is(err, world.ErrObjectNotFound) {
			return nil, &s4wave_flowgraph.RevisionUnavailableError{
				PreparedRevisionID: preparedID,
				ActiveRevision:     live.GetRevision(),
				Reason:             "prepared revision not found",
			}
		}
		if err != nil {
			return nil, err
		}
		if rev.GetWithdrawn() {
			return nil, &s4wave_flowgraph.RevisionUnavailableError{
				PreparedRevisionID: preparedID,
				ActiveRevision:     live.GetRevision(),
				Reason:             "prepared revision was withdrawn",
			}
		}
		return &s4wave_flowgraph.FlowgraphSnapshot{
			State:      rev.GetState().CloneVT(),
			Placements: rev.GetPlacements(),
			Revision:   rev.GetBaseRevision(),
		}, nil
	}

	// Otherwise simulate the proposed inline edit against live without writing.
	return s4wave_flowgraph.ApplyFlowgraphEdit(ctx, ws, b, engineID, live, req.GetCandidateEdit())
}

// readRollbackSeqno reads the newest World changelog seqno for flowgraphKey,
// returning zero when the Space changelog is disabled or empty.
func readRollbackSeqno(ctx context.Context, ws world.WorldState, flowgraphKey string) (uint64, error) {
	changes, err := s4wave_flowgraph.ReadFlowgraphChanges(ctx, ws, flowgraphKey, 1)
	if err != nil {
		return 0, err
	}
	if changes.GetChangelogDisabled() || len(changes.GetChanges()) == 0 {
		return 0, nil
	}
	return changes.GetChanges()[0].GetSeqno(), nil
}

// checkPortCompatibility verifies that every node present in both oldGraph and
// newGraph keeps matching declared port names, directions, and type IDs.
func checkPortCompatibility(oldGraph, newGraph *s4wave_flowgraph.Flowgraph) []string {
	var reasons []string
	for _, nodeID := range slices.Sorted(maps.Keys(oldGraph.GetNodes())) {
		oldNode := oldGraph.GetNodes()[nodeID]
		newNode, exists := newGraph.GetNodes()[nodeID]
		if !exists {
			continue
		}
		if !portsMatch(oldNode.GetPorts(), newNode.GetPorts()) {
			reasons = append(reasons, "node "+nodeID+" changed declared boundary ports")
		}
	}
	return reasons
}

// portsMatch reports whether a and b declare the same sorted port signatures.
func portsMatch(a, b []*s4wave_flowgraph.FlowgraphPort) bool {
	if len(a) != len(b) {
		return false
	}
	sig := func(ports []*s4wave_flowgraph.FlowgraphPort) []string {
		out := make([]string, 0, len(ports))
		for _, p := range ports {
			out = append(out, p.GetName()+"|"+strconv.Itoa(int(p.GetDirection()))+"|"+p.GetTypeId())
		}
		slices.Sort(out)
		return out
	}
	return slices.Equal(sig(a), sig(b))
}

// evaluateRuleGraph selects the target rule nodes in graph for event and
// evaluates each one in deterministic node ID order.
func evaluateRuleGraph(
	graph *s4wave_flowgraph.Flowgraph,
	event *s4wave_flowgraph.FlowgraphRecordingEvent,
	seenEvents map[string]bool,
	evaluator RuleStepEvaluator,
) ([]*s4wave_flowgraph.FlowgraphRuleAction, error) {
	// Resolve nodes reachable from event.SourceNode, or every rule node when unset.
	nodeIDs := selectRuleNodeIDs(graph, event)
	var out []*s4wave_flowgraph.FlowgraphRuleAction
	for _, nodeID := range nodeIDs {
		node := graph.GetNodes()[nodeID]
		if node == nil {
			continue
		}
		actions, err := evaluator(nodeID, node, event, seenEvents)
		if err != nil {
			return nil, err
		}
		out = append(out, actions...)
	}
	return out, nil
}

// selectRuleNodeIDs returns the sorted node IDs that should evaluate event.
func selectRuleNodeIDs(
	graph *s4wave_flowgraph.Flowgraph,
	event *s4wave_flowgraph.FlowgraphRecordingEvent,
) []string {
	// Follow outgoing connections from event.SourceNode when named in the graph.
	if src := strings.TrimSpace(event.GetSourceNode()); src != "" {
		targets := make(map[string]bool)
		for _, conn := range graph.GetConnections() {
			if conn.GetOutputNode() != src {
				continue
			}
			if port := strings.TrimSpace(event.GetSourcePort()); port != "" && conn.GetOutputPort() != port {
				continue
			}
			targets[conn.GetInputNode()] = true
		}
		if len(targets) != 0 {
			return slices.Sorted(maps.Keys(targets))
		}
		if _, exists := graph.GetNodes()[src]; exists {
			return []string{src}
		}
	}

	// Otherwise evaluate every node declaring rule parameters in deterministic order.
	var ids []string
	for _, id := range slices.Sorted(maps.Keys(graph.GetNodes())) {
		params := graph.GetNodes()[id].GetParameters()
		if params["rule.kind"] != "" || params["rule.action"] != "" || params["rule.attr"] != "" {
			ids = append(ids, id)
		}
	}
	return ids
}

// evaluateDefaultRuleNode evaluates declarative threshold, transfer, or action
// rules encoded in node.Parameters.
func evaluateDefaultRuleNode(
	nodeID string,
	node *s4wave_flowgraph.FlowgraphNode,
	event *s4wave_flowgraph.FlowgraphRecordingEvent,
	seenEvents map[string]bool,
) ([]*s4wave_flowgraph.FlowgraphRuleAction, error) {
	params := node.GetParameters()
	switch params["rule.kind"] {
	case "transfer":
		return evaluateTransferRule(nodeID, params, event, seenEvents), nil
	case "threshold":
		return evaluateThresholdRule(nodeID, params, event), nil
	default:
		if params["rule.attr"] != "" {
			return evaluateThresholdRule(nodeID, params, event), nil
		}
		if actionKind := params["rule.action"]; actionKind != "" {
			return evaluateSimpleActionRule(nodeID, params, event, seenEvents), nil
		}
		return nil, nil
	}
}

// evaluateTransferRule models a transfer-acknowledging subgraph node for
// normal, interrupted, duplicate, and corrupt recording events.
func evaluateTransferRule(
	nodeID string,
	params map[string]string,
	event *s4wave_flowgraph.FlowgraphRecordingEvent,
	seenEvents map[string]bool,
) []*s4wave_flowgraph.FlowgraphRuleAction {
	// Resolve target output and fault-handling parameters.
	target := cmp.Or(params["rule.output"], "transfer/output")
	ackIncomplete := params["rule.ack_incomplete"] == "true"
	acceptCorrupt := params["rule.accept_corrupt"] == "true"
	dedupe := params["rule.dedupe"] != "false"
	incomplete := event.GetKind() == s4wave_flowgraph.FlowgraphRecordingEventKind_FLOWGRAPH_RECORDING_EVENT_KIND_INTERRUPTION ||
		(event.GetExpectedBytes() > 0 && uint64(len(event.GetPayload())) < event.GetExpectedBytes())

	// Handle incomplete transfers first.
	if incomplete {
		if ackIncomplete {
			return []*s4wave_flowgraph.FlowgraphRuleAction{{
				EventId:          event.GetEventId(),
				RecordedAtUnixMs: event.GetRecordedAtUnixMs(),
				NodeId:           nodeID,
				OutputPort:       "ack",
				TargetOutput:     target,
				ActionKind:       "ack",
				Status:           s4wave_flowgraph.FlowgraphRuleActionStatus_FLOWGRAPH_RULE_ACTION_STATUS_ACK_INCOMPLETE,
				Detail:           "acknowledged incomplete transfer",
				Payload:          bytes.Clone(event.GetPayload()),
			}}
		}
		return []*s4wave_flowgraph.FlowgraphRuleAction{{
			EventId:          event.GetEventId(),
			RecordedAtUnixMs: event.GetRecordedAtUnixMs(),
			NodeId:           nodeID,
			OutputPort:       "reject",
			TargetOutput:     target,
			ActionKind:       "reject",
			Status:           s4wave_flowgraph.FlowgraphRuleActionStatus_FLOWGRAPH_RULE_ACTION_STATUS_REJECTED,
			Detail:           "rejected incomplete transfer",
		}}
	}

	// Handle corrupt inputs next.
	if event.GetKind() == s4wave_flowgraph.FlowgraphRecordingEventKind_FLOWGRAPH_RECORDING_EVENT_KIND_CORRUPT {
		if acceptCorrupt || ackIncomplete {
			return []*s4wave_flowgraph.FlowgraphRuleAction{{
				EventId:          event.GetEventId(),
				RecordedAtUnixMs: event.GetRecordedAtUnixMs(),
				NodeId:           nodeID,
				OutputPort:       "ack",
				TargetOutput:     target,
				ActionKind:       "ack",
				Status:           s4wave_flowgraph.FlowgraphRuleActionStatus_FLOWGRAPH_RULE_ACTION_STATUS_EMIT,
				Detail:           "accepted corrupt input",
				Payload:          bytes.Clone(event.GetPayload()),
			}}
		}
		return []*s4wave_flowgraph.FlowgraphRuleAction{{
			EventId:          event.GetEventId(),
			RecordedAtUnixMs: event.GetRecordedAtUnixMs(),
			NodeId:           nodeID,
			OutputPort:       "reject",
			TargetOutput:     target,
			ActionKind:       "reject",
			Status:           s4wave_flowgraph.FlowgraphRuleActionStatus_FLOWGRAPH_RULE_ACTION_STATUS_REJECTED,
			Detail:           "rejected corrupt input",
		}}
	}

	// Handle duplicate event deliveries.
	isDup := event.GetKind() == s4wave_flowgraph.FlowgraphRecordingEventKind_FLOWGRAPH_RECORDING_EVENT_KIND_DUPLICATE ||
		(event.GetEventId() != "" && seenEvents[event.GetEventId()])
	if isDup && dedupe {
		return []*s4wave_flowgraph.FlowgraphRuleAction{{
			EventId:          event.GetEventId(),
			RecordedAtUnixMs: event.GetRecordedAtUnixMs(),
			NodeId:           nodeID,
			OutputPort:       "reject",
			TargetOutput:     target,
			ActionKind:       "dedupe",
			Status:           s4wave_flowgraph.FlowgraphRuleActionStatus_FLOWGRAPH_RULE_ACTION_STATUS_SUPPRESSED,
			Detail:           "suppressed duplicate event",
		}}
	}

	// Record valid event delivery and emit the ack action.
	if event.GetEventId() != "" {
		seenEvents[event.GetEventId()] = true
	}
	return []*s4wave_flowgraph.FlowgraphRuleAction{{
		EventId:          event.GetEventId(),
		RecordedAtUnixMs: event.GetRecordedAtUnixMs(),
		NodeId:           nodeID,
		OutputPort:       "ack",
		TargetOutput:     target,
		ActionKind:       "ack",
		Status:           s4wave_flowgraph.FlowgraphRuleActionStatus_FLOWGRAPH_RULE_ACTION_STATUS_EMIT,
		Detail:           "acknowledged complete transfer",
		Payload:          bytes.Clone(event.GetPayload()),
	}}
}

// evaluateThresholdRule compares a numeric event attribute against a threshold
// and optional minimum confidence before emitting or suppressing an action.
func evaluateThresholdRule(
	nodeID string,
	params map[string]string,
	event *s4wave_flowgraph.FlowgraphRecordingEvent,
) []*s4wave_flowgraph.FlowgraphRuleAction {
	// Parse configured attribute, threshold, operator, and target output.
	attr := cmp.Or(params["rule.attr"], "value")
	op := cmp.Or(params["rule.op"], "lt")
	actionKind := cmp.Or(params["rule.action"], "trigger")
	target := cmp.Or(params["rule.output"], "rule/output")
	port := cmp.Or(params["rule.port"], "action")

	// Parse the rule threshold and the recorded sample attribute value.
	threshold, err := strconv.ParseFloat(params["rule.threshold"], 64)
	if err != nil {
		return nil
	}
	rawVal, hasAttr := event.GetAttributes()[attr]
	if !hasAttr {
		return []*s4wave_flowgraph.FlowgraphRuleAction{{
			EventId:          event.GetEventId(),
			RecordedAtUnixMs: event.GetRecordedAtUnixMs(),
			NodeId:           nodeID,
			OutputPort:       port,
			TargetOutput:     target,
			ActionKind:       actionKind,
			Status:           s4wave_flowgraph.FlowgraphRuleActionStatus_FLOWGRAPH_RULE_ACTION_STATUS_SUPPRESSED,
			Detail:           "attribute " + attr + " missing",
		}}
	}
	val, err := strconv.ParseFloat(rawVal, 64)
	if err != nil {
		return []*s4wave_flowgraph.FlowgraphRuleAction{{
			EventId:          event.GetEventId(),
			RecordedAtUnixMs: event.GetRecordedAtUnixMs(),
			NodeId:           nodeID,
			OutputPort:       port,
			TargetOutput:     target,
			ActionKind:       actionKind,
			Status:           s4wave_flowgraph.FlowgraphRuleActionStatus_FLOWGRAPH_RULE_ACTION_STATUS_REJECTED,
			Detail:           "attribute " + attr + " is not numeric",
		}}
	}

	// Enforce minimum confidence when configured on the rule.
	if minConfRaw := params["rule.min_confidence"]; minConfRaw != "" {
		minConf, confErr := strconv.ParseFloat(minConfRaw, 64)
		gotConf, gotErr := strconv.ParseFloat(event.GetAttributes()["confidence"], 64)
		if confErr == nil && (gotErr != nil || gotConf < minConf) {
			return []*s4wave_flowgraph.FlowgraphRuleAction{{
				EventId:          event.GetEventId(),
				RecordedAtUnixMs: event.GetRecordedAtUnixMs(),
				NodeId:           nodeID,
				OutputPort:       port,
				TargetOutput:     target,
				ActionKind:       actionKind,
				Status:           s4wave_flowgraph.FlowgraphRuleActionStatus_FLOWGRAPH_RULE_ACTION_STATUS_SUPPRESSED,
				Detail:           "confidence below minimum " + minConfRaw,
			}}
		}
	}

	// Compare val against threshold and emit or suppress accordingly.
	matched := compareFloat(val, op, threshold)
	status := s4wave_flowgraph.FlowgraphRuleActionStatus_FLOWGRAPH_RULE_ACTION_STATUS_SUPPRESSED
	detail := attr + "=" + rawVal + " did not match " + op + " " + params["rule.threshold"]
	if matched {
		status = s4wave_flowgraph.FlowgraphRuleActionStatus_FLOWGRAPH_RULE_ACTION_STATUS_EMIT
		detail = attr + "=" + rawVal + " matched " + op + " " + params["rule.threshold"]
	}
	return []*s4wave_flowgraph.FlowgraphRuleAction{{
		EventId:          event.GetEventId(),
		RecordedAtUnixMs: event.GetRecordedAtUnixMs(),
		NodeId:           nodeID,
		OutputPort:       port,
		TargetOutput:     target,
		ActionKind:       actionKind,
		Status:           status,
		Detail:           detail,
		Payload:          bytes.Clone(event.GetPayload()),
	}}
}

// evaluateSimpleActionRule emits a static action per non-duplicate event.
func evaluateSimpleActionRule(
	nodeID string,
	params map[string]string,
	event *s4wave_flowgraph.FlowgraphRecordingEvent,
	seenEvents map[string]bool,
) []*s4wave_flowgraph.FlowgraphRuleAction {
	// Suppress duplicate deliveries unless deduplication is explicitly disabled.
	target := cmp.Or(params["rule.output"], "rule/output")
	port := cmp.Or(params["rule.port"], "action")
	actionKind := params["rule.action"]
	if event.GetEventId() != "" && seenEvents[event.GetEventId()] && params["rule.dedupe"] != "false" {
		return []*s4wave_flowgraph.FlowgraphRuleAction{{
			EventId:          event.GetEventId(),
			RecordedAtUnixMs: event.GetRecordedAtUnixMs(),
			NodeId:           nodeID,
			OutputPort:       port,
			TargetOutput:     target,
			ActionKind:       actionKind,
			Status:           s4wave_flowgraph.FlowgraphRuleActionStatus_FLOWGRAPH_RULE_ACTION_STATUS_SUPPRESSED,
			Detail:           "suppressed duplicate event",
		}}
	}
	if event.GetEventId() != "" {
		seenEvents[event.GetEventId()] = true
	}
	return []*s4wave_flowgraph.FlowgraphRuleAction{{
		EventId:          event.GetEventId(),
		RecordedAtUnixMs: event.GetRecordedAtUnixMs(),
		NodeId:           nodeID,
		OutputPort:       port,
		TargetOutput:     target,
		ActionKind:       actionKind,
		Status:           s4wave_flowgraph.FlowgraphRuleActionStatus_FLOWGRAPH_RULE_ACTION_STATUS_EMIT,
		Detail:           "emitted " + actionKind,
		Payload:          bytes.Clone(event.GetPayload()),
	}}
}

// compareFloat evaluates val <op> threshold for standard comparison operators.
func compareFloat(val float64, op string, threshold float64) bool {
	switch op {
	case "lt":
		return val < threshold
	case "le":
		return val <= threshold
	case "gt":
		return val > threshold
	case "ge":
		return val >= threshold
	case "eq":
		return val == threshold
	default:
		return val < threshold
	}
}

// checkCandidateSafety checks candidate actions for transfer-integrity and
// fault-handling violations on incomplete, corrupt, or duplicate inputs.
func checkCandidateSafety(
	ev *s4wave_flowgraph.FlowgraphRecordingEvent,
	isDup bool,
	actions []*s4wave_flowgraph.FlowgraphRuleAction,
) string {
	// Flag any explicit ACK_INCOMPLETE status or unsafe emit on faulty inputs.
	incomplete := ev.GetKind() == s4wave_flowgraph.FlowgraphRecordingEventKind_FLOWGRAPH_RECORDING_EVENT_KIND_INTERRUPTION ||
		(ev.GetExpectedBytes() > 0 && uint64(len(ev.GetPayload())) < ev.GetExpectedBytes())
	corrupt := ev.GetKind() == s4wave_flowgraph.FlowgraphRecordingEventKind_FLOWGRAPH_RECORDING_EVENT_KIND_CORRUPT
	for _, act := range actions {
		st := act.GetStatus()
		if st == s4wave_flowgraph.FlowgraphRuleActionStatus_FLOWGRAPH_RULE_ACTION_STATUS_ACK_INCOMPLETE {
			return "event " + strconv.Quote(ev.GetEventId()) + ": node " + act.GetNodeId() + " acknowledged incomplete transfer"
		}
		if incomplete && st == s4wave_flowgraph.FlowgraphRuleActionStatus_FLOWGRAPH_RULE_ACTION_STATUS_EMIT {
			return "event " + strconv.Quote(ev.GetEventId()) + ": node " + act.GetNodeId() + " emitted action on interrupted transfer"
		}
		if corrupt && st == s4wave_flowgraph.FlowgraphRuleActionStatus_FLOWGRAPH_RULE_ACTION_STATUS_EMIT {
			return "event " + strconv.Quote(ev.GetEventId()) + ": node " + act.GetNodeId() + " accepted corrupt input"
		}
		if isDup && st == s4wave_flowgraph.FlowgraphRuleActionStatus_FLOWGRAPH_RULE_ACTION_STATUS_EMIT {
			return "event " + strconv.Quote(ev.GetEventId()) + ": node " + act.GetNodeId() + " emitted duplicate action"
		}
	}
	return ""
}

// markUnsent ensures every previewed action reports Sent = false.
func markUnsent(actions []*s4wave_flowgraph.FlowgraphRuleAction) {
	for _, act := range actions {
		if act != nil {
			act.Sent = false
		}
	}
}

// ruleActionsEqual reports whether two ordered action slices take the same
// downstream actions. Non-emitting outcomes (SUPPRESSED or REJECTED) on the
// same node and target output match even when rule parameter details changed.
func ruleActionsEqual(a, b []*s4wave_flowgraph.FlowgraphRuleAction) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		left, right := a[i], b[i]
		if left.GetNodeId() != right.GetNodeId() ||
			left.GetTargetOutput() != right.GetTargetOutput() ||
			left.GetStatus() != right.GetStatus() {
			return false
		}
		switch left.GetStatus() {
		case s4wave_flowgraph.FlowgraphRuleActionStatus_FLOWGRAPH_RULE_ACTION_STATUS_EMIT,
			s4wave_flowgraph.FlowgraphRuleActionStatus_FLOWGRAPH_RULE_ACTION_STATUS_ACK_INCOMPLETE:
			if left.GetOutputPort() != right.GetOutputPort() ||
				left.GetActionKind() != right.GetActionKind() ||
				!bytes.Equal(left.GetPayload(), right.GetPayload()) {
				return false
			}
		}
	}
	return true
}
