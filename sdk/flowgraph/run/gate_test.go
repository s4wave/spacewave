package flowgraph_run_test

import (
	"context"
	"strings"
	"testing"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
	forge_task "github.com/s4wave/spacewave/forge/task"
	forge_worker "github.com/s4wave/spacewave/forge/worker"
	s4wave_device "github.com/s4wave/spacewave/sdk/device"
	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
	flowgraph_run "github.com/s4wave/spacewave/sdk/flowgraph/run"
)

// TestFlowgraphGateParkAutoResumeAndFillEligiblePlacement proves that a gated
// Step parks in PausedBranches without failing when its FlowgraphGate is closed,
// wakes automatically via gateWatcher (zero polling) once the gate opens, and
// enforces Device.FillEligible() on both dynamic and explicit Device placements.
func TestFlowgraphGateParkAutoResumeAndFillEligiblePlacement(t *testing.T) {
	// Start the Forge testbed and enroll one fill-eligible Device hosting workerKey.
	e := newEnv(t)
	const gateKey = "gates/review-pool"
	const deviceKey = "devices/fill-worker"
	setDevice := func(fillEnabled bool) {
		e.exec(func(ctx context.Context, tx world.WorldState) error {
			exists, err := tx.HasObject(ctx, deviceKey)
			if err != nil {
				return err
			}
			dev := &s4wave_device.Device{
				PeerId:     e.workerPeerID.String(),
				Label:      "fill-worker",
				SetupState: s4wave_device.DeviceSetupState_DEVICE_SETUP_STATE_DEVICE_SESSION_READY,
				LastStatus: &s4wave_device.DeviceStatus{
					Liveness: s4wave_device.DeviceLiveness_DEVICE_LIVENESS_ONLINE,
					FillReadiness: &s4wave_device.DeviceFillReadiness{
						FillEnabled:       fillEnabled,
						MaxFillQueueDepth: 2,
					},
				},
				Capabilities: []*s4wave_device.DeviceCapability{{
					Id:    "forge-worker",
					Kind:  s4wave_device.DeviceCapabilityKindForgeWorker,
					State: s4wave_device.DeviceCapabilityState_DEVICE_CAPABILITY_STATE_AVAILABLE,
					Link:  &s4wave_device.DeviceCapabilityLink{ObjectKey: workerKey, TypeId: forge_worker.WorkerTypeID},
				}},
			}
			if !exists {
				obj, _, createErr := world.CreateWorldObject(ctx, tx, deviceKey, func(cursor *block.Cursor) error {
					cursor.SetBlock(dev, true)
					return nil
				})
				world.ReleaseObjectState(obj)
				if createErr != nil {
					return createErr
				}
				return world_types.SetObjectType(ctx, tx, deviceKey, s4wave_device.DeviceTypeID)
			}
			obj, err := world.MustGetObject(ctx, tx, deviceKey)
			if err != nil {
				return err
			}
			defer world.ReleaseObjectState(obj)
			_, _, err = world.AccessObjectState(ctx, obj, true, func(cursor *block.Cursor) error {
				cursor.SetBlock(dev, true)
				return nil
			})
			return err
		})
	}
	setDevice(true)

	// Write a closed FlowgraphGate and build a 2-step graph: ungated "execute" -> gated "review".
	e.exec(func(ctx context.Context, tx world.WorldState) error {
		wrote, err := s4wave_flowgraph.UpsertFlowgraphGate(ctx, tx, gateKey, &s4wave_flowgraph.FlowgraphGate{
			Open:   false,
			Reason: "review pool reserve curve closed",
		})
		if err != nil || !wrote {
			t.Fatalf("initial UpsertFlowgraphGate = (%v, %v), want (true, nil)", wrote, err)
		}
		// Writing identical open/reason must be a no-op (zero World churn).
		wroteAgain, err := s4wave_flowgraph.UpsertFlowgraphGate(ctx, tx, gateKey, &s4wave_flowgraph.FlowgraphGate{
			Open:   false,
			Reason: "review pool reserve curve closed",
		})
		if err != nil || wroteAgain {
			t.Fatalf("duplicate UpsertFlowgraphGate = (%v, %v), want (false, nil)", wroteAgain, err)
		}
		return nil
	})
	reviewStep := e.step([]string{"in"}, [2]string{"done", "none"}, true, nil)
	reviewStep.GetStep().GateObjectKey = gateKey
	reviewStep.GetStep().RequireFillEligibleDevice = true
	e.createGraph(map[string]*s4wave_flowgraph.FlowgraphNode{
		"execute": e.step(nil, [2]string{"out", "none"}, true, nil),
		"review":  reviewStep,
	}, map[string]*s4wave_flowgraph.FlowgraphConnection{
		"exec-review": connect("execute", "out", "review", "in"),
	})

	// Start Worker, Run, and Controller: "execute" finishes, "review" parks on the closed gate.
	e.startWorker()
	e.startRun()
	e.startController()
	paused := e.waitRun(s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_PAUSED)
	if paused.GetPausedNode() != "review" || len(paused.GetPausedBranches()) != 1 ||
		paused.GetPausedBranches()[0].GetGateObjectKey() != gateKey {
		t.Fatalf("paused run = %+v, want paused at review behind gate %q", paused, gateKey)
	}
	if paused.GetVisits()["execute"].GetCount() != 1 || paused.GetVisits()["review"].GetCount() != 0 {
		t.Fatalf("visits = %+v, want execute=1 review=0", paused.GetVisits())
	}

	// Open the FlowgraphGate in World: gateWatcher wakes the run automatically without ResumeRun.
	e.exec(func(ctx context.Context, tx world.WorldState) error {
		wrote, err := s4wave_flowgraph.UpsertFlowgraphGate(ctx, tx, gateKey, &s4wave_flowgraph.FlowgraphGate{
			Open:   true,
			Reason: "review pool surplus open",
		})
		if err != nil || !wrote {
			t.Fatalf("open UpsertFlowgraphGate = (%v, %v), want (true, nil)", wrote, err)
		}
		return nil
	})
	done := e.waitRun(s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_COMPLETE)
	requireTrace(t, done, "execute.out", "review.done")
	if len(done.GetPausedBranches()) != 0 {
		t.Fatalf("completed run retained paused branches: %+v", done.GetPausedBranches())
	}

	// Verify the dynamically selected fill-eligible Device placement was applied to review's Task.
	reviewTask, err := forge_task.LookupTaskBody(e.ctx, e.tb.WorldState, done.GetActivations()[1].GetTaskKey())
	if err != nil {
		t.Fatal(err)
	}
	wantPlacement := &forge_worker.Placement{WorkerObjectKey: workerKey, PeerId: e.workerPeerID.String()}
	if !reviewTask.GetPlacement().EqualVT(wantPlacement) {
		t.Fatalf("review task placement = %v, want %v", reviewTask.GetPlacement(), wantPlacement)
	}

	// Disable fill on the Device and verify a second run pauses with a fill-eligibility refusal.
	setDevice(false)
	e.editGraph(&s4wave_flowgraph.UpdateFlowgraphRequest{SetPlacements: map[string]*s4wave_flowgraph.FlowgraphPlacements{
		"review": {Copies: []*s4wave_flowgraph.FlowgraphPlacement{{
			Kind:      s4wave_flowgraph.FlowgraphPlacementKind_FLOWGRAPH_PLACEMENT_KIND_DEVICE,
			ObjectKey: deviceKey,
		}}},
	}})
	const runKey2 = "flowgraph-run/test-fill-disabled"
	e.exec(func(ctx context.Context, tx world.WorldState) error {
		return flowgraph_run.StartRun(ctx, tx, e.sender, runKey2, graphKey, clusterKey, nil)
	})
	_, ref2, err := flowgraph_run.StartControllerWithConfig(e.ctx, e.tb.Bus, flowgraph_run.NewConfig(e.tb.EngineID, runKey2))
	if err != nil {
		t.Fatal(err)
	}
	defer ref2.Release()
	e.waitFor("fill-disabled device pause", func() bool {
		run2, _, readErr := s4wave_flowgraph.ReadFlowgraphRun(e.ctx, e.tb.WorldState, runKey2)
		return readErr == nil && run2.GetState() == s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_PAUSED
	})
	run2, _, err := s4wave_flowgraph.ReadFlowgraphRun(e.ctx, e.tb.WorldState, runKey2)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(run2.GetPauseReason(), "not fill-eligible") {
		t.Fatalf("pause reason = %q, want fill-eligibility rejection", run2.GetPauseReason())
	}
	if len(run2.GetPausedBranches()) != 1 || run2.GetPausedBranches()[0].GetGateObjectKey() != "" {
		t.Fatalf("fill-eligibility refusal must leave GateObjectKey empty; got %+v", run2.GetPausedBranches())
	}
}

