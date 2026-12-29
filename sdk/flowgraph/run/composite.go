package flowgraph_run

import (
	"context"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/world"
	forge_job "github.com/s4wave/spacewave/forge/job"
	forge_task "github.com/s4wave/spacewave/forge/task"
	forge_worker "github.com/s4wave/spacewave/forge/worker"
	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
)

// maxCompositeDepth bounds nested composite Flowgraph recursion so cyclic
// graphs fail fast instead of exhausting stack or storage.
const maxCompositeDepth = 16

// activateComposite starts a nested child FlowgraphRun for a composite Step
// activation, forwards parent arrivals into matching unconnected child input
// ports, and advances the child run once so its initial Forge Tasks exist.
func (r *runner) activateComposite(
	ctx context.Context,
	nodeID string,
	step *s4wave_flowgraph.FlowgraphStep,
	key string,
	placement *forge_worker.Placement,
	inputs []*s4wave_flowgraph.FlowgraphArrival,
) error {
	// Reject direct self-cycles and excessive nesting depth.
	childGraphKey := step.GetCompositeFlowgraphKey()
	if childGraphKey == r.run.GetFlowgraphKey() {
		r.pauseBranch(nodeID, key, "composite step cannot reference its own flowgraph")
		return nil
	}
	if strings.Count(r.runKey, "/child/") >= maxCompositeDepth {
		r.pauseBranch(nodeID, key, "composite step exceeded maximum nesting depth")
		return nil
	}

	// Read the child Flowgraph and map parent input arrivals to its entry Steps.
	childSnap, err := s4wave_flowgraph.ReadFlowgraph(ctx, r.ws, childGraphKey)
	if err != nil {
		if errors.Is(err, world.ErrObjectNotFound) {
			r.pauseBranch(nodeID, key, "composite flowgraph "+childGraphKey+" not found")
			return nil
		}
		return err
	}
	mapped := mapCompositeInputs(childSnap.GetState(), inputs)

	// Inherit the parent Job's placement when the Step has no Device placement.
	if placement == nil {
		job, err := forge_job.LookupJobBody(ctx, r.ws, r.run.GetJobKey())
		if err != nil {
			return err
		}
		placement = job.GetPlacement()
	}

	// Create and immediately advance the nested child run.
	childRunKey, err := r.newChildRunKey(ctx)
	if err != nil {
		return err
	}
	if err := StartRun(
		ctx,
		r.ws,
		"",
		childRunKey,
		childGraphKey,
		r.run.GetClusterKey(),
		placement,
		WithInitialArrivals(mapped...),
	); err != nil {
		return err
	}
	if _, err := advance(ctx, r.ws, childRunKey); err != nil {
		return err
	}

	// Record the composite activation with its exact pinned revision and 1-based attempt.
	visits := r.visits(nodeID)
	visits.Count++
	r.run.Activations = append(r.run.Activations, &s4wave_flowgraph.FlowgraphActivation{
		NodeId:             nodeID,
		ChildRunKey:        childRunKey,
		Inputs:             inputs,
		Key:                key,
		FlowgraphRevision:  r.run.GetFlowgraphRevision(),
		PreparedRevisionId: r.run.GetSelectedPreparedRevisionId(),
		Attempt:            visits.GetCount(),
	})
	return nil
}

