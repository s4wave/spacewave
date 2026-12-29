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
		oldActions, evalErr := evaluateRuleGraph(ctx, ws, live.GetState(), ev, oldSeen, evaluator, nil)
		if evalErr != nil {
			return nil, evalErr
		}
		newActions, evalErr := evaluateRuleGraph(ctx, ws, candidate.GetState(), ev, newSeen, evaluator, nil)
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

	// Also reject external acknowledgment, idempotency, or effect contract weakening
	// that was not already reported by a replayed fault event.
	contractReasons, err := checkSubgraphContractChanges(ctx, ws, live.GetState(), candidate.GetState(), rejectionReasons)
	if err != nil {
		return nil, err
	}
	rejectionReasons = append(rejectionReasons, contractReasons...)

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
		actions, evalErr := evaluateRuleGraph(ctx, ws, live.GetState(), ev, seen, evaluator, nil)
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
// evaluates each one in deterministic node ID order, recursively descending
// into composite subgraphs without sending any live output.
func evaluateRuleGraph(
	ctx context.Context,
	ws world.WorldState,
	graph *s4wave_flowgraph.Flowgraph,
	event *s4wave_flowgraph.FlowgraphRecordingEvent,
	seenEvents map[string]bool,
	evaluator RuleStepEvaluator,
	visited map[string]bool,
) ([]*s4wave_flowgraph.FlowgraphRuleAction, error) {
	// Resolve nodes reachable from event.SourceNode, or every rule/composite node when unset.
	nodeIDs := selectRuleNodeIDs(graph, event)
	var out []*s4wave_flowgraph.FlowgraphRuleAction
	for _, nodeID := range nodeIDs {
		node := graph.GetNodes()[nodeID]
		if node == nil {
			continue
		}
		if childKey := strings.TrimSpace(node.GetStep().GetCompositeFlowgraphKey()); childKey != "" {
			childActions, err := evaluateCompositeRuleNode(ctx, ws, nodeID, childKey, event, seenEvents, evaluator, visited)
			if err != nil {
				return nil, err
			}
			out = append(out, childActions...)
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

// evaluateCompositeRuleNode loads a composite Step's child Flowgraph and
// evaluates event through its inner rule nodes, attributing outcomes to the
// outer composite node boundary so replacements with matching ports compare
// directly.
func evaluateCompositeRuleNode(
	ctx context.Context,
	ws world.WorldState,
	nodeID, childKey string,
	event *s4wave_flowgraph.FlowgraphRecordingEvent,
	seenEvents map[string]bool,
	evaluator RuleStepEvaluator,
	visited map[string]bool,
) ([]*s4wave_flowgraph.FlowgraphRuleAction, error) {
	// Guard against cyclic composite subgraph references and load the child graph.
	if visited[childKey] {
		return nil, errors.Errorf("cyclic composite flowgraph reference %q", childKey)
	}
	childSnap, err := s4wave_flowgraph.ReadFlowgraph(ctx, ws, childKey)
	if err != nil {
		return nil, errors.Wrapf(err, "read composite subgraph %q for node %q", childKey, nodeID)
	}
	nextVisited := maps.Clone(visited)
	if nextVisited == nil {
		nextVisited = make(map[string]bool, 1)
	}
	nextVisited[childKey] = true

	// Clear parent-scoped SourceNode so inner rule nodes evaluate the forwarded event.
	childEvent := event.CloneVT()
	childEvent.SourceNode = ""
	childEvent.SourcePort = ""
	actions, err := evaluateRuleGraph(ctx, ws, childSnap.GetState(), childEvent, seenEvents, evaluator, nextVisited)
	if err != nil {
		return nil, err
	}
	for _, act := range actions {
		if act != nil {
			act.NodeId = nodeID
		}
	}
	return actions, nil
}

// isRuleOrCompositeNode reports whether node declares rule parameters or wraps
// a composite subgraph.
func isRuleOrCompositeNode(node *s4wave_flowgraph.FlowgraphNode) bool {
	if node == nil {
		return false
	}
	params := node.GetParameters()
	return params["rule.kind"] != "" || params["rule.action"] != "" || params["rule.attr"] != "" ||
		strings.TrimSpace(node.GetStep().GetCompositeFlowgraphKey()) != ""
}

// selectRuleNodeIDs returns the sorted node IDs that should evaluate event.
func selectRuleNodeIDs(
	graph *s4wave_flowgraph.Flowgraph,
	event *s4wave_flowgraph.FlowgraphRecordingEvent,
) []string {
	// Evaluate event.SourceNode directly when it is a rule or composite node;
	// otherwise follow its outgoing connections to downstream rule nodes.
	if src := strings.TrimSpace(event.GetSourceNode()); src != "" {
		if srcNode := graph.GetNodes()[src]; isRuleOrCompositeNode(srcNode) {
			return []string{src}
		}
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

	// Otherwise evaluate every rule or composite node in deterministic order.
	var ids []string
	for _, id := range slices.Sorted(maps.Keys(graph.GetNodes())) {
		if isRuleOrCompositeNode(graph.GetNodes()[id]) {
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

// checkSubgraphContractChanges compares live and candidate nodes (including
// replaced composite subgraphs) and rejects replacements that weaken external
// acknowledgment, integrity, deduplication, or effect contracts even when
// boundary ports still match.
func checkSubgraphContractChanges(
	ctx context.Context,
	ws world.WorldState,
	liveGraph, candidateGraph *s4wave_flowgraph.Flowgraph,
	existingReasons []string,
) ([]string, error) {
	// Index already-reported per-event fault violations so static checks do not duplicate them.
	hasReason := func(nodeID, needle string) bool {
		prefix := "node " + nodeID + " "
		for _, r := range existingReasons {
			if strings.Contains(r, prefix) && strings.Contains(r, needle) {
				return true
			}
		}
		return false
	}

	// Inspect each surviving node or composite subgraph for weakened external ack contracts.
	var reasons []string
	for _, nodeID := range slices.Sorted(maps.Keys(liveGraph.GetNodes())) {
		liveNode := liveGraph.GetNodes()[nodeID]
		candNode, exists := candidateGraph.GetNodes()[nodeID]
		if !exists {
			continue
		}

		// Collect effective acknowledgment and effect contracts across each node or subgraph.
		liveContract, err := collectNodeAckContract(ctx, ws, liveNode, nil)
		if err != nil {
			return nil, err
		}
		candContract, err := collectNodeAckContract(ctx, ws, candNode, nil)
		if err != nil {
			return nil, err
		}

		// Reject any replacement that weakens transfer integrity or external ack guarantees.
		if !liveContract.ackIncomplete && candContract.ackIncomplete && !hasReason(nodeID, "incomplete") && !hasReason(nodeID, "interrupted") {
			reasons = append(reasons, "node "+nodeID+" replacement acknowledges incomplete transfers")
		}
		if !liveContract.acceptCorrupt && candContract.acceptCorrupt && !hasReason(nodeID, "corrupt") {
			reasons = append(reasons, "node "+nodeID+" replacement accepts corrupt input")
		}
		if dedupeWeakened(liveContract.dedupe, candContract.dedupe) && !hasReason(nodeID, "duplicate") {
			reasons = append(reasons, "node "+nodeID+" replacement disables duplicate suppression")
		}
		if liveContract.ackMode != candContract.ackMode && isWeakerAckMode(liveContract.ackMode, candContract.ackMode) {
			reasons = append(reasons, "node "+nodeID+" replacement weakened external ack mode from "+
				strconv.Quote(liveContract.ackMode)+" to "+strconv.Quote(candContract.ackMode))
		}
		if (liveContract.idempotency != "" && candContract.idempotency != liveContract.idempotency) ||
			(!liveContract.idempotencyWeak && candContract.idempotencyWeak) {
			reasons = append(reasons, "node "+nodeID+" replacement changed idempotency semantics from "+
				strconv.Quote(liveContract.idempotency)+" to "+strconv.Quote(candContract.idempotency))
		}
		if liveContract.effectful && !candContract.effectful {
			reasons = append(reasons, "node "+nodeID+" replacement removed external effect declaration")
		}
	}
	return reasons, nil
}

// dedupePolicy classifies a node or subgraph's duplicate-suppression contract.
type dedupePolicy uint8

const (
	// dedupePolicyUnspecified means the node makes no duplicate-suppression claim.
	dedupePolicyUnspecified dedupePolicy = iota
	// dedupePolicyEnabled means duplicate deliveries are suppressed.
	dedupePolicyEnabled
	// dedupePolicyDisabled means duplicate suppression was explicitly disabled.
	dedupePolicyDisabled
)

// dedupeWeakened reports whether cand weakens duplicate suppression relative to live.
func dedupeWeakened(live, cand dedupePolicy) bool {
	switch cand {
	case dedupePolicyDisabled:
		return live != dedupePolicyDisabled
	case dedupePolicyUnspecified:
		return live == dedupePolicyEnabled
	default:
		return false
	}
}

// mergeDedupePolicy folds inner into current using weakest-link safety semantics.
func mergeDedupePolicy(current, inner dedupePolicy) dedupePolicy {
	if current == dedupePolicyDisabled || inner == dedupePolicyDisabled {
		return dedupePolicyDisabled
	}
	if current == dedupePolicyEnabled || inner == dedupePolicyEnabled {
		return dedupePolicyEnabled
	}
	return dedupePolicyUnspecified
}

// nodeAckContract summarizes the external acknowledgment, transfer-integrity,
// idempotency, and effect declarations of one node or composite subgraph.
type nodeAckContract struct {
	// ackIncomplete reports whether incomplete transfers are acknowledged.
	ackIncomplete bool
	// acceptCorrupt reports whether corrupt inputs are accepted.
	acceptCorrupt bool
	// dedupe records the duplicate-suppression policy.
	dedupe dedupePolicy
	// ackMode records the weakest declared external acknowledgment mode.
	ackMode string
	// idempotency records the sorted, deduplicated union of declared
	// idempotency values across this node and all nested subgraph nodes.
	idempotency string
	// idempotencyWeak reports whether this node or any nested subgraph node
	// declares a weak or disabled idempotency policy (none, best_effort, disabled, false).
	idempotencyWeak bool
	// effectful reports whether the node or any inner subgraph Step is effectful.
	effectful bool
}

// collectNodeAckContract inspects node and, when node is a composite Step,
// recursively inspects its child Flowgraph without modifying World state.
func collectNodeAckContract(
	ctx context.Context,
	ws world.WorldState,
	node *s4wave_flowgraph.FlowgraphNode,
	visited map[string]bool,
) (nodeAckContract, error) {
	// Read direct node parameters and Step effect declarations first.
	params := node.GetParameters()
	directIdem := mergeIdempotencyValues(
		strings.TrimSpace(params["rule.idempotency"]),
		strings.TrimSpace(params["idempotency"]),
	)
	contract := nodeAckContract{
		ackIncomplete:   params["rule.ack_incomplete"] == "true",
		acceptCorrupt:   params["rule.accept_corrupt"] == "true",
		dedupe:          parseDedupePolicy(params),
		ackMode:         mergeAckMode(strings.TrimSpace(params["rule.ack_mode"]), strings.TrimSpace(params["ack_mode"])),
		idempotency:     directIdem,
		idempotencyWeak: hasWeakIdempotency(directIdem),
		effectful:       node.GetStep().IsEffectful(),
	}

	// Descend into a composite child Flowgraph when present.
	childKey := strings.TrimSpace(node.GetStep().GetCompositeFlowgraphKey())
	if childKey == "" {
		return contract, nil
	}
	if visited[childKey] {
		return contract, errors.Errorf("cyclic composite flowgraph reference %q", childKey)
	}
	childSnap, err := s4wave_flowgraph.ReadFlowgraph(ctx, ws, childKey)
	if err != nil {
		return contract, errors.Wrapf(err, "read composite subgraph %q", childKey)
	}
	nextVisited := maps.Clone(visited)
	if nextVisited == nil {
		nextVisited = make(map[string]bool, 1)
	}
	nextVisited[childKey] = true

	// Merge every inner node's contract into the composite boundary summary
	// using order-independent weakest-link semantics.
	childNodes := childSnap.GetState().GetNodes()
	for _, innerID := range slices.Sorted(maps.Keys(childNodes)) {
		inner, err := collectNodeAckContract(ctx, ws, childNodes[innerID], nextVisited)
		if err != nil {
			return contract, err
		}
		contract.ackIncomplete = contract.ackIncomplete || inner.ackIncomplete
		contract.acceptCorrupt = contract.acceptCorrupt || inner.acceptCorrupt
		contract.dedupe = mergeDedupePolicy(contract.dedupe, inner.dedupe)
		contract.effectful = contract.effectful || inner.effectful
		contract.ackMode = mergeAckMode(contract.ackMode, inner.ackMode)
		contract.idempotency = mergeIdempotencyValues(contract.idempotency, inner.idempotency)
		contract.idempotencyWeak = contract.idempotencyWeak || inner.idempotencyWeak
	}
	return contract, nil
}

// ackModeStrength ranks external acknowledgment modes from weakest to strongest:
// 0 = unset, 1 = explicitly weak, 2 = unrecognized non-empty/custom,
// 3 = at_least_once/retry, 4 = confirmed/after_commit/durable/two_phase.
func ackModeStrength(mode string) int {
	trimmed := strings.ToLower(strings.TrimSpace(mode))
	if trimmed == "" {
		return 0
	}
	switch trimmed {
	case "confirmed", "after_commit", "durable", "two_phase":
		return 4
	case "at_least_once", "retry":
		return 3
	case "optimistic", "before_commit", "unconfirmed", "fire_and_forget", "async", "none":
		return 1
	default:
		return 2
	}
}

// mergeAckMode combines two declared acknowledgment modes using order-independent
// weakest-link semantics so an explicitly weak mode is never masked by a custom
// or stronger sibling.
func mergeAckMode(a, b string) string {
	// Return immediately when at most one side declares an acknowledgment mode.
	a, b = strings.TrimSpace(a), strings.TrimSpace(b)
	if a == "" {
		return b
	}
	if b == "" {
		return a
	}

	// Keep the strictly weaker mode, breaking ties lexicographically for order independence.
	ra, rb := ackModeStrength(a), ackModeStrength(b)
	if rb < ra {
		return b
	}
	if ra < rb {
		return a
	}
	return min(a, b)
}

// isWeakerAckMode reports whether cand represents a weaker external
// acknowledgment guarantee than live (for example, changing from confirmed or
// after_commit to custom, retry, optimistic, before_commit, unconfirmed, or
// fire_and_forget, or introducing an explicitly weak mode when live was unset).
func isWeakerAckMode(live, cand string) bool {
	ls, cs := ackModeStrength(live), ackModeStrength(cand)
	if ls > 0 {
		return cs == 0 || cs < ls
	}
	return cs == 1
}

// mergeIdempotencyValues merges two comma-separated idempotency declarations
// into one canonical, sorted, deduplicated comma-separated string so any inner
// subgraph node changing or weakening idempotency is always visible.
func mergeIdempotencyValues(a, b string) string {
	// Collect every non-empty trimmed token from both inputs.
	var parts []string
	for _, raw := range []string{a, b} {
		for token := range strings.SplitSeq(raw, ",") {
			if cleaned := strings.TrimSpace(token); cleaned != "" {
				parts = append(parts, cleaned)
			}
		}
	}
	if len(parts) == 0 {
		return ""
	}

	// Sort and deduplicate for deterministic, order-independent comparison.
	slices.Sort(parts)
	parts = slices.Compact(parts)
	return strings.Join(parts, ",")
}

// hasWeakIdempotency reports whether any token in a canonical idempotency string
// declares weak or disabled idempotency semantics.
func hasWeakIdempotency(idempotency string) bool {
	for token := range strings.SplitSeq(idempotency, ",") {
		switch strings.ToLower(strings.TrimSpace(token)) {
		case "none", "best_effort", "disabled", "false":
			return true
		}
	}
	return false
}

// parseDedupePolicy extracts the duplicate-suppression policy from node parameters.
func parseDedupePolicy(params map[string]string) dedupePolicy {
	if params["rule.dedupe"] == "false" {
		return dedupePolicyDisabled
	}
	if params["rule.dedupe"] == "true" || params["rule.kind"] == "transfer" {
		return dedupePolicyEnabled
	}
	return dedupePolicyUnspecified
}