// TestCompositeChildPausedOnFlowgraphGateWaitsAndCompletes verifies that a
// composite Step waits cleanly while its nested child run is paused solely on
// a closed FlowgraphGate, then completes once the gate opens.
func TestCompositeChildPausedOnFlowgraphGateWaitsAndCompletes(t *testing.T) {
	// Start the Forge testbed and create a child Flowgraph holding one gated Step.
	e := newEnv(t)
	const (
		childGraphKey = "flowgraph/child-gated"
		gateKey       = "gates/child-pool"
	)
	e.exec(func(ctx context.Context, tx world.WorldState) error {
		if _, err := s4wave_flowgraph.UpsertFlowgraphGate(ctx, tx, gateKey, &s4wave_flowgraph.FlowgraphGate{
			Open: false, Reason: "child pool closed",
		}); err != nil {
			return err
		}
		op := &s4wave_flowgraph.CreateFlowgraphOp{ObjectKey: childGraphKey, Name: "child-gated"}
		if _, err := op.ApplyWorldOp(ctx, nil, tx, e.sender); err != nil {
			return err
		}
		childStep := e.step([]string{"in"}, [2]string{"out", "none"}, true, nil)
		childStep.GetStep().GateObjectKey = gateKey
		_, err := s4wave_flowgraph.UpdateFlowgraph(ctx, tx, childGraphKey, &s4wave_flowgraph.UpdateFlowgraphRequest{
			SetNodes: map[string]*s4wave_flowgraph.FlowgraphNode{"inner": childStep},
		})
		return err
	})

	// Create a parent Flowgraph wrapping childGraphKey in a composite Step.
	e.createGraph(map[string]*s4wave_flowgraph.FlowgraphNode{
		"start": e.step(nil, [2]string{"go", "none"}, true, nil),
		"wrap": {
			TypeId: s4wave_flowgraph.StepNodeTypeID,
			Ports: []*s4wave_flowgraph.FlowgraphPort{
				port("in", s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_INPUT),
				port("out", s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_OUTPUT),
			},
			StepPresence: &s4wave_flowgraph.FlowgraphNode_Step{Step: &s4wave_flowgraph.FlowgraphStep{CompositeFlowgraphKey: childGraphKey}},
		},
	}, map[string]*s4wave_flowgraph.FlowgraphConnection{
		"start-wrap": connect("start", "go", "wrap", "in"),
	})

	// Run parent: start finishes, wrap stays RUNNING while child pauses behind gateKey.
	e.startWorker()
	e.startRun()
	e.startController()
	e.waitFor("child paused on gate while parent stays running", func() bool {
		parent := e.readRun()
		if parent.GetState() != s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_RUNNING || len(parent.GetActivations()) < 2 {
			return false
		}
		childKey := parent.GetActivations()[1].GetChildRunKey()
		if childKey == "" {
			return false
		}
		child, _, readErr := s4wave_flowgraph.ReadFlowgraphRun(e.ctx, e.tb.WorldState, childKey)
		return readErr == nil && child.GetState() == s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_PAUSED &&
			len(child.GetPausedBranches()) == 1 && child.GetPausedBranches()[0].GetGateObjectKey() == gateKey
	})

	// Open the child gate: parent gateWatcher wakes automatically and completes cleanly.
	e.exec(func(ctx context.Context, tx world.WorldState) error {
		_, err := s4wave_flowgraph.UpsertFlowgraphGate(ctx, tx, gateKey, &s4wave_flowgraph.FlowgraphGate{
			Open: true, Reason: "child pool open",
		})
		return err
	})
	done := e.waitRun(s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_COMPLETE)
	requireTrace(t, done, "start.go", "wrap.out")
}