// routeComposite advances an active composite Step's child run and routes its
// terminal output (or failure/pause) back into the parent run once settled.
func (r *runner) routeComposite(ctx context.Context, activation *s4wave_flowgraph.FlowgraphActivation) error {
	// Advance the child run and inspect its settled state.
	childRunKey := activation.GetChildRunKey()
	if _, err := advance(ctx, r.ws, childRunKey); err != nil {
		return err
	}
	childObj, childRun, childGraph, err := readRun(ctx, r.ws, childRunKey)
	defer world.ReleaseObjectState(childObj)
	if err != nil {
		return err
	}
	if childRun.GetState() == s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_RUNNING {
		return nil
	}
	if childRun.GetState() == s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_PAUSED && (isGateOnlyPause(childRun) || childRun.GetPause().IsActive()) {
		return nil
	}

	// Determine the composite outcome: failure on pause/cancel, or terminal output on complete.
	var (
		outPort      string
		childTaskKey string
		childOutPort string
		failure      string
	)
	switch childRun.GetState() {
	case s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_COMPLETE:
		outPort, childTaskKey, childOutPort, failure = compositeOutcome(
			r.graph.GetNodes()[activation.GetNodeId()],
			childGraph,
			childRun,
		)
	case s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_PAUSED:
		failure = formatCompositeFailure(activation.GetNodeId(), childRun.GetFlowgraphKey(), childRun, "paused")
	case s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_CANCELLED:
		failure = formatCompositeFailure(activation.GetNodeId(), childRun.GetFlowgraphKey(), childRun, "cancelled")
	default:
		failure = "composite run ended in state " + childRun.GetState().String()
	}

	// Commit any object sinks wired to the composite node's chosen output port.
	if failure == "" && childTaskKey != "" {
		childTask, err := forge_task.LookupTaskBody(ctx, r.ws, childTaskKey)
		if err != nil {
			return err
		}
		failure, err = r.commitSinksOutput(ctx, activation.GetNodeId(), outPort, childTask, childOutPort)
		if err != nil {
			return err
		}
	}

	// Route failure through failure_port or pause this branch; otherwise deliver output.
	activation.Done = true
	if failure != "" {
		if r.graph.GetNodes()[activation.GetNodeId()].GetStep().IsEffectful() {
			activation.Receipt = s4wave_flowgraph.FlowgraphReceiptState_FLOWGRAPH_RECEIPT_STATE_UNKNOWN
		}
		routed, err := r.routeFailure(ctx, activation, failure)
		if err != nil {
			return err
		}
		if routed {
			r.returnInbox(activation)
			return nil
		}
		r.run.Arrivals = append(r.run.Arrivals, activation.GetInputs()...)
		r.returnInbox(activation)
		r.pauseBranchWithReceipt(activation.GetNodeId(), activation.GetKey(), "", failure, activation.GetReceipt())
		return nil
	}
	r.returnInbox(activation)

	// Accumulate child run spend and record the confirmed outcome and capture.
	var childSpend uint64
	for _, v := range childRun.GetVisits() {
		childSpend += v.GetSpend()
	}
	activation.Receipt = s4wave_flowgraph.FlowgraphReceiptState_FLOWGRAPH_RECEIPT_STATE_CONFIRMED
	activation.Output = outPort
	r.clearStaleNode(activation.GetNodeId())
	r.recordCapture(activation, outPort)

	// Charge spend to the composite Step and forward the child output downstream.
	r.visits(activation.GetNodeId()).Spend += childSpend
	r.deliverOutput(activation.GetNodeId(), outPort, childTaskKey, childOutPort, activation.GetKey())
	return nil
}

// mapCompositeInputs translates parent arrivals on a composite Step's input
// ports into arrivals for matching unconnected input ports in the child graph.
func mapCompositeInputs(
	childGraph *s4wave_flowgraph.Flowgraph,
	inputs []*s4wave_flowgraph.FlowgraphArrival,
) []*s4wave_flowgraph.FlowgraphArrival {
	var mapped []*s4wave_flowgraph.FlowgraphArrival
	for _, arrival := range inputs {
		port := arrival.GetPort()
		if port == "" {
			continue
		}
		for _, childNodeID := range slices.Sorted(maps.Keys(childGraph.GetNodes())) {
			childNode := childGraph.GetNodes()[childNodeID]
			if childNode.GetTypeId() != s4wave_flowgraph.StepNodeTypeID {
				continue
			}
			p := childNode.FindPort(port)
			if p == nil || p.GetDirection() != s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_INPUT {
				continue
			}
			if slices.Contains(inputPorts(childGraph, childNodeID), port) {
				continue
			}
			mapped = append(mapped, &s4wave_flowgraph.FlowgraphArrival{
				NodeId: childNodeID,
				Port:   port,
				Key:    arrival.GetKey(),
				Source: arrival.GetSource(),
			})
		}
	}
	return mapped
}

