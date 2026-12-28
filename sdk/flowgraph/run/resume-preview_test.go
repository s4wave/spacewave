package flowgraph_run_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/aperturerobotics/starpc/srpc"
	"github.com/s4wave/spacewave/db/world"
	forge_target "github.com/s4wave/spacewave/forge/target"
	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
	flowgraph_llm "github.com/s4wave/spacewave/sdk/flowgraph/llm"
	flowgraph_run "github.com/s4wave/spacewave/sdk/flowgraph/run"
)

// newFlowgraphClient wires a real FlowgraphResource SRPC client over an
// in-memory pipe against e's World engine.
func (e *env) newFlowgraphClient() s4wave_flowgraph.SRPCFlowgraphResourceServiceClient {
	resource := s4wave_flowgraph.NewFlowgraphResource(
		e.tb.WorldState,
		e.tb.Engine,
		e.tb.Bus,
		e.tb.EngineID,
		graphKey,
		"",
		flowgraph_run.Control{},
	)
	mux := srpc.NewMux()
	if err := s4wave_flowgraph.SRPCRegisterFlowgraphResourceService(mux, resource); err != nil {
		e.t.Fatal(err)
	}
	return s4wave_flowgraph.NewSRPCFlowgraphResourceServiceClient(
		srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(mux))),
	)
}

// setGate creates or updates a FlowgraphGate World object in one transaction.
func (e *env) setGate(key string, open bool, reason string) {
	e.exec(func(ctx context.Context, tx world.WorldState) error {
		_, err := s4wave_flowgraph.UpsertFlowgraphGate(ctx, tx, key, &s4wave_flowgraph.FlowgraphGate{
			Open:   open,
			Reason: reason,
		})
		return err
	})
}

// createAuditRunB builds the W17/W20 audit run/b graph (entry -> taken,
// untaken, loop [max_visits=2], blocked [failing]) and runs it until PAUSED.
func (e *env) createAuditRunB() uint64 {
	// Build a failing Step like W17's blocked node whose output port mismatches.
	blocked := e.step([]string{"in"}, [2]string{"present", "absent"}, false, nil)
	blocked.Ports[1].Name = "mismatch"
	blocked.Ports[2].Name = "other"

	// Create the W17/W20 graph and run it until both blocked and loop pause.
	pinned := e.createGraph(map[string]*s4wave_flowgraph.FlowgraphNode{
		"entry":   e.step(nil, [2]string{"present", "absent"}, false, nil),
		"taken":   e.step([]string{"in"}, [2]string{"present", "absent"}, false, nil),
		"untaken": e.step([]string{"in"}, [2]string{"present", "absent"}, false, nil),
		"loop":    e.step([]string{"in"}, [2]string{"present", "absent"}, false, &s4wave_flowgraph.FlowgraphBound{MaxVisits: 2}),
		"blocked": blocked,
	}, map[string]*s4wave_flowgraph.FlowgraphConnection{
		"e-taken":   connect("entry", "absent", "taken", "in"),
		"e-untaken": connect("entry", "present", "untaken", "in"),
		"e-loop":    connect("entry", "absent", "loop", "in"),
		"loop-loop": connect("loop", "absent", "loop", "in"),
		"e-blocked": connect("entry", "absent", "blocked", "in"),
	})
	e.startWorker()
	e.startRun()
	e.startController()

	// Wait for the run to settle into PAUSED with entry/taken done, loop at 2, and blocked failed.
	run := e.waitRun(s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_PAUSED)
	if run.GetVisits()["entry"].GetCount() != 1 ||
		run.GetVisits()["taken"].GetCount() != 1 ||
		run.GetVisits()["untaken"].GetCount() != 0 ||
		run.GetVisits()["loop"].GetCount() != 2 ||
		run.GetVisits()["blocked"].GetCount() != 1 {
		e.t.Fatalf("unexpected initial run/b visits: %v", run.GetVisits())
	}
	return pinned
}

