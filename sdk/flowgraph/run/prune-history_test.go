package flowgraph_run_test

import (
	"context"
	"errors"
	"strconv"
	"testing"

	timestamp "github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
	world_parent "github.com/s4wave/spacewave/db/world/parent"
	world_types "github.com/s4wave/spacewave/db/world/types"
	forge_execution "github.com/s4wave/spacewave/forge/execution"
	forge_job "github.com/s4wave/spacewave/forge/job"
	forge_pass "github.com/s4wave/spacewave/forge/pass"
	forge_target "github.com/s4wave/spacewave/forge/target"
	forge_task "github.com/s4wave/spacewave/forge/task"
	forge_value "github.com/s4wave/spacewave/forge/value"
	identity_world "github.com/s4wave/spacewave/identity/world"
	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
	flowgraph_run "github.com/s4wave/spacewave/sdk/flowgraph/run"
)

// seedSettledTask writes a complete, retired Forge Task subtree (Task, Target,
// Pass, Execution, optional Failure) directly into tx for adversarial tests.
func (e *env) seedSettledTask(
	ctx context.Context,
	tx world.WorldState,
	jobKey string,
	name string,
	withFailure bool,
) (taskKey, passKey, execKey, failureKey string) {
	// Create the complete Task and Target linked under jobKey.
	taskKey = forge_job.NewJobTaskKey(jobKey, name)
	target := e.step(nil, [2]string{"out", "none"}, true, nil).GetStep().GetTarget()
	obj, _, err := forge_task.CreateTaskWithTarget(ctx, tx, e.sender, taskKey, name, target, "", 1, nil, timestamp.Now())
	world.ReleaseObjectState(obj)
	if err != nil {
		e.t.Fatal(err)
	}
	if err := world_parent.SetObjectParent(ctx, tx, taskKey, jobKey, false); err != nil {
		e.t.Fatal(err)
	}
	if err := tx.SetGraphQuad(ctx, forge_job.NewJobToTaskQuad(jobKey, taskKey)); err != nil {
		e.t.Fatal(err)
	}
	taskObj, found, err := tx.GetObject(ctx, taskKey)
	if err != nil || !found {
		world.ReleaseObjectState(taskObj)
		e.t.Fatalf("get task %s: %v, %v", taskKey, found, err)
	}
	_, _, err = world.AccessObjectState(ctx, taskObj, true, func(cursor *block.Cursor) error {
		task := &forge_task.Task{
			TaskState: forge_task.State_TaskState_COMPLETE,
			Name:      name,
			Replicas:  1,
			PassNonce: 1,
			Result:    forge_value.NewResultWithSuccess(),
		}
		cursor.SetBlock(task, true)
		return nil
	})
	world.ReleaseObjectState(taskObj)
	if err != nil {
		e.t.Fatal(err)
	}

	// Create a complete Pass and Execution linked under taskKey.
	passKey = forge_task.NewPassKey(taskKey, 1)
	passObj, _, err := world.CreateWorldObject(ctx, tx, passKey, func(cursor *block.Cursor) error {
		cursor.SetBlock(&forge_pass.Pass{
			PassNonce: 1,
			PassState: forge_pass.State_PassState_COMPLETE,
			Result:    forge_value.NewResultWithSuccess(),
		}, true)
		return nil
	})
	world.ReleaseObjectState(passObj)
	if err != nil {
		e.t.Fatal(err)
	}
	if err := world_types.SetObjectType(ctx, tx, passKey, forge_pass.PassTypeID); err != nil {
		e.t.Fatal(err)
	}
	if err := world_parent.SetObjectParent(ctx, tx, passKey, taskKey, false); err != nil {
		e.t.Fatal(err)
	}
	if err := tx.SetGraphQuad(ctx, forge_task.NewTaskToPassQuad(taskKey, passKey, 1)); err != nil {
		e.t.Fatal(err)
	}
	execKey = passKey + "/exec/" + e.sender.String()
	execObj, _, err := world.CreateWorldObject(ctx, tx, execKey, func(cursor *block.Cursor) error {
		cursor.SetBlock(&forge_execution.Execution{
			ExecutionState: forge_execution.State_ExecutionState_COMPLETE,
			PeerId:         e.sender.String(),
			Result:         forge_value.NewResultWithSuccess(),
		}, true)
		return nil
	})
	world.ReleaseObjectState(execObj)
	if err != nil {
		e.t.Fatal(err)
	}
	if err := world_types.SetObjectType(ctx, tx, execKey, forge_execution.ExecutionTypeID); err != nil {
		e.t.Fatal(err)
	}
	if err := world_parent.SetObjectParent(ctx, tx, execKey, passKey, false); err != nil {
		e.t.Fatal(err)
	}
	if err := tx.SetGraphQuad(ctx, forge_pass.NewPassToExecutionQuad(passKey, execKey)); err != nil {
		e.t.Fatal(err)
	}

	// Optionally create a FlowgraphFailure sibling object.
	if withFailure {
		failureKey = taskKey + "/failure"
		failObj, _, err := world.CreateWorldObject(ctx, tx, failureKey, func(cursor *block.Cursor) error {
			cursor.SetBlock(&s4wave_flowgraph.FlowgraphFailure{NodeId: "a", Reason: "boom"}, true)
			return nil
		})
		world.ReleaseObjectState(failObj)
		if err != nil {
			e.t.Fatal(err)
		}
		if err := world_types.SetObjectType(ctx, tx, failureKey, s4wave_flowgraph.FlowgraphFailureTypeID); err != nil {
			e.t.Fatal(err)
		}
	}

	// Mark the Task retired so RetireTask clears any worker demand.
	if err := forge_task.RetireTask(ctx, tx, taskKey, ""); err != nil {
		e.t.Fatal(err)
	}
	return taskKey, passKey, execKey, failureKey
}

