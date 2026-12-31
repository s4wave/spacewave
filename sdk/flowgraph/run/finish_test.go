//go:build !js

package flowgraph_run

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"maps"
	"math"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/block/blob"
	hydra_testbed "github.com/s4wave/spacewave/db/testbed"
	volume_s4db "github.com/s4wave/spacewave/db/volume/s4db"
	"github.com/s4wave/spacewave/db/world"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	world_types "github.com/s4wave/spacewave/db/world/types"
	forge_cluster "github.com/s4wave/spacewave/forge/cluster"
	forge_lib_util_presence "github.com/s4wave/spacewave/forge/lib/util/presence"
	forge_target "github.com/s4wave/spacewave/forge/target"
	target_json "github.com/s4wave/spacewave/forge/target/json"
	forge_task "github.com/s4wave/spacewave/forge/task"
	task_tx "github.com/s4wave/spacewave/forge/task/tx"
	"github.com/s4wave/spacewave/forge/testbed"
	forge_value "github.com/s4wave/spacewave/forge/value"
	forge_world "github.com/s4wave/spacewave/forge/world"
	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
)

const (
	// finishRunKey is the run a finishEnv drives.
	finishRunKey = "flowgraph-run/finish"
	// finishClusterKey is the Cluster its Jobs belong to. It has no Worker, so
	// each test completes the Tasks itself.
	finishClusterKey = "cluster/finish"
	// finishSinkType is the World type of the test's object sinks.
	finishSinkType = "test/state"
)

// finishEnv advances a run by hand and completes its Tasks with chosen outputs.
type finishEnv struct {
	*testing.T
	ctx context.Context
	tb  *testbed.Testbed
	// target is a valid Target for every ordinary Step.
	target *forge_target.Target
	// late is the block a nil output of complete refers to.
	late *block.BlockRef
}

// newFinishEnv starts a World with a Cluster and no Worker.
func newFinishEnv(t *testing.T) *finishEnv {
	t.Helper()
	return openFinishEnv(t, testbed.Default)
}

// newFinishFileEnv is newFinishEnv for a World in a database file. The function
// it returns closes the World and opens it again.
func newFinishFileEnv(t *testing.T) (*finishEnv, func(*finishEnv) *finishEnv) {
	t.Helper()
	conf := &volume_s4db.Config{Path: filepath.Join(t.TempDir(), "world")}
	open := func(ctx context.Context, _ ...world_testbed.Option) (*testbed.Testbed, error) {
		tb, err := world_testbed.WithTestbedOptions(ctx, []hydra_testbed.Option{hydra_testbed.WithVolumeConfig(conf)}, nil)
		if err != nil {
			return nil, err
		}
		return testbed.NewTestbed(tb)
	}
	return openFinishEnv(t, open), func(e *finishEnv) *finishEnv {
		if _, err := e.tb.Engine.Sync(e.ctx); err != nil {
			t.Fatal(err)
		}
		e.tb.Release()
		return openFinishEnv(t, open)
	}
}

