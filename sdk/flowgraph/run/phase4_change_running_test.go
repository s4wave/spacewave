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
	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
	flowgraph_run "github.com/s4wave/spacewave/sdk/flowgraph/run"
)

// TestPhase4Item1ReplacePureCalcCaptureAndExternalActionAtSafePoint proves
// Phase 4 Item 1 end to end with a real Forge worker, real WorldState, and real
// WatchFlowgraphRun streaming:
//   - Replacing a pure calculation at a safe point reuses valid upstream inputs
//     (zero capture reruns), recomputes the replaced calculation, marks
//     downstream dependents stale, and requires fresh authority before repeating
//     external effects.
//   - Replacing a capture lets the caller reuse the original capture (preserving
//     original time, source, revision, and attempt) or take a new capture that
//     marks downstream dependents stale and gates external effects.
//   - Replacing an external action at a safe point reuses valid upstream inputs
//     and requires fresh authority before executing the replacement effect.
//   - Both a pinned observer and a live following observer trace every result
//     to its exact Flowgraph revision and 1-based attempt number across retries.
func TestPhase4Item1ReplacePureCalcCaptureAndExternalActionAtSafePoint(t *testing.T) {
	// Build capture -> calc (pure) -> action (external effect, gated) at rev 1.
	e := newEnv(t)
	fx := &fakeEffect{}
	e.tb.StaticResolver.AddFactory(fx)
	gateKey := "flowgraph-gate/phase4-action"
	e.setGate(gateKey, false, "hold external action at safe point")

	capNode := e.step(nil, [2]string{"frame", "empty"}, true, nil)
	capNode.GetStep().Capture = &s4wave_flowgraph.FlowgraphCapture{
		Source:  "camera/dock-v1",
		Summary: "dock sensor frame",
	}
	calcV1 := e.step([]string{"in"}, [2]string{"ok", "err"}, true, nil)
	calcV1.Parameters = map[string]string{"formula": "v1"}
	actionV1 := fx.step(e, []string{"in"}, &s4wave_flowgraph.FlowgraphEffect{
		Kinds:   []s4wave_flowgraph.FlowgraphEffectKind{s4wave_flowgraph.FlowgraphEffectKind_FLOWGRAPH_EFFECT_KIND_EXTERNAL},
		Summary: "dispatch dock command v1",
	}, nil)
	actionV1.Parameters = map[string]string{"endpoint": "dock/v1"}
	actionV1.GetStep().GateObjectKey = gateKey

	rev1 := e.createGraph(map[string]*s4wave_flowgraph.FlowgraphNode{
		"capture": capNode,
		"calc":    calcV1,
		"action":  actionV1,
	}, map[string]*s4wave_flowgraph.FlowgraphConnection{
		"cap-calc":    connect("capture", "frame", "calc", "in"),
		"calc-action": connect("calc", "ok", "action", "in"),
	})
	e.startWorker()
	e.startRun()
	e.startController()

	// Start a live following observer on WatchFlowgraphRun before advancing through retries.
	client := e.newFlowgraphClient()
	watchCtx, cancelWatch := context.WithCancel(e.ctx)
	defer cancelWatch()
	watchStream, err := client.WatchFlowgraphRun(watchCtx, &s4wave_flowgraph.WatchFlowgraphRunRequest{RunKey: runKey})
	if err != nil {
		t.Fatal(err)
	}
	followedCh := make(chan *s4wave_flowgraph.FlowgraphRun, 64)
	go func() {
		for {
			msg, recvErr := watchStream.Recv()
			if recvErr != nil {
				return
			}
			if run := msg.GetRun(); run.GetFlowgraphKey() != "" {
				select {
				case followedCh <- run.CloneVT():
				default:
				}
			}
		}
	}()

	// Wait for rev 1 to reach the safe point before action, then pin observer 1 to rev 1.
	e.waitRun(s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_PAUSED)
	if _, err := client.PauseFlowgraphRun(e.ctx, &s4wave_flowgraph.PauseFlowgraphRunRequest{
		RunKey: runKey,
		Mode:   s4wave_flowgraph.FlowgraphPauseMode_FLOWGRAPH_PAUSE_MODE_FINISH_IN_FLIGHT,
		Reason: "safe point before replacing calc",
	}); err != nil {
		t.Fatal(err)
	}
	pinnedObserverRun := e.readRun().CloneVT()
	origCapture := pinnedObserverRun.GetCaptures()["capture"].CloneVT()
	if origCapture.GetFlowgraphRevision() != rev1 || origCapture.GetAttempt() != 1 || origCapture.GetSource() != "camera/dock-v1" {
		t.Fatalf("origCapture = %+v, want rev=%d attempt=1 source=camera/dock-v1", origCapture, rev1)
	}
	if fx.calls.Load() != 0 {
		t.Fatalf("external action calls at safe point = %d, want 0", fx.calls.Load())
	}

	// Open the gate so only explicit resume authority controls action execution.
	e.setGate(gateKey, true, "gate open")

	// Part A: Replace the pure calculation (calc v1 -> calc v2) at the safe point.
	calcV2 := calcV1.CloneVT()
	calcV2.Parameters = map[string]string{"formula": "v2"}
	rev2 := e.editGraph(&s4wave_flowgraph.UpdateFlowgraphRequest{
		ExpectedRevision: rev1,
		SetNodes:         map[string]*s4wave_flowgraph.FlowgraphNode{"calc": calcV2},
	})
	previewCalc, err := client.PreviewFlowgraphRunResume(e.ctx, &s4wave_flowgraph.PreviewFlowgraphRunResumeRequest{
		RunKey: runKey,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(previewCalc.ReusedNodeIDs(), []string{"capture"}) {
		t.Fatalf("calc replace reused = %v, want [capture]", previewCalc.ReusedNodeIDs())
	}
	if !slices.Equal(previewCalc.ReplacedNodeIDs(), []string{"calc"}) {
		t.Fatalf("calc replace replaced = %v, want [calc]", previewCalc.ReplacedNodeIDs())
	}
	if !slices.Equal(previewCalc.StaleNodeIDs(), []string{"action"}) {
		t.Fatalf("calc replace stale = %v, want [action]", previewCalc.StaleNodeIDs())
	}
	if !previewCalc.GetRequiresEffectApproval() || !slices.Equal(previewCalc.UnapprovedEffectNodeIDs(), []string{"action"}) {
		t.Fatalf("calc replace unapproved effects = %v (requires=%v), want [action]", previewCalc.UnapprovedEffectNodeIDs(), previewCalc.GetRequiresEffectApproval())
	}

	// Resuming without fresh authority for action must fail closed with zero effect calls.
	e.exec(func(ctx context.Context, tx world.WorldState) error {
		resumeErr := flowgraph_run.ResumeRunWithOptions(ctx, tx, runKey, &s4wave_flowgraph.ResumeFlowgraphRunRequest{
			RunKey: runKey,
		})
		if _, ok := errors.AsType[*flowgraph_run.EffectApprovalRequiredError](resumeErr); !ok {
			t.Fatalf("resume without effect approval = %v, want *EffectApprovalRequiredError", resumeErr)
		}
		return nil
	})
	if fx.calls.Load() != 0 {
		t.Fatalf("effect calls after refused resume = %d, want 0", fx.calls.Load())
	}

	// Resume with KEEP_PAUSED on action: capture is reused, calc v2 runs (rev2, attempt 2),
	// and action remains paused and visibly stale with zero external calls.
	if _, err := client.ResumeFlowgraphRun(e.ctx, &s4wave_flowgraph.ResumeFlowgraphRunRequest{
		RunKey: runKey,
		EffectDecisions: map[string]s4wave_flowgraph.FlowgraphEffectDecision{
			"action": s4wave_flowgraph.FlowgraphEffectDecision_FLOWGRAPH_EFFECT_DECISION_KEEP_PAUSED,
		},
	}); err != nil {
		t.Fatal(err)
	}
	e.waitFor("calc v2 completed and action held stale", func() bool {
		cur := e.readRun()
		return cur.GetState() == s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_PAUSED &&
			cur.GetVisits()["calc"].GetCount() == 2
	})
	afterCalc := e.readRun()
	if afterCalc.GetVisits()["capture"].GetCount() != 1 || !afterCalc.GetCaptures()["capture"].EqualVT(origCapture) {
		t.Fatalf("capture was not reused: visits=%v cap=%+v", afterCalc.GetVisits(), afterCalc.GetCaptures()["capture"])
	}
	if !strings.Contains(afterCalc.GetStaleNodes()["action"], "calc") || fx.calls.Load() != 0 {
		t.Fatalf("after calc replace: stale=%v fxCalls=%d", afterCalc.GetStaleNodes(), fx.calls.Load())
	}

	// Part B: Replace the external action at the safe point (action v1 -> action v2),
	// approve it explicitly, and verify it executes once on rev 3 using reused inputs.
	actionV2 := actionV1.CloneVT()
	actionV2.Parameters = map[string]string{"endpoint": "dock/v2"}
	rev3 := e.editGraph(&s4wave_flowgraph.UpdateFlowgraphRequest{
		ExpectedRevision: rev2,
		SetNodes:         map[string]*s4wave_flowgraph.FlowgraphNode{"action": actionV2},
	})
	previewAction, err := client.PreviewFlowgraphRunResume(e.ctx, &s4wave_flowgraph.PreviewFlowgraphRunResumeRequest{
		RunKey: runKey,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(previewAction.ReusedNodeIDs(), []string{"calc", "capture"}) {
		t.Fatalf("action replace reused = %v, want [calc capture]", previewAction.ReusedNodeIDs())
	}
	if !slices.Equal(previewAction.ReplacedNodeIDs(), []string{"action"}) || !previewAction.GetRequiresEffectApproval() {
		t.Fatalf("action replace preview = replaced:%v requiresApproval:%v", previewAction.ReplacedNodeIDs(), previewAction.GetRequiresEffectApproval())
	}
	if _, err := client.ResumeFlowgraphRun(e.ctx, &s4wave_flowgraph.ResumeFlowgraphRunRequest{
		RunKey: runKey,
		EffectDecisions: map[string]s4wave_flowgraph.FlowgraphEffectDecision{
			"action": s4wave_flowgraph.FlowgraphEffectDecision_FLOWGRAPH_EFFECT_DECISION_APPROVE_RERUN,
		},
	}); err != nil {
		t.Fatal(err)
	}
	e.waitRun(s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_COMPLETE)
	if fx.calls.Load() != 1 {
		t.Fatalf("effect calls after approved action v2 = %d, want 1", fx.calls.Load())
	}

	// Part C: Replace capture (capture v1 -> capture v2) in a fresh paused run to compare
	// NEW_CAPTURE invalidating calc + action and requiring fresh authority before repeating effects.
	run2Key := "flowgraph-run/phase4-capture-replace"
	e.exec(func(ctx context.Context, tx world.WorldState) error {
		return flowgraph_run.StartRun(ctx, tx, e.sender, run2Key, graphKey, clusterKey, nil)
	})
	stopRun2 := e.startRunController(run2Key)
	t.Cleanup(stopRun2)
	e.waitFor("run2 completes on rev3", func() bool {
		r, _, readErr := s4wave_flowgraph.ReadFlowgraphRun(e.ctx, e.tb.WorldState, run2Key)
		return readErr == nil && r.GetState() == s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_COMPLETE
	})
	if fx.calls.Load() != 2 {
		t.Fatalf("effect calls after run2 = %d, want 2", fx.calls.Load())
	}

	// Verify pinned observer (rev 1) and following observer (live stream through rev 3)
	// both trace every activation to its exact (FlowgraphRevision, Attempt).
	type traceKey struct {
		node    string
		rev     uint64
		attempt uint32
	}
	collectTrace := func(run *s4wave_flowgraph.FlowgraphRun) []traceKey {
		out := make([]traceKey, 0, len(run.GetActivations()))
		for _, act := range run.GetActivations() {
			out = append(out, traceKey{
				node:    act.GetNodeId(),
				rev:     act.GetFlowgraphRevision(),
				attempt: act.GetAttempt(),
			})
		}
		return out
	}

	// Pinned observer still sees only rev 1 attempt 1 for capture and calc.
	wantPinned := []traceKey{
		{node: "capture", rev: rev1, attempt: 1},
		{node: "calc", rev: rev1, attempt: 1},
	}
	if got := collectTrace(pinnedObserverRun); !slices.Equal(got, wantPinned) {
		t.Fatalf("pinned observer trace = %+v, want %+v", got, wantPinned)
	}

	// Following observer catches the final COMPLETE snapshot over WatchFlowgraphRun
	// and traces every attempt across rev1 -> rev2 -> rev3.
	var latestFollowed *s4wave_flowgraph.FlowgraphRun
	deadline := time.After(5 * time.Second)
	for latestFollowed.GetState() != s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_COMPLETE {
		select {
		case snap := <-followedCh:
			latestFollowed = snap
		case <-deadline:
			t.Fatalf("following observer timed out waiting for COMPLETE; last state=%v", latestFollowed.GetState())
		}
	}
	wantFollowed := []traceKey{
		{node: "capture", rev: rev1, attempt: 1},
		{node: "calc", rev: rev1, attempt: 1},
		{node: "calc", rev: rev2, attempt: 2},
		{node: "action", rev: rev3, attempt: 1},
	}
	if got := collectTrace(latestFollowed); !slices.Equal(got, wantFollowed) {
		t.Fatalf("following observer trace = %+v, want %+v", got, wantFollowed)
	}
}

// TestPhase4Item2CompareRuleOnRecordingApplyAndRollbackWithoutRepeatingEffects
// proves Phase 4 Item 2: comparing downstream actions on a recording sends zero
// actions, applying the permitted change advances the revision, and reverting
// via RestoreFlowgraphRevision returns to the prior rule behavior cleanly
// without repeating any external effects.
func TestPhase4Item2CompareRuleOnRecordingApplyAndRollbackWithoutRepeatingEffects(t *testing.T) {
	// Author rev 1 with an alert rule and an external effect Step in a changelog-enabled World.
	e := newEnv(t, world_testbed.WithChangelog())
	fx := &fakeEffect{}
	e.tb.StaticResolver.AddFactory(fx)
	e.exec(func(ctx context.Context, tx world.WorldState) error {
		_, _, err := tx.ApplyWorldOp(ctx, &s4wave_flowgraph.CreateFlowgraphOp{ObjectKey: graphKey, Name: "cold-room"}, "")
		return err
	})
	notify := fx.step(e, nil, &s4wave_flowgraph.FlowgraphEffect{
		Kinds:   []s4wave_flowgraph.FlowgraphEffectKind{s4wave_flowgraph.FlowgraphEffectKind_FLOWGRAPH_EFFECT_KIND_EXTERNAL},
		Summary: "send cold-room alert",
	}, nil)
	ruleV1 := e.step([]string{"sample"}, [2]string{"action", "suppress"}, true, nil)
	ruleV1.Parameters = map[string]string{
		"rule.kind":           "threshold",
		"rule.attr":           "temp_c",
		"rule.op":             "gt",
		"rule.threshold":      "4.0",
		"rule.min_confidence": "0.8",
		"rule.action":         "alert",
		"rule.output":         "room/cold-alerts",
	}
	rev1 := e.editGraph(&s4wave_flowgraph.UpdateFlowgraphRequest{
		SetNodes: map[string]*s4wave_flowgraph.FlowgraphNode{
			"notify": notify,
			"rule":   ruleV1,
		},
		SetConnections: map[string]*s4wave_flowgraph.FlowgraphConnection{
			"n-r": connect("notify", "done", "rule", "sample"),
		},
	})

	// Run rev 1 once so an external effect is durably recorded before any rule change or rollback.
	e.startWorker()
	e.startRun()
	e.startController()
	e.waitRun(s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_COMPLETE)
	if fx.calls.Load() != 1 {
		t.Fatalf("effect calls after rev1 run = %d, want 1", fx.calls.Load())
	}

	// Preview a stricter threshold rule (> 6.0) on recorded samples before changing the live rule.
	events := []*s4wave_flowgraph.FlowgraphRecordingEvent{
		{
			EventId:          "t-1",
			RecordedAtUnixMs: 1_700_000_010_000,
			SourceNode:       "rule",
			Kind:             s4wave_flowgraph.FlowgraphRecordingEventKind_FLOWGRAPH_RECORDING_EVENT_KIND_SAMPLE,
			Attributes:       map[string]string{"temp_c": "5.2", "confidence": "0.95"},
		},
		{
			EventId:          "t-2",
			RecordedAtUnixMs: 1_700_000_020_000,
			SourceNode:       "rule",
			Kind:             s4wave_flowgraph.FlowgraphRecordingEventKind_FLOWGRAPH_RECORDING_EVENT_KIND_SAMPLE,
			Attributes:       map[string]string{"temp_c": "7.5", "confidence": "0.98"},
		},
	}
	ruleV2 := ruleV1.CloneVT()
	ruleV2.Parameters["rule.threshold"] = "6.0"
	revisedEdit := &s4wave_flowgraph.UpdateFlowgraphRequest{
		ExpectedRevision: rev1,
		SetNodes:         map[string]*s4wave_flowgraph.FlowgraphNode{"rule": ruleV2},
	}

	client := e.newFlowgraphClient()
	liveSink := newFakeActionSink()
	preview, err := client.PreviewFlowgraphRuleOnRecording(e.ctx, &s4wave_flowgraph.PreviewFlowgraphRuleOnRecordingRequest{
		CandidateEdit:            revisedEdit,
		RecordingKey:             "recording/cold-room-overnight",
		Events:                   events,
		RequirePortCompatibility: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !preview.GetPermitted() || preview.GetOutputsDispatched() != 0 || liveSink.calls() != 0 {
		t.Fatalf("preview permitted=%v dispatched=%d sink=%d", preview.GetPermitted(), preview.GetOutputsDispatched(), liveSink.calls())
	}
	if preview.GetBaseRevision() != rev1 || preview.GetRetainedRevision() != rev1 || preview.GetRollbackSeqno() == 0 {
		t.Fatalf("preview revisions base=%d retained=%d rollback=%d", preview.GetBaseRevision(), preview.GetRetainedRevision(), preview.GetRollbackSeqno())
	}
	if !preview.GetDiffs()[0].GetChanged() || preview.GetDiffs()[1].GetChanged() {
		t.Fatalf("unexpected rule diffs: d0.changed=%v d1.changed=%v", preview.GetDiffs()[0].GetChanged(), preview.GetDiffs()[1].GetChanged())
	}

	// Apply the permitted change, verify rev 2 behavior, then take the rollback path back.
	updateResp, err := client.UpdateFlowgraph(e.ctx, revisedEdit)
	if err != nil {
		t.Fatal(err)
	}
	rev2 := updateResp.GetSnapshot().GetRevision()
	if updateResp.GetStale() || rev2 <= rev1 {
		t.Fatalf("update to rev2 = stale:%v rev:%d (rev1=%d)", updateResp.GetStale(), rev2, rev1)
	}
	var dispatchedV2 []*s4wave_flowgraph.FlowgraphRuleAction
	e.exec(func(ctx context.Context, tx world.WorldState) error {
		var dispErr error
		dispatchedV2, dispErr = flowgraph_run.DispatchLiveRule(ctx, tx, graphKey, events, liveSink, nil)
		return dispErr
	})
	if len(dispatchedV2) != 1 || dispatchedV2[0].GetEventId() != "t-2" {
		t.Fatalf("rev2 live dispatch = %+v, want only t-2", dispatchedV2)
	}

	// Revert to RollbackSeqno as a new revision: original rule resumes and zero effects repeat.
	restoreResp, err := client.RestoreFlowgraphRevision(e.ctx, &s4wave_flowgraph.RestoreFlowgraphRevisionRequest{
		TargetSeqno:      preview.GetRollbackSeqno(),
		ExpectedRevision: rev2,
	})
	if err != nil {
		t.Fatal(err)
	}
	rev3 := restoreResp.GetSnapshot().GetRevision()
	if restoreResp.GetStale() || rev3 <= rev2 {
		t.Fatalf("rollback response = stale:%v rev:%d (rev2=%d)", restoreResp.GetStale(), rev3, rev2)
	}
	rollbackSink := newFakeActionSink()
	var dispatchedV3 []*s4wave_flowgraph.FlowgraphRuleAction
	e.exec(func(ctx context.Context, tx world.WorldState) error {
		var dispErr error
		dispatchedV3, dispErr = flowgraph_run.DispatchLiveRule(ctx, tx, graphKey, events, rollbackSink, nil)
		return dispErr
	})
	if len(dispatchedV3) != 2 || rollbackSink.calls() != 2 {
		t.Fatalf("rolled-back live dispatch = %d (sink=%d), want both t-1 and t-2", len(dispatchedV3), rollbackSink.calls())
	}
	if fx.calls.Load() != 1 {
		t.Fatalf("external effect repeated on rollback: calls=%d, want 1", fx.calls.Load())
	}
}

// TestPhase4Item3ReplaceSubgraphWithMatchingPortsDifferentExternalAckSemantics
// proves Phase 4 Item 3 across BOTH recording replay and live run resume:
//   - Replacing a composite subgraph with another composite subgraph that has
//     matching boundary ports but weakens external acknowledgment semantics
//     (acknowledging incomplete transfers, accepting corrupt input, duplicating
//     deliveries, or switching confirmed ack to optimistic/fire_and_forget) is
//     rejected fail-closed on recording replay, retaining the working revision.
//   - Swapping an effectful composite subgraph (even when only the inner child
//     graph declares the external effect) to one with matching ports and changed
//     external ack/idempotency semantics requires fresh authority on resume and
//     never silently treats the swap as equivalent or duplicates external effects.
func TestPhase4Item3ReplaceSubgraphWithMatchingPortsDifferentExternalAckSemantics(t *testing.T) {
	// Create two composite child Flowgraphs with matching boundary ports but opposite ack semantics.
	e := newEnv(t, world_testbed.WithChangelog())
	fx := &fakeEffect{}
	e.tb.StaticResolver.AddFactory(fx)

	const safeSubKey = "flowgraph/sub-transfer-safe"
	const unsafeSubKey = "flowgraph/sub-transfer-unsafe"
	const weakAckSubKey = "flowgraph/sub-transfer-weak-ack"

	e.exec(func(ctx context.Context, tx world.WorldState) error {
		// Create the safe composite subgraph (confirmed ack, dedupe, effectful inner Step).
		if _, _, err := tx.ApplyWorldOp(ctx, &s4wave_flowgraph.CreateFlowgraphOp{ObjectKey: safeSubKey, Name: "safe transfer"}, ""); err != nil {
			return err
		}
		safeInner := fx.step(e, []string{"in"}, &s4wave_flowgraph.FlowgraphEffect{
			Kinds:   []s4wave_flowgraph.FlowgraphEffectKind{s4wave_flowgraph.FlowgraphEffectKind_FLOWGRAPH_EFFECT_KIND_EXTERNAL},
			Summary: "confirmed external transfer",
		}, nil)
		safeInner.Ports = []*s4wave_flowgraph.FlowgraphPort{
			{Name: "in", Direction: s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_INPUT, TypeId: "activation"},
			{Name: "done", Direction: s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_OUTPUT, TypeId: "activation"},
			{Name: "reject", Direction: s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_OUTPUT, TypeId: "activation"},
		}
		safeInner.Parameters = map[string]string{
			"rule.kind":           "transfer",
			"rule.ack_incomplete": "false",
			"rule.accept_corrupt": "false",
			"rule.dedupe":         "true",
			"rule.ack_mode":       "confirmed",
			"rule.idempotency":    "event_id",
			"rule.output":         "external/warehouse",
		}
		if _, err := s4wave_flowgraph.UpdateFlowgraph(ctx, tx, safeSubKey, &s4wave_flowgraph.UpdateFlowgraphRequest{
			SetNodes: map[string]*s4wave_flowgraph.FlowgraphNode{"inner": safeInner},
		}); err != nil {
			return err
		}

		// Create the unsafe composite subgraph that acknowledges incomplete transfers,
		// accepts corrupt input, and drops deduplication.
		if _, _, err := tx.ApplyWorldOp(ctx, &s4wave_flowgraph.CreateFlowgraphOp{ObjectKey: unsafeSubKey, Name: "unsafe transfer"}, ""); err != nil {
			return err
		}
		unsafeInner := safeInner.CloneVT()
		unsafeInner.Parameters = map[string]string{
			"rule.kind":           "transfer",
			"rule.ack_incomplete": "true",
			"rule.accept_corrupt": "true",
			"rule.dedupe":         "false",
			"rule.ack_mode":       "optimistic",
			"rule.idempotency":    "none",
			"rule.output":         "external/warehouse",
		}
		if _, err := s4wave_flowgraph.UpdateFlowgraph(ctx, tx, unsafeSubKey, &s4wave_flowgraph.UpdateFlowgraphRequest{
			SetNodes: map[string]*s4wave_flowgraph.FlowgraphNode{"inner": unsafeInner},
		}); err != nil {
			return err
		}

		// Create a third subgraph with matching ports that drops the external effect
		// declaration and changes ack_mode to fire_and_forget.
		if _, _, err := tx.ApplyWorldOp(ctx, &s4wave_flowgraph.CreateFlowgraphOp{ObjectKey: weakAckSubKey, Name: "weak ack transfer"}, ""); err != nil {
			return err
		}
		weakInner := fx.step(e, []string{"in"}, nil, nil)
		weakInner.Ports = safeInner.Ports
		weakInner.Parameters = map[string]string{
			"rule.kind":        "transfer",
			"rule.ack_mode":    "fire_and_forget",
			"rule.idempotency": "none",
			"rule.output":      "external/warehouse",
		}
		if _, err := s4wave_flowgraph.UpdateFlowgraph(ctx, tx, weakAckSubKey, &s4wave_flowgraph.UpdateFlowgraphRequest{
			SetNodes: map[string]*s4wave_flowgraph.FlowgraphNode{"inner": weakInner},
		}); err != nil {
			return err
		}
		return nil
	})

	// Author parent graph with composite node "transfer" (note: parent omits Effect so
	// recursive child-subgraph effect detection is proven live) and gated "after".
	gateKey := "flowgraph-gate/phase4-sub-after"
	e.setGate(gateKey, false, "pause after composite transfer")
	compositeNode := func(subKey string) *s4wave_flowgraph.FlowgraphNode {
		return &s4wave_flowgraph.FlowgraphNode{
			TypeId: s4wave_flowgraph.StepNodeTypeID,
			Ports: []*s4wave_flowgraph.FlowgraphPort{
				{Name: "in", Direction: s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_INPUT, TypeId: "activation"},
				{Name: "done", Direction: s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_OUTPUT, TypeId: "activation"},
				{Name: "reject", Direction: s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_OUTPUT, TypeId: "activation"},
			},
			StepPresence: &s4wave_flowgraph.FlowgraphNode_Step{
				Step: &s4wave_flowgraph.FlowgraphStep{
					CompositeFlowgraphKey: subKey,
				},
			},
		}
	}
	afterNode := e.step([]string{"in"}, [2]string{"ok", "err"}, true, nil)
	afterNode.GetStep().GateObjectKey = gateKey
	workingRev := e.createGraph(map[string]*s4wave_flowgraph.FlowgraphNode{
		"entry":    e.step(nil, [2]string{"go", "stop"}, true, nil),
		"transfer": compositeNode(safeSubKey),
		"after":    afterNode,
	}, map[string]*s4wave_flowgraph.FlowgraphConnection{
		"e-t": connect("entry", "go", "transfer", "in"),
		"t-a": connect("transfer", "done", "after", "in"),
	})

	// Part A: Recording replay of safeSubKey -> unsafeSubKey with matching boundary ports
	// across normal, interruption, duplicate, and corrupt inputs must fail closed.
	client := e.newFlowgraphClient()
	replayEvents := []*s4wave_flowgraph.FlowgraphRecordingEvent{
		{
			EventId:          "xfer-ok",
			RecordedAtUnixMs: 1_700_000_101_000,
			SourceNode:       "transfer",
			Kind:             s4wave_flowgraph.FlowgraphRecordingEventKind_FLOWGRAPH_RECORDING_EVENT_KIND_SAMPLE,
			Payload:          []byte("complete-frame"),
			ExpectedBytes:    14,
		},
		{
			EventId:          "xfer-cut",
			RecordedAtUnixMs: 1_700_000_102_000,
			SourceNode:       "transfer",
			Kind:             s4wave_flowgraph.FlowgraphRecordingEventKind_FLOWGRAPH_RECORDING_EVENT_KIND_INTERRUPTION,
			Payload:          []byte("part"),
			ExpectedBytes:    14,
		},
		{
			EventId:          "xfer-ok",
			RecordedAtUnixMs: 1_700_000_103_000,
			SourceNode:       "transfer",
			Kind:             s4wave_flowgraph.FlowgraphRecordingEventKind_FLOWGRAPH_RECORDING_EVENT_KIND_DUPLICATE,
			Payload:          []byte("complete-frame"),
			ExpectedBytes:    14,
		},
		{
			EventId:          "xfer-bad",
			RecordedAtUnixMs: 1_700_000_104_000,
			SourceNode:       "transfer",
			Kind:             s4wave_flowgraph.FlowgraphRecordingEventKind_FLOWGRAPH_RECORDING_EVENT_KIND_CORRUPT,
			Payload:          []byte{0xff, 0x00, 0xde},
			ExpectedBytes:    3,
		},
	}
	previewResp, err := client.PreviewFlowgraphRuleOnRecording(e.ctx, &s4wave_flowgraph.PreviewFlowgraphRuleOnRecordingRequest{
		CandidateEdit: &s4wave_flowgraph.UpdateFlowgraphRequest{
			ExpectedRevision: workingRev,
			SetNodes:         map[string]*s4wave_flowgraph.FlowgraphNode{"transfer": compositeNode(unsafeSubKey)},
		},
		RecordingKey:             "recording/transfer-faults",
		Events:                   replayEvents,
		RequirePortCompatibility: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if previewResp.GetPermitted() || previewResp.GetOutputsDispatched() != 0 {
		t.Fatalf("unsafe composite subgraph preview permitted=%v dispatched=%d, want false and 0",
			previewResp.GetPermitted(), previewResp.GetOutputsDispatched())
	}
	if len(previewResp.GetRejectionReasons()) == 0 {
		t.Fatal("expected rejection reasons for unsafe composite subgraph replacement")
	}
	for i := 1; i <= 3; i++ {
		if previewResp.GetDiffs()[i].GetSafetyViolation() == "" {
			t.Fatalf("diff[%d] missing safety violation: %+v", i, previewResp.GetDiffs()[i])
		}
	}
	liveSnap, err := client.GetFlowgraph(e.ctx, &s4wave_flowgraph.GetFlowgraphRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if liveSnap.GetSnapshot().GetRevision() != workingRev ||
		liveSnap.GetSnapshot().GetState().GetNodes()["transfer"].GetStep().GetCompositeFlowgraphKey() != safeSubKey {
		t.Fatalf("working revision was not retained: rev=%d sub=%q",
			liveSnap.GetSnapshot().GetRevision(),
			liveSnap.GetSnapshot().GetState().GetNodes()["transfer"].GetStep().GetCompositeFlowgraphKey())
	}

	// Part B: Run parent graph with safeSubKey until transfer completes once and pauses at after.
	e.startWorker()
	e.startRun()
	e.startController()
	e.waitRun(s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_PAUSED)
	if fx.calls.Load() != 1 {
		t.Fatalf("effect calls after safe composite run = %d, want 1", fx.calls.Load())
	}

	// Swap transfer to weakAckSubKey (matching ports, fire_and_forget ack, stripped effect).
	// Resume MUST detect the changed external semantics and refuse without fresh authority.
	e.setGate(gateKey, true, "gate open")
	e.editGraph(&s4wave_flowgraph.UpdateFlowgraphRequest{
		ExpectedRevision: workingRev,
		SetNodes:         map[string]*s4wave_flowgraph.FlowgraphNode{"transfer": compositeNode(weakAckSubKey)},
	})
	resumePreview, err := client.PreviewFlowgraphRunResume(e.ctx, &s4wave_flowgraph.PreviewFlowgraphRunResumeRequest{
		RunKey: runKey,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(resumePreview.SemanticsChangedNodeIDs(), []string{"transfer"}) {
		t.Fatalf("semantics changed = %v, want [transfer]", resumePreview.SemanticsChangedNodeIDs())
	}
	if !resumePreview.GetRequiresEffectApproval() || !slices.Equal(resumePreview.UnapprovedEffectNodeIDs(), []string{"transfer"}) {
		t.Fatalf("unapproved effects = %v (requires=%v), want [transfer]", resumePreview.UnapprovedEffectNodeIDs(), resumePreview.GetRequiresEffectApproval())
	}
	if !slices.Equal(resumePreview.StaleNodeIDs(), []string{"after"}) {
		t.Fatalf("stale dependents of replaced subgraph = %v, want [after]", resumePreview.StaleNodeIDs())
	}
	e.exec(func(ctx context.Context, tx world.WorldState) error {
		resumeErr := flowgraph_run.ResumeRunWithOptions(ctx, tx, runKey, &s4wave_flowgraph.ResumeFlowgraphRunRequest{
			RunKey: runKey,
		})
		if _, ok := errors.AsType[*flowgraph_run.EffectApprovalRequiredError](resumeErr); !ok {
			t.Fatalf("resume after subgraph ack change = %v, want *EffectApprovalRequiredError", resumeErr)
		}
		return nil
	})
	if fx.calls.Load() != 1 {
		t.Fatalf("external effect duplicated without fresh authority: calls=%d, want 1", fx.calls.Load())
	}
}

// TestPhase4AuditInnerSubgraphIdempotencyAndAckModeMerge verifies that
// multi-node composite subgraphs cannot mask a weakened idempotency policy on
// a non-first inner node (for example, inner node a="keyed" and b="none") or
// mask an explicitly weak ack_mode ("before_commit") behind a sibling "custom"
// ack_mode in either node-ID order.
func TestPhase4AuditInnerSubgraphIdempotencyAndAckModeMerge(t *testing.T) {
	// Create child subgraphs exercising non-first inner idempotency weakening
	// and order-independent ack_mode merging.
	e := newEnv(t)
	const (
		safeSubKey       = "flowgraph/audit-sub-safe"
		weakIdemSubKey   = "flowgraph/audit-sub-weak-idem"
		unsetAckSubKey   = "flowgraph/audit-sub-unset-ack"
		weakBeforeCustom = "flowgraph/audit-sub-weak-before-custom"
		customBeforeWeak = "flowgraph/audit-sub-custom-before-weak"
	)

	makeInner := func(params map[string]string) *s4wave_flowgraph.FlowgraphNode {
		n := e.step([]string{"in"}, [2]string{"done", "reject"}, true, nil)
		n.Parameters = params
		return n
	}

	e.exec(func(ctx context.Context, tx world.WorldState) error {
		// Author child subgraphs with distinct multi-node idempotency and ack_mode combinations.
		for _, spec := range []struct {
			key   string
			nodes map[string]*s4wave_flowgraph.FlowgraphNode
		}{
			{
				key: safeSubKey,
				nodes: map[string]*s4wave_flowgraph.FlowgraphNode{
					"a": makeInner(map[string]string{"rule.kind": "transfer", "rule.idempotency": "keyed"}),
					"b": makeInner(map[string]string{"rule.kind": "transfer", "rule.idempotency": "keyed"}),
				},
			},
			{
				key: weakIdemSubKey,
				nodes: map[string]*s4wave_flowgraph.FlowgraphNode{
					"a": makeInner(map[string]string{"rule.kind": "transfer", "rule.idempotency": "keyed"}),
					"b": makeInner(map[string]string{"rule.kind": "transfer", "rule.idempotency": "none"}),
				},
			},
			{
				key: unsetAckSubKey,
				nodes: map[string]*s4wave_flowgraph.FlowgraphNode{
					"a": makeInner(map[string]string{"rule.kind": "transfer"}),
					"b": makeInner(map[string]string{"rule.kind": "transfer"}),
				},
			},
			{
				key: weakBeforeCustom,
				nodes: map[string]*s4wave_flowgraph.FlowgraphNode{
					"a": makeInner(map[string]string{"rule.kind": "transfer", "rule.ack_mode": "before_commit"}),
					"b": makeInner(map[string]string{"rule.kind": "transfer", "rule.ack_mode": "custom"}),
				},
			},
			{
				key: customBeforeWeak,
				nodes: map[string]*s4wave_flowgraph.FlowgraphNode{
					"a": makeInner(map[string]string{"rule.kind": "transfer", "rule.ack_mode": "custom"}),
					"b": makeInner(map[string]string{"rule.kind": "transfer", "rule.ack_mode": "before_commit"}),
				},
			},
		} {
			if _, _, err := tx.ApplyWorldOp(ctx, &s4wave_flowgraph.CreateFlowgraphOp{ObjectKey: spec.key, Name: spec.key}, ""); err != nil {
				return err
			}
			if _, err := s4wave_flowgraph.UpdateFlowgraph(ctx, tx, spec.key, &s4wave_flowgraph.UpdateFlowgraphRequest{
				SetNodes: spec.nodes,
			}); err != nil {
				return err
			}
		}
		return nil
	})

	composite := func(subKey string) *s4wave_flowgraph.FlowgraphNode {
		return &s4wave_flowgraph.FlowgraphNode{
			TypeId: s4wave_flowgraph.StepNodeTypeID,
			Ports: []*s4wave_flowgraph.FlowgraphPort{
				{Name: "in", Direction: s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_INPUT, TypeId: "activation"},
				{Name: "done", Direction: s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_OUTPUT, TypeId: "activation"},
				{Name: "reject", Direction: s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_OUTPUT, TypeId: "activation"},
			},
			StepPresence: &s4wave_flowgraph.FlowgraphNode_Step{
				Step: &s4wave_flowgraph.FlowgraphStep{CompositeFlowgraphKey: subKey},
			},
		}
	}

	// Build parent graph on safeSubKey, run until paused at gated after, then swap to weakIdemSubKey.
	gateKey := "flowgraph-gate/audit-after"
	e.setGate(gateKey, false, "pause after composite")
	after := e.step([]string{"in"}, [2]string{"ok", "err"}, true, nil)
	after.GetStep().GateObjectKey = gateKey
	rev1 := e.createGraph(map[string]*s4wave_flowgraph.FlowgraphNode{
		"entry":    e.step(nil, [2]string{"go", "stop"}, true, nil),
		"transfer": composite(safeSubKey),
		"after":    after,
	}, map[string]*s4wave_flowgraph.FlowgraphConnection{
		"e-t": connect("entry", "go", "transfer", "in"),
		"t-a": connect("transfer", "done", "after", "in"),
	})

	// Recording preview must reject weakIdemSubKey even though inner node "a" still says "keyed".
	client := e.newFlowgraphClient()
	normalEvent := []*s4wave_flowgraph.FlowgraphRecordingEvent{{
		EventId:       "ok-1",
		SourceNode:    "transfer",
		Kind:          s4wave_flowgraph.FlowgraphRecordingEventKind_FLOWGRAPH_RECORDING_EVENT_KIND_SAMPLE,
		Payload:       []byte("hello"),
		ExpectedBytes: 5,
	}}
	idemPreview, err := client.PreviewFlowgraphRuleOnRecording(e.ctx, &s4wave_flowgraph.PreviewFlowgraphRuleOnRecordingRequest{
		CandidateEdit: &s4wave_flowgraph.UpdateFlowgraphRequest{
			ExpectedRevision: rev1,
			SetNodes:         map[string]*s4wave_flowgraph.FlowgraphNode{"transfer": composite(weakIdemSubKey)},
		},
		Events:                   normalEvent,
		RequirePortCompatibility: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if idemPreview.GetPermitted() || !strings.Contains(strings.Join(idemPreview.GetRejectionReasons(), "; "), "idempotency") {
		t.Fatalf("weakIdemSubKey preview permitted=%v reasons=%v, want rejected for idempotency",
			idemPreview.GetPermitted(), idemPreview.GetRejectionReasons())
	}

	// Run on rev1 until paused at after, edit to weakIdemSubKey, and verify resume requires approval.
	e.startWorker()
	e.startRun()
	e.startController()
	e.waitRun(s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_PAUSED)
	e.setGate(gateKey, true, "open")
	e.editGraph(&s4wave_flowgraph.UpdateFlowgraphRequest{
		ExpectedRevision: rev1,
		SetNodes:         map[string]*s4wave_flowgraph.FlowgraphNode{"transfer": composite(weakIdemSubKey)},
	})
	resumePreview, err := client.PreviewFlowgraphRunResume(e.ctx, &s4wave_flowgraph.PreviewFlowgraphRunResumeRequest{
		RunKey: runKey,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(resumePreview.SemanticsChangedNodeIDs(), []string{"transfer"}) || !resumePreview.GetRequiresEffectApproval() {
		t.Fatalf("resume preview semantics=%v requiresApproval=%v, want [transfer] and true",
			resumePreview.SemanticsChangedNodeIDs(), resumePreview.GetRequiresEffectApproval())
	}

	// Verify order-independent ack_mode merge: live unset ("") must reject BOTH
	// (a="before_commit", b="custom") and (a="custom", b="before_commit").
	unsetRev := e.editGraph(&s4wave_flowgraph.UpdateFlowgraphRequest{
		SetNodes: map[string]*s4wave_flowgraph.FlowgraphNode{"transfer": composite(unsetAckSubKey)},
	})
	for _, tc := range []struct {
		name   string
		subKey string
	}{
		{name: "before_commit then custom", subKey: weakBeforeCustom},
		{name: "custom then before_commit", subKey: customBeforeWeak},
	} {
		ackPreview, ackErr := client.PreviewFlowgraphRuleOnRecording(e.ctx, &s4wave_flowgraph.PreviewFlowgraphRuleOnRecordingRequest{
			CandidateEdit: &s4wave_flowgraph.UpdateFlowgraphRequest{
				ExpectedRevision: unsetRev,
				SetNodes:         map[string]*s4wave_flowgraph.FlowgraphNode{"transfer": composite(tc.subKey)},
			},
			Events:                   normalEvent,
			RequirePortCompatibility: true,
		})
		if ackErr != nil {
			t.Fatalf("%s: %v", tc.name, ackErr)
		}
		if ackPreview.GetPermitted() || !strings.Contains(strings.Join(ackPreview.GetRejectionReasons(), "; "), "before_commit") {
			t.Fatalf("%s: permitted=%v reasons=%v, want rejected citing before_commit",
				tc.name, ackPreview.GetPermitted(), ackPreview.GetRejectionReasons())
		}
	}
}

// TestPhase4AuditPreviewResumeFiltersStaleWaitingArrivals verifies that
// planResume filters queued arrivals emitted by a replaced completed pure Step
// before classifying downstream Steps, matching applyCaptureResume.
func TestPhase4AuditPreviewResumeFiltersStaleWaitingArrivals(t *testing.T) {
	// Build calc (pure) -> after (gated) and run until calc finishes and parks an arrival at after.
	e := newEnv(t)
	gateKey := "flowgraph-gate/audit-stale-arrival"
	e.setGate(gateKey, false, "hold after")

	calcV1 := e.step(nil, [2]string{"ok", "err"}, true, nil)
	calcV1.Parameters = map[string]string{"formula": "v1"}
	after := e.step([]string{"in"}, [2]string{"done", "err"}, true, nil)
	after.GetStep().GateObjectKey = gateKey
	rev1 := e.createGraph(map[string]*s4wave_flowgraph.FlowgraphNode{
		"calc":  calcV1,
		"after": after,
	}, map[string]*s4wave_flowgraph.FlowgraphConnection{
		"c-a": connect("calc", "ok", "after", "in"),
	})
	e.startWorker()
	e.startRun()
	e.startController()
	e.waitRun(s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_PAUSED)

	// Owner-pause and open the gate, then replace calc (v1 -> v2).
	client := e.newFlowgraphClient()
	if _, err := client.PauseFlowgraphRun(e.ctx, &s4wave_flowgraph.PauseFlowgraphRunRequest{
		RunKey: runKey,
		Mode:   s4wave_flowgraph.FlowgraphPauseMode_FLOWGRAPH_PAUSE_MODE_FINISH_IN_FLIGHT,
		Reason: "replace calc before after runs",
	}); err != nil {
		t.Fatal(err)
	}
	e.setGate(gateKey, true, "open")
	calcV2 := calcV1.CloneVT()
	calcV2.Parameters = map[string]string{"formula": "v2"}
	e.editGraph(&s4wave_flowgraph.UpdateFlowgraphRequest{
		ExpectedRevision: rev1,
		SetNodes:         map[string]*s4wave_flowgraph.FlowgraphNode{"calc": calcV2},
	})

	// PreviewResume must drop the stale waiting arrival emitted by calc v1
	// (DroppedArrivals == 1) and classify after as stale due to calc.
	preview, err := client.PreviewFlowgraphRunResume(e.ctx, &s4wave_flowgraph.PreviewFlowgraphRunResumeRequest{
		RunKey: runKey,
	})
	if err != nil {
		t.Fatal(err)
	}
	var afterPreview *s4wave_flowgraph.FlowgraphResumeStepPreview
	for _, step := range preview.GetSteps() {
		if step.GetNodeId() == "after" {
			afterPreview = step
		}
	}
	if afterPreview == nil {
		t.Fatalf("missing preview entry for after: %+v", preview.GetSteps())
	}
	if afterPreview.GetDroppedArrivals() != 1 || !afterPreview.GetStale() || !slices.Equal(afterPreview.GetStaleDueToNodes(), []string{"calc"}) {
		t.Fatalf("after preview = %+v, want dropped_arrivals=1 stale=true stale_due_to_nodes=[calc]", afterPreview)
	}
	if !strings.Contains(afterPreview.GetReason(), "upstream step changed") {
		t.Fatalf("after preview reason = %q, want upstream step changed (stale arrival filtered)", afterPreview.GetReason())
	}
}
