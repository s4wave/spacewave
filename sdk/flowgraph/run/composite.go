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

// childCompletion advances a composite Step's child run and reads how it ended,
// or nil while it runs, waits at a closed gate, or is held by its owner.
func (r *runner) childCompletion(ctx context.Context, activation *s4wave_flowgraph.FlowgraphActivation) (*completion, error) {
	// Advance the child run and inspect its settled state.
	childRunKey := activation.GetChildRunKey()
	if _, err := advance(ctx, r.ws, childRunKey); err != nil {
		return nil, err
	}
	childObj, childRun, err := readRunBody(ctx, r.ws, childRunKey)
	world.ReleaseObjectState(childObj)
	if err != nil {
		return nil, err
	}
	if childRun.GetState() == s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_RUNNING {
		return nil, nil
	}
	if childRun.GetState() == s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_PAUSED && waitsToContinue(childRun) {
		return nil, nil
	}

	// Follow the output of a complete child to its Task. A paused or cancelled
	// child is a failure.
	nodeID, end := activation.GetNodeId(), &completion{}
	switch childRun.GetState() {
	case s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_COMPLETE:
		end, err = childOutput(ctx, r.ws, childRunKey, outputPorts(r.graph.GetNodes()[nodeID]))
		if err != nil {
			return nil, err
		}
	case s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_PAUSED:
		end.failure = formatCompositeFailure(nodeID, childRun.GetFlowgraphKey(), childRun, "paused")
	case s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_CANCELLED:
		end.failure = formatCompositeFailure(nodeID, childRun.GetFlowgraphKey(), childRun, "cancelled")
	default:
		end.failure = "composite run ended in state " + childRun.GetState().String()
	}

	// Charge what the child's Steps spent to the composite Step, also when the
	// child failed.
	for _, visits := range childRun.GetVisits() {
		end.spend = addSpend(end.spend, visits.GetSpend())
	}
	return end, nil
}

// childOutput finds the output of a complete child run that leaves one of the
// composite Step's output ports, and the Task that produced it. A child that
// ended in a composite Step of its own is followed into that Step's child run.
func childOutput(ctx context.Context, ws world.WorldState, childRunKey string, ports []string) (*completion, error) {
	// Match the child's terminal output to one of the ports.
	obj, run, graph, err := readRun(ctx, ws, childRunKey)
	world.ReleaseObjectState(obj)
	if err != nil {
		return nil, err
	}
	port, terminal, failure := compositeOutcome(ports, graph, run)
	if failure != "" {
		return &completion{failure: failure}, nil
	}

	// Follow the port a nested composite Step chose, and rename its output.
	if nested := terminal.GetChildRunKey(); nested != "" {
		end, err := childOutput(ctx, ws, nested, []string{terminal.GetOutput()})
		if err != nil {
			return nil, err
		}
		end.port = port
		return end, nil
	}

	// Read the Task that produced the value.
	task, err := forge_task.LookupTaskBody(ctx, ws, terminal.GetTaskKey())
	if err != nil {
		return nil, err
	}
	return &completion{port: port, task: task, taskKey: terminal.GetTaskKey(), outputName: terminal.GetOutput()}, nil
}

// activationOutput returns the Task output that a routed activation delivered, or
// nil when it delivered none.
func activationOutput(ctx context.Context, ws world.WorldState, activation *s4wave_flowgraph.FlowgraphActivation) (*s4wave_flowgraph.FlowgraphTaskOutput, error) {
	// An ordinary Step delivered its own Task's output.
	port := activation.GetOutput()
	if taskKey := activation.GetTaskKey(); taskKey != "" && port != "" {
		return &s4wave_flowgraph.FlowgraphTaskOutput{TaskKey: taskKey, OutputName: port}, nil
	}
	if activation.GetChildRunKey() == "" || activation.GetReceipt() != s4wave_flowgraph.FlowgraphReceiptState_FLOWGRAPH_RECEIPT_STATE_CONFIRMED {
		return nil, nil
	}

	// A confirmed composite Step delivered the output its child run ended with.
	end, err := childOutput(ctx, ws, activation.GetChildRunKey(), []string{port})
	if err != nil || end.failure != "" {
		return nil, err
	}
	return &s4wave_flowgraph.FlowgraphTaskOutput{TaskKey: end.taskKey, OutputName: end.outputName}, nil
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

// compositeOutcome selects the one of the parent's output ports that a completed
// child FlowgraphRun chose and the child activation that produced its value. Only
// the newest output of each child Step counts, and none that a resume of the
// child replaced.
func compositeOutcome(
	parentPorts []string,
	childGraph *s4wave_flowgraph.Flowgraph,
	childRun *s4wave_flowgraph.FlowgraphRun,
) (parentPort string, terminal *s4wave_flowgraph.FlowgraphActivation, failure string) {
	// Find the newest output of each child Step.
	newest := make(map[string]*s4wave_flowgraph.FlowgraphActivation)
	for _, act := range childRun.GetActivations() {
		if act.GetDone() && act.GetOutput() != "" {
			newest[act.GetNodeId()] = act
		}
	}

	// Collect terminal child activations whose chosen output has no outgoing Step wire.
	child := &runner{graph: childGraph}
	var terminals []*s4wave_flowgraph.FlowgraphActivation
	for _, act := range childRun.GetActivations() {
		if newest[act.GetNodeId()] != act || childRun.GetStaleNodes()[act.GetNodeId()] != "" {
			continue
		}
		if len(child.leaving(act.GetNodeId(), act.GetOutput(), s4wave_flowgraph.StepNodeTypeID)) == 0 {
			terminals = append(terminals, act)
		}
	}

	// Match a terminal output by name against the parent's output ports.
	for _, act := range terminals {
		if slices.Contains(parentPorts, act.GetOutput()) {
			return act.GetOutput(), act, ""
		}
	}

	// Fall back to mapping a single terminal output to a single declared parent output port.
	if len(terminals) == 1 && len(parentPorts) == 1 {
		return parentPorts[0], terminals[0], ""
	}
	return "", nil, "composite run produced no output matching a declared output port"
}

// outputPorts returns the names of the output ports declared on node.
func outputPorts(node *s4wave_flowgraph.FlowgraphNode) []string {
	var ports []string
	for _, p := range node.GetPorts() {
		if p.GetDirection() == s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_OUTPUT {
			ports = append(ports, p.GetName())
		}
	}
	return ports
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
	if after, ok := strings.CutPrefix(reason, prefix); ok {
		nested := after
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