// openFinishEnv starts a testbed and creates its Cluster on first use.
func openFinishEnv(t *testing.T, open func(context.Context, ...world_testbed.Option) (*testbed.Testbed, error)) *finishEnv {
	// Start the testbed with the Forge operations.
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	t.Cleanup(cancel)
	tb, err := open(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)
	tb.StaticResolver.AddFactory(forge_lib_util_presence.NewFactory(tb.Bus))
	opc := world.NewLookupOpController("forge-ops", tb.EngineID, world.NewSchema(forge_world.Types).LookupOp)
	releaseOps, err := tb.Bus.AddController(ctx, opc, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(releaseOps)

	// Create the Cluster and resolve one Target.
	sender := tb.Volume.GetPeerID()
	found, err := tb.WorldState.HasObject(ctx, finishClusterKey)
	if err != nil {
		t.Fatal(err)
	}
	if !found {
		if _, _, err := forge_cluster.CreateCluster(ctx, tb.WorldState, finishClusterKey, "finish", sender, sender); err != nil {
			t.Fatal(err)
		}
	}
	target, err := target_json.ResolveYAML(ctx, tb.Bus, []byte(`
outputs:
  - name: "out"
    outputType: OutputType_EXEC
    execOutput: "out"
exec:
  controller:
    id: forge/lib/util/presence
    config:
      path: "/nonexistent"
      presentOutput: "out"
      absentOutput: "out"
`))
	if err != nil {
		t.Fatal(err)
	}
	return &finishEnv{T: t, ctx: ctx, tb: tb, target: target}
}

// exec runs fn in one write transaction.
func (e *finishEnv) exec(fn func(ctx context.Context, tx world.WorldState) error) {
	e.Helper()
	if err := world.ExecTransaction(e.ctx, e.tb.Engine, true, fn); err != nil {
		e.Fatal(err)
	}
}

// graph creates a Flowgraph.
func (e *finishEnv) graph(key string, nodes map[string]*s4wave_flowgraph.FlowgraphNode, connections map[string]*s4wave_flowgraph.FlowgraphConnection) {
	e.Helper()
	e.exec(func(ctx context.Context, tx world.WorldState) error {
		op := &s4wave_flowgraph.CreateFlowgraphOp{ObjectKey: key, Name: key}
		if _, err := op.ApplyWorldOp(ctx, nil, tx, e.tb.Volume.GetPeerID()); err != nil {
			return err
		}
		_, err := s4wave_flowgraph.UpdateFlowgraph(ctx, tx, key, &s4wave_flowgraph.UpdateFlowgraphRequest{SetNodes: nodes, SetConnections: connections})
		return err
	})
}

// step builds a Step running the shared Target.
func (e *finishEnv) step(inputs, outputs []string) *s4wave_flowgraph.FlowgraphNode {
	return finishNode(&s4wave_flowgraph.FlowgraphStep{Target: e.target.CloneVT()}, inputs, outputs)
}

// finishNode builds a Step node with activation ports.
func finishNode(step *s4wave_flowgraph.FlowgraphStep, inputs, outputs []string) *s4wave_flowgraph.FlowgraphNode {
	node := &s4wave_flowgraph.FlowgraphNode{
		TypeId:       s4wave_flowgraph.StepNodeTypeID,
		StepPresence: &s4wave_flowgraph.FlowgraphNode_Step{Step: step},
	}
	for _, name := range inputs {
		node.Ports = append(node.Ports, finishPort(name, s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_INPUT))
	}
	for _, name := range outputs {
		node.Ports = append(node.Ports, finishPort(name, s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_OUTPUT))
	}
	return node
}

// finishPort builds an activation port.
func finishPort(name string, direction s4wave_flowgraph.FlowgraphPortDirection) *s4wave_flowgraph.FlowgraphPort {
	return &s4wave_flowgraph.FlowgraphPort{Name: name, Direction: direction, TypeId: "activation"}
}

// finishSink builds an object sink.
func finishSink(objectKey string) *s4wave_flowgraph.FlowgraphNode {
	return &s4wave_flowgraph.FlowgraphNode{
		TypeId:     s4wave_flowgraph.ObjectSinkNodeTypeID,
		ObjectKey:  objectKey,
		Parameters: map[string]string{s4wave_flowgraph.ObjectSinkTypeParameter: finishSinkType},
		Ports:      []*s4wave_flowgraph.FlowgraphPort{finishPort("state", s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_INPUT)},
	}
}

// finishConnect builds a connection.
func finishConnect(outputNode, outputPort, inputNode, inputPort string) *s4wave_flowgraph.FlowgraphConnection {
	return &s4wave_flowgraph.FlowgraphConnection{OutputNode: outputNode, OutputPort: outputPort, InputNode: inputNode, InputPort: inputPort}
}

// advance advances the run once in its own transaction.
func (e *finishEnv) advance() error {
	return e.advanceRun(finishRunKey)
}

// advanceRun advances any run once in its own transaction.
func (e *finishEnv) advanceRun(runKey string) error {
	return world.ExecTransaction(e.ctx, e.tb.Engine, true, func(ctx context.Context, tx world.WorldState) error {
		_, err := advance(ctx, tx, runKey)
		return err
	})
}

// mustAdvance advances the run and fails the test on a World error.
func (e *finishEnv) mustAdvance() {
	e.Helper()
	if err := e.advance(); err != nil {
		e.Fatal(err)
	}
}

// readRun reads a run.
func (e *finishEnv) readRun(key string) *s4wave_flowgraph.FlowgraphRun {
	e.Helper()
	run, _, err := s4wave_flowgraph.ReadFlowgraphRun(e.ctx, e.tb.WorldState, key)
	if err != nil {
		e.Fatal(err)
	}
	return run
}

// runningTask returns the one running Task, inside any child run.
func (e *finishEnv) runningTask() string {
	e.Helper()
	var keys []string
	e.exec(func(ctx context.Context, tx world.WorldState) error {
		obj, run, graph, err := readRun(ctx, tx, finishRunKey)
		defer world.ReleaseObjectState(obj)
		if err != nil {
			return err
		}
		keys, err = (&runner{runKey: finishRunKey, ws: tx, graph: graph, run: run}).running(ctx)
		return err
	})
	if len(keys) != 1 {
		e.Fatalf("running Tasks = %v, want one", keys)
	}
	return keys[0]
}

// blob stores a blob through a World and returns its block.
func (e *finishEnv) blob(ctx context.Context, storage world.WorldStorage, data []byte) (*block.BlockRef, error) {
	ref, err := world.AccessObject(ctx, storage.AccessWorldState, nil, func(cursor *block.Cursor) error {
		_, err := blob.BuildBlob(ctx, int64(len(data)), bytes.NewReader(data), cursor, nil)
		return err
	})
	return ref.GetRootRef(), err
}

// complete completes a Task with a blob per output. A nil blob refers to the
// late block, which need not be stored.
func (e *finishEnv) complete(taskKey string, outputs map[string][]byte) {
	e.Helper()
	e.exec(func(ctx context.Context, tx world.WorldState) error {
		// Store each output's blob, or refer to the late block.
		var values forge_value.ValueSlice
		for _, name := range slices.Sorted(maps.Keys(outputs)) {
			ref := e.late
			if data := outputs[name]; data != nil {
				var err error
				if ref, err = e.blob(ctx, tx, data); err != nil {
					return err
				}
			}
			values = append(values, forge_value.NewValueWithBlockRef(name, ref))
		}

		// Mark the Task complete after one Pass, as its Worker would.
		return changeTask(ctx, tx, taskKey, func(task *forge_task.Task) {
			task.PassNonce = 1
			task.TaskState = forge_task.State_TaskState_COMPLETE
			task.Result = forge_value.NewResultWithSuccess()
			if task.ValueSet == nil {
				task.ValueSet = &forge_target.ValueSet{}
			}
			task.ValueSet.Outputs = values
		})
	})
}

// changeTask changes a Task's body.
func changeTask(ctx context.Context, tx world.WorldState, taskKey string, change func(*forge_task.Task)) error {
	obj, err := world.MustGetObject(ctx, tx, taskKey)
	if err != nil {
		return err
	}
	defer world.ReleaseObjectState(obj)
	_, _, err = world.AccessObjectState(ctx, obj, true, func(cursor *block.Cursor) error {
		task, err := block.UnmarshalBlock[forge_task.Task](ctx, cursor)
		if err != nil {
			return err
		}
		change(task)
		cursor.SetBlock(task, true)
		return nil
	})
	return err
}

// sink reads an object sink's bytes, or "absent".
func (e *finishEnv) sink(key string) string {
	e.Helper()
	obj, found, err := e.tb.WorldState.GetObject(e.ctx, key)
	defer world.ReleaseObjectState(obj)
	if err != nil {
		e.Fatal(err)
	}
	if !found {
		return "absent"
	}
	var data []byte
	_, _, err = world.AccessObjectState(e.ctx, obj, false, func(cursor *block.Cursor) error {
		var err error
		data, err = blob.FetchToBytes(e.ctx, cursor)
		return err
	})
	if err != nil {
		return "unreadable"
	}
	return string(data)
}

// taken creates an object another writer owns.
func (e *finishEnv) taken(key string) {
	e.Helper()
	e.exec(func(ctx context.Context, tx world.WorldState) error {
		obj, _, err := world.CreateWorldObject(ctx, tx, key, func(cursor *block.Cursor) error {
			_, err := blob.BuildBlob(ctx, 6, bytes.NewReader([]byte("theirs")), cursor, nil)
			return err
		})
		world.ReleaseObjectState(obj)
		if err != nil {
			return err
		}
		return world_types.SetObjectType(ctx, tx, key, "test/other")
	})
}

// finishNodes and finishConnections shorten the graph literals below.
type (
	finishNodes       = map[string]*s4wave_flowgraph.FlowgraphNode
	finishConnections = map[string]*s4wave_flowgraph.FlowgraphConnection
)

// finishKinds names where a Step's result comes from: its own Task, the Task of
// a child run, or the Task of a child run's child run.
var finishKinds = []string{"task", "child", "grandchild"}

// work builds a Step of one of the finishKinds that leaves on the output port
// "result". A child's Task calls the same output "out".
func (e *finishEnv) work(kind string, inputs, outputs []string) *s4wave_flowgraph.FlowgraphNode {
	// An ordinary Step runs its own Task.
	e.Helper()
	outputs = append([]string{"result"}, outputs...)
	if kind == "task" {
		return e.step(inputs, outputs)
	}

	// A composite Step runs a child graph, whose output it renames.
	graphKey := "flowgraph/leaf"
	e.graph(graphKey, finishNodes{"leaf": e.step(inputs, []string{"out"})}, nil)
	if kind == "grandchild" {
		graphKey = "flowgraph/middle"
		e.graph(graphKey, finishNodes{
			"middle": finishNode(&s4wave_flowgraph.FlowgraphStep{CompositeFlowgraphKey: "flowgraph/leaf"}, inputs, []string{"between"}),
		}, nil)
	}
	return finishNode(&s4wave_flowgraph.FlowgraphStep{CompositeFlowgraphKey: graphKey}, inputs, outputs)
}

// outputs builds the Task outputs of a Step of a kind, with value as its result.
func finishOutputs(kind string, value []byte, reserved map[string][]byte) map[string][]byte {
	outputs := maps.Clone(reserved)
	if outputs == nil {
		outputs = make(map[string][]byte)
	}
	name := "out"
	if kind == "task" {
		name = "result"
	}
	outputs[name] = value
	return outputs
}

// start starts the run of a graph and advances it once.
func (e *finishEnv) start(nodes finishNodes, connections finishConnections) {
	e.Helper()
	e.graph("flowgraph/top", nodes, connections)
	e.exec(func(ctx context.Context, tx world.WorldState) error {
		return StartRun(ctx, tx, e.tb.Volume.GetPeerID(), finishRunKey, "flowgraph/top", finishClusterKey, nil)
	})
	e.mustAdvance()
}

// retired reports whether a Task is retired.
func (e *finishEnv) retired(taskKey string) bool {
	e.Helper()
	quad := world.NewGraphQuadWithKeys(taskKey, forge_task.PredObjectRetired.String(), taskKey, "")
	links, err := e.tb.WorldState.LookupGraphQuads(e.ctx, quad, 1)
	if err != nil {
		e.Fatal(err)
	}
	return len(links) != 0
}

// TestResultLeavesStepByOneRule completes a Step whose result comes from its own
// Task, a child run and a child run's child run. Each delivers the same value
// once, under the name its Task gave it, to the next Step and to both sinks,
// with the routing key the Task reported.
func TestResultLeavesStepByOneRule(t *testing.T) {
	for _, kind := range finishKinds {
		t.Run(kind, func(t *testing.T) {
			// Complete the Step and advance twice.
			e := newFinishEnv(t)
			work := e.work(kind, nil, nil)
			work.GetStep().Capture = &s4wave_flowgraph.FlowgraphCapture{Source: "camera"}
			e.start(finishNodes{
				"work": work, "next": e.step([]string{"in"}, []string{"done"}),
				"one": finishSink("sink/one"), "two": finishSink("sink/two"),
			}, finishConnections{
				"next": finishConnect("work", "result", "next", "in"),
				"one":  finishConnect("work", "result", "one", "state"),
				"two":  finishConnect("work", "result", "two", "state"),
			})
			task := e.runningTask()
			outputs := finishOutputs(kind, []byte("value"), map[string][]byte{
				s4wave_flowgraph.SpendOutputName: []byte("5"),
				s4wave_flowgraph.KeyOutputName:   []byte("topic"),
			})
			e.complete(task, outputs)
			e.mustAdvance()
			first := e.readRun(finishRunKey)
			e.mustAdvance()
			run := e.readRun(finishRunKey)
			if !run.EqualVT(first) {
				t.Fatalf("a second advance changed the run from %v to %v", first, run)
			}

			// The next Step reads the Task's output under the reported key.
			if got := len(run.GetActivations()); got != 2 {
				t.Fatalf("activations = %d, want the Step and the next one", got)
			}
			name := "out"
			if kind == "task" {
				name = "result"
			}
			input := run.GetActivations()[1].GetInputs()[0]
			if input.GetTaskOutput().GetTaskKey() != task || input.GetTaskOutput().GetOutputName() != name || input.GetKey() != "topic" {
				t.Errorf("next Step's input = %v, want output %q of %q with key topic", input, name, task)
			}

			// Both sinks hold the value, and the Step is settled.
			if one, two := e.sink("sink/one"), e.sink("sink/two"); one != "value" || two != "value" {
				t.Errorf("sinks = %q and %q, want value in both", one, two)
			}
			done := run.GetActivations()[0]
			if !done.GetDone() || done.GetOutput() != "result" || done.GetReceipt() != s4wave_flowgraph.FlowgraphReceiptState_FLOWGRAPH_RECEIPT_STATE_CONFIRMED {
				t.Errorf("activation = %v, want a confirmed result", done)
			}
			if got := done.GetCapture().GetTaskKey(); got != task {
				t.Errorf("capture Task = %q, want %q", got, task)
			}
			if got := run.GetVisits()["work"].GetSpend(); got != 5 {
				t.Errorf("spend = %d, want 5", got)
			}
			if !e.retired(task) {
				t.Error("Task is not retired")
			}
		})
	}
}

// TestFailureLeavesStepByOneRule fails a Step after its Task ran: the second of
// two sinks refuses the value, or the routing key is malformed. The Step pauses
// with its inputs kept, no sink changes, and an effect inside a child run leaves
// the same unknown receipt as one on the Step itself.
func TestFailureLeavesStepByOneRule(t *testing.T) {
	for _, malformed := range []bool{false, true} {
		for _, kind := range finishKinds {
			t.Run(kind+"/malformed="+strconv.FormatBool(malformed), func(t *testing.T) {
				// Build an effectful Step whose second sink another writer owns.
				e := newFinishEnv(t)
				e.target.Outputs = append(e.target.Outputs, &forge_target.Output{
					Name:       s4wave_flowgraph.SpendOutputName,
					OutputType: forge_target.OutputType_OutputType_EXEC,
					ExecOutput: s4wave_flowgraph.SpendOutputName,
				})
				e.taken("sink/two")
				e.start(finishNodes{
					"work": e.work(kind, nil, nil),
					"one":  finishSink("sink/one"), "two": finishSink("sink/two"),
				}, finishConnections{
					"one": finishConnect("work", "result", "one", "state"),
					"two": finishConnect("work", "result", "two", "state"),
				})

				// Complete its Task.
				reserved := map[string][]byte{s4wave_flowgraph.SpendOutputName: []byte("5")}
				if malformed {
					reserved[s4wave_flowgraph.KeyOutputName] = []byte("two\nlines")
				}
				task := e.runningTask()
				e.complete(task, finishOutputs(kind, []byte("value"), reserved))
				e.mustAdvance()

				// The run pauses at the Step with its start arrival kept.
				run := e.readRun(finishRunKey)
				if run.GetState() != s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_PAUSED || run.GetPausedNode() != "work" {
					t.Errorf("run is %s at %q, want paused at work", run.GetState(), run.GetPausedNode())
				}
				if len(run.GetActivations()) != 1 || !run.GetActivations()[0].GetDone() || run.GetActivations()[0].GetOutput() != "" {
					t.Errorf("activations = %v, want one that ended without an output", run.GetActivations())
				}
				if len(run.GetArrivals()) != 1 || run.GetArrivals()[0].GetNodeId() != "work" {
					t.Errorf("arrivals = %v, want the Step's own", run.GetArrivals())
				}
				if len(run.GetPausedBranches()) != 1 || run.GetPausedBranches()[0].GetReceipt() != s4wave_flowgraph.FlowgraphReceiptState_FLOWGRAPH_RECEIPT_STATE_UNKNOWN {
					t.Errorf("paused branches = %v, want one with an unknown receipt", run.GetPausedBranches())
				}

				// No sink changed and the Task is retired.
				if one, two := e.sink("sink/one"), e.sink("sink/two"); one != "absent" || two != "theirs" {
					t.Errorf("sinks = %q and %q, want absent and theirs", one, two)
				}
				if !e.retired(task) {
					t.Error("Task is not retired")
				}
			})
		}
	}
}

// TestFailureEventNamesItsActivation fails a Step wired through its failure
// port. The event's ID names the Task or child run that failed.
func TestFailureEventNamesItsActivation(t *testing.T) {
	for _, kind := range finishKinds {
		t.Run(kind, func(t *testing.T) {
			// Fail the Step by choosing no port.
			e := newFinishEnv(t)
			work := e.work(kind, nil, []string{"bad"})
			work.GetStep().FailurePort = "bad"
			e.start(finishNodes{"work": work, "fix": e.step([]string{"in"}, []string{"done"})},
				finishConnections{"bad": finishConnect("work", "bad", "fix", "in")})
			e.complete(e.runningTask(), nil)
			e.mustAdvance()

			// The failure reaches the next Step under the failed activation's name.
			run := e.readRun(finishRunKey)
			if len(run.GetActivations()) != 2 {
				t.Fatalf("activations = %v, want the failed Step and its handler", run.GetActivations())
			}
			failed, event := run.GetActivations()[0], run.GetActivations()[1].GetInputs()[0].GetEvent()
			want := cmp.Or(failed.GetTaskKey(), failed.GetChildRunKey())
			if event.GetEventId() != want || event.GetObjectKey() != want+"/failure" {
				t.Errorf("failure event = %v, want ID %q", event, want)
			}
		})
	}
}

// TestFailedCompletionCountsSpend completes a Task that reports a spend of 5 and
// then fails: a sink refuses its value, its routing key is malformed, or it
// chooses no port. The spend counts once, so a Step bounded at 5 does not run
// again, and a bound of 6 lets it run once more and then holds it.
func TestFailedCompletionCountsSpend(t *testing.T) {
	spend := map[string][]byte{s4wave_flowgraph.SpendOutputName: []byte("5")}
	failures := map[string]func(kind string) map[string][]byte{
		"refused": func(kind string) map[string][]byte { return finishOutputs(kind, []byte("value"), spend) },
		"malformed": func(kind string) map[string][]byte {
			outputs := finishOutputs(kind, []byte("value"), spend)
			outputs[s4wave_flowgraph.KeyOutputName] = []byte("two\nlines")
			return outputs
		},
		"unchosen": func(string) map[string][]byte { return spend },
	}
	for _, name := range slices.Sorted(maps.Keys(failures)) {
		for _, kind := range finishKinds {
			t.Run(name+"/"+kind, func(t *testing.T) {
				// Fail the Step twice, resuming in between.
				e := newFinishEnv(t)
				e.taken("sink/one")
				work := e.work(kind, nil, nil)
				work.GetStep().Bound = &s4wave_flowgraph.FlowgraphBound{MaxSpend: 6}
				e.start(finishNodes{"work": work, "one": finishSink("sink/one")},
					finishConnections{"one": finishConnect("work", "result", "one", "state")})
				for attempt := range uint64(2) {
					e.complete(e.runningTask(), failures[name](kind))
					e.mustAdvance()
					e.mustAdvance()
					if got, want := e.readRun(finishRunKey).GetVisits()["work"].GetSpend(), 5*(attempt+1); got != want {
						t.Fatalf("spend after attempt %d = %d, want %d", attempt+1, got, want)
					}
					e.exec(func(ctx context.Context, tx world.WorldState) error {
						return ResumeRunWithOptions(ctx, tx, finishRunKey, &s4wave_flowgraph.ResumeFlowgraphRunRequest{
							EffectDecisions: map[string]s4wave_flowgraph.FlowgraphEffectDecision{
								"work": s4wave_flowgraph.FlowgraphEffectDecision_FLOWGRAPH_EFFECT_DECISION_APPROVE_RERUN,
							},
						})
					})
					e.mustAdvance()
				}

				// The bound holds the Step after the second attempt.
				run := e.readRun(finishRunKey)
				if len(run.GetActivations()) != 2 || run.GetPauseReason() != "step reached its bound of 6 spend" {
					t.Errorf("run has %d activations and reason %q, want 2 and its spend bound", len(run.GetActivations()), run.GetPauseReason())
				}
			})
		}
	}
}

// TestCachedResultCountsNoSpend completes one Step with a spend of 5 and serves
// an equal Step the outputs of the first. The second delivers its result and
// counts no spend, also when the first Task is gone by then and when an earlier
// Pass of the second had failed.
func TestCachedResultCountsNoSpend(t *testing.T) {
	for _, source := range []string{"kept", "deleted", "retried"} {
		t.Run(source, func(t *testing.T) {
			// Start two equal Steps that reuse outputs.
			e := newFinishEnv(t)
			e.target.GetExec().ReuseOutputs = true
			e.start(finishNodes{
				"first":  e.step(nil, []string{"result"}),
				"second": e.step(nil, []string{"result"}),
			}, nil)
			tasks := make(map[string]string)
			for _, activation := range e.readRun(finishRunKey).GetActivations() {
				tasks[activation.GetNodeId()] = activation.GetTaskKey()
			}

			// Run the first and record its outputs for reuse.
			e.complete(tasks["first"], finishOutputs("task", []byte("value"), map[string][]byte{s4wave_flowgraph.SpendOutputName: []byte("5")}))
			e.mustAdvance()
			e.exec(func(ctx context.Context, tx world.WorldState) error {
				task, err := forge_task.LookupTaskBody(ctx, tx, tasks["first"])
				if err != nil {
					return err
				}
				target, _, err := forge_task.LookupTaskTarget(ctx, tx, tasks["first"])
				if err != nil {
					return err
				}
				key, err := forge_task.NewReuseKey(target, task.GetValueSet().GetInputs())
				if err != nil {
					return err
				}
				return tx.SetGraphQuad(ctx, forge_task.NewTaskToReuseKeyQuad(tasks["first"], key))
			})

			// Serve them to the second, as its Task controller does.
			e.exec(func(ctx context.Context, tx world.WorldState) error {
				if source == "retried" {
					if err := changeTask(ctx, tx, tasks["second"], func(task *forge_task.Task) { task.PassNonce = 1 }); err != nil {
						return err
					}
				}
				task, err := forge_task.LookupTaskBody(ctx, tx, tasks["second"])
				if err != nil {
					return err
				}
				update := task_tx.NewTxUpdateInputs(tasks["second"])
				update.TxUpdateInputs.UpdateTarget = true
				update.TxUpdateInputs.ValueSet = &forge_target.ValueSet{Inputs: task.GetValueSet().GetInputs()}
				if _, _, err := tx.ApplyWorldOp(ctx, update, ""); err != nil {
					return err
				}
				_, _, err = tx.ApplyWorldOp(ctx, task_tx.NewTxCompleteCached(tasks["second"], tasks["first"]), "")
				if err != nil || source != "deleted" {
					return err
				}
				_, err = tx.DeleteObject(ctx, tasks["first"])
				return err
			})
			e.mustAdvance()

			// Both delivered, and the spend counts once.
			run := e.readRun(finishRunKey)
			for _, activation := range run.GetActivations() {
				if activation.GetOutput() != "result" {
					t.Errorf("%s delivered %q, want its result", activation.GetNodeId(), activation.GetOutput())
				}
			}
			if first, second := run.GetVisits()["first"].GetSpend(), run.GetVisits()["second"].GetSpend(); first != 5 || second != 0 {
				t.Errorf("spend = %d and %d, want 5 and 0", first, second)
			}
		})
	}
}

// TestCanceledChildCountsSpend cancels a composite Step whose child run spent 5
// in one Step and runs another. The 5 count against the Step's bound, so it runs
// once more after a resume and is then held, and the canceled run keeps them.
func TestCanceledChildCountsSpend(t *testing.T) {
	for _, kind := range []string{"child", "grandchild"} {
		t.Run(kind, func(t *testing.T) {
			// Start a child graph of two Steps, the grandchild through a graph of
			// one composite Step.
			e := newFinishEnv(t)
			e.graph("flowgraph/pair", finishNodes{
				"paid": e.step(nil, []string{"out"}),
				"last": e.step([]string{"in"}, []string{"result"}),
			}, finishConnections{"next": finishConnect("paid", "out", "last", "in")})
			graphKey := "flowgraph/pair"
			if kind == "grandchild" {
				graphKey = "flowgraph/middle"
				e.graph(graphKey, finishNodes{
					"middle": finishNode(&s4wave_flowgraph.FlowgraphStep{CompositeFlowgraphKey: "flowgraph/pair"}, nil, []string{"result"}),
				}, nil)
			}
			work := finishNode(&s4wave_flowgraph.FlowgraphStep{
				CompositeFlowgraphKey: graphKey,
				Bound:                 &s4wave_flowgraph.FlowgraphBound{MaxSpend: 6},
			}, nil, []string{"result"})
			e.start(finishNodes{"work": work}, nil)

			// Cancel the child twice after its first Step has spent, resuming in
			// between.
			for attempt := range uint64(2) {
				e.complete(e.runningTask(), map[string][]byte{"out": []byte("value"), s4wave_flowgraph.SpendOutputName: []byte("5")})
				e.mustAdvance()
				for range 2 {
					// A repeated pause finds nothing more to count.
					e.exec(func(ctx context.Context, tx world.WorldState) error {
						_, err := PauseRun(ctx, tx, finishRunKey, s4wave_flowgraph.FlowgraphPauseMode_FLOWGRAPH_PAUSE_MODE_CANCEL_IN_FLIGHT, "stop")
						return err
					})
				}
				if got, want := e.readRun(finishRunKey).GetVisits()["work"].GetSpend(), 5*(attempt+1); got != want {
					t.Fatalf("spend after cancel %d = %d, want %d", attempt+1, got, want)
				}
				e.exec(func(ctx context.Context, tx world.WorldState) error {
					return ResumeRunWithOptions(ctx, tx, finishRunKey, &s4wave_flowgraph.ResumeFlowgraphRunRequest{
						EffectDecisions: map[string]s4wave_flowgraph.FlowgraphEffectDecision{
							"work": s4wave_flowgraph.FlowgraphEffectDecision_FLOWGRAPH_EFFECT_DECISION_APPROVE_RERUN,
						},
					})
				})
				e.mustAdvance()
			}
			run := e.readRun(finishRunKey)
			if len(run.GetActivations()) != 2 || run.GetPauseReason() != "step reached its bound of 6 spend" {
				t.Fatalf("run has %d activations and reason %q, want 2 and its spend bound", len(run.GetActivations()), run.GetPauseReason())
			}
		})
	}
}

// TestCanceledRunKeepsChildSpend cancels a whole run while its child run has
// spent 5 and still runs.
func TestCanceledRunKeepsChildSpend(t *testing.T) {
	// Spend 5 in the first Step of the child.
	e := newFinishEnv(t)
	e.graph("flowgraph/pair", finishNodes{
		"paid": e.step(nil, []string{"out"}),
		"last": e.step([]string{"in"}, []string{"result"}),
	}, finishConnections{"next": finishConnect("paid", "out", "last", "in")})
	e.start(finishNodes{"work": finishNode(&s4wave_flowgraph.FlowgraphStep{CompositeFlowgraphKey: "flowgraph/pair"}, nil, []string{"result"})}, nil)
	e.complete(e.runningTask(), map[string][]byte{"out": []byte("value"), s4wave_flowgraph.SpendOutputName: []byte("5")})
	e.mustAdvance()

	// Cancel the run, which reports the spend from then on.
	e.exec(func(ctx context.Context, tx world.WorldState) error { return CancelRun(ctx, tx, finishRunKey) })
	if got := e.readRun(finishRunKey).GetVisits()["work"].GetSpend(); got != 5 {
		t.Errorf("spend of the canceled run = %d, want 5", got)
	}
}

// TestSpendStopsAtLargestValue adds spend past the largest value, which must not
// wrap below a bound.
func TestSpendStopsAtLargestValue(t *testing.T) {
	if got := addSpend(math.MaxUint64-1, 5); got != math.MaxUint64 {
		t.Errorf("spend = %d, want the largest value", got)
	}
	if got := addSpend(3, 4); got != 7 {
		t.Errorf("spend = %d, want 7", got)
	}
}

// TestSinksSharingAnObject wires one output to two sinks of one object that does
// not exist yet. Sinks that agree on its type write it once. Sinks that disagree
// refuse, and pause the run at the Step.
func TestSinksSharingAnObject(t *testing.T) {
	for _, agree := range []bool{true, false} {
		t.Run("agree="+strconv.FormatBool(agree), func(t *testing.T) {
			// Complete a Step that feeds both sinks.
			e := newFinishEnv(t)
			second := finishSink("sink/one")
			if !agree {
				second.Parameters[s4wave_flowgraph.ObjectSinkTypeParameter] = "test/other"
			}
			e.start(finishNodes{"work": e.step(nil, []string{"result"}), "one": finishSink("sink/one"), "two": second},
				finishConnections{
					"one": finishConnect("work", "result", "one", "state"),
					"two": finishConnect("work", "result", "two", "state"),
				})
			e.complete(e.runningTask(), map[string][]byte{"result": []byte("value")})
			e.mustAdvance()

			// The run completes with the value, or pauses without writing it.
			state, value := s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_COMPLETE, "value"
			if !agree {
				state, value = s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_PAUSED, "absent"
			}
			if run := e.readRun(finishRunKey); run.GetState() != state {
				t.Errorf("run is %s, want %s", run.GetState(), state)
			}
			if got := e.sink("sink/one"); got != value {
				t.Errorf("sink = %q, want %q", got, value)
			}
		})
	}
}

// TestSinkChoiceIgnoresUnrelatedConnections chooses the sinks of a port that has
// one connection in graphs of 100 and 1,000 connections. After the first choice
// of an advance, one more costs the same in both.
func TestSinkChoiceIgnoresUnrelatedConnections(t *testing.T) {
	cost := make(map[int]float64)
	for _, size := range []int{100, 1000} {
		// Build a graph whose other connections leave another node.
		graph := &s4wave_flowgraph.Flowgraph{
			Nodes: finishNodes{
				"work":  finishNode(&s4wave_flowgraph.FlowgraphStep{}, nil, []string{"result"}),
				"next":  finishNode(&s4wave_flowgraph.FlowgraphStep{}, []string{"in"}, nil),
				"other": finishNode(&s4wave_flowgraph.FlowgraphStep{}, nil, []string{"out"}),
			},
			Connections: finishConnections{"work": finishConnect("work", "result", "next", "in")},
		}
		for i := range size - 1 {
			graph.Connections["other"+strconv.Itoa(i)] = finishConnect("other", "out", "next", "in")
		}

		// Choose again, as each further completion of an advance does.
		r := &runner{graph: graph, run: &s4wave_flowgraph.FlowgraphRun{}}
		choose := func() {
			if failure, err := r.commitSinks(t.Context(), "work", &completion{port: "result"}); err != nil || failure != "" {
				t.Fatal(failure, err)
			}
		}
		choose()
		cost[size] = testing.AllocsPerRun(100, choose)
	}
	if cost[100] != cost[1000] {
		t.Errorf("one more choice allocates %v times with 100 connections and %v times with 1,000", cost[100], cost[1000])
	}
}

// TestChildResultIsNewest pauses a child run after its last Step ended, and
// resumes it with a new capture, so the child computes its result again. The
// composite Step delivers the second result: from the same Step, or from another
// when the new capture takes another branch and leaves the first result stale.
func TestChildResultIsNewest(t *testing.T) {
	for _, branch := range []bool{false, true} {
		t.Run("branch="+strconv.FormatBool(branch), func(t *testing.T) {
			// Run a child of a capture that feeds one of two Steps.
			e := newFinishEnv(t)
			capture := e.step(nil, []string{"left", "right"})
			capture.GetStep().Capture = &s4wave_flowgraph.FlowgraphCapture{Source: "camera"}
			e.graph("flowgraph/leaf", finishNodes{
				"capture": capture,
				"left":    e.step([]string{"in"}, []string{"result"}),
				"right":   e.step([]string{"in"}, []string{"result"}),
			}, finishConnections{
				"left":  finishConnect("capture", "left", "left", "in"),
				"right": finishConnect("capture", "right", "right", "in"),
			})
			e.start(finishNodes{
				"work": finishNode(&s4wave_flowgraph.FlowgraphStep{CompositeFlowgraphKey: "flowgraph/leaf"}, nil, []string{"result"}),
				"next": e.step([]string{"in"}, []string{"done"}),
			}, finishConnections{"next": finishConnect("work", "result", "next", "in")})
			child := e.readRun(finishRunKey).GetActivations()[0].GetChildRunKey()

			// Hold the child at its first result, then ask for a new capture.
			e.complete(e.runningTask(), map[string][]byte{"left": []byte("first")})
			e.mustAdvance()
			e.exec(func(ctx context.Context, tx world.WorldState) error {
				_, err := PauseRun(ctx, tx, child, s4wave_flowgraph.FlowgraphPauseMode_FLOWGRAPH_PAUSE_MODE_FINISH_IN_FLIGHT, "look")
				return err
			})
			e.complete(e.runningTask(), map[string][]byte{"result": []byte("first")})
			e.mustAdvance()
			e.exec(func(ctx context.Context, tx world.WorldState) error {
				return ResumeRunWithOptions(ctx, tx, child, &s4wave_flowgraph.ResumeFlowgraphRunRequest{
					CaptureDecisions: map[string]s4wave_flowgraph.FlowgraphCaptureDecision{
						"capture": s4wave_flowgraph.FlowgraphCaptureDecision_FLOWGRAPH_CAPTURE_DECISION_NEW_CAPTURE,
					},
				})
			})
			e.mustAdvance()

			// Compute the second result.
			port := "left"
			if branch {
				port = "right"
			}
			e.complete(e.runningTask(), map[string][]byte{port: []byte("second")})
			e.mustAdvance()
			second := e.runningTask()
			e.complete(second, map[string][]byte{"result": []byte("second")})
			e.mustAdvance()

			// The next Step reads the second result.
			run := e.readRun(finishRunKey)
			if len(run.GetActivations()) != 2 {
				t.Fatalf("run %s has activations %v, want the composite Step and the next one", run.GetPauseReason(), run.GetActivations())
			}
			if got := run.GetActivations()[1].GetInputs()[0].GetTaskOutput().GetTaskKey(); got != second {
				t.Errorf("next Step reads %q, want %q", got, second)
			}
		})
	}
}

// finishDynamicKey is a child run that a Step of the test's run started itself.
const finishDynamicKey = "flowgraph-run/dynamic"

// startDynamic starts finishDynamicKey for the running activation of the run.
func (e *finishEnv) startDynamic() {
	e.Helper()
	e.graph("flowgraph/dynamic", finishNodes{"leaf": e.step(nil, []string{"out"})}, nil)
	parentTask := e.runningTask()
	e.exec(func(ctx context.Context, tx world.WorldState) error {
		return StartChildRun(ctx, tx, "", finishDynamicKey, "flowgraph/dynamic", finishRunKey, parentTask, "done")
	})
}

// completeDynamic completes the child run and advances it.
func (e *finishEnv) completeDynamic() {
	e.Helper()
	e.complete(e.readRun(finishDynamicKey).GetActivations()[0].GetTaskKey(), map[string][]byte{"out": []byte("value")})
	if err := e.advanceRun(finishDynamicKey); err != nil {
		e.Fatal(err)
	}
}

// TestDynamicChildReportsAfterOwnerPause pauses and resumes a child run that a
// Step started. The Step hears nothing of the pause, and hears the completion
// once.
func TestDynamicChildReportsAfterOwnerPause(t *testing.T) {
	// Pause the child as its owner.
	e := newFinishEnv(t)
	e.start(finishNodes{"work": e.step(nil, []string{"result"})}, nil)
	e.startDynamic()
	e.exec(func(ctx context.Context, tx world.WorldState) error {
		_, err := PauseRun(ctx, tx, finishDynamicKey, s4wave_flowgraph.FlowgraphPauseMode_FLOWGRAPH_PAUSE_MODE_FINISH_IN_FLIGHT, "look")
		return err
	})
	if err := e.advanceRun(finishDynamicKey); err != nil {
		t.Fatal(err)
	}
	if inbox := e.readRun(finishRunKey).GetActivations()[0].GetInbox(); len(inbox) != 0 {
		t.Errorf("inbox during the pause = %v, want none", inbox)
	}

	// Resume the child and complete it, advancing it once more than needed.
	e.exec(func(ctx context.Context, tx world.WorldState) error { return ResumeRun(ctx, tx, finishDynamicKey) })
	e.completeDynamic()
	if err := e.advanceRun(finishDynamicKey); err != nil {
		t.Fatal(err)
	}
	inbox := e.readRun(finishRunKey).GetActivations()[0].GetInbox()
	if len(inbox) != 1 || inbox[0].GetArrival().GetEvent().GetPort() != ChildOutcomeComplete {
		t.Errorf("inbox = %v, want one completion", inbox)
	}
}

// TestDynamicChildOutlivesParent completes a child run after the run that
// started it was cancelled, completed, or lost the Step to an edit. The parent
// keeps no arrival it can never consume, and the link to the child is gone.
func TestDynamicChildOutlivesParent(t *testing.T) {
	endings := map[string]func(e *finishEnv){
		"cancelled": func(e *finishEnv) {
			e.exec(func(ctx context.Context, tx world.WorldState) error { return CancelRun(ctx, tx, finishRunKey) })
		},
		"complete": func(e *finishEnv) {
			e.complete(e.runningTask(), map[string][]byte{"result": []byte("value")})
			e.mustAdvance()
		},
		"removed": func(e *finishEnv) {
			// Pin a graph without the Step, as a repin of a standing run does.
			e.exec(func(ctx context.Context, tx world.WorldState) error {
				obj, run, _, err := readRun(ctx, tx, finishRunKey)
				defer world.ReleaseObjectState(obj)
				if err != nil {
					return err
				}
				_, _, err = world.AccessObjectState(ctx, obj, true, func(cursor *block.Cursor) error {
					run.Activations[0].Done = true
					cursor.SetBlock(run, true)
					run.SetGraph(cursor, &s4wave_flowgraph.Flowgraph{Nodes: finishNodes{"other": e.step(nil, []string{"result"})}}, 3)
					return nil
				})
				return err
			})
		},
	}
	for _, name := range slices.Sorted(maps.Keys(endings)) {
		t.Run(name, func(t *testing.T) {
			// End the parent first, then the child.
			e := newFinishEnv(t)
			e.start(finishNodes{"work": e.step(nil, []string{"result"})}, nil)
			e.startDynamic()
			endings[name](e)
			e.completeDynamic()

			// The parent holds nothing and the child is settled.
			if arrivals := e.readRun(finishRunKey).GetArrivals(); len(arrivals) != 0 {
				t.Errorf("parent arrivals = %v, want none", arrivals)
			}
			if !e.readRun(finishDynamicKey).GetParentDelivered() {
				t.Error("child still owes its parent an outcome")
			}
			links, err := e.tb.WorldState.LookupGraphQuads(e.ctx, newActiveChildRunQuad(finishRunKey, ""), 1)
			if err != nil {
				t.Fatal(err)
			}
			if len(links) != 0 {
				t.Errorf("links to active child runs = %v, want none", links)
			}
		})
	}
}

// TestReusedResultFeedsJoinAgain resumes a run with a new capture for one input
// of a join. The other input is reused, whether a Task or a child run produced
// it, so the join runs again with both.
func TestReusedResultFeedsJoinAgain(t *testing.T) {
	for _, kind := range finishKinds {
		t.Run(kind, func(t *testing.T) {
			// Run the join once and hold the run there.
			e := newFinishEnv(t)
			capture := e.step(nil, []string{"out"})
			capture.GetStep().Capture = &s4wave_flowgraph.FlowgraphCapture{Source: "camera"}
			e.start(finishNodes{"capture": capture, "work": e.work(kind, nil, nil), "join": e.step([]string{"left", "right"}, []string{"done"})},
				finishConnections{"left": finishConnect("capture", "out", "join", "left"), "right": finishConnect("work", "result", "join", "right")})
			e.complete(e.readRun(finishRunKey).GetActivations()[0].GetTaskKey(), map[string][]byte{"out": []byte("first")})
			e.mustAdvance()
			reused := e.runningTask()
			e.complete(reused, finishOutputs(kind, []byte("reused"), nil))
			e.mustAdvance()
			e.exec(func(ctx context.Context, tx world.WorldState) error {
				_, err := PauseRun(ctx, tx, finishRunKey, s4wave_flowgraph.FlowgraphPauseMode_FLOWGRAPH_PAUSE_MODE_FINISH_IN_FLIGHT, "look")
				return err
			})
			e.complete(e.runningTask(), map[string][]byte{"done": []byte("first")})
			e.mustAdvance()

			// Take a new capture. The join needs both inputs again.
			e.exec(func(ctx context.Context, tx world.WorldState) error {
				return ResumeRunWithOptions(ctx, tx, finishRunKey, &s4wave_flowgraph.ResumeFlowgraphRunRequest{
					CaptureDecisions: map[string]s4wave_flowgraph.FlowgraphCaptureDecision{
						"capture": s4wave_flowgraph.FlowgraphCaptureDecision_FLOWGRAPH_CAPTURE_DECISION_NEW_CAPTURE,
					},
				})
			})
			e.mustAdvance()
			e.complete(e.runningTask(), map[string][]byte{"out": []byte("second")})
			e.mustAdvance()

			// The second join reads the reused Task again.
			run := e.readRun(finishRunKey)
			last := run.GetActivations()[len(run.GetActivations())-1]
			if last.GetNodeId() != "join" || last.GetDone() {
				t.Fatalf("run is %s for %q and last activated %s, want the join running", run.GetState(), run.GetPauseReason(), last.GetNodeId())
			}
			if !slices.ContainsFunc(last.GetInputs(), func(input *s4wave_flowgraph.FlowgraphArrival) bool {
				return input.GetPort() == "right" && input.GetTaskOutput().GetTaskKey() == reused
			}) {
				t.Errorf("join reads %v, want %q on the right", last.GetInputs(), reused)
			}
		})
	}
}

// TestStandingRunShowsLastResult reads the value a Step of a standing run last
// sent, after the run has dropped the activations that carried it.
func TestStandingRunShowsLastResult(t *testing.T) {
	for _, kind := range finishKinds {
		t.Run(kind, func(t *testing.T) {
			// Complete both Steps, then read the connection between them.
			e := newFinishEnv(t)
			e.start(finishNodes{"work": e.work(kind, nil, nil), "next": e.step([]string{"in"}, []string{"done"})},
				finishConnections{"next": finishConnect("work", "result", "next", "in")})
			e.exec(func(ctx context.Context, tx world.WorldState) error {
				obj, run, _, err := readRun(ctx, tx, finishRunKey)
				defer world.ReleaseObjectState(obj)
				if err != nil {
					return err
				}
				_, _, err = world.AccessObjectState(ctx, obj, true, func(cursor *block.Cursor) error {
					run.Standing = true
					cursor.SetBlock(run, true)
					return nil
				})
				return err
			})
			e.complete(e.runningTask(), finishOutputs(kind, []byte("value"), nil))
			e.mustAdvance()
			e.complete(e.runningTask(), map[string][]byte{"done": []byte("end")})
			e.mustAdvance()
			if left := e.readRun(finishRunKey).GetActivations(); len(left) != 0 {
				t.Fatalf("activations = %v, want none", left)
			}
			value, err := ReadValue(e.ctx, e.tb.WorldState, finishRunKey, "next")
			if err != nil {
				t.Fatal(err)
			}
			if string(value.GetPreview()) != "value" {
				t.Errorf("value = %v, want the last result", value)
			}
		})
	}
}

// describe summarizes what the run, its Task and its sinks hold.
func (e *finishEnv) describe(taskKey string) string {
	// Describe the Step's first activation.
	e.Helper()
	run := e.readRun(finishRunKey)
	work := run.GetActivations()[0]
	ended := "running"
	if work.GetDone() {
		ended = "ended"
		if work.GetOutput() != "" {
			ended += " on " + work.GetOutput()
		}
	}
	receipt := strings.ToLower(strings.TrimPrefix(work.GetReceipt().String(), "FLOWGRAPH_RECEIPT_STATE_"))

	// Count what waits, inside the activation and for the next one.
	next := 0
	for _, activation := range run.GetActivations()[1:] {
		if activation.GetNodeId() == "next" {
			next++
		}
	}
	waiting := 0
	for _, arrival := range run.GetArrivals() {
		if arrival.GetNodeId() == "work" {
			waiting++
		}
	}
	return fmt.Sprintf("%s, receipt %s, spend %d, inbox %d, waiting %d, next %d, sinks %s and %s, retired %t",
		ended, receipt, run.GetVisits()["work"].GetSpend(), len(work.GetInbox()), waiting, next, e.sink("sink/one"), e.sink("sink/two"), e.retired(taskKey))
}

// TestCompletionOutcomes compares what four endings leave behind for a result of
// a Task, a child run and a child run's child run: the output is renamed on its
// way out, the routing key's block is missing, the routing key is malformed, or
// the second of two sinks refuses. The Step spends 5 and has one live input that
// it never acknowledged. Every kind leaves the same, a second advance changes
// nothing, and a World opened again from its file holds it all.
func TestCompletionOutcomes(t *testing.T) {
	cases := []struct {
		name    string
		key     []byte
		noKey   bool
		refused bool
		want    string
	}{
		{name: "renamed", noKey: true, want: "ended on result, receipt confirmed, spend 5, inbox 0, waiting 0, next 1, sinks value and value, retired true"},
		{name: "missing block", want: "running, receipt unspecified, spend 0, inbox 1, waiting 0, next 0, sinks absent and absent, retired false"},
		{name: "malformed key", key: []byte("two\nlines"), want: "ended, receipt unspecified, spend 5, inbox 0, waiting 2, next 0, sinks absent and absent, retired true"},
		{name: "refused sink", noKey: true, refused: true, want: "ended, receipt unspecified, spend 5, inbox 0, waiting 2, next 0, sinks absent and theirs, retired true"},
	}
	for _, test := range cases {
		for _, kind := range finishKinds {
			t.Run(test.name+"/"+kind, func(t *testing.T) {
				// Start the Step with a live input in its inbox.
				e, reopen := newFinishFileEnv(t)
				if test.refused {
					e.taken("sink/two")
				}
				work := e.work(kind, nil, nil)
				work.GetStep().Keyed = true
				e.start(finishNodes{
					"work": work, "next": e.step([]string{"in"}, []string{"done"}),
					"one": finishSink("sink/one"), "two": finishSink("sink/two"),
				}, finishConnections{
					"next": finishConnect("work", "result", "next", "in"),
					"one":  finishConnect("work", "result", "one", "state"),
					"two":  finishConnect("work", "result", "two", "state"),
				})
				e.exec(func(ctx context.Context, tx world.WorldState) error {
					obj, run, _, err := readRun(ctx, tx, finishRunKey)
					defer world.ReleaseObjectState(obj)
					if err != nil {
						return err
					}
					_, _, err = world.AccessObjectState(ctx, obj, true, func(cursor *block.Cursor) error {
						run.Arrivals = append(run.Arrivals, &s4wave_flowgraph.FlowgraphArrival{NodeId: "work"})
						cursor.SetBlock(run, true)
						return nil
					})
					return err
				})
				e.mustAdvance()

				// Complete its Task.
				reserved := map[string][]byte{s4wave_flowgraph.SpendOutputName: []byte("5")}
				if !test.noKey {
					reserved[s4wave_flowgraph.KeyOutputName] = test.key
				}
				task := e.runningTask()
				missing, err := block.BuildBlockRef([]byte("missing"), nil)
				if err != nil {
					t.Fatal(err)
				}
				e.late = missing
				e.complete(task, finishOutputs(kind, []byte("value"), reserved))

				// Only a missing block fails the transaction.
				for range 2 {
					err := e.advance()
					if missing := !test.noKey && test.key == nil; missing != errors.Is(err, block.ErrNotFound) || !missing && err != nil {
						t.Fatalf("advance returned %v", err)
					}
					if got := e.describe(task); got != test.want {
						t.Fatalf("run is\n%s, want\n%s", got, test.want)
					}
				}

				// Read the same from the file.
				before := e.readRun(finishRunKey)
				e = reopen(e)
				if after := e.readRun(finishRunKey); !after.EqualVT(before) {
					t.Errorf("run opened again is %v, want %v", after, before)
				}
				if got := e.describe(task); got != test.want {
					t.Errorf("run opened again is\n%s, want\n%s", got, test.want)
				}
			})
		}
	}
}