// TestPruneStandingHistoryRetainsTailAndBumpsWatermark exercises the real
// standing-run controller and worker across 5 activations, runs DryRun and
// live pruning, then resets Visits and verifies the 6th activation never reuses
// a pruned Task key.
func TestPruneStandingHistoryRetainsTailAndBumpsWatermark(t *testing.T) {
	// Start a standing run with one Step and run five real activations through the worker.
	e := newEnv(t)
	e.createGraph(map[string]*s4wave_flowgraph.FlowgraphNode{
		sourceID: sourceNode(),
		"a":      e.step([]string{"in"}, [2]string{"out", "none"}, true, nil),
	}, map[string]*s4wave_flowgraph.FlowgraphConnection{
		"src-a": connect(sourceID, "events", "a", "in"),
	})
	e.createEventObject()
	key := e.standingRun()
	e.startWorker()
	_, ref, err := flowgraph_run.StartControllerWithConfig(e.ctx, e.tb.Bus, flowgraph_run.NewConfig(e.tb.EngineID, key))
	if err != nil {
		t.Fatal(err)
	}
	for i := range 5 {
		prev := ""
		if i > 0 {
			prev = "c" + strconv.Itoa(i)
		}
		next := "c" + strconv.Itoa(i+1)
		if res := e.deliverStanding(prev, next, event("e"+strconv.Itoa(i+1), "")); res != flowgraph_run.DeliverEventsResult_DELIVER_EVENTS_RESULT_DELIVERED {
			t.Fatalf("delivery %d = %s", i+1, res)
		}
	}
	e.waitFor("5 standing activations routed", func() bool {
		run := e.readStanding()
		return run.GetVisits()["a"].GetCount() == 5 && len(run.GetActivations()) == 0
	})
	ref.Release()

	// Simulate an upgraded legacy standing run with NextActivationSeq == 0 and
	// verify DryRun reports 3 eligible Tasks without modifying state.
	e.writeStanding(func(run *s4wave_flowgraph.FlowgraphRun) {
		run.NextActivationSeq = 0
	})
	dry, err := flowgraph_run.PruneStandingHistory(e.ctx, e.tb.Engine, key, flowgraph_run.PruneHistoryOptions{
		Retain:     2,
		BatchLimit: 2,
		DryRun:     true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if dry.TotalTasks != 5 || dry.EligibleTasks != 3 || dry.PrunedTasks != 0 || dry.PrunedObjects != 0 || dry.WatermarkSeq != 0 {
		t.Fatalf("dry run = %+v, want total=5 eligible=3 pruned=0 watermark=0", dry)
	}
	if got := e.readStanding().GetNextActivationSeq(); got != 0 {
		t.Fatalf("dry run bumped NextActivationSeq to %d", got)
	}

	// Prune with Retain=2 and BatchLimit=2: a0..a2 subtrees are removed, a3..a4
	// stay, NextActivationSeq rises to 5, and the unrelated event object stays.
	res, err := flowgraph_run.PruneStandingHistory(e.ctx, e.tb.Engine, key, flowgraph_run.PruneHistoryOptions{
		Retain:     2,
		BatchLimit: 2,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.TotalTasks != 5 || res.PrunedTasks != 3 || res.PrunedObjects != 12 || res.WatermarkSeq != 5 {
		t.Fatalf("prune = %+v, want total=5 pruned_tasks=3 pruned_objects=12 watermark=5", res)
	}
	jobKey := flowgraph_run.JobKey(key)
	remaining, err := forge_job.ListJobTasks(e.ctx, e.tb.WorldState, jobKey)
	if err != nil || len(remaining) != 2 {
		t.Fatalf("remaining job tasks = %v, %v; want 2 (a3, a4)", remaining, err)
	}
	if _, _, err := forge_job.CollectJobTasks(e.ctx, e.tb.WorldState, jobKey); err != nil {
		t.Fatalf("CollectJobTasks after prune: %v", err)
	}
	for i := range 3 {
		tk := forge_job.NewJobTaskKey(jobKey, "a"+strconv.Itoa(i))
		for _, k := range []string{tk, forge_task.NewTargetKey(tk), forge_task.NewPassKey(tk, 1)} {
			if found, err := e.tb.WorldState.HasObject(e.ctx, k); err != nil || found {
				t.Fatalf("object %s still exists after prune: found=%v err=%v", k, found, err)
			}
		}
	}
	if found, err := e.tb.WorldState.HasObject(e.ctx, eventObjectKey); err != nil || !found {
		t.Fatalf("independent event object %s missing after prune: found=%v err=%v", eventObjectKey, found, err)
	}

	// Wipe Visits (as RepinStandingRun/ResumeRun can do), restart the controller,
	// and verify the next activation allocates a5 rather than reusing a0.
	e.writeStanding(func(run *s4wave_flowgraph.FlowgraphRun) {
		run.Visits = nil
	})
	_, ref2, err := flowgraph_run.StartControllerWithConfig(e.ctx, e.tb.Bus, flowgraph_run.NewConfig(e.tb.EngineID, key))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(ref2.Release)
	if res := e.deliverStanding("c5", "c6", event("e6", "")); res != flowgraph_run.DeliverEventsResult_DELIVER_EVENTS_RESULT_DELIVERED {
		t.Fatalf("delivery 6 = %s", res)
	}
	e.waitFor("6th standing activation routed", func() bool {
		run := e.readStanding()
		return run.GetVisits()["a"].GetCount() == 1 && len(run.GetActivations()) == 0
	})
	if got := e.readStanding().GetNextActivationSeq(); got != 6 {
		t.Fatalf("NextActivationSeq after 6th activation = %d, want 6", got)
	}
	if found, err := e.tb.WorldState.HasObject(e.ctx, forge_job.NewJobTaskKey(jobKey, "a0")); err != nil || found {
		t.Fatalf("pruned key a0 was reused: found=%v err=%v", found, err)
	}
	if found, err := e.tb.WorldState.HasObject(e.ctx, forge_job.NewJobTaskKey(jobKey, "a5")); err != nil || !found {
		t.Fatalf("expected new key a5 to exist: found=%v err=%v", found, err)
	}
}

// TestPruneStandingHistoryAdversarialPinsAndSafetyGuards verifies that every
// live pin, draining worker keypair link, external incoming graph quad, nested
// composite child run reference, non-sequence Task, and non-standing run
// blocks deletion while an unpinned settled Task subtree is pruned cleanly.
func TestPruneStandingHistoryAdversarialPinsAndSafetyGuards(t *testing.T) {
	// Build a standing run plus an ordinary run and a nested composite child run.
	e := newEnv(t)
	e.createGraph(map[string]*s4wave_flowgraph.FlowgraphNode{
		sourceID: sourceNode(),
		"a":      e.step([]string{"in"}, [2]string{"out", "none"}, true, nil),
	}, map[string]*s4wave_flowgraph.FlowgraphConnection{
		"src-a": connect(sourceID, "events", "a", "in"),
	})
	key := e.standingRun()
	e.startWorker()
	jobKey := flowgraph_run.JobKey(key)
	const ordinaryKey = graphKey + "/ordinary-run"
	const childKey = graphKey + "/child-run"
	e.exec(func(ctx context.Context, tx world.WorldState) error {
		if err := flowgraph_run.StartRun(ctx, tx, e.sender, ordinaryKey, graphKey, clusterKey, nil); err != nil {
			return err
		}
		return flowgraph_run.StartRun(ctx, tx, e.sender, childKey, graphKey, clusterKey, nil)
	})

	// Refuse pruning on a non-standing run.
	if _, err := flowgraph_run.PruneStandingHistory(e.ctx, e.tb.Engine, ordinaryKey, flowgraph_run.PruneHistoryOptions{Retain: 0}); !errors.Is(err, flowgraph_run.ErrNotStandingRun) {
		t.Fatalf("prune ordinary run err = %v, want ErrNotStandingRun", err)
	}

	// Seed 10 Tasks (a0..a8 + non-sequence "custom") with one distinct hazard on
	// each of a0..a6 and a8, and a completely clean settled subtree on a7.
	var keys [9]string
	var a3Fail, a5Pass, a7Fail string
	e.exec(func(ctx context.Context, tx world.WorldState) error {
		for i := range keys {
			withFail := i == 3 || i == 7
			tk, pk, _, fk := e.seedSettledTask(ctx, tx, jobKey, "a"+strconv.Itoa(i), withFail)
			keys[i] = tk
			if i == 3 {
				a3Fail = fk
			}
			if i == 5 {
				a5Pass = pk
			}
			if i == 7 {
				a7Fail = fk
			}
		}
		e.seedSettledTask(ctx, tx, jobKey, "custom", false)

		// Attach an external incoming quad to a4 (as cached-task reuse does).
		if err := tx.SetGraphQuad(ctx, world.NewGraphQuadWithKeys(ordinaryKey, "forge/task-cached", keys[4], "")); err != nil {
			return err
		}

		// Attach a live worker keypair link to a5's Pass (draining worker).
		_, _, err := identity_world.LinkObjectToKeypair(ctx, tx, e.sender, a5Pass, e.sender, "", nil)
		return err
	})

	// Pin a0 via Arrivals, a1 via Activation.Inputs, a2 via Activation.Inbox,
	// a3 via its failure Event object in Arrivals, a6 inside childKey's Arrivals,
	// and a8 as the last Task a Step settled.
	e.writeRun(childKey, func(child *s4wave_flowgraph.FlowgraphRun) {
		child.Arrivals = append(child.Arrivals, &s4wave_flowgraph.FlowgraphArrival{
			NodeId: "a",
			Port:   "in",
			Source: &s4wave_flowgraph.FlowgraphArrival_TaskOutput{
				TaskOutput: &s4wave_flowgraph.FlowgraphTaskOutput{TaskKey: keys[6], OutputName: "out"},
			},
		})
	})
	e.writeStanding(func(run *s4wave_flowgraph.FlowgraphRun) {
		run.Settled = map[string]*s4wave_flowgraph.FlowgraphActivation{"a": {NodeId: "a", TaskKey: keys[8], Done: true}}
		run.Arrivals = []*s4wave_flowgraph.FlowgraphArrival{
			{
				NodeId: "a",
				Port:   "in",
				Source: &s4wave_flowgraph.FlowgraphArrival_TaskOutput{
					TaskOutput: &s4wave_flowgraph.FlowgraphTaskOutput{TaskKey: keys[0], OutputName: "out"},
				},
			},
			{
				NodeId: "a",
				Port:   "in",
				Source: &s4wave_flowgraph.FlowgraphArrival_Event{
					Event: &s4wave_flowgraph.FlowgraphEvent{ObjectKey: a3Fail, EventId: "fail-3"},
				},
			},
		}
		run.Activations = []*s4wave_flowgraph.FlowgraphActivation{
			{
				NodeId:  "a",
				TaskKey: "other/active-task",
				Inputs: []*s4wave_flowgraph.FlowgraphArrival{{
					NodeId: "a",
					Port:   "in",
					Source: &s4wave_flowgraph.FlowgraphArrival_TaskOutput{
						TaskOutput: &s4wave_flowgraph.FlowgraphTaskOutput{TaskKey: keys[1], OutputName: "out"},
					},
				}},
				Inbox: []*s4wave_flowgraph.FlowgraphLiveInput{{
					Seq: 1,
					Arrival: &s4wave_flowgraph.FlowgraphArrival{
						NodeId: "a",
						Port:   "in",
						Source: &s4wave_flowgraph.FlowgraphArrival_TaskOutput{
							TaskOutput: &s4wave_flowgraph.FlowgraphTaskOutput{TaskKey: keys[2], OutputName: "out"},
						},
					},
				}},
			},
			{
				NodeId:      "a",
				ChildRunKey: childKey,
			},
		}
	})

	// Prune with Retain=0: only a7 (and its target/pass/exec/failure = 5 objects)
	// may be deleted; all eight guarded Tasks and "custom" must survive intact.
	res, err := flowgraph_run.PruneStandingHistory(e.ctx, e.tb.Engine, key, flowgraph_run.PruneHistoryOptions{
		Retain:     0,
		BatchLimit: 4,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.PrunedTasks != 1 || res.PrunedObjects != 5 ||
		res.SkippedPinned != 6 || res.SkippedUnsettled != 1 ||
		res.SkippedExternalRef != 1 || res.SkippedNonSequence != 1 ||
		res.WatermarkSeq != 9 {
		t.Fatalf("adversarial prune = %+v, want pruned=1(5 objs) pinned=6 unsettled=1 ext=1 non_seq=1 watermark=9", res)
	}
	for _, i := range []int{0, 1, 2, 3, 4, 5, 6, 8} {
		if found, err := e.tb.WorldState.HasObject(e.ctx, keys[i]); err != nil || !found {
			t.Fatalf("guarded task a%d was deleted: found=%v err=%v", i, found, err)
		}
	}
	if found, err := e.tb.WorldState.HasObject(e.ctx, a3Fail); err != nil || !found {
		t.Fatalf("pinned failure object %s was deleted", a3Fail)
	}
	if found, err := e.tb.WorldState.HasObject(e.ctx, forge_job.NewJobTaskKey(jobKey, "custom")); err != nil || !found {
		t.Fatalf("non-sequence task custom was deleted")
	}
	for _, k := range []string{keys[7], a7Fail} {
		if found, err := e.tb.WorldState.HasObject(e.ctx, k); err != nil || found {
			t.Fatalf("eligible settled object %s survived prune: found=%v err=%v", k, found, err)
		}
	}
}

// TestPruneStandingHistoryRuntimeSwitch verifies that Controller background
// pruning stays off by default and prunes beyond DefaultPruneRetainTasks once
// SPACEWAVE_FLOWGRAPH_PRUNE_STANDING_TASKS is explicitly enabled.
func TestPruneStandingHistoryRuntimeSwitch(t *testing.T) {
	// Seed 260 settled retired Tasks on a standing run (4 above DefaultPruneRetainTasks).
	e := newEnv(t)
	e.createGraph(map[string]*s4wave_flowgraph.FlowgraphNode{
		sourceID: sourceNode(),
		"a":      e.step([]string{"in"}, [2]string{"out", "none"}, true, nil),
	}, map[string]*s4wave_flowgraph.FlowgraphConnection{
		"src-a": connect(sourceID, "events", "a", "in"),
	})
	key := e.standingRun()
	jobKey := flowgraph_run.JobKey(key)
	const seeded = flowgraph_run.DefaultPruneRetainTasks + 4
	e.exec(func(ctx context.Context, tx world.WorldState) error {
		for i := range seeded {
			e.seedSettledTask(ctx, tx, jobKey, "a"+strconv.Itoa(i), false)
		}
		return nil
	})

	// With the runtime switch unset, starting and stopping the controller leaves
	// every retired Task intact.
	t.Setenv(flowgraph_run.PruneStandingTasksEnv, "")
	_, refOff, err := flowgraph_run.StartControllerWithConfig(e.ctx, e.tb.Bus, flowgraph_run.NewConfig(e.tb.EngineID, key))
	if err != nil {
		t.Fatal(err)
	}
	refOff.Release()
	tasks, err := forge_job.ListJobTasks(e.ctx, e.tb.WorldState, jobKey)
	if err != nil || len(tasks) != seeded {
		t.Fatalf("tasks with switch off = %d (err %v), want %d", len(tasks), err, seeded)
	}

	// With the runtime switch enabled, restarting the controller prunes the 4
	// oldest Tasks in the background and leaves DefaultPruneRetainTasks intact.
	t.Setenv(flowgraph_run.PruneStandingTasksEnv, "true")
	_, refOn, err := flowgraph_run.StartControllerWithConfig(e.ctx, e.tb.Bus, flowgraph_run.NewConfig(e.tb.EngineID, key))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(refOn.Release)
	e.waitFor("background standing task prune", func() bool {
		remaining, err := forge_job.ListJobTasks(e.ctx, e.tb.WorldState, jobKey)
		return err == nil && len(remaining) == flowgraph_run.DefaultPruneRetainTasks
	})
	if got := e.readStanding().GetNextActivationSeq(); got != seeded {
		t.Fatalf("NextActivationSeq after background prune = %d, want %d", got, seeded)
	}
}

// TestPruneStandingHistoryMissingAndDynamicChild verifies ErrObjectNotFound on
// missing runs, refusal on cancelled runs, and live pinning through StartChildRun
// until deliverParentCallback clears PredActiveChildRun.
func TestPruneStandingHistoryMissingAndDynamicChild(t *testing.T) {
	// Refuse a missing run key with world.ErrObjectNotFound.
	e := newEnv(t)
	if _, err := flowgraph_run.PruneStandingHistory(e.ctx, e.tb.Engine, "flowgraph/missing/standing-run", flowgraph_run.PruneHistoryOptions{}); !errors.Is(err, world.ErrObjectNotFound) {
		t.Fatalf("missing run err = %v, want ErrObjectNotFound", err)
	}

	// Build a standing run with a settled Task a0 and an active parent activation a1.
	e.createGraph(map[string]*s4wave_flowgraph.FlowgraphNode{
		sourceID: sourceNode(),
		"a":      e.step([]string{"in"}, [2]string{"out", "none"}, true, nil),
	}, map[string]*s4wave_flowgraph.FlowgraphConnection{
		"src-a": connect(sourceID, "events", "a", "in"),
	})
	key := e.standingRun()
	jobKey := flowgraph_run.JobKey(key)
	var a0Key, a1Key string
	e.exec(func(ctx context.Context, tx world.WorldState) error {
		a0Key, _, _, _ = e.seedSettledTask(ctx, tx, jobKey, "a0", false)
		a1Key, _, _, _ = e.seedSettledTask(ctx, tx, jobKey, "a1", false)
		return nil
	})
	e.writeStanding(func(run *s4wave_flowgraph.FlowgraphRun) {
		run.Activations = []*s4wave_flowgraph.FlowgraphActivation{{NodeId: "a", TaskKey: a1Key}}
	})

	// Launch a real dynamic child run via StartChildRun whose initial arrival
	// references a0; pruning must keep a0 pinned while the child run is unsettled.
	const dynChildKey = graphKey + "/dyn-child"
	e.exec(func(ctx context.Context, tx world.WorldState) error {
		return flowgraph_run.StartChildRun(
			ctx, tx, e.sender, dynChildKey, graphKey, key, a1Key, "in",
			&s4wave_flowgraph.FlowgraphArrival{
				NodeId: "a",
				Port:   "in",
				Source: &s4wave_flowgraph.FlowgraphArrival_TaskOutput{
					TaskOutput: &s4wave_flowgraph.FlowgraphTaskOutput{TaskKey: a0Key, OutputName: "out"},
				},
			},
		)
	})
	res, err := flowgraph_run.PruneStandingHistory(e.ctx, e.tb.Engine, key, flowgraph_run.PruneHistoryOptions{Retain: 0})
	if err != nil {
		t.Fatal(err)
	}
	if res.PrunedTasks != 0 || res.SkippedPinned != 2 {
		t.Fatalf("while dynamic child active: res = %+v, want pruned=0 skipped_pinned=2", res)
	}
	if found, err := e.tb.WorldState.HasObject(e.ctx, a0Key); err != nil || !found {
		t.Fatalf("a0 pinned by dynamic child was deleted: found=%v err=%v", found, err)
	}

	// Cancel the dynamic child run so deliverParentCallback clears PredActiveChildRun,
	// then confirm a0 becomes prunable while a1 stays pinned.
	e.exec(func(ctx context.Context, tx world.WorldState) error {
		return flowgraph_run.CancelRun(ctx, tx, dynChildKey)
	})
	res, err = flowgraph_run.PruneStandingHistory(e.ctx, e.tb.Engine, key, flowgraph_run.PruneHistoryOptions{Retain: 0})
	if err != nil {
		t.Fatal(err)
	}
	if res.PrunedTasks != 1 || res.SkippedPinned != 1 {
		t.Fatalf("after dynamic child settled: res = %+v, want pruned=1 skipped_pinned=1", res)
	}
	if found, err := e.tb.WorldState.HasObject(e.ctx, a0Key); err != nil || found {
		t.Fatalf("a0 survived prune after dynamic child settled: found=%v err=%v", found, err)
	}

	// Refuse pruning on a cancelled standing run.
	e.writeStanding(func(run *s4wave_flowgraph.FlowgraphRun) {
		run.State = s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_CANCELLED
	})
	if _, err := flowgraph_run.PruneStandingHistory(e.ctx, e.tb.Engine, key, flowgraph_run.PruneHistoryOptions{Retain: 0}); err == nil {
		t.Fatal("PruneStandingHistory succeeded on a CANCELLED run")
	}
}

// TestPruneStandingHistoryActorTailMultiPassAndSnapshot verifies the active
// actor retention floor, multi-pass Task cleanup, 0-pass cached Task cleanup,
// and preservation of independent WorldObjectSnapshot targets.
func TestPruneStandingHistoryActorTailMultiPassAndSnapshot(t *testing.T) {
	// Create a standing run with 18 settled Tasks plus an independent output World object.
	e := newEnv(t)
	e.createGraph(map[string]*s4wave_flowgraph.FlowgraphNode{
		sourceID: sourceNode(),
		"a":      e.step([]string{"in"}, [2]string{"out", "none"}, true, nil),
	}, map[string]*s4wave_flowgraph.FlowgraphConnection{
		"src-a": connect(sourceID, "events", "a", "in"),
	})
	key := e.standingRun()
	e.startWorker()
	jobKey := flowgraph_run.JobKey(key)
	const snapshotTargetKey = "outputs/keep-me"
	var multiPassTask, cachedTask string
	e.exec(func(ctx context.Context, tx world.WorldState) error {
		// Create an independent output object referenced by a0's WorldObjectSnapshot.
		snapObj, _, err := world.CreateWorldObject(ctx, tx, snapshotTargetKey, func(cursor *block.Cursor) error {
			cursor.SetBlock(&s4wave_flowgraph.FlowgraphVisits{Count: 42}, true)
			return nil
		})
		world.ReleaseObjectState(snapObj)
		if err != nil {
			return err
		}

		// Seed a0 as a multi-pass Task (Pass 1 + Pass 2) with a WorldObjectSnapshot output.
		multiPassTask, _, _, _ = e.seedSettledTask(ctx, tx, jobKey, "a0", false)
		pass2Key := forge_task.NewPassKey(multiPassTask, 2)
		pass2Obj, _, err := world.CreateWorldObject(ctx, tx, pass2Key, func(cursor *block.Cursor) error {
			cursor.SetBlock(&forge_pass.Pass{
				PassNonce: 2,
				PassState: forge_pass.State_PassState_COMPLETE,
				Result:    forge_value.NewResultWithSuccess(),
			}, true)
			return nil
		})
		world.ReleaseObjectState(pass2Obj)
		if err != nil {
			return err
		}
		if err := world_types.SetObjectType(ctx, tx, pass2Key, forge_pass.PassTypeID); err != nil {
			return err
		}
		if err := world_parent.SetObjectParent(ctx, tx, pass2Key, multiPassTask, false); err != nil {
			return err
		}
		if err := tx.SetGraphQuad(ctx, forge_task.NewTaskToPassQuad(multiPassTask, pass2Key, 2)); err != nil {
			return err
		}
		taskObj, found, err := tx.GetObject(ctx, multiPassTask)
		if err != nil || !found {
			world.ReleaseObjectState(taskObj)
			return errors.New("missing multi-pass task")
		}
		_, _, err = world.AccessObjectState(ctx, taskObj, true, func(cursor *block.Cursor) error {
			cursor.SetBlock(&forge_task.Task{
				TaskState: forge_task.State_TaskState_COMPLETE,
				Name:      "a0",
				Replicas:  1,
				PassNonce: 2,
				Result:    forge_value.NewResultWithSuccess(),
				ValueSet: &forge_target.ValueSet{
					Outputs: []*forge_value.Value{{
						Name: "out",
						WorldObjectSnapshot: &forge_value.WorldObjectSnapshot{
							Key: snapshotTargetKey,
						},
					}},
				},
			}, true)
			return nil
		})
		world.ReleaseObjectState(taskObj)
		if err != nil {
			return err
		}

		// Seed a1 as a 0-pass cached Task (Task + Target only, retired).
		cachedTask = forge_job.NewJobTaskKey(jobKey, "a1")
		target := e.step(nil, [2]string{"out", "none"}, true, nil).GetStep().GetTarget()
		cObj, _, err := forge_task.CreateTaskWithTarget(ctx, tx, e.sender, cachedTask, "a1", target, "", 1, nil, timestamp.Now())
		world.ReleaseObjectState(cObj)
		if err != nil {
			return err
		}
		if err := world_parent.SetObjectParent(ctx, tx, cachedTask, jobKey, false); err != nil {
			return err
		}
		if err := tx.SetGraphQuad(ctx, forge_job.NewJobToTaskQuad(jobKey, cachedTask)); err != nil {
			return err
		}
		cTaskObj, found, err := tx.GetObject(ctx, cachedTask)
		if err != nil || !found {
			world.ReleaseObjectState(cTaskObj)
			return errors.New("missing cached task")
		}
		_, _, err = world.AccessObjectState(ctx, cTaskObj, true, func(cursor *block.Cursor) error {
			cursor.SetBlock(&forge_task.Task{
				TaskState: forge_task.State_TaskState_COMPLETE,
				Name:      "a1",
				Replicas:  1,
				Result:    forge_value.NewResultWithSuccess(),
			}, true)
			return nil
		})
		world.ReleaseObjectState(cTaskObj)
		if err != nil {
			return err
		}
		if err := forge_task.RetireTask(ctx, tx, cachedTask, ""); err != nil {
			return err
		}

		// Seed a2..a17 (16 more Tasks, 18 total).
		for i := 2; i < 18; i++ {
			e.seedSettledTask(ctx, tx, jobKey, "a"+strconv.Itoa(i), false)
		}
		return nil
	})

	// While an active activation holds ActorKey, Retain=0 is clamped to 16 so
	// only a0 (multi-pass, 5 objects) and a1 (0-pass cached, 2 objects) prune,
	// leaving 16 newest Tasks and the independent WorldObjectSnapshot target intact.
	e.writeStanding(func(run *s4wave_flowgraph.FlowgraphRun) {
		run.Activations = []*s4wave_flowgraph.FlowgraphActivation{{
			NodeId:   "a",
			TaskKey:  "other/actor-task",
			ActorKey: "glados/sessions/live-actor",
		}}
	})
	res, err := flowgraph_run.PruneStandingHistory(e.ctx, e.tb.Engine, key, flowgraph_run.PruneHistoryOptions{Retain: 0})
	if err != nil {
		t.Fatal(err)
	}
	if res.PrunedTasks != 2 || res.PrunedObjects != 7 || res.WatermarkSeq != 18 {
		t.Fatalf("actor-clamped prune = %+v, want pruned_tasks=2 pruned_objects=7 watermark=18", res)
	}
	remaining, err := forge_job.ListJobTasks(e.ctx, e.tb.WorldState, jobKey)
	if err != nil || len(remaining) != 16 {
		t.Fatalf("remaining tasks with active actor = %d (%v), want 16", len(remaining), err)
	}
	if found, err := e.tb.WorldState.HasObject(e.ctx, snapshotTargetKey); err != nil || !found {
		t.Fatalf("WorldObjectSnapshot target %s was deleted: found=%v err=%v", snapshotTargetKey, found, err)
	}
	if found, err := e.tb.WorldState.HasObject(e.ctx, forge_task.NewPassKey(multiPassTask, 2)); err != nil || found {
		t.Fatalf("multi-pass Pass 2 survived prune: found=%v err=%v", found, err)
	}
	if found, err := e.tb.WorldState.HasObject(e.ctx, cachedTask); err != nil || found {
		t.Fatalf("0-pass cached Task survived prune: found=%v err=%v", found, err)
	}
}
