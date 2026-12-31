package flowgraph_run

import (
	"cmp"
	"context"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"

	timestamp "github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/block/blob"
	"github.com/s4wave/spacewave/db/world"
	world_parent "github.com/s4wave/spacewave/db/world/parent"
	world_types "github.com/s4wave/spacewave/db/world/types"
	forge_job "github.com/s4wave/spacewave/forge/job"
	forge_target "github.com/s4wave/spacewave/forge/target"
	forge_task "github.com/s4wave/spacewave/forge/task"
	task_tx "github.com/s4wave/spacewave/forge/task/tx"
	forge_value "github.com/s4wave/spacewave/forge/value"
	forge_worker "github.com/s4wave/spacewave/forge/worker"
	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
)

// pausedBranchKey indexes one (nodeID, key) pair inside runner.pausedSet.
type pausedBranchKey struct {
	// nodeID is the Step node ID.
	nodeID string
	// key is the arrival key, or empty for unkeyed Steps.
	key string
}

// gateSnapshot caches one FlowgraphGate evaluation for the duration of one advance call.
type gateSnapshot struct {
	// open reports whether the gate admits new Step activations.
	open bool
	// reason describes why the gate is closed when open is false.
	reason string
}

// runner advances one run within a World transaction.
type runner struct {
	// runKey identifies the owning run.
	runKey string
	// ws is the write transaction.
	ws world.WorldState
	// graph is the pinned Flowgraph body.
	graph *s4wave_flowgraph.Flowgraph
	// run is the run state being advanced.
	run *s4wave_flowgraph.FlowgraphRun
	// gates memoizes FlowgraphGate reads per advance call so K waiting keys pay 1 lookup.
	gates map[string]gateSnapshot
	// pausedSet mirrors r.run.PausedBranches for O(1) branch-pause checks.
	pausedSet map[pausedBranchKey]bool
	// connections indexes graph's connections once a completion needs them.
	connections connectionIndex
	// fillDeviceChecked memoizes generic fill-eligible Device placement per advance call.
	fillDeviceChecked bool
	// fillDevicePlacement is the memoized placement selected when fillDeviceChecked is true.
	fillDevicePlacement *forge_worker.Placement
	// fillDeviceReason holds the memoized pause reason when no fill-eligible Device exists.
	fillDeviceReason string
}

