package flowgraph_run_test

import (
	"context"
	"strconv"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
	target_json "github.com/s4wave/spacewave/forge/target/json"
	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
	flowgraph_run "github.com/s4wave/spacewave/sdk/flowgraph/run"
)

// TestStartChildRunDeliversOutcomeToRunningParentInbox proves that a
// dynamically started child FlowgraphRun delivers its terminal COMPLETE outcome
// directly into the running parent activation's live-input inbox in the same
// transaction, wakes WatchLiveInputs, and never duplicates delivery.
func TestStartChildRunDeliversOutcomeToRunningParentInbox(t *testing.T) {
	// Start a testbed with a keyed live Step whose activation stays running.
	e := newEnv(t)
	steps := &liveSteps{
		e:        e,
		ack:      true,
		tokens:   make(chan struct{}, 2),
		echoed:   make(chan string, 4),
		runKey:   runKey,
		attached: make(chan string, 16),
		stopped:  make(chan string, 16),
	}
	e.tb.StaticResolver.AddFactory(steps)
	e.createGraph(map[string]*s4wave_flowgraph.FlowgraphNode{
		keyedID: e.liveStepNode(runKey, true),
	}, nil)
	e.placeLiveTemplate(keyedID)
	const childGraphKey = "flowgraph/child-complete"
	e.exec(func(ctx context.Context, tx world.WorldState) error {
		if _, _, err := tx.ApplyWorldOp(ctx, &s4wave_flowgraph.CreateFlowgraphOp{
			ObjectKey: childGraphKey,
			Name:      "child-complete",
		}, e.sender); err != nil {
			return err
		}
		_, err := s4wave_flowgraph.UpdateFlowgraph(ctx, tx, childGraphKey, &s4wave_flowgraph.UpdateFlowgraphRequest{
			SetNodes: map[string]*s4wave_flowgraph.FlowgraphNode{
				"work": e.step(nil, [2]string{"ok", "miss"}, true, nil),
			},
		})
		return err
	})
	e.startRun()
	stopWorker := e.startWorker()
	defer stopWorker()
	stopParent := e.startController()
	defer stopParent()

	// Wait until the parent Step activation is running and obtain its Task key.
	var parentTaskKey string
	e.waitFor("parent activation running", func() bool {
		run := e.readRun()
		if len(run.GetActivations()) == 0 || run.GetActivations()[0].GetDone() {
			return false
		}
		parentTaskKey = run.GetActivations()[0].GetTaskKey()
		return parentTaskKey != ""
	})

	// Start a child FlowgraphRun linked to the running parent activation.
	const childRunKey = runKey + "/child/dynamic-1"
	e.exec(func(ctx context.Context, tx world.WorldState) error {
		return flowgraph_run.StartChildRun(ctx, tx, e.sender, childRunKey, childGraphKey, runKey, parentTaskKey, "child_done")
	})
	stopChild := e.startRunController(childRunKey)
	defer stopChild()

	// Confirm the running parent activation receives the child run key as a live input.
	select {
	case got := <-steps.echoed:
		if got != childRunKey {
			t.Fatalf("live input event id = %q, want %q", got, childRunKey)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("timed out waiting for child completion live input on parent activation")
	}

	// Confirm the child run recorded ParentDelivered and never delivers a second time.
	e.waitFor("child run complete and delivered", func() bool {
		var childRun *s4wave_flowgraph.FlowgraphRun
		e.exec(func(ctx context.Context, tx world.WorldState) error {
			var err error
			childRun, _, err = s4wave_flowgraph.ReadFlowgraphRun(ctx, tx, childRunKey)
			return err
		})
		return childRun.GetState() == s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_COMPLETE && childRun.GetParentDelivered()
	})
	e.waitFor("parent inbox acked", func() bool {
		return len(e.readRun().GetActivations()[0].GetInbox()) == 0
	})
	steps.tokens <- struct{}{}
	e.waitRun(s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_COMPLETE)
}

// TestStartChildRunCancelDeliversToParent proves that cancelling a child run
// delivers ChildOutcomeCancelled atomically to the parent activation's inbox.
func TestStartChildRunCancelDeliversToParent(t *testing.T) {
	// Start a parent run with a running activation and a child run that stays running.
	e := newEnv(t)
	steps := &liveSteps{
		e:        e,
		ack:      true,
		tokens:   make(chan struct{}, 2),
		echoed:   make(chan string, 4),
		runKey:   runKey,
		attached: make(chan string, 16),
		stopped:  make(chan string, 16),
	}
	e.tb.StaticResolver.AddFactory(steps)
	e.createGraph(map[string]*s4wave_flowgraph.FlowgraphNode{
		keyedID: e.liveStepNode(runKey, true),
	}, nil)
	e.placeLiveTemplate(keyedID)
	const childGraphKey = "flowgraph/child-cancel"
	e.exec(func(ctx context.Context, tx world.WorldState) error {
		if _, _, err := tx.ApplyWorldOp(ctx, &s4wave_flowgraph.CreateFlowgraphOp{
			ObjectKey: childGraphKey,
			Name:      "child-cancel",
		}, e.sender); err != nil {
			return err
		}
		_, err := s4wave_flowgraph.UpdateFlowgraph(ctx, tx, childGraphKey, &s4wave_flowgraph.UpdateFlowgraphRequest{
			SetNodes: map[string]*s4wave_flowgraph.FlowgraphNode{
				"hold": e.liveStepNode(runKey+"/child/cancel-1", false),
			},
		})
		return err
	})
	e.startRun()
	stopWorker := e.startWorker()
	defer stopWorker()
	stopParent := e.startController()
	defer stopParent()

	// Wait for the parent activation, then start and immediately cancel the child run.
	var parentTaskKey string
	e.waitFor("parent activation running", func() bool {
		run := e.readRun()
		if len(run.GetActivations()) == 0 {
			return false
		}
		parentTaskKey = run.GetActivations()[0].GetTaskKey()
		return parentTaskKey != ""
	})
	const childRunKey = runKey + "/child/cancel-1"
	e.exec(func(ctx context.Context, tx world.WorldState) error {
		if err := flowgraph_run.StartChildRun(ctx, tx, e.sender, childRunKey, childGraphKey, runKey, parentTaskKey, "child_done"); err != nil {
			return err
		}
		return flowgraph_run.CancelRun(ctx, tx, childRunKey)
	})

	// Confirm the cancellation outcome reaches the running parent activation once.
	select {
	case got := <-steps.echoed:
		if got != childRunKey {
			t.Fatalf("live input event id = %q, want %q", got, childRunKey)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("timed out waiting for child cancellation live input")
	}
	e.waitFor("parent inbox acked", func() bool {
		return len(e.readRun().GetActivations()[0].GetInbox()) == 0
	})
	steps.tokens <- struct{}{}
	e.waitRun(s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_COMPLETE)
}

// liveStepNode builds a Step node backed by the test liveStep controller.
func (e *env) liveStepNode(targetRunKey string, keyed bool) *s4wave_flowgraph.FlowgraphNode {
	e.t.Helper()
	target, err := target_json.ResolveYAML(e.ctx, e.tb.Bus, []byte(`
outputs:
  - name: out
    outputType: OutputType_EXEC
    execOutput: out
  - name: none
    outputType: OutputType_EXEC
    execOutput: none
exec:
  controller:
    id: `+liveStepID+`
    config:
      engineId: `+strconv.Quote(e.tb.EngineID)+`
      objectKey: `+strconv.Quote(targetRunKey)+`
`))
	if err != nil {
		e.t.Fatal(err)
	}
	return &s4wave_flowgraph.FlowgraphNode{
		TypeId:       s4wave_flowgraph.StepNodeTypeID,
		StepPresence: &s4wave_flowgraph.FlowgraphNode_Step{Step: &s4wave_flowgraph.FlowgraphStep{Target: target, Keyed: keyed}},
		Ports: []*s4wave_flowgraph.FlowgraphPort{
			{Name: "out", Direction: s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_OUTPUT, TypeId: "activation"},
			{Name: "none", Direction: s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_OUTPUT, TypeId: "activation"},
		},
	}
}

// placeLiveTemplate creates templateKey and places nodeID on it as an actor template.
func (e *env) placeLiveTemplate(nodeID string) {
	e.t.Helper()
	e.exec(func(ctx context.Context, tx world.WorldState) error {
		obj, _, err := world.CreateWorldObject(ctx, tx, templateKey, func(cursor *block.Cursor) error {
			cursor.SetBlock(&s4wave_flowgraph.FlowgraphVisits{}, true)
			return nil
		})
		world.ReleaseObjectState(obj)
		return err
	})
	e.editGraph(&s4wave_flowgraph.UpdateFlowgraphRequest{SetPlacements: map[string]*s4wave_flowgraph.FlowgraphPlacements{
		nodeID: {Copies: []*s4wave_flowgraph.FlowgraphPlacement{{
			Kind:      s4wave_flowgraph.FlowgraphPlacementKind_FLOWGRAPH_PLACEMENT_KIND_ACTOR_TEMPLATE,
			ObjectKey: templateKey,
		}}},
	}})
}

// startRunController starts a flowgraph_run controller for an arbitrary run key.
func (e *env) startRunController(targetRunKey string) func() {
	e.t.Helper()
	_, ref, err := flowgraph_run.StartControllerWithConfig(e.ctx, e.tb.Bus, flowgraph_run.NewConfig(e.tb.EngineID, targetRunKey))
	if err != nil {
		e.t.Fatal(err)
	}
	e.t.Cleanup(ref.Release)
	return ref.Release
}