// TestPreviewResumeAuditRunB verifies Iteration 1 against the W20 audit run/b
// case: preview compares pinned and target revisions, names blocked and loop
// only (when loop is granted an extra visit) or blocked only (when loop stays
// held at its 2-visit bound), lists dropped Steps when removed, and matches
// what resume actually executes.
func TestPreviewResumeAuditRunB(t *testing.T) {
	t.Run("blocked and loop rerun with extra visit matches resume", func(t *testing.T) {
		// Run run/b to PAUSED, then edit blocked to succeed in a newer revision.
		e := newEnv(t)
		pinned := e.createAuditRunB()
		edited := e.editGraph(&s4wave_flowgraph.UpdateFlowgraphRequest{
			SetNodes: map[string]*s4wave_flowgraph.FlowgraphNode{
				"blocked": e.step([]string{"in"}, [2]string{"present", "absent"}, false, nil),
			},
		})
		client := e.newFlowgraphClient()

		// Preview with one extra visit for loop through the FlowgraphResource RPC.
		preview, err := client.PreviewFlowgraphRunResume(e.ctx, &s4wave_flowgraph.PreviewFlowgraphRunResumeRequest{
			RunKey:      runKey,
			ExtraVisits: map[string]uint32{"loop": 1},
		})
		if err != nil {
			t.Fatal(err)
		}
		if preview.GetPinnedRevision() != pinned || preview.GetTargetRevision() != edited {
			t.Fatalf("revisions = (%d -> %d), want (%d -> %d)", preview.GetPinnedRevision(), preview.GetTargetRevision(), pinned, edited)
		}
		if !slices.Equal(preview.RerunNodeIDs(), []string{"blocked", "loop"}) {
			t.Fatalf("rerun = %v, want [blocked loop]", preview.RerunNodeIDs())
		}
		if !slices.Equal(preview.ReusedNodeIDs(), []string{"entry", "taken"}) {
			t.Fatalf("reused = %v, want [entry taken]", preview.ReusedNodeIDs())
		}
		if len(preview.DroppedNodeIDs()) != 0 || len(preview.HeldNodeIDs()) != 0 {
			t.Fatalf("dropped=%v held=%v, want empty", preview.DroppedNodeIDs(), preview.HeldNodeIDs())
		}

		// Record pre-resume activation counts, resume through RPC, and compare actual reruns.
		before := len(e.readRun().GetActivations())
		if _, err := client.ResumeFlowgraphRun(e.ctx, &s4wave_flowgraph.ResumeFlowgraphRunRequest{
			RunKey:      runKey,
			ExtraVisits: map[string]uint32{"loop": 1},
		}); err != nil {
			t.Fatal(err)
		}
		e.waitFor("blocked and loop both rerun", func() bool {
			cur := e.readRun()
			return cur.GetState() == s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_PAUSED &&
				cur.GetVisits()["blocked"].GetCount() == 2 &&
				cur.GetVisits()["loop"].GetCount() == 3
		})
		run := e.readRun()
		var actualReruns []string
		for _, act := range run.GetActivations()[before:] {
			actualReruns = append(actualReruns, act.GetNodeId())
		}
		slices.Sort(actualReruns)
		if !slices.Equal(actualReruns, preview.RerunNodeIDs()) {
			t.Fatalf("actual reruns = %v, want preview %v", actualReruns, preview.RerunNodeIDs())
		}
		if run.GetVisits()["entry"].GetCount() != 1 || run.GetVisits()["taken"].GetCount() != 1 || run.GetVisits()["untaken"].GetCount() != 0 {
			t.Fatalf("reused or untaken Steps reran: visits=%v", run.GetVisits())
		}
	})

	t.Run("without extra visits only blocked reruns and loop stays held", func(t *testing.T) {
		// Run run/b to PAUSED and fix blocked without granting extra visits to loop.
		e := newEnv(t)
		e.createAuditRunB()
		e.editGraph(&s4wave_flowgraph.UpdateFlowgraphRequest{
			SetNodes: map[string]*s4wave_flowgraph.FlowgraphNode{
				"blocked": e.step([]string{"in"}, [2]string{"present", "absent"}, false, nil),
			},
		})
		preview, err := flowgraph_run.PreviewResume(e.ctx, e.tb.WorldState, &s4wave_flowgraph.PreviewFlowgraphRunResumeRequest{
			RunKey: runKey,
		})
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(preview.RerunNodeIDs(), []string{"blocked"}) {
			t.Fatalf("rerun = %v, want [blocked]", preview.RerunNodeIDs())
		}
		if !slices.Equal(preview.HeldNodeIDs(), []string{"loop"}) {
			t.Fatalf("held = %v, want [loop]", preview.HeldNodeIDs())
		}
		var loopPreview *s4wave_flowgraph.FlowgraphResumeStepPreview
		for _, step := range preview.GetSteps() {
			if step.GetNodeId() == "loop" {
				loopPreview = step
			}
		}
		if !loopPreview.GetNeedsExtraVisits() || loopPreview.GetCurrentVisits() != 2 || loopPreview.GetEffectiveMaxVisits() != 2 {
			t.Fatalf("loop preview = %v, want needs_extra_visits=true current=2 effective_max=2", loopPreview)
		}

		// Resume without extra visits: only blocked reruns while loop stays at 2 visits.
		before := len(e.readRun().GetActivations())
		e.resume()
		e.waitFor("blocked reran while loop stayed paused", func() bool {
			cur := e.readRun()
			return cur.GetState() == s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_PAUSED &&
				cur.GetVisits()["blocked"].GetCount() == 2
		})
		run := e.readRun()
		var actualReruns []string
		for _, act := range run.GetActivations()[before:] {
			actualReruns = append(actualReruns, act.GetNodeId())
		}
		if !slices.Equal(actualReruns, preview.RerunNodeIDs()) {
			t.Fatalf("actual reruns = %v, want preview %v", actualReruns, preview.RerunNodeIDs())
		}
		if run.GetVisits()["loop"].GetCount() != 2 {
			t.Fatalf("loop visits = %d, want 2", run.GetVisits()["loop"].GetCount())
		}
	})

	t.Run("removed step is listed as dropped and discarded on resume", func(t *testing.T) {
		// Remove blocked in the target graph so its pending arrival is dropped.
		e := newEnv(t)
		e.createAuditRunB()
		e.editGraph(&s4wave_flowgraph.UpdateFlowgraphRequest{
			RemoveNodeIds: []string{"blocked"},
		})
		preview, err := flowgraph_run.PreviewResume(e.ctx, e.tb.WorldState, &s4wave_flowgraph.PreviewFlowgraphRunResumeRequest{
			RunKey: runKey,
		})
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(preview.DroppedNodeIDs(), []string{"blocked"}) {
			t.Fatalf("dropped = %v, want [blocked]", preview.DroppedNodeIDs())
		}
		if len(preview.RerunNodeIDs()) != 0 {
			t.Fatalf("rerun = %v, want empty", preview.RerunNodeIDs())
		}

		// Resume drops blocked's queued arrival and keeps loop held at 2 visits.
		before := len(e.readRun().GetActivations())
		e.resume()
		run := e.readRun()
		if len(run.GetActivations()) != before {
			t.Fatalf("activations grew from %d to %d, want 0 new activations", before, len(run.GetActivations()))
		}
		for _, arrival := range run.GetArrivals() {
			if arrival.GetNodeId() == "blocked" {
				t.Fatalf("dropped step blocked still has queued arrival %v", arrival)
			}
		}
	})
}