// compositeOutcome selects the parent output port and backing child Task output
// from a completed child FlowgraphRun.
func compositeOutcome(
	parentNode *s4wave_flowgraph.FlowgraphNode,
	childGraph *s4wave_flowgraph.Flowgraph,
	childRun *s4wave_flowgraph.FlowgraphRun,
) (parentPort, childTaskKey, childOutPort, failure string) {
	// Collect terminal child activations whose chosen output has no outgoing Step wire.
	type terminal struct {
		taskKey string
		port    string
	}
	var terminals []terminal
	for _, act := range childRun.GetActivations() {
		if !act.GetDone() || act.GetOutput() == "" {
			continue
		}
		hasOutgoing := false
		for _, conn := range outgoing(childGraph, act.GetNodeId()) {
			if conn.GetOutputPort() == act.GetOutput() {
				hasOutgoing = true
				break
			}
		}
		if !hasOutgoing {
			terminals = append(terminals, terminal{taskKey: act.GetTaskKey(), port: act.GetOutput()})
		}
	}

	// Match a terminal output by name against the parent node's declared output ports.
	for _, t := range terminals {
		if p := parentNode.FindPort(t.port); p != nil && p.GetDirection() == s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_OUTPUT {
			return t.port, t.taskKey, t.port, ""
		}
	}

	// Fall back to mapping a single terminal output to a single declared parent output port.
	var parentOuts []string
	for _, p := range parentNode.GetPorts() {
		if p.GetDirection() == s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_OUTPUT {
			parentOuts = append(parentOuts, p.GetName())
		}
	}
	if len(terminals) == 1 && len(parentOuts) == 1 {
		return parentOuts[0], terminals[0].taskKey, terminals[0].port, ""
	}
	return "", "", "", "composite run produced no output matching a declared output port"
}

// newChildRunKey allocates an unused nested child run key under r.runKey.
func (r *runner) newChildRunKey(ctx context.Context) (string, error) {
	n := len(r.run.GetActivations())
	for _, v := range r.run.GetVisits() {
		n = max(n, int(v.GetCount()))
	}
	for {
		childKey := r.runKey + "/child/c" + strconv.Itoa(n)
		found, err := r.ws.HasObject(ctx, childKey)
		if err != nil {
			return "", err
		}
		if !found {
			return childKey, nil
		}
		n++
	}
}

// formatCompositeFailure builds a full causal failure path across nested
// composite subgraphs so every ancestor Step and the failing leaf Step stay
// visible from the root run.
func formatCompositeFailure(parentNodeID, childGraphKey string, childRun *s4wave_flowgraph.FlowgraphRun, outcome string) string {
	// Extract the child Step and reason from the child run's pause state.
	childNode := childRun.GetPausedNode()
	reason := childRun.GetPauseReason()
	if childNode == "" || reason == "" {
		for _, branch := range childRun.GetPausedBranches() {
			if childNode == "" {
				childNode = branch.GetNodeId()
			}
			if reason == "" {
				reason = branch.GetReason()
			}
			if childNode != "" && reason != "" {
				break
			}
		}
	}

	// Preserve any deeper causal chain already built by a grandchild composite.
	const prefix = "composite run paused at "
	if strings.HasPrefix(reason, prefix) {
		nested := strings.TrimPrefix(reason, prefix)
		return prefix + parentNodeID + " -> " + childGraphKey + "/" + nested
	}
	if outcome == "cancelled" {
		return "composite run cancelled at " + parentNodeID + " -> " + childGraphKey
	}
	target := childGraphKey
	if childNode != "" {
		target = childGraphKey + "/" + childNode
	}
	if reason == "" {
		return prefix + parentNodeID + " -> " + target
	}
	return prefix + parentNodeID + " -> " + target + ": " + reason
}
