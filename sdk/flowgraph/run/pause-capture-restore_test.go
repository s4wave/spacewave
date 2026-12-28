package flowgraph_run_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/world"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	forge_task "github.com/s4wave/spacewave/forge/task"
	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
	flowgraph_run "github.com/s4wave/spacewave/sdk/flowgraph/run"
)

// TestPauseFinishInFlightSurvivesRestart verifies Iteration 4 in finish mode:
// pausing shows the safe point, lets running Steps finish, starts zero new
// Steps, survives controller restarts while draining and at the safe point,
// does not auto-wake when a gate opens, and completes once resumed.
func TestPauseFinishInFlightSurvivesRestart(t *testing.T) {
	// Build entry -> slow (blocking) -> after (with a gate) and start the run.
	e := newEnv(t)
	blocker := newFakeBlocker()
	e.tb.StaticResolver.AddFactory(blocker)
	gateKey := "flowgraph-gate/after"
	e.setGate(gateKey, false, "waiting for operator")
	after := e.step([]string{"in"}, [2]string{"done", "other"}, true, nil)
	after.GetStep().GateObjectKey = gateKey
	e.createGraph(map[string]*s4wave_flowgraph.FlowgraphNode{
		"entry": e.step(nil, [2]string{"go", "stop"}, true, nil),
		"slow":  blocker.step(e, []string{"in"}, nil),
		"after": after,
	}, map[string]*s4wave_flowgraph.FlowgraphConnection{
		"e-slow":  connect("entry", "go", "slow", "in"),
		"s-after": connect("slow", "done", "after", "in"),
	})
	e.startWorker()
	e.startRun()
	stopCtrl1 := e.startRunController(runKey)

	// Wait until slow is actively running in flight, then pause in FINISH_IN_FLIGHT mode.
	select {
	case <-blocker.startedCh:
	case <-e.ctx.Done():
		t.Fatal("timed out waiting for slow step to start")
	}
	client := e.newFlowgraphClient()
	pauseResp, err := client.PauseFlowgraphRun(e.ctx, &s4wave_flowgraph.PauseFlowgraphRunRequest{
		RunKey: runKey,
		Mode:   s4wave_flowgraph.FlowgraphPauseMode_FLOWGRAPH_PAUSE_MODE_FINISH_IN_FLIGHT,
		Reason: "pause after slow finishes",
	})
	if err != nil {
		t.Fatal(err)
	}
	pause := pauseResp.GetPause()
	if pause.GetSafePointReached() || !slices.Equal(pause.GetInFlightNodeIds(), []string{"slow"}) {
		t.Fatalf("initial pause = %+v, want safe_point_reached=false in_flight=[slow]", pause)
	}
	if !strings.Contains(pause.GetSafePoint(), "slow") {
		t.Fatalf("initial safe_point = %q, want slow named", pause.GetSafePoint())
	}

	// Simulate a controller restart while paused and draining, then let slow finish.
	stopCtrl1()
	blocker.release()
	stopCtrl2 := e.startRunController(runKey)
	e.waitFor("safe point reached after slow finishes", func() bool {
		run := e.readRun()
		return run.GetState() == s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_PAUSED &&
			run.GetPause().GetSafePointReached()
	})
	atSafePoint := e.readRun()
	if atSafePoint.GetVisits()["slow"].GetCount() != 1 || atSafePoint.GetVisits()["after"].GetCount() != 0 {
		t.Fatalf("visits at safe point = %v, want slow=1 after=0", atSafePoint.GetVisits())
	}
	if !slices.Equal(atSafePoint.GetPause().GetCompletedNodeIds(), []string{"entry", "slow"}) ||
		!slices.Equal(atSafePoint.GetPause().GetWaitingNodeIds(), []string{"after"}) {
		t.Fatalf("safe point boundary = %+v", atSafePoint.GetPause())
	}
	if !strings.Contains(atSafePoint.GetPause().GetSafePoint(), "at safe point") {
		t.Fatalf("safe_point = %q, want at safe point summary", atSafePoint.GetPause().GetSafePoint())
	}

	// Open the gate on after and restart the controller again: owner pause must hold.
	e.setGate(gateKey, true, "opened while owner-paused")
	stopCtrl2()
	stopCtrl3 := e.startRunController(runKey)
	t.Cleanup(stopCtrl3)
	preview, err := client.PreviewFlowgraphRunResume(e.ctx, &s4wave_flowgraph.PreviewFlowgraphRunResumeRequest{
		RunKey: runKey,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !preview.GetPause().GetSafePointReached() {
		t.Fatalf("preview pause = %+v, want reached safe point preserved after restart", preview.GetPause())
	}
	if !slices.Equal(preview.RerunNodeIDs(), []string{"after"}) {
		t.Fatalf("preview rerun = %v, want [after]", preview.RerunNodeIDs())
	}
	stillPaused := e.readRun()
	if stillPaused.GetState() != s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_PAUSED ||
		stillPaused.GetVisits()["after"].GetCount() != 0 {
		t.Fatalf("owner-paused run woke unexpectedly: state=%s visits=%v", stillPaused.GetState(), stillPaused.GetVisits())
	}

	// Resume clears the pause and runs after to completion.
	if _, err := client.ResumeFlowgraphRun(e.ctx, &s4wave_flowgraph.ResumeFlowgraphRunRequest{RunKey: runKey}); err != nil {
		t.Fatal(err)
	}
	done := e.waitRun(s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_COMPLETE)
	if done.GetPause().IsActive() || done.GetVisits()["after"].GetCount() != 1 {
		t.Fatalf("completed run = pause:%v visits:%v", done.GetPause(), done.GetVisits())
	}
}

// TestPauseCancelInFlightAndRestart verifies Iteration 4 in cancel mode:
// canceling in-flight Steps reaches the safe point immediately, marks an
// effectful canceled Step with an unknown receipt, starts zero new Steps,
// survives a controller restart, and guards rerun with effect approval.
func TestPauseCancelInFlightAndRestart(t *testing.T) {
	// Build entry -> slow (effectful blocker) -> after and wait for slow to start.
	e := newEnv(t)
	blocker := newFakeBlocker()
	e.tb.StaticResolver.AddFactory(blocker)
	e.createGraph(map[string]*s4wave_flowgraph.FlowgraphNode{
		"entry": e.step(nil, [2]string{"go", "stop"}, true, nil),
		"slow": blocker.step(e, []string{"in"}, &s4wave_flowgraph.FlowgraphEffect{
			Kinds:   []s4wave_flowgraph.FlowgraphEffectKind{s4wave_flowgraph.FlowgraphEffectKind_FLOWGRAPH_EFFECT_KIND_EXTERNAL},
			Summary: "external deploy",
		}),
		"after": e.step([]string{"in"}, [2]string{"done", "other"}, true, nil),
	}, map[string]*s4wave_flowgraph.FlowgraphConnection{
		"e-slow":  connect("entry", "go", "slow", "in"),
		"s-after": connect("slow", "done", "after", "in"),
	})
	e.startWorker()
	e.startRun()
	stopCtrl1 := e.startRunController(runKey)

	select {
	case <-blocker.startedCh:
	case <-e.ctx.Done():
		t.Fatal("timed out waiting for slow step to start")
	}

	// Pause with CANCEL_IN_FLIGHT: slow's Task cancels and the safe point is reached immediately.
	client := e.newFlowgraphClient()
	pauseResp, err := client.PauseFlowgraphRun(e.ctx, &s4wave_flowgraph.PauseFlowgraphRunRequest{
		RunKey: runKey,
		Mode:   s4wave_flowgraph.FlowgraphPauseMode_FLOWGRAPH_PAUSE_MODE_CANCEL_IN_FLIGHT,
		Reason: "stop deploy now",
	})
	if err != nil {
		t.Fatal(err)
	}
	pause := pauseResp.GetPause()
	if !pause.GetSafePointReached() ||
		len(pause.GetInFlightNodeIds()) != 0 ||
		!slices.Equal(pause.GetCanceledNodeIds(), []string{"slow"}) ||
		!slices.Equal(pause.GetWaitingNodeIds(), []string{"slow"}) {
		t.Fatalf("cancel pause = %+v", pause)
	}
	runAfterPause := e.readRun()
	if runAfterPause.GetVisits()["after"].GetCount() != 0 {
		t.Fatalf("after started despite cancel pause: %v", runAfterPause.GetVisits())
	}
	var slowTaskKey string
	for _, act := range runAfterPause.GetActivations() {
		if act.GetNodeId() == "slow" {
			slowTaskKey = act.GetTaskKey()
			if !act.GetDone() || act.GetReceipt() != s4wave_flowgraph.FlowgraphReceiptState_FLOWGRAPH_RECEIPT_STATE_UNKNOWN {
				t.Fatalf("canceled effect activation = %+v, want done + UNKNOWN receipt", act)
			}
		}
	}
	task, err := forge_task.LookupTaskBody(e.ctx, e.tb.WorldState, slowTaskKey)
	if err != nil {
		t.Fatal(err)
	}
	if !task.IsComplete() || task.GetResult().IsSuccessful() {
		t.Fatalf("canceled task = complete:%v success:%v, want complete+canceled", task.IsComplete(), task.GetResult().IsSuccessful())
	}

	// Restart the controller: the paused state survives and zero new Steps start.
	stopCtrl1()
	stopCtrl2 := e.startRunController(runKey)
	t.Cleanup(stopCtrl2)
	e.waitFor("blocker observed cancel", func() bool {
		return blocker.canceled.Load() == 1
	})
	if cur := e.readRun(); cur.GetState() != s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_PAUSED ||
		cur.GetVisits()["slow"].GetCount() != 1 || cur.GetVisits()["after"].GetCount() != 0 {
		t.Fatalf("post-restart state = %s visits=%v", cur.GetState(), cur.GetVisits())
	}

	// Resume without approval must be refused because slow's canceled effect has an unknown receipt.
	err = world.ExecTransaction(e.ctx, e.tb.Engine, true, func(ctx context.Context, tx world.WorldState) error {
		return flowgraph_run.ResumeRun(ctx, tx, runKey)
	})
	var approvalErr *flowgraph_run.EffectApprovalRequiredError
	if !errors.As(err, &approvalErr) || len(approvalErr.Steps) != 1 || approvalErr.Steps[0].GetNodeId() != "slow" {
		t.Fatalf("err = %v, want EffectApprovalRequiredError for slow", err)
	}

	// Approve slow, release the blocker, and resume to completion.
	blocker.release()
	if _, err := client.ResumeFlowgraphRun(e.ctx, &s4wave_flowgraph.ResumeFlowgraphRunRequest{
		RunKey: runKey,
		EffectDecisions: map[string]s4wave_flowgraph.FlowgraphEffectDecision{
			"slow": s4wave_flowgraph.FlowgraphEffectDecision_FLOWGRAPH_EFFECT_DECISION_APPROVE_RERUN,
		},
	}); err != nil {
		t.Fatal(err)
	}
	done := e.waitRun(s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_COMPLETE)
	if done.GetVisits()["slow"].GetCount() != 2 || done.GetVisits()["after"].GetCount() != 1 {
		t.Fatalf("final visits = %v, want slow=2 after=1", done.GetVisits())
	}
}

// TestPerCaptureReuseVsNewCapture verifies Iteration 5: choosing REUSE on camA
// preserves camA's original capture timestamp and source (and reuses procA),
// while choosing NEW_CAPTURE on camB takes a fresh capture, marks downstream
// dependents procB, join, and publish stale, re-supplies procA's reused output
// into join, and still guards effectful dependent publish.
func TestPerCaptureReuseVsNewCapture(t *testing.T) {
	// Build two capture branches joining into an effectful gated publish Step.
	e := newEnv(t)
	fx := &fakeEffect{}
	e.tb.StaticResolver.AddFactory(fx)
	gateKey := "flowgraph-gate/publish"
	e.setGate(gateKey, false, "review captures before publish")

	camA := e.step(nil, [2]string{"frame", "empty"}, true, nil)
	camA.GetStep().Capture = &s4wave_flowgraph.FlowgraphCapture{
		Source:  "camera/front",
		Summary: "front RGB capture",
	}
	camB := e.step(nil, [2]string{"frame", "empty"}, true, nil)
	camB.GetStep().Capture = &s4wave_flowgraph.FlowgraphCapture{
		Source:  "camera/rear",
		Summary: "rear depth capture",
	}
	publish := fx.step(e, []string{"in"}, &s4wave_flowgraph.FlowgraphEffect{
		Kinds:   []s4wave_flowgraph.FlowgraphEffectKind{s4wave_flowgraph.FlowgraphEffectKind_FLOWGRAPH_EFFECT_KIND_EXTERNAL},
		Summary: "publish composite",
	}, nil)
	publish.GetStep().GateObjectKey = gateKey

	e.createGraph(map[string]*s4wave_flowgraph.FlowgraphNode{
		"camA":    camA,
		"procA":   e.step([]string{"in"}, [2]string{"ok", "err"}, true, nil),
		"camB":    camB,
		"procB":   e.step([]string{"in"}, [2]string{"ok", "err"}, true, nil),
		"join":    e.step([]string{"a", "b"}, [2]string{"merged", "err"}, true, nil),
		"publish": publish,
	}, map[string]*s4wave_flowgraph.FlowgraphConnection{
		"ca-pa": connect("camA", "frame", "procA", "in"),
		"pa-j":  connect("procA", "ok", "join", "a"),
		"cb-pb": connect("camB", "frame", "procB", "in"),
		"pb-j":  connect("procB", "ok", "join", "b"),
		"j-pub": connect("join", "merged", "publish", "in"),
	})
	e.startWorker()
	e.startRun()
	e.startController()

	// Wait until both captures, processors, and join complete and publish parks on its closed gate.
	paused := e.waitRun(s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_PAUSED)
	origA := paused.GetCaptures()["camA"].CloneVT()
	origB := paused.GetCaptures()["camB"].CloneVT()
	if origA == nil || origA.GetCapturedAt() == nil || origA.GetSource() != "camera/front" || origA.GetOutputPort() != "frame" {
		t.Fatalf("origA capture record = %+v", origA)
	}
	if origB == nil || origB.GetCapturedAt() == nil || origB.GetSource() != "camera/rear" || origB.GetOutputPort() != "frame" {
		t.Fatalf("origB capture record = %+v", origB)
	}

	// Owner-pause the run before opening the gate so publish stays paused
	// until explicit capture and effect choices are reviewed and applied.
	client := e.newFlowgraphClient()
	if _, err := client.PauseFlowgraphRun(e.ctx, &s4wave_flowgraph.PauseFlowgraphRunRequest{
		RunKey: runKey,
		Mode:   s4wave_flowgraph.FlowgraphPauseMode_FLOWGRAPH_PAUSE_MODE_FINISH_IN_FLIGHT,
		Reason: "review captures before publish",
	}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(5 * time.Millisecond)
	camAEdited := camA.CloneVT()
	camAEdited.GetStep().Capture.Source = "camera/front-v2"
	camBEdited := camB.CloneVT()
	camBEdited.GetStep().Capture.Source = "camera/rear-v2"
	e.editGraph(&s4wave_flowgraph.UpdateFlowgraphRequest{
		SetNodes: map[string]*s4wave_flowgraph.FlowgraphNode{
			"camA": camAEdited,
			"camB": camBEdited,
		},
	})
	e.setGate(gateKey, true, "gate open")

	// Preview reusing camA while taking a new capture on camB.
	preview, err := client.PreviewFlowgraphRunResume(e.ctx, &s4wave_flowgraph.PreviewFlowgraphRunResumeRequest{
		RunKey: runKey,
		CaptureDecisions: map[string]s4wave_flowgraph.FlowgraphCaptureDecision{
			"camA": s4wave_flowgraph.FlowgraphCaptureDecision_FLOWGRAPH_CAPTURE_DECISION_REUSE,
			"camB": s4wave_flowgraph.FlowgraphCaptureDecision_FLOWGRAPH_CAPTURE_DECISION_NEW_CAPTURE,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !preview.GetRequiresEffectApproval() {
		t.Fatal("preview RequiresEffectApproval = false, want true for effectful publish")
	}
	if !slices.Equal(preview.StaleNodeIDs(), []string{"join", "procB", "publish"}) {
		t.Fatalf("preview stale nodes = %v, want [join procB publish]", preview.StaleNodeIDs())
	}
	byID := make(map[string]*s4wave_flowgraph.FlowgraphResumeStepPreview, len(preview.GetSteps()))
	for _, s := range preview.GetSteps() {
		byID[s.GetNodeId()] = s
	}
	if byID["camA"].GetAction() != s4wave_flowgraph.FlowgraphResumeStepAction_FLOWGRAPH_RESUME_STEP_ACTION_REUSED ||
		byID["camA"].GetStale() ||
		byID["camA"].GetExistingCapture().GetSource() != "camera/front" ||
		!byID["camA"].GetExistingCapture().GetCapturedAt().EqualVT(origA.GetCapturedAt()) {
		t.Fatalf("preview camA = %+v", byID["camA"])
	}
	if byID["procA"].GetAction() != s4wave_flowgraph.FlowgraphResumeStepAction_FLOWGRAPH_RESUME_STEP_ACTION_REUSED ||
		byID["procA"].GetStale() {
		t.Fatalf("preview procA = %+v, want REUSED non-stale", byID["procA"])
	}
	if byID["camB"].GetAction() != s4wave_flowgraph.FlowgraphResumeStepAction_FLOWGRAPH_RESUME_STEP_ACTION_RERUN ||
		!slices.Equal(byID["procB"].GetStaleDueToCaptures(), []string{"camB"}) ||
		!slices.Equal(byID["join"].GetStaleDueToCaptures(), []string{"camB"}) {
		t.Fatalf("preview camB/procB/join = %+v / %+v / %+v", byID["camB"], byID["procB"], byID["join"])
	}

	// Resume with KEEP_PAUSED on publish: camB, procB, and join recompute while
	// camA keeps its original time and source and publish remains visibly stale.
	if _, err := client.ResumeFlowgraphRun(e.ctx, &s4wave_flowgraph.ResumeFlowgraphRunRequest{
		RunKey: runKey,
		CaptureDecisions: map[string]s4wave_flowgraph.FlowgraphCaptureDecision{
			"camA": s4wave_flowgraph.FlowgraphCaptureDecision_FLOWGRAPH_CAPTURE_DECISION_REUSE,
			"camB": s4wave_flowgraph.FlowgraphCaptureDecision_FLOWGRAPH_CAPTURE_DECISION_NEW_CAPTURE,
		},
		EffectDecisions: map[string]s4wave_flowgraph.FlowgraphEffectDecision{
			"publish": s4wave_flowgraph.FlowgraphEffectDecision_FLOWGRAPH_EFFECT_DECISION_KEEP_PAUSED,
		},
	}); err != nil {
		t.Fatal(err)
	}
	e.waitFor("camB/procB/join recomputed and paused on publish", func() bool {
		cur := e.readRun()
		return cur.GetState() == s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_PAUSED &&
			cur.GetVisits()["join"].GetCount() == 2
	})
	after := e.readRun()
	if after.GetVisits()["camA"].GetCount() != 1 || after.GetVisits()["procA"].GetCount() != 1 {
		t.Fatalf("reused branch reran: visits=%v", after.GetVisits())
	}
	if !after.GetCaptures()["camA"].EqualVT(origA) {
		t.Fatalf("reused camA capture changed: got %+v, want %+v", after.GetCaptures()["camA"], origA)
	}
	newB := after.GetCaptures()["camB"]
	if after.GetVisits()["camB"].GetCount() != 2 || after.GetVisits()["procB"].GetCount() != 2 {
		t.Fatalf("new capture branch visits = %v, want camB=2 procB=2", after.GetVisits())
	}
	if newB.GetTaskKey() == origB.GetTaskKey() || newB.GetSource() != "camera/rear-v2" ||
		!newB.GetCapturedAt().AsTime().After(origB.GetCapturedAt().AsTime()) {
		t.Fatalf("newB capture = %+v, want newer task/time and camera/rear-v2 (orig=%+v)", newB, origB)
	}
	if after.GetStaleNodes()["procB"] != "" || after.GetStaleNodes()["join"] != "" {
		t.Fatalf("recomputed dependents still stale: %v", after.GetStaleNodes())
	}
	if !strings.Contains(after.GetStaleNodes()["publish"], "camB") {
		t.Fatalf("kept-paused dependent publish stale_nodes = %v, want camB", after.GetStaleNodes())
	}
	if fx.calls.Load() != 0 {
		t.Fatalf("publish ran %d times under KEEP_PAUSED, want 0", fx.calls.Load())
	}

	// Approving publish completes the run and clears its stale entry.
	if _, err := client.ResumeFlowgraphRun(e.ctx, &s4wave_flowgraph.ResumeFlowgraphRunRequest{
		RunKey: runKey,
		EffectDecisions: map[string]s4wave_flowgraph.FlowgraphEffectDecision{
			"publish": s4wave_flowgraph.FlowgraphEffectDecision_FLOWGRAPH_EFFECT_DECISION_APPROVE_RERUN,
		},
	}); err != nil {
		t.Fatal(err)
	}
	done := e.waitRun(s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_COMPLETE)
	if len(done.GetStaleNodes()) != 0 || fx.calls.Load() != 1 {
		t.Fatalf("final run stale=%v effectCalls=%d", done.GetStaleNodes(), fx.calls.Load())
	}

	// Reject capture decisions targeting a non-capture Step.
	if _, err := client.PreviewFlowgraphRunResume(e.ctx, &s4wave_flowgraph.PreviewFlowgraphRunResumeRequest{
		RunKey: runKey,
		CaptureDecisions: map[string]s4wave_flowgraph.FlowgraphCaptureDecision{
			"procA": s4wave_flowgraph.FlowgraphCaptureDecision_FLOWGRAPH_CAPTURE_DECISION_NEW_CAPTURE,
		},
	}); err == nil {
		t.Fatal("non-capture Step accepted capture decision")
	}
}

// TestRestoreEarlierDesignPreservesRunsAndEffects verifies Iteration 6:
// restoring an earlier graph design creates a new revision, history shows both
// designs, old runs remain open with their pinned revisions intact, zero
// effects repeat, and spaces without a changelog return a clear error.
func TestRestoreEarlierDesignPreservesRunsAndEffects(t *testing.T) {
	t.Run("changelog enabled", func(t *testing.T) {
		// Create rev 1 (entry -> notify effect) and run run/1 to completion.
		e := newEnv(t, world_testbed.WithChangelog())
		fx := &fakeEffect{}
		e.tb.StaticResolver.AddFactory(fx)
		notify := fx.step(e, []string{"in"}, &s4wave_flowgraph.FlowgraphEffect{
			Kinds:   []s4wave_flowgraph.FlowgraphEffectKind{s4wave_flowgraph.FlowgraphEffectKind_FLOWGRAPH_EFFECT_KIND_EXTERNAL},
			Summary: "send alert",
		}, nil)
		e.exec(func(ctx context.Context, tx world.WorldState) error {
			_, _, err := tx.ApplyWorldOp(ctx, &s4wave_flowgraph.CreateFlowgraphOp{ObjectKey: graphKey, Name: "test"}, "")
			return err
		})
		rev1 := e.editGraph(&s4wave_flowgraph.UpdateFlowgraphRequest{
			SetNodes: map[string]*s4wave_flowgraph.FlowgraphNode{
				"entry":  e.step(nil, [2]string{"go", "stop"}, true, nil),
				"notify": notify,
			},
			SetConnections: map[string]*s4wave_flowgraph.FlowgraphConnection{
				"e-n": connect("entry", "go", "notify", "in"),
			},
		})
		e.startWorker()
		run1Key := "flowgraph-run/v1"
		e.exec(func(ctx context.Context, tx world.WorldState) error {
			return flowgraph_run.StartRun(ctx, tx, e.sender, run1Key, graphKey, clusterKey, nil)
		})
		stopRun1 := e.startRunController(run1Key)
		t.Cleanup(stopRun1)
		e.waitFor("run1 complete", func() bool {
			r, _, err := s4wave_flowgraph.ReadFlowgraphRun(e.ctx, e.tb.WorldState, run1Key)
			return err == nil && r.GetState() == s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_COMPLETE
		})
		if fx.calls.Load() != 1 {
			t.Fatalf("effect calls after run1 = %d, want 1", fx.calls.Load())
		}

		// Edit to rev 2 (add extra Step and rename), then run run/2 to completion.
		nameV2 := "design-v2"
		rev2 := e.editGraph(&s4wave_flowgraph.UpdateFlowgraphRequest{
			Name: &nameV2,
			SetNodes: map[string]*s4wave_flowgraph.FlowgraphNode{
				"extra": e.step([]string{"in"}, [2]string{"done", "other"}, true, nil),
			},
			SetConnections: map[string]*s4wave_flowgraph.FlowgraphConnection{
				"n-extra": connect("notify", "done", "extra", "in"),
			},
		})
		run2Key := "flowgraph-run/v2"
		e.exec(func(ctx context.Context, tx world.WorldState) error {
			return flowgraph_run.StartRun(ctx, tx, e.sender, run2Key, graphKey, clusterKey, nil)
		})
		stopRun2 := e.startRunController(run2Key)
		t.Cleanup(stopRun2)
		e.waitFor("run2 complete", func() bool {
			r, _, err := s4wave_flowgraph.ReadFlowgraphRun(e.ctx, e.tb.WorldState, run2Key)
			return err == nil && r.GetState() == s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_COMPLETE
		})
		if fx.calls.Load() != 2 {
			t.Fatalf("effect calls after run2 = %d, want 2", fx.calls.Load())
		}

		// Inspect changelog history and restore rev 1 as a new revision.
		client := e.newFlowgraphClient()
		beforeHistory, err := client.ListFlowgraphChanges(e.ctx, &s4wave_flowgraph.ListFlowgraphChangesRequest{})
		if err != nil {
			t.Fatal(err)
		}
		if beforeHistory.GetChangelogDisabled() || len(beforeHistory.GetChanges()) < 2 {
			t.Fatalf("beforeHistory = %+v, want >= 2 changes with changelog enabled", beforeHistory)
		}
		seqnoV2 := beforeHistory.GetChanges()[0].GetSeqno()
		seqnoV1 := beforeHistory.GetChanges()[1].GetSeqno()

		restoreResp, err := client.RestoreFlowgraphRevision(e.ctx, &s4wave_flowgraph.RestoreFlowgraphRevisionRequest{
			TargetSeqno: seqnoV1,
		})
		if err != nil {
			t.Fatal(err)
		}
		restored := restoreResp.GetSnapshot()
		if restoreResp.GetStale() || restoreResp.GetRestoredFromSeqno() != seqnoV1 {
			t.Fatalf("restoreResp = %+v", restoreResp)
		}
		if restored.GetRevision() <= rev2 {
			t.Fatalf("restored revision = %d, want > %d (new revision)", restored.GetRevision(), rev2)
		}
		if restored.GetState().GetName() != "test" || restored.GetState().GetNodes()["extra"] != nil || restored.GetState().GetNodes()["notify"] == nil {
			t.Fatalf("restored graph = %+v, want rev 1 design without extra", restored.GetState())
		}

		// History must show the restored revision, the v2 design, and the v1 design.
		afterHistory, err := client.ListFlowgraphChanges(e.ctx, &s4wave_flowgraph.ListFlowgraphChangesRequest{})
		if err != nil {
			t.Fatal(err)
		}
		if len(afterHistory.GetChanges()) != len(beforeHistory.GetChanges())+1 {
			t.Fatalf("history len = %d, want %d", len(afterHistory.GetChanges()), len(beforeHistory.GetChanges())+1)
		}
		if afterHistory.GetChanges()[1].GetSeqno() != seqnoV2 || afterHistory.GetChanges()[2].GetSeqno() != seqnoV1 {
			t.Fatalf("history did not preserve both v2 (%d) and v1 (%d): %v", seqnoV2, seqnoV1, afterHistory.GetChanges())
		}

		// Both old runs still open with their pinned revisions intact and zero effects repeated.
		r1, _, err := s4wave_flowgraph.ReadFlowgraphRun(e.ctx, e.tb.WorldState, run1Key)
		if err != nil {
			t.Fatal(err)
		}
		r2, _, err := s4wave_flowgraph.ReadFlowgraphRun(e.ctx, e.tb.WorldState, run2Key)
		if err != nil {
			t.Fatal(err)
		}
		if r1.GetFlowgraphRevision() != rev1 || r2.GetFlowgraphRevision() != rev2 {
			t.Fatalf("old run revisions = r1:%d r2:%d, want %d and %d", r1.GetFlowgraphRevision(), r2.GetFlowgraphRevision(), rev1, rev2)
		}
		runList, err := s4wave_flowgraph.ReadRunList(e.ctx, e.tb.WorldState, graphKey, 10)
		if err != nil {
			t.Fatal(err)
		}
		if runList.GetTotal() != 2 {
			t.Fatalf("run list total = %d, want 2", runList.GetTotal())
		}
		if fx.calls.Load() != 2 {
			t.Fatalf("effect calls after restore = %d, want 2 (no effect repeated)", fx.calls.Load())
		}
	})

	t.Run("changelog disabled reports clearly", func(t *testing.T) {
		// Default testbed keeps no changelog; restore must refuse and say so clearly.
		e := newEnv(t)
		rev := e.createGraph(map[string]*s4wave_flowgraph.FlowgraphNode{
			"entry": e.step(nil, [2]string{"go", "stop"}, true, nil),
		}, nil)
		client := e.newFlowgraphClient()
		_, err := client.RestoreFlowgraphRevision(e.ctx, &s4wave_flowgraph.RestoreFlowgraphRevisionRequest{
			TargetSeqno: 1,
		})
		if err == nil || !strings.Contains(err.Error(), "changelog") || !strings.Contains(err.Error(), "spacewave space settings --changelog on") {
			t.Fatalf("err = %v, want clear changelog-disabled error", err)
		}
		snap, err := s4wave_flowgraph.ReadFlowgraph(e.ctx, e.tb.WorldState, graphKey)
		if err != nil {
			t.Fatal(err)
		}
		if snap.GetRevision() != rev {
			t.Fatalf("revision changed from %d to %d despite changelog disabled", rev, snap.GetRevision())
		}
	})
}

// TestStandingRunSettledUnknownReceiptRequiresApproval verifies that when a
// standing run moves a canceled effectful activation with an UNKNOWN receipt
// into run.Settled, PreviewResume and ResumeRun still treat it as UNKNOWN and
// require explicit approval even if a later edit removes the Step's effect flag.
func TestStandingRunSettledUnknownReceiptRequiresApproval(t *testing.T) {
	// Start a standing run with an effectful blocking source Step.
	e := newEnv(t)
	blocker := newFakeBlocker()
	e.tb.StaticResolver.AddFactory(blocker)
	slow := blocker.step(e, nil, &s4wave_flowgraph.FlowgraphEffect{
		Kinds:   []s4wave_flowgraph.FlowgraphEffectKind{s4wave_flowgraph.FlowgraphEffectKind_FLOWGRAPH_EFFECT_KIND_EXTERNAL},
		Summary: "standing external call",
	})
	e.createGraph(map[string]*s4wave_flowgraph.FlowgraphNode{"slow": slow}, nil)
	e.startWorker()
	standingKey := flowgraph_run.StandingRunKey(graphKey)
	e.exec(func(ctx context.Context, tx world.WorldState) error {
		_, err := flowgraph_run.StandingRun(ctx, tx, e.sender, graphKey, clusterKey, nil)
		return err
	})
	stopCtrl := e.startRunController(standingKey)
	t.Cleanup(stopCtrl)

	// Wait for slow to start in flight, then pause with CANCEL_IN_FLIGHT.
	select {
	case <-blocker.startedCh:
	case <-e.ctx.Done():
		t.Fatal("timed out waiting for standing slow step to start")
	}
	client := e.newFlowgraphClient()
	if _, err := client.PauseFlowgraphRun(e.ctx, &s4wave_flowgraph.PauseFlowgraphRunRequest{
		RunKey: standingKey,
		Mode:   s4wave_flowgraph.FlowgraphPauseMode_FLOWGRAPH_PAUSE_MODE_CANCEL_IN_FLIGHT,
		Reason: "cancel standing step",
	}); err != nil {
		t.Fatal(err)
	}

	// Wait for dropSettled to move the canceled activation out of Activations into Settled.
	e.waitFor("standing run settled canceled activation", func() bool {
		run, _, err := s4wave_flowgraph.ReadFlowgraphRun(e.ctx, e.tb.WorldState, standingKey)
		if err != nil {
			return false
		}
		return len(run.GetActivations()) == 0 &&
			run.GetSettled()["slow"].GetReceipt() == s4wave_flowgraph.FlowgraphReceiptState_FLOWGRAPH_RECEIPT_STATE_UNKNOWN
	})

	// Remove the effect flag in a later edit: Settled's UNKNOWN receipt alone must still guard resume.
	stripped := slow.CloneVT()
	stripped.GetStep().Effect = nil
	e.editGraph(&s4wave_flowgraph.UpdateFlowgraphRequest{
		SetNodes: map[string]*s4wave_flowgraph.FlowgraphNode{"slow": stripped},
	})
	preview, err := client.PreviewFlowgraphRunResume(e.ctx, &s4wave_flowgraph.PreviewFlowgraphRunResumeRequest{
		RunKey: standingKey,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !preview.GetRequiresEffectApproval() || len(preview.GetSteps()) != 1 ||
		preview.GetSteps()[0].GetReceipt() != s4wave_flowgraph.FlowgraphReceiptState_FLOWGRAPH_RECEIPT_STATE_UNKNOWN ||
		!preview.GetSteps()[0].GetNeedsEffectApproval() {
		t.Fatalf("preview = %+v, want UNKNOWN receipt requiring approval from Settled", preview)
	}

	// Resume without approval must fail; approving allows the rerun to proceed.
	err = world.ExecTransaction(e.ctx, e.tb.Engine, true, func(ctx context.Context, tx world.WorldState) error {
		return flowgraph_run.ResumeRun(ctx, tx, standingKey)
	})
	var approvalErr *flowgraph_run.EffectApprovalRequiredError
	if !errors.As(err, &approvalErr) || len(approvalErr.Steps) != 1 || approvalErr.Steps[0].GetNodeId() != "slow" {
		t.Fatalf("err = %v, want EffectApprovalRequiredError for slow", err)
	}
	blocker.release()
	if _, err := client.ResumeFlowgraphRun(e.ctx, &s4wave_flowgraph.ResumeFlowgraphRunRequest{
		RunKey: standingKey,
		EffectDecisions: map[string]s4wave_flowgraph.FlowgraphEffectDecision{
			"slow": s4wave_flowgraph.FlowgraphEffectDecision_FLOWGRAPH_EFFECT_DECISION_APPROVE_RERUN,
		},
	}); err != nil {
		t.Fatal(err)
	}
	e.waitFor("standing slow step completed after approval", func() bool {
		run, _, err := s4wave_flowgraph.ReadFlowgraphRun(e.ctx, e.tb.WorldState, standingKey)
		if err != nil {
			return false
		}
		return run.GetVisits()["slow"].GetCount() == 2 &&
			run.GetSettled()["slow"].GetReceipt() == s4wave_flowgraph.FlowgraphReceiptState_FLOWGRAPH_RECEIPT_STATE_CONFIRMED
	})
}