// TestEffectfulLostReplyRequiresApproval verifies Iteration 2: a fake external
// effect that loses its reply records an UNKNOWN receipt ("possibly done") and
// runs zero more times on resume without explicit per-Step approval, even if
// the Step's effect flag is later edited away.
func TestEffectfulLostReplyRequiresApproval(t *testing.T) {
	// Register the fake effect exec configured to lose its reply on the first call.
	e := newEnv(t)
	fx := &fakeEffect{}
	fx.loseReply.Store(true)
	e.tb.StaticResolver.AddFactory(fx)

	// Build start -> charge (effectful) -> finish and run until charge loses its reply.
	effect := &s4wave_flowgraph.FlowgraphEffect{
		Kinds:   []s4wave_flowgraph.FlowgraphEffectKind{s4wave_flowgraph.FlowgraphEffectKind_FLOWGRAPH_EFFECT_KIND_EXTERNAL},
		Summary: "charge customer card",
	}
	e.createGraph(map[string]*s4wave_flowgraph.FlowgraphNode{
		"start":  e.step(nil, [2]string{"go", "stop"}, true, nil),
		"charge": fx.step(e, []string{"in"}, effect, nil),
		"finish": e.step([]string{"in"}, [2]string{"ok", "no"}, true, nil),
	}, map[string]*s4wave_flowgraph.FlowgraphConnection{
		"s-c": connect("start", "go", "charge", "in"),
		"c-f": connect("charge", "done", "finish", "in"),
	})
	e.startWorker()
	e.startRun()
	e.startController()

	// The fake effect ran once, lost its reply, and recorded an UNKNOWN receipt.
	run := e.waitRun(s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_PAUSED)
	if calls := fx.calls.Load(); calls != 1 {
		t.Fatalf("fake effect calls = %d, want 1", calls)
	}
	if len(run.GetPausedBranches()) != 1 ||
		run.GetPausedBranches()[0].GetNodeId() != "charge" ||
		run.GetPausedBranches()[0].GetReceipt() != s4wave_flowgraph.FlowgraphReceiptState_FLOWGRAPH_RECEIPT_STATE_UNKNOWN {
		t.Fatalf("paused_branches = %v, want charge with UNKNOWN receipt", run.GetPausedBranches())
	}
	if run.GetActivations()[1].GetReceipt() != s4wave_flowgraph.FlowgraphReceiptState_FLOWGRAPH_RECEIPT_STATE_UNKNOWN {
		t.Fatalf("charge activation receipt = %v, want UNKNOWN", run.GetActivations()[1].GetReceipt())
	}

	// Preview marks charge as RERUN with UNKNOWN receipt and requires approval.
	preview, err := flowgraph_run.PreviewResume(e.ctx, e.tb.WorldState, &s4wave_flowgraph.PreviewFlowgraphRunResumeRequest{
		RunKey: runKey,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !preview.GetRequiresEffectApproval() || !slices.Equal(preview.UnapprovedEffectNodeIDs(), []string{"charge"}) {
		t.Fatalf("preview approval = (%v, %v), want (true, [charge])", preview.GetRequiresEffectApproval(), preview.UnapprovedEffectNodeIDs())
	}
	var chargePreview *s4wave_flowgraph.FlowgraphResumeStepPreview
	for _, step := range preview.GetSteps() {
		if step.GetNodeId() == "charge" {
			chargePreview = step
		}
	}
	if chargePreview.GetReceipt() != s4wave_flowgraph.FlowgraphReceiptState_FLOWGRAPH_RECEIPT_STATE_UNKNOWN ||
		chargePreview.GetEffect().GetSummary() != "charge customer card" {
		t.Fatalf("charge preview = %v", chargePreview)
	}

	// Even when replies would now succeed, resuming without approval is refused
	// and executes the fake effect zero more times.
	fx.loseReply.Store(false)
	var resumeErr error
	e.exec(func(ctx context.Context, tx world.WorldState) error {
		resumeErr = flowgraph_run.ResumeRun(ctx, tx, runKey)
		return nil
	})
	approvalErr, ok := errors.AsType[*flowgraph_run.EffectApprovalRequiredError](resumeErr)
	if !ok || !slices.Equal(approvalErr.NodeIDs(), []string{"charge"}) || !strings.Contains(approvalErr.Error(), "unknown receipt") {
		t.Fatalf("unapproved resume err = %v, want EffectApprovalRequiredError naming charge with unknown receipt", resumeErr)
	}
	if calls := fx.calls.Load(); calls != 1 {
		t.Fatalf("fake effect calls after refused resume = %d, want 1 (zero extra runs)", calls)
	}

	// Editing away the Effect declaration cannot bypass the recorded UNKNOWN receipt.
	e.editGraph(&s4wave_flowgraph.UpdateFlowgraphRequest{
		SetNodes: map[string]*s4wave_flowgraph.FlowgraphNode{
			"charge": fx.step(e, []string{"in"}, nil, nil),
		},
	})
	e.exec(func(ctx context.Context, tx world.WorldState) error {
		resumeErr = flowgraph_run.ResumeRun(ctx, tx, runKey)
		return nil
	})
	if _, ok := errors.AsType[*flowgraph_run.EffectApprovalRequiredError](resumeErr); !ok {
		t.Fatalf("resume after removing effect flag err = %v, want EffectApprovalRequiredError", resumeErr)
	}
	if calls := fx.calls.Load(); calls != 1 {
		t.Fatalf("fake effect calls after edit bypass attempt = %d, want 1", calls)
	}

	// Explicit per-Step APPROVE_RERUN allows charge to rerun and finish with CONFIRMED receipt.
	e.resumeWith(&s4wave_flowgraph.ResumeFlowgraphRunRequest{
		EffectDecisions: map[string]s4wave_flowgraph.FlowgraphEffectDecision{
			"charge": s4wave_flowgraph.FlowgraphEffectDecision_FLOWGRAPH_EFFECT_DECISION_APPROVE_RERUN,
		},
	})
	run = e.waitRun(s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_COMPLETE)
	if calls := fx.calls.Load(); calls != 2 {
		t.Fatalf("fake effect calls after explicit approval = %d, want 2", calls)
	}
	requireTrace(t, run, "start.go", "charge.", "charge.done", "finish.ok")
	if run.GetActivations()[2].GetReceipt() != s4wave_flowgraph.FlowgraphReceiptState_FLOWGRAPH_RECEIPT_STATE_CONFIRMED {
		t.Fatalf("approved charge receipt = %v, want CONFIRMED", run.GetActivations()[2].GetReceipt())
	}
}

// TestEffectfulKeepPausedResumesSiblingAndImplicitKinds checks that KEEP_PAUSED
// lets a pure sibling resume while an effectful Step runs zero more times, and
// verifies implicit MODEL and SPEND effect detection.
func TestEffectfulKeepPausedResumesSiblingAndImplicitKinds(t *testing.T) {
	// Verify implicit effect detection for llm-transform (MODEL+SPEND) and MaxSpend (SPEND).
	llmTarget, err := flowgraph_llm.BuildTarget(&flowgraph_llm.LlmTransformConfig{Prompt: "summarize"}, true)
	if err != nil {
		t.Fatal(err)
	}
	llmStep := &s4wave_flowgraph.FlowgraphStep{Target: llmTarget}
	if got := llmStep.EffectiveEffect().GetKinds(); !slices.Equal(got, []s4wave_flowgraph.FlowgraphEffectKind{
		s4wave_flowgraph.FlowgraphEffectKind_FLOWGRAPH_EFFECT_KIND_MODEL,
		s4wave_flowgraph.FlowgraphEffectKind_FLOWGRAPH_EFFECT_KIND_SPEND,
	}) {
		t.Fatalf("llm-transform effect kinds = %v, want [MODEL SPEND]", got)
	}
	spendStep := &s4wave_flowgraph.FlowgraphStep{
		Target: &forge_target.Target{},
		Bound:  &s4wave_flowgraph.FlowgraphBound{MaxSpend: 5},
	}
	if got := spendStep.EffectiveEffect().GetKinds(); !slices.Equal(got, []s4wave_flowgraph.FlowgraphEffectKind{
		s4wave_flowgraph.FlowgraphEffectKind_FLOWGRAPH_EFFECT_KIND_SPEND,
	}) {
		t.Fatalf("max_spend effect kinds = %v, want [SPEND]", got)
	}

	// Build a fork with a failing pure Step and a lost-reply effectful Step.
	e := newEnv(t)
	fx := &fakeEffect{}
	fx.loseReply.Store(true)
	e.tb.StaticResolver.AddFactory(fx)
	badPure := e.step([]string{"in"}, [2]string{"ok", "no"}, true, nil)
	badPure.Ports[1].Name = "mismatch"
	e.createGraph(map[string]*s4wave_flowgraph.FlowgraphNode{
		"start": e.step(nil, [2]string{"go", "stop"}, true, nil),
		"pure":  badPure,
		"effect": fx.step(e, []string{"in"}, &s4wave_flowgraph.FlowgraphEffect{
			Kinds: []s4wave_flowgraph.FlowgraphEffectKind{s4wave_flowgraph.FlowgraphEffectKind_FLOWGRAPH_EFFECT_KIND_EXTERNAL},
		}, nil),
	}, map[string]*s4wave_flowgraph.FlowgraphConnection{
		"s-p": connect("start", "go", "pure", "in"),
		"s-e": connect("start", "go", "effect", "in"),
	})
	e.startWorker()
	e.startRun()
	e.startController()
	e.waitRun(s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_PAUSED)
	if fx.calls.Load() != 1 {
		t.Fatalf("initial effect calls = %d, want 1", fx.calls.Load())
	}

	// Fix pure and resume with KEEP_PAUSED on effect: pure finishes and effect runs zero more times.
	fx.loseReply.Store(false)
	e.editGraph(&s4wave_flowgraph.UpdateFlowgraphRequest{
		SetNodes: map[string]*s4wave_flowgraph.FlowgraphNode{
			"pure": e.step([]string{"in"}, [2]string{"ok", "no"}, true, nil),
		},
	})
	e.resumeWith(&s4wave_flowgraph.ResumeFlowgraphRunRequest{
		EffectDecisions: map[string]s4wave_flowgraph.FlowgraphEffectDecision{
			"effect": s4wave_flowgraph.FlowgraphEffectDecision_FLOWGRAPH_EFFECT_DECISION_KEEP_PAUSED,
		},
	})
	e.waitFor("pure completed while effect stayed paused", func() bool {
		cur := e.readRun()
		return cur.GetState() == s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_PAUSED &&
			cur.GetVisits()["pure"].GetCount() == 2
	})
	if fx.calls.Load() != 1 {
		t.Fatalf("effect calls after KEEP_PAUSED resume = %d, want 1", fx.calls.Load())
	}
	run := e.readRun()
	if len(run.GetPausedBranches()) != 1 ||
		run.GetPausedBranches()[0].GetNodeId() != "effect" ||
		run.GetPausedBranches()[0].GetReceipt() != s4wave_flowgraph.FlowgraphReceiptState_FLOWGRAPH_RECEIPT_STATE_UNKNOWN {
		t.Fatalf("paused_branches = %v, want only effect with UNKNOWN receipt", run.GetPausedBranches())
	}
}

// TestVisitCountPreservedAcrossResume verifies Iteration 3: resuming a loop of
// 2 visits keeps its visit count and never runs it again without an explicit
// extra-visits grant or a higher max_visits bound in the target graph.
func TestVisitCountPreservedAcrossResume(t *testing.T) {
	// Run a loop bounded to 2 visits until it pauses.
	e := newEnv(t)
	e.loopGraph()
	e.startWorker()
	e.startRun()
	e.startController()
	run := e.waitRun(s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_PAUSED)
	e.requirePausedAtLoop(run)

	// Preview without extra visits reports loop HELD at 2/2 visits.
	preview, err := flowgraph_run.PreviewResume(e.ctx, e.tb.WorldState, &s4wave_flowgraph.PreviewFlowgraphRunResumeRequest{
		RunKey: runKey,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(preview.RerunNodeIDs()) != 0 || !slices.Equal(preview.HeldNodeIDs(), []string{"loop"}) {
		t.Fatalf("preview rerun=%v held=%v, want rerun=[] held=[loop]", preview.RerunNodeIDs(), preview.HeldNodeIDs())
	}

	// Plain resume keeps visits=2 and runs loop zero more times, even after an edit keeping max_visits=2.
	e.resume()
	edited := e.editGraph(&s4wave_flowgraph.UpdateFlowgraphRequest{
		SetNodes: map[string]*s4wave_flowgraph.FlowgraphNode{
			"loop": e.step([]string{"in"}, [2]string{"again", "exit"}, true, &s4wave_flowgraph.FlowgraphBound{MaxVisits: 2}),
		},
	})
	e.resume()
	run = e.readRun()
	if run.GetFlowgraphRevision() != edited {
		t.Fatalf("revision = %d, want %d", run.GetFlowgraphRevision(), edited)
	}
	if run.GetState() != s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_PAUSED ||
		run.GetVisits()["loop"].GetCount() != 2 ||
		len(run.GetActivations()) != 3 {
		t.Fatalf("loop reran without extra visits: state=%s visits=%v activations=%d", run.GetState(), run.GetVisits(), len(run.GetActivations()))
	}

	// Granting 1 extra visit runs loop exactly once more (count=3, extra_visits=1), then pauses at 3.
	e.resumeWith(&s4wave_flowgraph.ResumeFlowgraphRunRequest{
		ExtraVisits: map[string]uint32{"loop": 1},
	})
	e.waitFor("loop reaches 3 visits", func() bool {
		cur := e.readRun()
		return cur.GetState() == s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_PAUSED &&
			cur.GetVisits()["loop"].GetCount() == 3
	})
	run = e.readRun()
	if run.GetVisits()["loop"].GetExtraVisits() != 1 || run.GetPauseReason() != "step reached its bound of 3 visits" {
		t.Fatalf("loop after 1 extra visit: visits=%v reason=%q", run.GetVisits()["loop"], run.GetPauseReason())
	}

	// Another plain resume does not run a 4th visit.
	e.resume()
	run = e.readRun()
	if run.GetVisits()["loop"].GetCount() != 3 || len(run.GetActivations()) != 4 {
		t.Fatalf("loop reran on second plain resume: visits=%v activations=%d", run.GetVisits()["loop"], len(run.GetActivations()))
	}

	// Raising max_visits to 4 (plus 1 persisted extra visit = effective bound 5) runs 2 more times to 5.
	e.editGraph(&s4wave_flowgraph.UpdateFlowgraphRequest{
		SetNodes: map[string]*s4wave_flowgraph.FlowgraphNode{
			"loop": e.step([]string{"in"}, [2]string{"again", "exit"}, true, &s4wave_flowgraph.FlowgraphBound{MaxVisits: 4}),
		},
	})
	e.resume()
	e.waitFor("loop reaches 5 visits", func() bool {
		cur := e.readRun()
		return cur.GetState() == s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_PAUSED &&
			cur.GetVisits()["loop"].GetCount() == 5
	})
	if got := e.readRun().GetPauseReason(); got != "step reached its bound of 5 visits" {
		t.Fatalf("pause reason = %q, want bound of 5 visits", got)
	}
}

// TestStandingRunKeepPausedNewSourceStep verifies audit fix 1: adding a new
// effectful source Step to a standing run and resuming with KEEP_PAUSED writes
// the Step into PausedBranches instead of early-returning and letting advance
// execute it.
func TestStandingRunKeepPausedNewSourceStep(t *testing.T) {
	// Start a standing run with one event source feeding a pure Step.
	e := newEnv(t)
	fx := &fakeEffect{}
	e.tb.StaticResolver.AddFactory(fx)
	e.createGraph(map[string]*s4wave_flowgraph.FlowgraphNode{
		sourceID: sourceNode(),
		"a":      e.step([]string{"in"}, [2]string{"done", "none"}, true, nil),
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
	t.Cleanup(ref.Release)
	e.deliverStanding("", "c1", event("e1", ""))
	e.waitVisits(1)

	// Add a new effectful source Step (no connected inputs) and verify unapproved resume refuses.
	e.editGraph(&s4wave_flowgraph.UpdateFlowgraphRequest{
		SetNodes: map[string]*s4wave_flowgraph.FlowgraphNode{
			"newsrc": fx.step(e, nil, &s4wave_flowgraph.FlowgraphEffect{
				Kinds:   []s4wave_flowgraph.FlowgraphEffectKind{s4wave_flowgraph.FlowgraphEffectKind_FLOWGRAPH_EFFECT_KIND_EXTERNAL},
				Summary: "emit external startup webhook",
			}, nil),
		},
	})
	var resumeErr error
	e.exec(func(ctx context.Context, tx world.WorldState) error {
		resumeErr = flowgraph_run.ResumeRun(ctx, tx, key)
		return nil
	})
	if _, ok := errors.AsType[*flowgraph_run.EffectApprovalRequiredError](resumeErr); !ok {
		t.Fatalf("unapproved standing resume err = %v, want EffectApprovalRequiredError", resumeErr)
	}

	// Resume with KEEP_PAUSED on newsrc: the standing run repins and records newsrc paused.
	e.exec(func(ctx context.Context, tx world.WorldState) error {
		return flowgraph_run.ResumeRunWithOptions(ctx, tx, key, &s4wave_flowgraph.ResumeFlowgraphRunRequest{
			RunKey: key,
			EffectDecisions: map[string]s4wave_flowgraph.FlowgraphEffectDecision{
				"newsrc": s4wave_flowgraph.FlowgraphEffectDecision_FLOWGRAPH_EFFECT_DECISION_KEEP_PAUSED,
			},
		})
	})

	// Deliver another event so the controller advances on the new revision; newsrc runs zero times.
	e.deliverStanding("c1", "c2", event("e2", ""))
	e.waitVisits(2)
	if calls := fx.calls.Load(); calls != 0 {
		t.Fatalf("new effectful standing source ran %d times under KEEP_PAUSED, want 0", calls)
	}
	run := e.readStanding()
	if len(run.GetPausedBranches()) != 1 || run.GetPausedBranches()[0].GetNodeId() != "newsrc" {
		t.Fatalf("standing paused_branches = %v, want [newsrc]", run.GetPausedBranches())
	}
}

// TestKeepPausedKeyedStepHoldsAllReadyKeys verifies audit fix 2: when a keyed
// effectful Step has one paused key and another unpaused ready arrival key,
// KEEP_PAUSED parks every ready arrival key so none execute on resume.
func TestKeepPausedKeyedStepHoldsAllReadyKeys(t *testing.T) {
	// Build a fork with a failing pure Step and a keyed effectful Step.
	e := newEnv(t)
	fx := &fakeEffect{}
	fx.loseReply.Store(true)
	e.tb.StaticResolver.AddFactory(fx)
	badPure := e.step([]string{"in"}, [2]string{"ok", "no"}, true, nil)
	badPure.Ports[1].Name = "mismatch"
	keyedEffect := fx.step(e, []string{"in"}, &s4wave_flowgraph.FlowgraphEffect{
		Kinds: []s4wave_flowgraph.FlowgraphEffectKind{s4wave_flowgraph.FlowgraphEffectKind_FLOWGRAPH_EFFECT_KIND_EXTERNAL},
	}, nil)
	keyedEffect.GetStep().Keyed = true
	e.createGraph(map[string]*s4wave_flowgraph.FlowgraphNode{
		"start":  e.step(nil, [2]string{"go", "stop"}, true, nil),
		"pure":   badPure,
		"charge": keyedEffect,
	}, map[string]*s4wave_flowgraph.FlowgraphConnection{
		"s-p": connect("start", "go", "pure", "in"),
		"s-c": connect("start", "go", "charge", "in"),
	})
	e.startWorker()
	e.startRun()
	e.startController()
	e.waitRun(s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_PAUSED)
	if fx.calls.Load() != 1 {
		t.Fatalf("initial keyed effect calls = %d, want 1", fx.calls.Load())
	}

	// Queue a second ready arrival under key "k2" while only key "" is paused.
	e.writeRun(runKey, func(run *s4wave_flowgraph.FlowgraphRun) {
		var src *s4wave_flowgraph.FlowgraphArrival
		for _, arr := range run.GetArrivals() {
			if arr.GetNodeId() == "charge" {
				src = arr.CloneVT()
				break
			}
		}
		src.Key = "k2"
		run.Arrivals = append(run.Arrivals, src)
	})

	// Fix pure, allow replies, and resume with KEEP_PAUSED on charge: pure finishes
	// and neither key "" nor key "k2" executes on charge.
	fx.loseReply.Store(false)
	e.editGraph(&s4wave_flowgraph.UpdateFlowgraphRequest{
		SetNodes: map[string]*s4wave_flowgraph.FlowgraphNode{
			"pure": e.step([]string{"in"}, [2]string{"ok", "no"}, true, nil),
		},
	})
	e.resumeWith(&s4wave_flowgraph.ResumeFlowgraphRunRequest{
		EffectDecisions: map[string]s4wave_flowgraph.FlowgraphEffectDecision{
			"charge": s4wave_flowgraph.FlowgraphEffectDecision_FLOWGRAPH_EFFECT_DECISION_KEEP_PAUSED,
		},
	})
	e.waitFor("pure completed while all keyed charge branches stayed paused", func() bool {
		cur := e.readRun()
		return cur.GetState() == s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_PAUSED &&
			cur.GetVisits()["pure"].GetCount() == 2
	})
	if calls := fx.calls.Load(); calls != 1 {
		t.Fatalf("keyed effect calls after KEEP_PAUSED resume = %d, want 1", calls)
	}
	var heldKeys []string
	for _, branch := range e.readRun().GetPausedBranches() {
		if branch.GetNodeId() == "charge" {
			heldKeys = append(heldKeys, branch.GetKey())
		}
	}
	slices.Sort(heldKeys)
	if !slices.Equal(heldKeys, []string{"", "k2"}) {
		t.Fatalf("charge paused branch keys = %v, want [\"\" \"k2\"]", heldKeys)
	}
}

// TestGateHeldResumePreservesGateKeyAndRespectsKeepPaused verifies audit fix 3:
// a Step newly held by a closed FlowgraphGate records GateObjectKey so opening
// the gate auto-releases it, whereas KEEP_PAUSED on an effectful Step takes
// precedence over a closed gate and never auto-releases when the gate opens.
func TestGateHeldResumePreservesGateKeyAndRespectsKeepPaused(t *testing.T) {
	t.Run("newly gate-held step records GateObjectKey and wakes when gate opens", func(t *testing.T) {
		// Pause on a failing pure Step without a gate, then edit to fix it behind a closed gate.
		const gateKey = "gate/resume-closed"
		e := newEnv(t)
		bad := e.step(nil, [2]string{"ok", "no"}, true, nil)
		bad.Ports[0].Name = "mismatch"
		e.createGraph(map[string]*s4wave_flowgraph.FlowgraphNode{"a": bad}, nil)
		e.startWorker()
		e.startRun()
		e.startController()
		e.waitRun(s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_PAUSED)

		// Create the closed gate, attach it to the fixed Step, and resume.
		e.setGate(gateKey, false, "waiting for operator")
		fixed := e.step(nil, [2]string{"ok", "no"}, true, nil)
		fixed.GetStep().GateObjectKey = gateKey
		e.editGraph(&s4wave_flowgraph.UpdateFlowgraphRequest{
			SetNodes: map[string]*s4wave_flowgraph.FlowgraphNode{"a": fixed},
		})
		e.resume()

		// The paused branch preserves GateObjectKey so opening the gate releases it automatically.
		run := e.readRun()
		if len(run.GetPausedBranches()) != 1 || run.GetPausedBranches()[0].GetGateObjectKey() != gateKey {
			t.Fatalf("paused_branches = %v, want GateObjectKey %q", run.GetPausedBranches(), gateKey)
		}
		e.setGate(gateKey, true, "opened")
		run = e.waitRun(s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_COMPLETE)
		if run.GetVisits()["a"].GetCount() != 2 {
			t.Fatalf("a visits = %d, want 2", run.GetVisits()["a"].GetCount())
		}
	})

	t.Run("KEEP_PAUSED takes precedence over closed gate and never auto-releases", func(t *testing.T) {
		// Run an effectful Step that loses its reply beside a failing pure sibling.
		const gateKey = "gate/effect-closed"
		e := newEnv(t)
		fx := &fakeEffect{}
		fx.loseReply.Store(true)
		e.tb.StaticResolver.AddFactory(fx)
		badPure := e.step([]string{"in"}, [2]string{"ok", "no"}, true, nil)
		badPure.Ports[1].Name = "mismatch"
		e.createGraph(map[string]*s4wave_flowgraph.FlowgraphNode{
			"start": e.step(nil, [2]string{"go", "stop"}, true, nil),
			"pure":  badPure,
			"effect": fx.step(e, []string{"in"}, &s4wave_flowgraph.FlowgraphEffect{
				Kinds: []s4wave_flowgraph.FlowgraphEffectKind{s4wave_flowgraph.FlowgraphEffectKind_FLOWGRAPH_EFFECT_KIND_EXTERNAL},
			}, nil),
		}, map[string]*s4wave_flowgraph.FlowgraphConnection{
			"s-p": connect("start", "go", "pure", "in"),
			"s-e": connect("start", "go", "effect", "in"),
		})
		e.startWorker()
		e.startRun()
		e.startController()
		e.waitRun(s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_PAUSED)

		// Attach a closed gate to effect, fix pure, and resume with KEEP_PAUSED on effect.
		e.setGate(gateKey, false, "closed")
		fx.loseReply.Store(false)
		gatedEffect := fx.step(e, []string{"in"}, &s4wave_flowgraph.FlowgraphEffect{
			Kinds: []s4wave_flowgraph.FlowgraphEffectKind{s4wave_flowgraph.FlowgraphEffectKind_FLOWGRAPH_EFFECT_KIND_EXTERNAL},
		}, nil)
		gatedEffect.GetStep().GateObjectKey = gateKey
		e.editGraph(&s4wave_flowgraph.UpdateFlowgraphRequest{
			SetNodes: map[string]*s4wave_flowgraph.FlowgraphNode{
				"pure":   e.step([]string{"in"}, [2]string{"ok", "no"}, true, nil),
				"effect": gatedEffect,
			},
		})
		e.resumeWith(&s4wave_flowgraph.ResumeFlowgraphRunRequest{
			EffectDecisions: map[string]s4wave_flowgraph.FlowgraphEffectDecision{
				"effect": s4wave_flowgraph.FlowgraphEffectDecision_FLOWGRAPH_EFFECT_DECISION_KEEP_PAUSED,
			},
		})
		e.waitFor("pure completed while effect stayed KEEP_PAUSED", func() bool {
			cur := e.readRun()
			return cur.GetState() == s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_PAUSED &&
				cur.GetVisits()["pure"].GetCount() == 2
		})

		// GateObjectKey must be empty on the KEEP_PAUSED branch, so opening the gate does not run effect.
		run := e.readRun()
		if len(run.GetPausedBranches()) != 1 || run.GetPausedBranches()[0].GetGateObjectKey() != "" {
			t.Fatalf("KEEP_PAUSED branch = %v, want empty GateObjectKey", run.GetPausedBranches())
		}
		e.setGate(gateKey, true, "opened")
		e.exec(func(ctx context.Context, tx world.WorldState) error {
			// Re-read after an extra transaction so any gate watch event has time to settle.
			return nil
		})
		if calls := fx.calls.Load(); calls != 1 {
			t.Fatalf("effect ran %d times after gate opened under KEEP_PAUSED, want 1", calls)
		}
	})
}