// advance routes the completed activations of a run, starts its ready Steps,
// and settles its state. It returns the Task keys of the running activations.
func advance(ctx context.Context, ws world.WorldState, runKey string) ([]string, error) {
	// Read the run and its pinned graph.
	obj, previous, graph, err := readRun(ctx, ws, runKey)
	defer world.ReleaseObjectState(obj)
	if err != nil {
		return nil, err
	}

	// A cancelled run never changes: its outputs are not routed.
	if previous.GetState() == s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_CANCELLED {
		return nil, nil
	}

	// Route outcomes, then start Steps and settle the state.
	r := &runner{runKey: runKey, ws: ws, graph: graph, run: previous.CloneVT()}
	if err := r.route(ctx); err != nil {
		return nil, err
	}
	if err := r.start(ctx); err != nil {
		return nil, err
	}
	r.settle()
	if r.run.GetPause().IsActive() && r.run.GetState() == s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_PAUSED {
		r.run.Pause = refreshRunPause(r.run)
		r.run.PauseReason = cmp.Or(r.run.Pause.GetReason(), r.run.Pause.GetSafePoint())
	}
	if err := deliverParentCallback(ctx, ws, runKey, r.run); err != nil {
		return nil, err
	}

	// Write the run only when it changed, so its own revision settles the loop.
	if !r.run.EqualVT(previous) {
		_, _, err = world.AccessObjectState(ctx, obj, true, func(cursor *block.Cursor) error {
			cursor.SetBlock(r.run, true)
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	return r.running(ctx)
}

// readRun reads a run object and its pinned graph. The caller releases obj.
func readRun(ctx context.Context, ws world.WorldState, runKey string) (
	world.ObjectState,
	*s4wave_flowgraph.FlowgraphRun,
	*s4wave_flowgraph.Flowgraph,
	error,
) {
	// Look up the run object.
	obj, found, err := ws.GetObject(ctx, runKey)
	if err != nil {
		return obj, nil, nil, err
	}
	if !found {
		return obj, nil, nil, world.ErrObjectNotFound
	}

	// Decode the run state and follow its graph reference.
	var run *s4wave_flowgraph.FlowgraphRun
	var graph *s4wave_flowgraph.Flowgraph
	_, _, err = world.AccessObjectState(ctx, obj, false, func(cursor *block.Cursor) error {
		// Decode the run. An empty object holds no run.
		var err error
		run, err = s4wave_flowgraph.UnmarshalFlowgraphRun(ctx, cursor)
		if err != nil {
			return err
		}
		if run == nil {
			return errors.New("flowgraph run object is empty")
		}

		// Follow the pinned graph.
		graph, err = run.FollowGraph(ctx, cursor)
		return err
	})
	return obj, run, graph, err
}

// completion is how one activation ended. An ordinary Step's own Task and the
// last Task of a composite Step's child run both report one, and finish applies
// the same rule to each.
type completion struct {
	// port is the output port the Step chose, empty after a failure.
	port string
	// task is the completed Task whose output leaves port, nil after a failure.
	task *forge_task.Task
	// taskKey is the key of task.
	taskKey string
	// outputName is the output of task that leaves port. It differs from port
	// when a child run's output is renamed.
	outputName string
	// spend is what the activation reported, also when it failed.
	spend uint64
	// failure says why the Step failed, empty after a success.
	failure string
}

// route finishes each activation that ended since the last advance. A standing
// run then drops the activations it routed, keeping the newest of each Step in
// Settled: their Tasks and the Job keep the record, so the run holds only the
// activations still running and at most one settled activation per Step.
func (r *runner) route(ctx context.Context) error {
	if r.run.GetStanding() {
		defer r.dropSettled()
	}
	for _, activation := range r.run.GetActivations() {
		// Skip routed activations.
		if activation.GetDone() {
			continue
		}

		// Read how the activation ended, advancing a composite Step's child
		// run first. A nil completion is still running.
		complete := r.taskCompletion
		if activation.GetChildRunKey() != "" {
			complete = r.childCompletion
		}
		end, err := complete(ctx, activation)
		if err != nil {
			return err
		}
		if end == nil {
			continue
		}
		if err := r.finish(ctx, activation, end); err != nil {
			return err
		}
	}
	return nil
}

// finish marks an ended activation done and delivers its chosen output along
// the chosen port's connections, committing it to the object sinks they reach
// in the same transaction. A failed activation, or one a sink refuses, requeues
// its inputs and pauses the run at its Step, unless its failure port takes the
// failure. Either way the reported spend counts, and the live inputs the
// activation never acknowledged return to the arrivals with their keys, so the
// next readiness pass starts a successor that receives them.
func (r *runner) finish(ctx context.Context, activation *s4wave_flowgraph.FlowgraphActivation, end *completion) error {
	// Resolve the routing key and commit the sinks of a successful outcome.
	nodeID, key, failure := activation.GetNodeId(), activation.GetKey(), end.failure
	var err error
	if failure == "" {
		key, failure, err = r.routingKey(ctx, end.task, key)
		if err != nil {
			return err
		}
	}
	if failure == "" {
		failure, err = r.commitSinks(ctx, nodeID, end)
		if err != nil {
			return err
		}
	}

	// Mark the activation done, count its spend once, and retire its one-shot
	// Task so workers drop keypair demand while keeping its body and outputs.
	// A child run retires its own Tasks.
	activation.Done = true
	countSpend(r.run, nodeID, end.spend)
	if taskKey := activation.GetTaskKey(); taskKey != "" {
		if err := forge_task.RetireTask(ctx, r.ws, taskKey, ""); err != nil {
			return err
		}
	}

	// Route a failure through failure_port, or requeue the inputs and pause.
	if failure != "" {
		effect, err := resolveStepEffectiveEffect(ctx, r.ws, r.graph.GetNodes()[nodeID].GetStep(), nil)
		if err != nil {
			return err
		}
		if effect != nil {
			activation.Receipt = s4wave_flowgraph.FlowgraphReceiptState_FLOWGRAPH_RECEIPT_STATE_UNKNOWN
		}
		routed, err := r.routeFailure(ctx, activation, failure)
		if err != nil {
			return err
		}
		if !routed {
			r.run.Arrivals = append(r.run.Arrivals, activation.GetInputs()...)
			r.pauseBranchWithReceipt(nodeID, activation.GetKey(), "", failure, activation.GetReceipt())
		}
		r.returnInbox(activation)
		return nil
	}
	r.returnInbox(activation)

	// Record the confirmed receipt and capture provenance, then deliver.
	activation.Receipt = s4wave_flowgraph.FlowgraphReceiptState_FLOWGRAPH_RECEIPT_STATE_CONFIRMED
	activation.Output = end.port
	r.clearStaleNode(nodeID)
	r.recordCapture(activation, end)
	r.deliver(nodeID, end, key)
	return nil
}

// taskCompletion reads how an ordinary Step's activation ended, or nil while
// its Task runs.
func (r *runner) taskCompletion(ctx context.Context, activation *s4wave_flowgraph.FlowgraphActivation) (*completion, error) {
	// Wait for the Task.
	task, err := forge_task.LookupTaskBody(ctx, r.ws, activation.GetTaskKey())
	if err != nil || !task.IsComplete() {
		return nil, err
	}

	// Read the outcome. A Step failure leaves the inputs for a resume.
	port, spend, failure, err := r.outcome(ctx, activation.GetNodeId(), task)
	if err != nil {
		return nil, err
	}

	// Reused outputs repeat the spend that already counted where they were
	// produced.
	if spend != 0 {
		cached, err := forge_task.IsTaskResultCached(ctx, r.ws, activation.GetTaskKey(), task)
		if err != nil {
			return nil, err
		}
		if cached {
			spend = 0
		}
	}
	return &completion{
		port:       port,
		task:       task,
		taskKey:    activation.GetTaskKey(),
		outputName: port,
		spend:      spend,
		failure:    failure,
	}, nil
}

// outcome reads the output port a completed activation chose and the spend it
// reported, also when it chose no port. failure describes a Step failure; err is
// a World error.
func (r *runner) outcome(ctx context.Context, nodeID string, task *forge_task.Task) (
	port string,
	spend uint64,
	failure string,
	err error,
) {
	// Fail the Step when its Task failed.
	if result := task.GetResult(); !result.IsSuccessful() {
		result.FillFailError()
		return "", 0, "step failed: " + result.GetFailError(), nil
	}

	// Collect the set outputs that select output ports, and read the spend.
	node := r.graph.GetNodes()[nodeID]
	var ports []string
	for _, output := range task.GetValueSet().GetOutputs() {
		if output.IsEmpty() {
			continue
		}
		if output.GetName() == s4wave_flowgraph.SpendOutputName {
			spend, failure, err = r.readSpend(ctx, output)
			if failure != "" || err != nil {
				return "", 0, failure, err
			}
			continue
		}
		if node.FindPort(output.GetName()).GetDirection() == s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_OUTPUT {
			ports = append(ports, output.GetName())
		}
	}

	// Require exactly one chosen port.
	if len(ports) != 1 {
		return "", spend, "step set " + strconv.Itoa(len(ports)) + " output ports, want one", nil
	}
	return ports[0], spend, "", nil
}

// readSpend reads a spend output as a decimal integer blob.
func (r *runner) readSpend(ctx context.Context, output *forge_value.Value) (uint64, string, error) {
	// Read the blob the output references.
	data, err := r.readOutput(ctx, output)
	if err != nil {
		return 0, "", err
	}

	// Parse the decimal spend.
	spend, err := strconv.ParseUint(strings.TrimSpace(string(data)), 10, 64)
	if err != nil {
		return 0, "spend: " + err.Error(), nil
	}
	return spend, "", nil
}

// addSpend adds two spends. The sum stops at the largest value, so it never
// wraps back below a Step's bound.
func addSpend(a, b uint64) uint64 {
	return a + min(b, math.MaxUint64-a)
}

// countSpend adds the spend of an ended activation to its Step's counters.
func countSpend(run *s4wave_flowgraph.FlowgraphRun, nodeID string, spend uint64) {
	visits := (&runner{run: run}).visits(nodeID)
	visits.Spend = addSpend(visits.Spend, spend)
}

// totalSpend sums what the Steps of a run spent.
func totalSpend(run *s4wave_flowgraph.FlowgraphRun) uint64 {
	var spend uint64
	for _, visits := range run.GetVisits() {
		spend = addSpend(spend, visits.GetSpend())
	}
	return spend
}

// deliver queues a completed output for each Step input connected to the node's
// chosen port, in connection ID order, so a port with several connections forks
// the run.
func (r *runner) deliver(nodeID string, end *completion, key string) {
	for _, connection := range r.leaving(nodeID, end.port, s4wave_flowgraph.StepNodeTypeID) {
		arrival := newArrival(connection, key)
		arrival.Source = &s4wave_flowgraph.FlowgraphArrival_TaskOutput{
			TaskOutput: &s4wave_flowgraph.FlowgraphTaskOutput{TaskKey: end.taskKey, OutputName: end.outputName},
		}
		r.run.Arrivals = append(r.run.Arrivals, arrival)
	}
}

// newArrival returns an arrival that crossed connection, without its source.
func newArrival(connection *s4wave_flowgraph.FlowgraphConnection, key string) *s4wave_flowgraph.FlowgraphArrival {
	return &s4wave_flowgraph.FlowgraphArrival{
		NodeId:   connection.GetInputNode(),
		Port:     connection.GetInputPort(),
		Key:      key,
		FromNode: connection.GetOutputNode(),
		FromPort: connection.GetOutputPort(),
	}
}

// commitSinks writes the output a completed activation chose as the state of
// each object sink its port feeds. It runs in the transaction that routes the
// activation, so a sink's object changes exactly when the activation routes, and
// once. A sink whose object exists without the sink's type belongs to another
// writer: failure identifies the object and no sink is written, so the run
// pauses at the Step with its inputs kept. So does a port that feeds one object
// under two types. A missing object is created with the sink's type, and an
// object that several sinks share is written once. ObjectSink.tla models the
// rule for one sink.
func (r *runner) commitSinks(ctx context.Context, nodeID string, end *completion) (string, error) {
	// Find the sinks the port feeds.
	connections := r.leaving(nodeID, end.port, s4wave_flowgraph.ObjectSinkNodeTypeID)
	if len(connections) == 0 {
		return "", nil
	}

	// Resolve the chosen value.
	output, _ := end.task.GetValueSet().LookupOutput(end.outputName)
	ref, err := output.ToBucketRef()
	if err != nil {
		return "", err
	}
	if ref.GetRootRef().GetEmpty() {
		return "output " + end.port + " feeds an object sink but holds no value", nil
	}

	// Keep one sink per object, since they all write the same value.
	types := make(map[string]string, len(connections))
	sinks := make([]*s4wave_flowgraph.FlowgraphNode, 0, len(connections))
	for _, connection := range connections {
		sink := r.graph.GetNodes()[connection.GetInputNode()]
		key, typeID := sink.GetObjectKey(), sink.GetParameters()[s4wave_flowgraph.ObjectSinkTypeParameter]
		if other, shared := types[key]; !shared {
			types[key] = typeID
			sinks = append(sinks, sink)
		} else if other != typeID {
			return "object sinks want " + key + " as both " + other + " and " + typeID, nil
		}
	}

	// Check every sink's object before writing any, so a refusal writes none.
	objs := make([]world.ObjectState, len(sinks))
	defer func() {
		for _, obj := range objs {
			world.ReleaseObjectState(obj)
		}
	}()
	for i, sink := range sinks {
		key, typeID := sink.GetObjectKey(), sink.GetParameters()[s4wave_flowgraph.ObjectSinkTypeParameter]
		obj, found, err := r.ws.GetObject(ctx, key)
		objs[i] = obj
		if err != nil || !found {
			if err != nil {
				return "", err
			}
			continue
		}
		objType, err := world_types.GetObjectType(ctx, r.ws, key)
		if err != nil {
			return "", err
		}
		if objType != typeID {
			return "object sink " + key + " holds type " + strconv.Quote(objType) + ", want " + typeID, nil
		}
	}

	// Write each sink, creating a missing object with the sink's type.
	for i, sink := range sinks {
		if objs[i] != nil {
			base, _, err := objs[i].GetRootRef(ctx)
			if err != nil {
				return "", err
			}
			if _, err := objs[i].SetRootRef(ctx, ref, world.ObjectRootExpectation(base)); err != nil {
				return "", err
			}
			continue
		}
		key := sink.GetObjectKey()
		created, err := r.ws.CreateObject(ctx, key, ref)
		world.ReleaseObjectState(created)
		if err != nil {
			return "", err
		}
		if err := world_types.SetObjectType(ctx, r.ws, key, sink.GetParameters()[s4wave_flowgraph.ObjectSinkTypeParameter]); err != nil {
			return "", err
		}
	}
	return "", nil
}

// outputEnd names an output port of one node.
type outputEnd struct {
	// nodeID is the node.
	nodeID string
	// port is its output port.
	port string
}

// connectionIndex lists a graph's connections by the output port they leave, in
// connection ID order.
type connectionIndex map[outputEnd][]*s4wave_flowgraph.FlowgraphConnection

// indexConnections indexes graph in one pass over its connections.
func indexConnections(graph *s4wave_flowgraph.Flowgraph) connectionIndex {
	connections := graph.GetConnections()
	index := make(connectionIndex, len(connections))
	for _, id := range slices.Sorted(maps.Keys(connections)) {
		connection := connections[id]
		end := outputEnd{nodeID: connection.GetOutputNode(), port: connection.GetOutputPort()}
		index[end] = append(index[end], connection)
	}
	return index
}

// leaving returns the connections from a node's port into nodes of a type. The
// first call of an advance indexes the graph, and each call then visits only the
// port's own connections.
func (r *runner) leaving(nodeID, port, typeID string) []*s4wave_flowgraph.FlowgraphConnection {
	// Index the graph on first use.
	if r.connections == nil {
		r.connections = indexConnections(r.graph)
	}

	// Keep the port's connections that end at the type.
	var out []*s4wave_flowgraph.FlowgraphConnection
	for _, connection := range r.connections[outputEnd{nodeID: nodeID, port: port}] {
		if r.graph.GetNodes()[connection.GetInputNode()].GetTypeId() == typeID {
			out = append(out, connection)
		}
	}
	return out
}

// outgoing returns the connections from a node into Step inputs, in
// connection ID order.
func outgoing(graph *s4wave_flowgraph.Flowgraph, nodeID string) []*s4wave_flowgraph.FlowgraphConnection {
	var out []*s4wave_flowgraph.FlowgraphConnection
	connections := graph.GetConnections()
	for _, id := range slices.Sorted(maps.Keys(connections)) {
		connection := connections[id]
		if connection.GetOutputNode() == nodeID && graph.GetNodes()[connection.GetInputNode()].GetTypeId() == s4wave_flowgraph.StepNodeTypeID {
			out = append(out, connection)
		}
	}
	return out
}

// start activates each ready Step while the run is running. A Step is ready
// when every connected input port has an arrival, so a Step joins its inbound
// branches. A Step with no connected input is ready on a start arrival. A
// keyed Step is ready per key: its ports are met by arrivals that carry one
// key, and an arrival for a key with a running activation goes to that
// activation's inbox, in any run state.
func (r *runner) start(ctx context.Context) error {
	// Clear gate-paused branches whose FlowgraphGate has opened before admitting Steps.
	if err := r.releaseOpenGates(ctx); err != nil {
		return err
	}
	nodes := r.graph.GetNodes()
	for _, id := range slices.Sorted(maps.Keys(nodes)) {
		// Skip nodes that are not Steps.
		step := nodes[id].GetStep()
		if step == nil {
			continue
		}

		// Activate the Step once per complete set of inputs.
		ports := inputPorts(r.graph, id)
		gateKey := strings.TrimSpace(step.GetGateObjectKey())
		if step.GetKeyed() {
			r.deliverLive(id)
		}
		if r.run.GetState() != s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_RUNNING {
			continue
		}
		if gateKey != "" && r.blocked(id, step) == "" {
			if !r.hasArrivalsForNode(id) {
				continue
			}
			snap, err := r.checkGate(ctx, gateKey)
			if err != nil {
				return err
			}
			if !snap.open {
				r.parkReadyBranchesForGate(id, ports, step.GetKeyed(), gateKey, snap.reason)
				continue
			}
		}
		for r.run.GetState() == s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_RUNNING {
			taken, key := r.ready(id, ports, step.GetKeyed())
			if taken == nil {
				break
			}
			if reason := r.blocked(id, step); reason != "" {
				r.pauseBranch(id, key, reason)
				continue
			}
			if gateKey != "" {
				snap, err := r.checkGate(ctx, gateKey)
				if err != nil {
					return err
				}
				if !snap.open {
					r.pauseBranchForGate(id, key, gateKey, snap.reason)
					continue
				}
			}
			placement, reason, err := r.stepPlacement(ctx, id, step)
			if err != nil {
				return err
			}
			if reason != "" {
				r.pauseBranch(id, key, reason)
				continue
			}
			if err := r.activate(ctx, id, step, key, placement, r.consume(taken)); err != nil {
				return err
			}
			if step.GetKeyed() {
				r.deliverLive(id)
			}
		}
	}
	return nil
}

// ready returns the indexes of the arrivals that activate a Step and the key
// they share, or nil when an input port has none. An unkeyed Step takes the
// earliest arrival at each port, whatever its key, and returns no key. A
// keyed Step takes the earliest key, in arrival order, that has an arrival at
// every port.
func (r *runner) ready(nodeID string, ports []string, keyed bool) ([]int, string) {
	// A Step without connected inputs takes a start arrival (port ""), or its
	// declared boundary input ports when seeded by a composite parent run.
	if len(ports) == 0 {
		hasStart := false
		for _, arrival := range r.run.GetArrivals() {
			if arrival.GetNodeId() == nodeID && arrival.GetPort() == "" {
				hasStart = true
				break
			}
		}
		if !hasStart {
			if declared := declaredInputPorts(r.graph.GetNodes()[nodeID]); len(declared) > 0 {
				ports = declared
			}
		}
		if len(ports) == 0 {
			ports = []string{""}
		}
	}

	// Index the Step's earliest arrival at each port, by key for a keyed Step
	// and under one empty key otherwise, keeping the keys in arrival order.
	var tries []string
	earliest := make(map[string]map[string]int)
	for i, arrival := range r.run.GetArrivals() {
		if arrival.GetNodeId() != nodeID {
			continue
		}
		var key string
		if keyed {
			key = arrival.GetKey()
		}
		byPort := earliest[key]
		if byPort == nil {
			byPort = make(map[string]int)
			earliest[key] = byPort
			tries = append(tries, key)
		}
		if _, ok := byPort[arrival.GetPort()]; !ok {
			byPort[arrival.GetPort()] = i
		}
	}

	// Take the first unpaused key with an arrival at every port.
	for _, key := range tries {
		if r.isBranchPaused(nodeID, key) {
			continue
		}
		taken := make([]int, 0, len(ports))
		for _, port := range ports {
			i, ok := earliest[key][port]
			if !ok {
				break
			}
			taken = append(taken, i)
		}
		if len(taken) == len(ports) {
			return taken, key
		}
	}
	return nil, ""
}

// consume removes the arrivals at the given indexes and returns them.
func (r *runner) consume(taken []int) []*s4wave_flowgraph.FlowgraphArrival {
	// Collect the taken arrivals, then remove them from the queue.
	inputs := make([]*s4wave_flowgraph.FlowgraphArrival, 0, len(taken))
	drop := make(map[*s4wave_flowgraph.FlowgraphArrival]bool, len(taken))
	for _, i := range taken {
		inputs = append(inputs, r.run.Arrivals[i])
		drop[r.run.Arrivals[i]] = true
	}
	r.run.Arrivals = slices.DeleteFunc(r.run.Arrivals, func(arrival *s4wave_flowgraph.FlowgraphArrival) bool {
		return drop[arrival]
	})
	return inputs
}

// blocked returns why a Step may not activate again, or an empty string when
// the Step may activate again.
func (r *runner) blocked(nodeID string, step *s4wave_flowgraph.FlowgraphStep) string {
	reason, _ := stepBlockReason(step, r.run.GetVisits()[nodeID], 0)
	return reason
}

// activate adds a Task running the Step to the run's Job, with each input
// port wired to the output or event object that arrived there. key is the key
// of a keyed Step's activation, and empty for an unkeyed Step. placement fixes
// the Worker that runs the Task, or is nil for any Worker of the Cluster.
func (r *runner) activate(
	ctx context.Context,
	nodeID string,
	step *s4wave_flowgraph.FlowgraphStep,
	key string,
	placement *forge_worker.Placement,
	inputs []*s4wave_flowgraph.FlowgraphArrival,
) error {
	// Composite Steps start a nested child FlowgraphRun instead of a Forge Task.
	if step.GetCompositeFlowgraphKey() != "" {
		return r.activateComposite(ctx, nodeID, step, key, placement, inputs)
	}

	// Wire each arrival as a Forge input named after its port.
	target := step.GetTarget().CloneVT()
	for _, arrival := range inputs {
		input := arrivalInput(arrival)
		if input == nil {
			continue
		}
		target.Inputs = slices.DeleteFunc(target.Inputs, func(existing *forge_target.Input) bool {
			return existing.GetName() == input.GetName()
		})
		target.Inputs = append(target.Inputs, input)
	}

	// Reserve the next activation identity and advance the monotonic watermark.
	jobKey := r.run.GetJobKey()
	name, taskKey, seq, err := r.newTaskName(ctx, jobKey)
	if err != nil {
		return err
	}
	if seq < math.MaxUint64 {
		r.run.NextActivationSeq = max(r.run.GetNextActivationSeq(), seq+1)
	}

	// Stage the activation context until TxUpdateInputs adopts it into the Task.
	stage, err := r.ws.StageWorldState(ctx)
	if err != nil {
		return err
	}
	defer stage.Release()
	contextValue, err := r.contextInput(ctx, stage.AccessWorldState, target, taskKey, key, nodeID)
	if err != nil {
		return err
	}
	obj, _, err := forge_task.CreateTaskWithTarget(ctx, r.ws, "", taskKey, name, target, "", 1, placement, timestamp.Now())
	world.ReleaseObjectState(obj)
	if err != nil {
		return err
	}

	// Retain the context as a scheduler-supplied Task input before publishing
	// the activation. Forge carries this ValueSet through its Pass and Execution.
	update := task_tx.NewTxUpdateInputs(taskKey)
	update.TxUpdateInputs.ValueSet = &forge_target.ValueSet{Inputs: []*forge_value.Value{contextValue}}
	if _, _, err := r.ws.ApplyWorldOp(ctx, update, ""); err != nil {
		return err
	}

	// Link the Task into the Job, which wakes the Job's Cluster.
	if err := world_parent.SetObjectParent(ctx, r.ws, taskKey, jobKey, false); err != nil {
		return err
	}
	if err := forge_job.LinkTask(ctx, r.ws, jobKey, taskKey); err != nil {
		return err
	}

	// Record the activation with its exact pinned revision and 1-based attempt.
	visits := r.visits(nodeID)
	visits.Count++
	r.run.Activations = append(r.run.Activations, &s4wave_flowgraph.FlowgraphActivation{
		NodeId:             nodeID,
		TaskKey:            taskKey,
		Inputs:             inputs,
		Key:                key,
		FlowgraphRevision:  r.run.GetFlowgraphRevision(),
		PreparedRevisionId: r.run.GetSelectedPreparedRevisionId(),
		Attempt:            visits.GetCount(),
	})
	return nil
}

// newTaskName returns the name, key, and sequence number of the Job's next
// Task. A standing run drops routed activations and may prune older completed
// Tasks or reset Step visits, so the search starts at the largest of the
// monotonic NextActivationSeq watermark, the active activation count, and the
// summed Step visits, then skips any existing Task key.
func (r *runner) newTaskName(ctx context.Context, jobKey string) (string, string, uint64, error) {
	// Start beyond every activation already recorded by the run.
	n := max(uint64(len(r.run.GetActivations())), r.run.GetNextActivationSeq())
	var visits uint64
	for _, v := range r.run.GetVisits() {
		visits += uint64(v.GetCount())
	}
	n = max(n, visits)

	// Skip durable Tasks retained by the Job after the run drops their activations.
	for {
		name := "a" + strconv.FormatUint(n, 10)
		taskKey := forge_job.NewJobTaskKey(jobKey, name)
		found, err := r.ws.HasObject(ctx, taskKey)
		if err != nil {
			return "", "", 0, err
		}
		if !found {
			return name, taskKey, n, nil
		}
		n++
	}
}

// arrivalInput returns the Forge input that reads an arrival at its port: the
// Task output for a Task-output arrival, and the World object for an event
// arrival. The Task reads that object as any WORLD_OBJECT input. The event
// ID stays in the run's record of the activation's inputs. A start arrival has
// no port and no input, so arrivalInput returns nil.
func arrivalInput(arrival *s4wave_flowgraph.FlowgraphArrival) *forge_target.Input {
	port := arrival.GetPort()
	if port == "" {
		return nil
	}
	if event := arrival.GetEvent(); event != nil {
		return &forge_target.Input{
			Name:      port,
			InputType: forge_target.InputType_InputType_WORLD_OBJECT,
			WorldObject: &forge_target.InputWorldObject{
				ObjectKey: event.GetObjectKey(),
			},
		}
	}
	return &forge_target.Input{
		Name:      port,
		InputType: forge_target.InputType_InputType_TASK_OUTPUT,
		TaskOutput: &forge_target.InputTaskOutput{
			TaskKey:    arrival.GetTaskOutput().GetTaskKey(),
			OutputName: arrival.GetTaskOutput().GetOutputName(),
		},
	}
}

// settle completes a running run with nothing running or waiting, and pauses
// one whose waiting inputs can no longer meet. Inputs waiting at a Step that a
// branch not taken left unable to run are dropped first, so a run whose
// decision routed away from a join completes. A standing run does neither: it
// is never COMPLETE, and an arrival waiting at a joined Step is the next
// event's partner, not a stuck input.
func (r *runner) settle() {
	// Settle only a running run with nothing running, never a standing one.
	if r.run.GetStanding() || r.run.GetState() != s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_RUNNING || r.hasActiveActivation() {
		return
	}

	// Drop the inputs of each Step a branch not taken left unable to run.
	filled := make(map[string]map[string]bool)
	for _, arrival := range r.run.GetArrivals() {
		id := arrival.GetNodeId()
		if filled[id] == nil {
			filled[id] = make(map[string]bool)
		}
		filled[id][arrival.GetPort()] = true
	}
	stranded := make(map[string]bool, len(filled))
	for id, ports := range filled {
		stranded[id] = r.stranded(id, ports)
	}
	r.run.Arrivals = slices.DeleteFunc(r.run.GetArrivals(), func(arrival *s4wave_flowgraph.FlowgraphArrival) bool {
		return stranded[arrival.GetNodeId()]
	})

	// Pause on any waiting input when no branch paused yet, then settle to
	// PAUSED if any branch remains paused or COMPLETE otherwise.
	if len(r.run.GetPausedBranches()) == 0 {
		if arrivals := r.run.GetArrivals(); len(arrivals) != 0 {
			r.pauseBranch(arrivals[0].GetNodeId(), arrivals[0].GetKey(), "step is missing inputs")
		}
	}
	if branches := r.run.GetPausedBranches(); len(branches) != 0 {
		r.run.State = s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_PAUSED
		r.run.PausedNode = branches[0].GetNodeId()
		r.run.PauseReason = branches[0].GetReason()
		return
	}
	r.run.State = s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_COMPLETE
	if r.run.GetSettledAt() == nil {
		r.run.SettledAt = timestamp.Now()
	}
}

// stranded reports whether a Step, whose waiting arrivals fill the ports in
// filled, waits on an input port that a branch not taken will never fill:
// every node feeding the port has activated, and none of its activations chose
// the output that feeds it. A port missing for another reason, such as a
// feeding node that never ran, leaves the Step waiting, so the run pauses
// there.
func (r *runner) stranded(nodeID string, filled map[string]bool) bool {
	for _, port := range inputPorts(r.graph, nodeID) {
		if !filled[port] && r.notTaken(nodeID, port) {
			return true
		}
	}
	return false
}

// notTaken reports whether every connection into a Step's input port comes
// from a node whose activations all routed an output, none of them the
// connection's output. A failed activation routed nothing.
func (r *runner) notTaken(nodeID, port string) bool {
	for _, connection := range r.graph.GetConnections() {
		if connection.GetInputNode() != nodeID || connection.GetInputPort() != port {
			continue
		}

		// Require the feeding node to have run and routed elsewhere.
		ran := false
		for _, activation := range r.run.GetActivations() {
			if activation.GetNodeId() != connection.GetOutputNode() {
				continue
			}
			output := activation.GetOutput()
			if !activation.GetDone() || output == "" || output == connection.GetOutputPort() {
				return false
			}
			ran = true
		}
		if !ran {
			return false
		}
	}
	return true
}

// pauseBranch records a paused Step and key without stopping independent
// branches of the same run. The first reason for a (nodeID, key) is kept.
func (r *runner) pauseBranch(nodeID, key, reason string) {
	r.pauseBranchWithReceipt(nodeID, key, "", reason, s4wave_flowgraph.FlowgraphReceiptState_FLOWGRAPH_RECEIPT_STATE_UNSPECIFIED)
}

// pauseBranchForGate records a paused Step and key, tagging gateKey when a
// closed FlowgraphGate caused the pause so releaseOpenGates can auto-clear it.
func (r *runner) pauseBranchForGate(nodeID, key, gateKey, reason string) {
	r.pauseBranchWithReceipt(nodeID, key, gateKey, reason, s4wave_flowgraph.FlowgraphReceiptState_FLOWGRAPH_RECEIPT_STATE_UNSPECIFIED)
}

// pauseBranchWithReceipt records a paused Step and key with its optional gate
// key and receipt state.
func (r *runner) pauseBranchWithReceipt(
	nodeID, key, gateKey, reason string,
	receipt s4wave_flowgraph.FlowgraphReceiptState,
) {
	if r.isBranchPaused(nodeID, key) {
		return
	}
	r.run.PausedBranches = append(r.run.PausedBranches, &s4wave_flowgraph.FlowgraphPausedBranch{
		NodeId:        nodeID,
		Key:           key,
		Reason:        reason,
		GateObjectKey: gateKey,
		Receipt:       receipt,
	})
	if r.pausedSet != nil {
		r.pausedSet[pausedBranchKey{nodeID: nodeID, key: key}] = true
	}
}

// parkReadyBranchesForGate parks every ready unpaused key for nodeID behind a
// closed gate in one O(arrivals) pass instead of repeatedly scanning arrivals.
func (r *runner) parkReadyBranchesForGate(nodeID string, ports []string, keyed bool, gateKey, reason string) {
	// Resolve effective input ports the same way ready() does.
	if len(ports) == 0 {
		hasStart := false
		for _, arrival := range r.run.GetArrivals() {
			if arrival.GetNodeId() == nodeID && arrival.GetPort() == "" {
				hasStart = true
				break
			}
		}
		if !hasStart {
			if declared := declaredInputPorts(r.graph.GetNodes()[nodeID]); len(declared) > 0 {
				ports = declared
			}
		}
		if len(ports) == 0 {
			ports = []string{""}
		}
	}

	// Collect all keys with arrivals at every required port in arrival order.
	var tries []string
	seenPorts := make(map[string]map[string]bool)
	for _, arrival := range r.run.GetArrivals() {
		if arrival.GetNodeId() != nodeID {
			continue
		}
		var key string
		if keyed {
			key = arrival.GetKey()
		}
		byPort := seenPorts[key]
		if byPort == nil {
			byPort = make(map[string]bool)
			seenPorts[key] = byPort
			tries = append(tries, key)
		}
		byPort[arrival.GetPort()] = true
	}
	for _, key := range tries {
		if r.isBranchPaused(nodeID, key) {
			continue
		}
		complete := true
		for _, port := range ports {
			if !seenPorts[key][port] {
				complete = false
				break
			}
		}
		if complete {
			r.pauseBranchForGate(nodeID, key, gateKey, reason)
		}
	}
}

// hasArrivalsForNode reports whether r.run.Arrivals holds at least one entry for nodeID.
func (r *runner) hasArrivalsForNode(nodeID string) bool {
	for _, arrival := range r.run.GetArrivals() {
		if arrival.GetNodeId() == nodeID {
			return true
		}
	}
	return false
}

// isGateOnlyPause reports whether run is paused solely on closed FlowgraphGates
// so a parent composite Step keeps waiting instead of failing immediately.
func isGateOnlyPause(run *s4wave_flowgraph.FlowgraphRun) bool {
	branches := run.GetPausedBranches()
	if len(branches) == 0 {
		return false
	}
	for _, branch := range branches {
		if strings.TrimSpace(branch.GetGateObjectKey()) == "" {
			return false
		}
	}
	return true
}

// waitsToContinue reports whether a paused child run is only held, by a closed
// gate or by its owner, so its parent waits for the outcome.
func waitsToContinue(run *s4wave_flowgraph.FlowgraphRun) bool {
	return isGateOnlyPause(run) || run.GetPause().IsActive()
}

// checkGate reads and memoizes gateKey once per advance call, failing closed
// when the gate object is absent or open is false.
func (r *runner) checkGate(ctx context.Context, gateKey string) (gateSnapshot, error) {
	// Return the memoized gate evaluation when already read during this advance.
	if r.gates == nil {
		r.gates = make(map[string]gateSnapshot)
	}
	if snap, cached := r.gates[gateKey]; cached {
		return snap, nil
	}

	// Read the FlowgraphGate World object once and cache its open/closed decision.
	snap, err := lookupGateSnapshot(ctx, r.ws, gateKey)
	if err != nil {
		return gateSnapshot{}, err
	}
	r.gates[gateKey] = snap
	return snap, nil
}

// lookupGateSnapshot reads gateKey from ws, failing closed when the gate
// object is absent or open is false.
func lookupGateSnapshot(ctx context.Context, ws world.WorldState, gateKey string) (gateSnapshot, error) {
	gate, err := s4wave_flowgraph.LookupFlowgraphGateBody(ctx, ws, gateKey)
	switch {
	case errors.Is(err, world.ErrObjectNotFound):
		return gateSnapshot{open: false, reason: "flowgraph gate " + gateKey + " is closed"}, nil
	case err != nil:
		return gateSnapshot{}, err
	case !gate.GetOpen():
		reason := strings.TrimSpace(gate.GetReason())
		if reason == "" {
			reason = "flowgraph gate " + gateKey + " is closed"
		}
		return gateSnapshot{open: false, reason: reason}, nil
	default:
		return gateSnapshot{open: true}, nil
	}
}

// releaseOpenGates removes gate-paused branches whose FlowgraphGate is now open
// and wakes a PAUSED run so newly unblocked branches can admit immediately.
func (r *runner) releaseOpenGates(ctx context.Context) error {
	// Skip when no branches are paused.
	if len(r.run.GetPausedBranches()) == 0 {
		return nil
	}

	// Evaluate each gate-paused branch via the memoized gate cache, and on
	// standing runs also retry transient fill-device eligibility pauses.
	cleared := false
	kept := make([]*s4wave_flowgraph.FlowgraphPausedBranch, 0, len(r.run.GetPausedBranches()))
	for _, branch := range r.run.GetPausedBranches() {
		gateKey := strings.TrimSpace(branch.GetGateObjectKey())
		if gateKey == "" {
			step := r.graph.GetNodes()[branch.GetNodeId()].GetStep()
			if r.run.GetStanding() && step.GetRequireFillEligibleDevice() && strings.Contains(branch.GetReason(), "fill-eligible") {
				cleared = true
				continue
			}
			kept = append(kept, branch)
			continue
		}
		snap, err := r.checkGate(ctx, gateKey)
		if err != nil {
			return err
		}
		if snap.open {
			cleared = true
			continue
		}
		kept = append(kept, branch)
	}
	if !cleared {
		return nil
	}

	// Update PausedBranches, invalidate pausedSet, and wake a gate-paused run
	// unless an explicit owner pause holds the run at its safe point.
	r.run.PausedBranches = kept
	r.pausedSet = nil
	if r.run.GetState() == s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_PAUSED && !r.run.GetPause().IsActive() {
		r.run.State = s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_RUNNING
		r.run.PausedNode = ""
		r.run.PauseReason = ""
	}
	return nil
}

// isBranchPaused reports whether (nodeID, key) is paused in this run in O(1).
func (r *runner) isBranchPaused(nodeID, key string) bool {
	if r.pausedSet == nil {
		branches := r.run.GetPausedBranches()
		r.pausedSet = make(map[pausedBranchKey]bool, len(branches))
		for _, branch := range branches {
			r.pausedSet[pausedBranchKey{nodeID: branch.GetNodeId(), key: branch.GetKey()}] = true
		}
	}
	return r.pausedSet[pausedBranchKey{nodeID: nodeID, key: key}]
}

// routeFailure delivers a FlowgraphFailure World object along the Step's
// failure_port when one is declared and wired, returning true if delivered.
func (r *runner) routeFailure(ctx context.Context, activation *s4wave_flowgraph.FlowgraphActivation, reason string) (bool, error) {
	// Require a declared failure_port with at least one outgoing Step connection.
	nodeID := activation.GetNodeId()
	failurePort := r.graph.GetNodes()[nodeID].GetStep().GetFailurePort()
	if failurePort == "" {
		return false, nil
	}
	conns := r.leaving(nodeID, failurePort, s4wave_flowgraph.StepNodeTypeID)
	if len(conns) == 0 {
		return false, nil
	}

	// Persist the FlowgraphFailure record beside the failed Task or child run.
	baseKey := activation.GetTaskKey()
	if baseKey == "" {
		baseKey = activation.GetChildRunKey()
	}
	failKey := baseKey + "/failure"
	record := &s4wave_flowgraph.FlowgraphFailure{
		NodeId: nodeID,
		Key:    activation.GetKey(),
		Reason: reason,
	}
	obj, _, err := world.CreateWorldObject(ctx, r.ws, failKey, func(cursor *block.Cursor) error {
		cursor.SetBlock(record, true)
		return nil
	})
	world.ReleaseObjectState(obj)
	if err != nil {
		return false, err
	}
	if err := world_types.SetObjectType(ctx, r.ws, failKey, s4wave_flowgraph.FlowgraphFailureTypeID); err != nil {
		return false, err
	}

	// Deliver the failure record on each connection leaving failurePort.
	activation.Output = failurePort
	for _, conn := range conns {
		arrival := newArrival(conn, activation.GetKey())
		arrival.Source = &s4wave_flowgraph.FlowgraphArrival_Event{
			Event: &s4wave_flowgraph.FlowgraphEvent{
				ObjectKey: failKey,
				EventId:   baseKey,
				Port:      failurePort,
			},
		}
		r.run.Arrivals = append(r.run.Arrivals, arrival)
	}
	return true, nil
}

// dropSettled removes the routed activations from a standing run and keeps the
// newest of each Step the graph still has as the Step's settled activation.
func (r *runner) dropSettled() {
	r.run.Activations = slices.DeleteFunc(r.run.Activations, func(activation *s4wave_flowgraph.FlowgraphActivation) bool {
		// Keep running activations.
		if !activation.GetDone() {
			return false
		}

		// Record the outcome without the inputs its Task already holds.
		nodeID := activation.GetNodeId()
		if r.graph.GetNodes()[nodeID].GetTypeId() == s4wave_flowgraph.StepNodeTypeID {
			activation.Inputs, activation.Inbox = nil, nil
			if r.run.Settled == nil {
				r.run.Settled = make(map[string]*s4wave_flowgraph.FlowgraphActivation)
			}
			r.run.Settled[nodeID] = activation
		}
		return true
	})
}

// clearStaleNode removes nodeID from r.run.StaleNodes once a fresh output is
// confirmed.
func (r *runner) clearStaleNode(nodeID string) {
	if len(r.run.GetStaleNodes()) == 0 {
		return
	}
	delete(r.run.StaleNodes, nodeID)
	if len(r.run.StaleNodes) == 0 {
		r.run.StaleNodes = nil
	}
}

// recordCapture records the capture timestamp and source on both activation
// and r.run.Captures when activation completed a capture Step.
func (r *runner) recordCapture(activation *s4wave_flowgraph.FlowgraphActivation, end *completion) {
	// Skip Steps that are not declared as captures.
	nodeID := activation.GetNodeId()
	if !r.graph.GetNodes()[nodeID].GetStep().IsCapture() {
		return
	}

	// Persist the capture provenance on the activation and the run's capture map.
	rec := &s4wave_flowgraph.FlowgraphCaptureRecord{
		CapturedAt:         timestamp.Now(),
		Source:             captureSource(r.graph, nodeID, activation.GetInputs()),
		TaskKey:            end.taskKey,
		OutputPort:         end.port,
		FlowgraphRevision:  activation.GetFlowgraphRevision(),
		PreparedRevisionId: activation.GetPreparedRevisionId(),
		Attempt:            activation.GetAttempt(),
	}
	activation.Capture = rec
	if r.run.Captures == nil {
		r.run.Captures = make(map[string]*s4wave_flowgraph.FlowgraphCaptureRecord)
	}
	r.run.Captures[nodeID] = rec.CloneVT()
}

// captureSource resolves the source label recorded for a completed capture Step.
func captureSource(
	graph *s4wave_flowgraph.Flowgraph,
	nodeID string,
	inputs []*s4wave_flowgraph.FlowgraphArrival,
) string {
	// Prefer the explicit capture source, then the bound object key, then the first input source.
	node := graph.GetNodes()[nodeID]
	if src := strings.TrimSpace(node.GetStep().GetCapture().GetSource()); src != "" {
		return src
	}
	if objKey := strings.TrimSpace(node.GetObjectKey()); objKey != "" {
		return objKey
	}
	for _, in := range inputs {
		if ev := in.GetEvent(); ev != nil && strings.TrimSpace(ev.GetObjectKey()) != "" {
			return strings.TrimSpace(ev.GetObjectKey())
		}
		if from := strings.TrimSpace(in.GetFromNode()); from != "" {
			return from
		}
	}
	return nodeID
}

// visits returns a Step's counters, creating them on first use.
func (r *runner) visits(nodeID string) *s4wave_flowgraph.FlowgraphVisits {
	if r.run.Visits == nil {
		r.run.Visits = make(map[string]*s4wave_flowgraph.FlowgraphVisits)
	}
	visits := r.run.Visits[nodeID]
	if visits == nil {
		visits = &s4wave_flowgraph.FlowgraphVisits{}
		r.run.Visits[nodeID] = visits
	}
	return visits
}

// hasActiveActivation reports whether any activation is still unfinished.
func (r *runner) hasActiveActivation() bool {
	for _, activation := range r.run.GetActivations() {
		if !activation.GetDone() {
			return true
		}
	}
	return false
}

// running returns the Task keys of activations not yet routed, including Tasks
// inside active nested composite child runs so the parent controller watches them.
func (r *runner) running(ctx context.Context) ([]string, error) {
	var keys []string
	for _, activation := range r.run.GetActivations() {
		if activation.GetDone() {
			continue
		}
		if childKey := activation.GetChildRunKey(); childKey != "" {
			childObj, childRun, childGraph, err := readRun(ctx, r.ws, childKey)
			if err != nil {
				world.ReleaseObjectState(childObj)
				return nil, err
			}
			childRunner := &runner{runKey: childKey, ws: r.ws, graph: childGraph, run: childRun}
			childKeys, err := childRunner.running(ctx)
			world.ReleaseObjectState(childObj)
			if err != nil {
				return nil, err
			}
			keys = append(keys, childKeys...)
			continue
		}
		keys = append(keys, activation.GetTaskKey())
	}
	return keys, nil
}

// hasDeclaredInputPorts reports whether node declares at least one input port.
func hasDeclaredInputPorts(node *s4wave_flowgraph.FlowgraphNode) bool {
	return len(declaredInputPorts(node)) > 0
}

// declaredInputPorts returns the sorted names of input ports declared on node.
func declaredInputPorts(node *s4wave_flowgraph.FlowgraphNode) []string {
	var ports []string
	for _, p := range node.GetPorts() {
		if p.GetDirection() == s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_INPUT {
			ports = append(ports, p.GetName())
		}
	}
	slices.Sort(ports)
	return ports
}

// inputPorts returns the sorted input ports of a node that have a connection.
func inputPorts(graph *s4wave_flowgraph.Flowgraph, nodeID string) []string {
	var ports []string
	for _, connection := range graph.GetConnections() {
		if connection.GetInputNode() == nodeID {
			ports = append(ports, connection.GetInputPort())
		}
	}
	slices.Sort(ports)
	return slices.Compact(ports)
}

// readOutput reads a reserved output's blob through its storage reference.
func (r *runner) readOutput(ctx context.Context, output *forge_value.Value) ([]byte, error) {
	// Resolve the Forge value to its stored object.
	ref, err := output.ToBucketRef()
	if err != nil {
		return nil, err
	}

	// Read the output blob without changing it.
	var data []byte
	_, err = world.AccessObject(ctx, r.ws.AccessWorldState, ref, func(cursor *block.Cursor) error {
		var err error
		data, err = blob.FetchToBytes(ctx, cursor)
		return err
	})
	return data, err
}

// routingKey reads the reserved key output, or inherits the activation's key.
func (r *runner) routingKey(ctx context.Context, task *forge_task.Task, inherited string) (string, string, error) {
	// An absent output inherits the activation's key. An explicitly empty
	// blob clears the key.
	output, _ := task.GetValueSet().LookupOutput(s4wave_flowgraph.KeyOutputName)
	if output == nil || output.IsEmpty() {
		return inherited, "", nil
	}
	data, err := r.readOutput(ctx, output)
	if err != nil {
		return "", "", err
	}

	// Permit one terminal line ending, but reject multiline routing keys.
	key := strings.TrimSuffix(strings.TrimSuffix(string(data), "\n"), "\r")
	if strings.ContainsAny(key, "\r\n") {
		return "", "flowgraph/key must be a one-line blob", nil
	}
	return key, "", nil
}
