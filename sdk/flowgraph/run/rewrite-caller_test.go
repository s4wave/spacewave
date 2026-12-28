package flowgraph_run_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/s4wave/spacewave/db/world"
	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
	flowgraph_run "github.com/s4wave/spacewave/sdk/flowgraph/run"
)

// TestRewriteCallerPrepareWithoutChangingSelectionAndExactResume verifies a second
// caller using ordinary code Steps with external orchestrators disconnected:
//   - A second caller ("rewrite") prepares a candidate graph revision without
//     changing the live Flowgraph or the active running selection.
//   - Resuming against a superseded live revision, a missing prepared revision,
//     or a withdrawn prepared revision reports it unavailable instead of
//     silently running another revision.
//   - Resuming against the exact reviewed prepared revision runs its ordinary
//     code Steps while keeping the live Flowgraph revision unchanged.
func TestRewriteCallerPrepareWithoutChangingSelectionAndExactResume(t *testing.T) {
	// Build an ordinary code Step graph (entry -> assign) paused by a gate before assign.
	e := newEnv(t)
	gateKey := "flowgraph-gate/rewrite-assign"
	e.setGate(gateKey, false, "awaiting reviewed candidate selection")
	assignV1 := e.step([]string{"in"}, [2]string{"done", "other"}, true, nil)
	assignV1.GetStep().GateObjectKey = gateKey
	baseRev := e.createGraph(map[string]*s4wave_flowgraph.FlowgraphNode{
		"entry":  e.step(nil, [2]string{"go", "stop"}, true, nil),
		"assign": assignV1,
	}, map[string]*s4wave_flowgraph.FlowgraphConnection{
		"e-a": connect("entry", "go", "assign", "in"),
	})
	e.startWorker()
	e.startRun()
	stopCtrl := e.startRunController(runKey)
	t.Cleanup(stopCtrl)

	// Wait for entry to finish and the run to pause at assign on baseRev.
	paused := e.waitRun(s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_PAUSED)
	if paused.GetFlowgraphRevision() != baseRev || paused.GetVisits()["entry"].GetCount() != 1 || paused.GetVisits()["assign"].GetCount() != 0 {
		t.Fatalf("initial paused run = rev:%d visits:%v", paused.GetFlowgraphRevision(), paused.GetVisits())
	}

	// Second caller "rewrite" stages a candidate revision adding a code Step "verify"
	// and un-gating "assign" — without mutating the live graph or running selection.
	client := e.newFlowgraphClient()
	assignV2 := e.step([]string{"in"}, [2]string{"done", "other"}, true, nil)
	verifyStep := e.step([]string{"in"}, [2]string{"ok", "fail"}, true, nil)
	prepResp, err := client.PrepareFlowgraphRevision(e.ctx, &s4wave_flowgraph.PrepareFlowgraphRevisionRequest{
		PreparedId: "rewrite-rev-1",
		CallerId:   "rewrite",
		Summary:    "add verify code step after assign",
		Edit: &s4wave_flowgraph.UpdateFlowgraphRequest{
			ExpectedRevision: baseRev,
			SetNodes: map[string]*s4wave_flowgraph.FlowgraphNode{
				"assign": assignV2,
				"verify": verifyStep,
			},
			SetConnections: map[string]*s4wave_flowgraph.FlowgraphConnection{
				"a-v": connect("assign", "done", "verify", "in"),
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if prepResp.GetStale() || prepResp.GetRevision().GetPreparedId() != "rewrite-rev-1" {
		t.Fatalf("prepare response = %+v", prepResp)
	}

	// Confirm the live graph and active paused run were NOT altered by Prepare.
	liveSnap, err := client.GetFlowgraph(e.ctx, &s4wave_flowgraph.GetFlowgraphRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if liveSnap.GetSnapshot().GetRevision() != baseRev {
		t.Fatalf("live revision after prepare = %d, want %d", liveSnap.GetSnapshot().GetRevision(), baseRev)
	}
	if _, hasVerify := liveSnap.GetSnapshot().GetState().GetNodes()["verify"]; hasVerify {
		t.Fatalf("live graph unexpectedly gained prepared node verify")
	}
	runAfterPrep := e.readRun()
	if runAfterPrep.GetState() != s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_PAUSED ||
		runAfterPrep.GetSelectedPreparedRevisionId() != "" ||
		runAfterPrep.GetVisits()["assign"].GetCount() != 0 {
		t.Fatalf("prepare altered running selection: state=%s prep=%q visits=%v",
			runAfterPrep.GetState(), runAfterPrep.GetSelectedPreparedRevisionId(), runAfterPrep.GetVisits())
	}

	// Stage and withdraw a second prepared revision; resuming against it must fail unavailable.
	if _, err := client.PrepareFlowgraphRevision(e.ctx, &s4wave_flowgraph.PrepareFlowgraphRevisionRequest{
		PreparedId: "rewrite-withdrawn",
		CallerId:   "rewrite",
		Edit: &s4wave_flowgraph.UpdateFlowgraphRequest{
			ExpectedRevision: baseRev,
			Name:             new("withdrawn draft"),
		},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := client.WithdrawFlowgraphPreparedRevision(e.ctx, &s4wave_flowgraph.WithdrawFlowgraphPreparedRevisionRequest{
		PreparedId: "rewrite-withdrawn",
	}); err != nil {
		t.Fatal(err)
	}

	// A teammate saves a new live revision (baseRev -> teammateRev).
	teammateResp, err := client.UpdateFlowgraph(e.ctx, &s4wave_flowgraph.UpdateFlowgraphRequest{
		ExpectedRevision: baseRev,
		Name:             new("teammate live edit"),
	})
	if err != nil {
		t.Fatal(err)
	}
	teammateRev := teammateResp.GetSnapshot().GetRevision()
	if teammateRev == baseRev {
		t.Fatalf("expected teammate edit to advance revision beyond %d", baseRev)
	}

	// ListPreparedRevisions shows active prepared revisions alongside the new active revision.
	listed, err := client.ListFlowgraphPreparedRevisions(e.ctx, &s4wave_flowgraph.ListFlowgraphPreparedRevisionsRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if listed.GetActiveRevision() != teammateRev || len(listed.GetRevisions()) != 1 || listed.GetRevisions()[0].GetPreparedId() != "rewrite-rev-1" {
		t.Fatalf("listed prepared revisions = %+v, want only rewrite-rev-1 with active=%d", listed, teammateRev)
	}

	// Resuming against exact superseded live baseRev must report unavailable, never silently run teammateRev.
	e.exec(func(ctx context.Context, tx world.WorldState) error {
		err := flowgraph_run.ResumeRunWithOptions(ctx, tx, runKey, &s4wave_flowgraph.ResumeFlowgraphRunRequest{
			RunKey:         runKey,
			TargetRevision: baseRev,
		})
		unavail, ok := errors.AsType[*s4wave_flowgraph.RevisionUnavailableError](err)
		if !ok {
			t.Fatalf("superseded live resume err = %v, want *RevisionUnavailableError", err)
		}
		if unavail.RequestedRevision != baseRev || unavail.ActiveRevision != teammateRev {
			t.Fatalf("unavailable = %+v, want requested=%d active=%d", unavail, baseRev, teammateRev)
		}
		return nil
	})

	// Resuming against withdrawn or missing prepared revisions must report unavailable.
	for _, badID := range []string{"rewrite-withdrawn", "rewrite-missing"} {
		_, badErr := client.ResumeFlowgraphRun(e.ctx, &s4wave_flowgraph.ResumeFlowgraphRunRequest{
			RunKey:             runKey,
			PreparedRevisionId: badID,
		})
		if badErr == nil || !strings.Contains(badErr.Error(), "unavailable") {
			t.Fatalf("resume(%q) err = %v, want unavailable error", badID, badErr)
		}
	}

	// Preview and resume against the exact reviewed prepared revision "rewrite-rev-1".
	preview, err := client.PreviewFlowgraphRunResume(e.ctx, &s4wave_flowgraph.PreviewFlowgraphRunResumeRequest{
		RunKey:             runKey,
		PreparedRevisionId: "rewrite-rev-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if preview.GetPreparedRevisionId() != "rewrite-rev-1" || preview.GetActiveRevision() != teammateRev {
		t.Fatalf("preview ids = prep:%q active:%d, want rewrite-rev-1 active:%d", preview.GetPreparedRevisionId(), preview.GetActiveRevision(), teammateRev)
	}
	if !slices.Equal(preview.RerunNodeIDs(), []string{"assign"}) || !slices.Equal(preview.ReusedNodeIDs(), []string{"entry"}) {
		t.Fatalf("preview rerun=%v reused=%v, want [assign] [entry]", preview.RerunNodeIDs(), preview.ReusedNodeIDs())
	}

	if _, err := client.ResumeFlowgraphRun(e.ctx, &s4wave_flowgraph.ResumeFlowgraphRunRequest{
		RunKey:             runKey,
		PreparedRevisionId: "rewrite-rev-1",
		SelectionId:        "sel-rewrite-1",
	}); err != nil {
		t.Fatal(err)
	}

	// Both ordinary code Steps (assign and verify) complete once, while the live graph stays at teammateRev.
	done := e.waitRun(s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_COMPLETE)
	if done.GetSelectedPreparedRevisionId() != "rewrite-rev-1" {
		t.Fatalf("selected_prepared_revision_id = %q, want rewrite-rev-1", done.GetSelectedPreparedRevisionId())
	}
	if done.GetVisits()["entry"].GetCount() != 1 || done.GetVisits()["assign"].GetCount() != 1 || done.GetVisits()["verify"].GetCount() != 1 {
		t.Fatalf("visits = %v, want entry=1 assign=1 verify=1", done.GetVisits())
	}
	finalLive, err := client.GetFlowgraph(e.ctx, &s4wave_flowgraph.GetFlowgraphRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if finalLive.GetSnapshot().GetRevision() != teammateRev {
		t.Fatalf("live revision = %d, want unchanged teammateRev %d", finalLive.GetSnapshot().GetRevision(), teammateRev)
	}
}

// TestRewriteCallerEditorRaceAndPostSelectionInterruptRetry verifies
// concurrent editor races and post-selection retry idempotency:
//   - Two editors racing on the live graph from the same base revision produce
//     exactly one winner and one stale refusal with the winning snapshot.
//   - Interrupting the second caller right after selection commits and retrying
//     the same selection concurrently while the code Step runs (and again after
//     completion) keeps strictly ONE activation and ONE extra-visit grant per
//     accepted assignment.
func TestRewriteCallerEditorRaceAndPostSelectionInterruptRetry(t *testing.T) {
	// Build entry -> assign (using blocking ordinary code Step with max_visits=1)
	// and pause before assign via a closed gate.
	e := newEnv(t)
	blocker := newFakeBlocker()
	e.tb.StaticResolver.AddFactory(blocker)
	gateKey := "flowgraph-gate/race-assign"
	e.setGate(gateKey, false, "hold assignment until reviewed")

	assignV1 := blocker.step(e, []string{"in"}, nil)
	assignV1.GetStep().Bound = &s4wave_flowgraph.FlowgraphBound{MaxVisits: 1}
	assignV1.GetStep().GateObjectKey = gateKey
	baseRev := e.createGraph(map[string]*s4wave_flowgraph.FlowgraphNode{
		"entry":  e.step(nil, [2]string{"go", "stop"}, true, nil),
		"assign": assignV1,
	}, map[string]*s4wave_flowgraph.FlowgraphConnection{
		"e-a": connect("entry", "go", "assign", "in"),
	})
	e.startWorker()
	e.startRun()
	stopCtrl := e.startRunController(runKey)
	t.Cleanup(stopCtrl)

	e.waitRun(s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_PAUSED)
	clientA := e.newFlowgraphClient()
	clientB := e.newFlowgraphClient()

	// Race two editors concurrently from the exact same baseRev.
	startRace := make(chan struct{})
	type raceResult struct {
		resp *s4wave_flowgraph.UpdateFlowgraphResponse
		err  error
	}
	results := make(chan raceResult, 2)
	runEditor := func(c s4wave_flowgraph.SRPCFlowgraphResourceServiceClient, name string) {
		<-startRace
		resp, err := c.UpdateFlowgraph(e.ctx, &s4wave_flowgraph.UpdateFlowgraphRequest{
			ExpectedRevision: baseRev,
			Name:             new(name),
		})
		results <- raceResult{resp: resp, err: err}
	}
	go runEditor(clientA, "editor-a-win")
	go runEditor(clientB, "editor-b-win")
	close(startRace)

	r1, r2 := <-results, <-results
	if r1.err != nil || r2.err != nil {
		t.Fatalf("editor race errors: r1=%v r2=%v", r1.err, r2.err)
	}
	wins, stales := 0, 0
	for _, r := range []raceResult{r1, r2} {
		if r.resp.GetStale() {
			stales++
		} else {
			wins++
		}
	}
	if wins != 1 || stales != 1 {
		t.Fatalf("editor race outcomes: wins=%d stales=%d, want 1 winner and 1 stale", wins, stales)
	}

	// Second caller "rewrite" prepares a reviewed candidate that opens the gate
	// on assign, then selects it with selection_id="accepted-assign-1".
	assignReady := blocker.step(e, []string{"in"}, nil)
	assignReady.GetStep().Bound = &s4wave_flowgraph.FlowgraphBound{MaxVisits: 1}
	if _, err := clientA.PrepareFlowgraphRevision(e.ctx, &s4wave_flowgraph.PrepareFlowgraphRevisionRequest{
		PreparedId: "rewrite-assign-ready",
		CallerId:   "rewrite",
		Edit: &s4wave_flowgraph.UpdateFlowgraphRequest{
			SetNodes: map[string]*s4wave_flowgraph.FlowgraphNode{
				"assign": assignReady,
			},
		},
	}); err != nil {
		t.Fatal(err)
	}

	selReq := &s4wave_flowgraph.ResumeFlowgraphRunRequest{
		RunKey:             runKey,
		PreparedRevisionId: "rewrite-assign-ready",
		SelectionId:        "accepted-assign-1",
		ExtraVisits:        map[string]uint32{"assign": 1},
	}
	if _, err := clientA.ResumeFlowgraphRun(e.ctx, selReq); err != nil {
		t.Fatal(err)
	}

	// Wait for assign to start running in flight, simulating a caller interrupted
	// after selection committed, then fire 5 concurrent retries of the exact same selection.
	select {
	case <-blocker.startedCh:
	case <-e.ctx.Done():
		t.Fatal("timed out waiting for assign step to start")
	}

	var wg sync.WaitGroup
	retryErrs := make(chan error, 5)
	for range 5 {
		wg.Go(func() {
			_, err := clientB.ResumeFlowgraphRun(e.ctx, selReq)
			retryErrs <- err
		})
	}
	wg.Wait()
	close(retryErrs)
	for err := range retryErrs {
		if err != nil {
			t.Fatalf("in-flight retry failed: %v", err)
		}
	}

	// Reusing the same selection_id for a different prepared revision must be refused.
	if _, err := clientB.ResumeFlowgraphRun(e.ctx, &s4wave_flowgraph.ResumeFlowgraphRunRequest{
		RunKey:             runKey,
		PreparedRevisionId: "other-revision",
		SelectionId:        "accepted-assign-1",
	}); err == nil {
		t.Fatalf("expected conflicting selection_id reuse to fail")
	}

	// Let assign complete, then retry the same selection once more after COMPLETE.
	blocker.release()
	done := e.waitRun(s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_COMPLETE)
	if _, err := clientA.ResumeFlowgraphRun(e.ctx, selReq); err != nil {
		t.Fatalf("post-complete retry failed: %v", err)
	}

	// Verify strictly ONE activation and ONE extra-visit grant for the accepted assignment.
	assignActivations := 0
	for _, act := range done.GetActivations() {
		if act.GetNodeId() == "assign" {
			assignActivations++
		}
	}
	if assignActivations != 1 {
		t.Fatalf("assign activations = %d, want 1", assignActivations)
	}
	if got := done.GetVisits()["assign"].GetCount(); got != 1 {
		t.Fatalf("assign visit count = %d, want 1", got)
	}
	if got := done.GetVisits()["assign"].GetExtraVisits(); got != 1 {
		t.Fatalf("assign extra_visits = %d, want 1 (must not double-grant on retry)", got)
	}
	if got := blocker.calls.Load(); got != 1 {
		t.Fatalf("assign code step executions = %d, want 1", got)
	}
}
