package flowgraph_run_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/s4wave/spacewave/db/world"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
	flowgraph_run "github.com/s4wave/spacewave/sdk/flowgraph/run"
)

// ruleNode builds a declarative rule Step node with input and output ports.
func ruleNode(params map[string]string, inputs, outputs []string) *s4wave_flowgraph.FlowgraphNode {
	ports := make([]*s4wave_flowgraph.FlowgraphPort, 0, len(inputs)+len(outputs))
	for _, name := range inputs {
		ports = append(ports, &s4wave_flowgraph.FlowgraphPort{
			Name:      name,
			Direction: s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_INPUT,
			TypeId:    "value",
		})
	}
	for _, name := range outputs {
		ports = append(ports, &s4wave_flowgraph.FlowgraphPort{
			Name:      name,
			Direction: s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_OUTPUT,
			TypeId:    "value",
		})
	}
	return &s4wave_flowgraph.FlowgraphNode{
		TypeId:     s4wave_flowgraph.StepNodeTypeID,
		Parameters: params,
		Ports:      ports,
		StepPresence: &s4wave_flowgraph.FlowgraphNode_Step{
			Step: &s4wave_flowgraph.FlowgraphStep{},
		},
	}
}

// TestPreviewRevisedRuleOnRecordingComparesActionsAndSendsNone verifies
// recording-based rule comparison: previewing a revised rule on a recording
// lists the exact actions old and new rules would take, sends zero actions to
// any output (verified with a call-counting fake output), leaves the live
// revision untouched, and reports the changelog rollback path back.
func TestPreviewRevisedRuleOnRecordingComparesActionsAndSendsNone(t *testing.T) {
	// Create the Flowgraph, then author the live safety threshold rule in its
	// own transaction so the changelog records the authored rule revision cleanly.
	e := newEnv(t, world_testbed.WithChangelog())
	e.exec(func(ctx context.Context, tx world.WorldState) error {
		_, _, err := tx.ApplyWorldOp(ctx, &s4wave_flowgraph.CreateFlowgraphOp{ObjectKey: graphKey, Name: "test"}, "")
		return err
	})
	baseRev := e.editGraph(&s4wave_flowgraph.UpdateFlowgraphRequest{
		SetNodes: map[string]*s4wave_flowgraph.FlowgraphNode{
			"guard": ruleNode(map[string]string{
				"rule.kind":           "threshold",
				"rule.attr":           "distance",
				"rule.op":             "lt",
				"rule.threshold":      "2.0",
				"rule.min_confidence": "0.8",
				"rule.action":         "slow",
				"rule.output":         "device/rover-1/drive",
			}, []string{"sample"}, []string{"action"}),
		},
	})

	// Build a recorded interval with three timestamped observations.
	events := []*s4wave_flowgraph.FlowgraphRecordingEvent{
		{
			EventId:          "rec-1",
			RecordedAtUnixMs: 1_700_000_001_000,
			SourceNode:       "guard",
			Kind:             s4wave_flowgraph.FlowgraphRecordingEventKind_FLOWGRAPH_RECORDING_EVENT_KIND_SAMPLE,
			Attributes:       map[string]string{"distance": "3.5", "confidence": "0.95"},
		},
		{
			EventId:          "rec-2",
			RecordedAtUnixMs: 1_700_000_002_000,
			SourceNode:       "guard",
			Kind:             s4wave_flowgraph.FlowgraphRecordingEventKind_FLOWGRAPH_RECORDING_EVENT_KIND_SAMPLE,
			Attributes:       map[string]string{"distance": "2.4", "confidence": "0.92"},
		},
		{
			EventId:          "rec-3",
			RecordedAtUnixMs: 1_700_000_003_000,
			SourceNode:       "guard",
			Kind:             s4wave_flowgraph.FlowgraphRecordingEventKind_FLOWGRAPH_RECORDING_EVENT_KIND_SAMPLE,
			Attributes:       map[string]string{"distance": "1.1", "confidence": "0.99"},
		},
	}

	// Propose a stricter revised rule: distance < 3.0 emits "stop".
	revisedEdit := &s4wave_flowgraph.UpdateFlowgraphRequest{
		ExpectedRevision: baseRev,
		SetNodes: map[string]*s4wave_flowgraph.FlowgraphNode{
			"guard": ruleNode(map[string]string{
				"rule.kind":           "threshold",
				"rule.attr":           "distance",
				"rule.op":             "lt",
				"rule.threshold":      "3.0",
				"rule.min_confidence": "0.8",
				"rule.action":         "stop",
				"rule.output":         "device/rover-1/drive",
			}, []string{"sample"}, []string{"action"}),
		},
	}

	// Preview via FlowgraphResourceService with a call-counting fake output wired.
	sink := newFakeActionSink()
	client := e.newFlowgraphClient()
	resp, err := client.PreviewFlowgraphRuleOnRecording(e.ctx, &s4wave_flowgraph.PreviewFlowgraphRuleOnRecordingRequest{
		CandidateEdit:            revisedEdit,
		RecordingKey:             "recording/bay-run-42",
		Events:                   events,
		RequirePortCompatibility: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Verify zero outputs were dispatched and the live graph stayed unchanged.
	if resp.GetOutputsDispatched() != 0 {
		t.Fatalf("outputs_dispatched = %d, want 0", resp.GetOutputsDispatched())
	}
	if sink.calls() != 0 {
		t.Fatalf("fake output calls during preview = %d, want 0", sink.calls())
	}
	if !resp.GetPermitted() || len(resp.GetRejectionReasons()) != 0 {
		t.Fatalf("permitted=%v reasons=%v, want permitted with zero rejections", resp.GetPermitted(), resp.GetRejectionReasons())
	}
	if resp.GetBaseRevision() != baseRev || resp.GetRetainedRevision() != baseRev {
		t.Fatalf("base=%d retained=%d, want %d", resp.GetBaseRevision(), resp.GetRetainedRevision(), baseRev)
	}
	if resp.GetRollbackSeqno() == 0 {
		t.Fatalf("rollback_seqno = 0, want changelog seqno for path back")
	}

	// Confirm the live graph still holds the old rule after preview.
	liveSnap, err := client.GetFlowgraph(e.ctx, &s4wave_flowgraph.GetFlowgraphRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if liveSnap.GetSnapshot().GetRevision() != baseRev {
		t.Fatalf("live revision after preview = %d, want %d", liveSnap.GetSnapshot().GetRevision(), baseRev)
	}
	if got := liveSnap.GetSnapshot().GetState().GetNodes()["guard"].GetParameters()["rule.action"]; got != "slow" {
		t.Fatalf("live rule.action after preview = %q, want slow", got)
	}

	// Verify old vs new action lists and per-event diffs.
	if len(resp.GetOldActions()) != 3 || len(resp.GetNewActions()) != 3 || len(resp.GetDiffs()) != 3 {
		t.Fatalf("lengths old=%d new=%d diffs=%d, want 3 each", len(resp.GetOldActions()), len(resp.GetNewActions()), len(resp.GetDiffs()))
	}
	for _, act := range append(resp.GetOldActions(), resp.GetNewActions()...) {
		if act.GetSent() {
			t.Fatalf("preview action %+v has sent=true, want false", act)
		}
	}
	if resp.GetOldActions()[1].GetStatus() != s4wave_flowgraph.FlowgraphRuleActionStatus_FLOWGRAPH_RULE_ACTION_STATUS_SUPPRESSED ||
		resp.GetNewActions()[1].GetStatus() != s4wave_flowgraph.FlowgraphRuleActionStatus_FLOWGRAPH_RULE_ACTION_STATUS_EMIT ||
		resp.GetNewActions()[1].GetActionKind() != "stop" {
		t.Fatalf("rec-2 old=%+v new=%+v, want old suppressed and new emit stop", resp.GetOldActions()[1], resp.GetNewActions()[1])
	}
	if resp.GetOldActions()[2].GetActionKind() != "slow" || resp.GetNewActions()[2].GetActionKind() != "stop" {
		t.Fatalf("rec-3 old=%q new=%q, want slow vs stop", resp.GetOldActions()[2].GetActionKind(), resp.GetNewActions()[2].GetActionKind())
	}
	if resp.GetDiffs()[0].GetChanged() || !resp.GetDiffs()[1].GetChanged() || !resp.GetDiffs()[2].GetChanged() {
		t.Fatalf("diff changed flags = [%v %v %v], want [false true true]",
			resp.GetDiffs()[0].GetChanged(), resp.GetDiffs()[1].GetChanged(), resp.GetDiffs()[2].GetChanged())
	}

	// Apply the permitted edit, confirm live dispatch reaches the output sink,
	// then restore the working revision using RollbackSeqno.
	upd, err := client.UpdateFlowgraph(e.ctx, revisedEdit)
	if err != nil {
		t.Fatal(err)
	}
	if upd.GetStale() {
		t.Fatalf("expected clean update, got stale")
	}
	e.exec(func(ctx context.Context, tx world.WorldState) error {
		dispatched, dispatchErr := flowgraph_run.DispatchLiveRule(ctx, tx, graphKey, events, sink, nil)
		if dispatchErr != nil {
			return dispatchErr
		}
		if len(dispatched) != 2 {
			t.Fatalf("live dispatched = %d, want 2 stop actions", len(dispatched))
		}
		return nil
	})
	if sink.calls() != 2 {
		t.Fatalf("fake output calls after live dispatch = %d, want 2", sink.calls())
	}
	for _, sent := range sink.actions() {
		if !sent.GetSent() || sent.GetActionKind() != "stop" {
			t.Fatalf("sent live action = %+v, want sent stop", sent)
		}
	}

	// Verify the recorded path back restores the original "slow" rule as a new revision.
	restored, err := client.RestoreFlowgraphRevision(e.ctx, &s4wave_flowgraph.RestoreFlowgraphRevisionRequest{
		TargetSeqno: resp.GetRollbackSeqno(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := restored.GetSnapshot().GetState().GetNodes()["guard"].GetParameters()["rule.action"]; got != "slow" {
		t.Fatalf("restored rule.action = %q, want slow", got)
	}
}

// TestPreviewSubgraphReplacementRejectsIncompleteTransferAndRetainsWorkingRevision
// verifies
// subgraph replacement rejection: replacing a transfer subgraph
// with one that has matching ports but acknowledges an incomplete transfer fails
// replay across interruption, duplicate, and corrupt inputs, rejects the
// replacement, retains the working revision, and sends zero outputs.
func TestPreviewSubgraphReplacementRejectsIncompleteTransferAndRetainsWorkingRevision(t *testing.T) {
	// Author the working transfer subgraph with ports in -> ack, reject.
	e := newEnv(t)
	workingRev := e.createGraph(map[string]*s4wave_flowgraph.FlowgraphNode{
		"transfer": ruleNode(map[string]string{
			"rule.kind":           "transfer",
			"rule.ack_incomplete": "false",
			"rule.accept_corrupt": "false",
			"rule.dedupe":         "true",
			"rule.output":         "device/loader-1/ack",
		}, []string{"in"}, []string{"ack", "reject"}),
	}, nil)

	// Propose a buggy replacement subgraph with identical boundary ports.
	buggyEdit := &s4wave_flowgraph.UpdateFlowgraphRequest{
		ExpectedRevision: workingRev,
		SetNodes: map[string]*s4wave_flowgraph.FlowgraphNode{
			"transfer": ruleNode(map[string]string{
				"rule.kind":           "transfer",
				"rule.ack_incomplete": "true",
				"rule.accept_corrupt": "true",
				"rule.dedupe":         "false",
				"rule.output":         "device/loader-1/ack",
			}, []string{"in"}, []string{"ack", "reject"}),
		},
	}

	// Replay normal, interrupted, duplicate, and corrupt transfer events.
	recording := []*s4wave_flowgraph.FlowgraphRecordingEvent{
		{
			EventId:          "tx-1",
			RecordedAtUnixMs: 1_700_000_010_000,
			SourceNode:       "transfer",
			Kind:             s4wave_flowgraph.FlowgraphRecordingEventKind_FLOWGRAPH_RECORDING_EVENT_KIND_SAMPLE,
			Payload:          []byte("complete-frame"),
			ExpectedBytes:    14,
		},
		{
			EventId:          "tx-2",
			RecordedAtUnixMs: 1_700_000_011_000,
			SourceNode:       "transfer",
			Kind:             s4wave_flowgraph.FlowgraphRecordingEventKind_FLOWGRAPH_RECORDING_EVENT_KIND_INTERRUPTION,
			Payload:          []byte("part"),
			ExpectedBytes:    100,
		},
		{
			EventId:          "tx-1",
			RecordedAtUnixMs: 1_700_000_012_000,
			SourceNode:       "transfer",
			Kind:             s4wave_flowgraph.FlowgraphRecordingEventKind_FLOWGRAPH_RECORDING_EVENT_KIND_DUPLICATE,
			Payload:          []byte("complete-frame"),
			ExpectedBytes:    14,
		},
		{
			EventId:          "tx-3",
			RecordedAtUnixMs: 1_700_000_013_000,
			SourceNode:       "transfer",
			Kind:             s4wave_flowgraph.FlowgraphRecordingEventKind_FLOWGRAPH_RECORDING_EVENT_KIND_CORRUPT,
			Payload:          []byte("corrupt-bytes"),
			ExpectedBytes:    13,
		},
	}

	sink := newFakeActionSink()
	client := e.newFlowgraphClient()
	resp, err := client.PreviewFlowgraphRuleOnRecording(e.ctx, &s4wave_flowgraph.PreviewFlowgraphRuleOnRecordingRequest{
		CandidateEdit:            buggyEdit,
		RecordingKey:             "recording/transfer-faults",
		Events:                   recording,
		RequirePortCompatibility: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Replacement must be rejected while keeping zero outputs dispatched.
	if resp.GetPermitted() {
		t.Fatalf("expected buggy replacement to be rejected, got permitted=true")
	}
	if resp.GetOutputsDispatched() != 0 || sink.calls() != 0 {
		t.Fatalf("outputs dispatched=%d sink=%d, want 0", resp.GetOutputsDispatched(), sink.calls())
	}
	if len(resp.GetRejectionReasons()) != 3 {
		t.Fatalf("rejection_reasons = %v, want 3 (interruption, duplicate, corrupt)", resp.GetRejectionReasons())
	}

	// Verify old rule safely handled all 4 events while new rule failed on faults.
	if resp.GetOldActions()[0].GetStatus() != s4wave_flowgraph.FlowgraphRuleActionStatus_FLOWGRAPH_RULE_ACTION_STATUS_EMIT ||
		resp.GetOldActions()[1].GetStatus() != s4wave_flowgraph.FlowgraphRuleActionStatus_FLOWGRAPH_RULE_ACTION_STATUS_REJECTED ||
		resp.GetOldActions()[2].GetStatus() != s4wave_flowgraph.FlowgraphRuleActionStatus_FLOWGRAPH_RULE_ACTION_STATUS_SUPPRESSED ||
		resp.GetOldActions()[3].GetStatus() != s4wave_flowgraph.FlowgraphRuleActionStatus_FLOWGRAPH_RULE_ACTION_STATUS_REJECTED {
		t.Fatalf("old actions = %+v", resp.GetOldActions())
	}
	if resp.GetNewActions()[1].GetStatus() != s4wave_flowgraph.FlowgraphRuleActionStatus_FLOWGRAPH_RULE_ACTION_STATUS_ACK_INCOMPLETE {
		t.Fatalf("new interruption action = %+v, want ACK_INCOMPLETE", resp.GetNewActions()[1])
	}
	for i := 1; i <= 3; i++ {
		if !resp.GetDiffs()[i].GetChanged() || resp.GetDiffs()[i].GetSafetyViolation() == "" {
			t.Fatalf("diff[%d] = %+v, want changed=true and safety_violation", i, resp.GetDiffs()[i])
		}
	}

	// Verify the working revision remains untouched in the World.
	liveSnap, err := client.GetFlowgraph(e.ctx, &s4wave_flowgraph.GetFlowgraphRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if liveSnap.GetSnapshot().GetRevision() != workingRev || resp.GetRetainedRevision() != workingRev {
		t.Fatalf("live=%d retained=%d, want working revision %d", liveSnap.GetSnapshot().GetRevision(), resp.GetRetainedRevision(), workingRev)
	}
	if got := liveSnap.GetSnapshot().GetState().GetNodes()["transfer"].GetParameters()["rule.ack_incomplete"]; got != "false" {
		t.Fatalf("live rule.ack_incomplete = %q, want false", got)
	}
}

// TestPreviewRuleOnRecordingPreparedRevisionAndPortMismatch verifies previewing
// a staged prepared revision, port-mismatch rejection, and unavailable error on
// withdrawn prepared revisions.
func TestPreviewRuleOnRecordingPreparedRevisionAndPortMismatch(t *testing.T) {
	// Author a live rule and stage a prepared revision with a changed port signature.
	e := newEnv(t)
	baseRev := e.createGraph(map[string]*s4wave_flowgraph.FlowgraphNode{
		"transfer": ruleNode(map[string]string{
			"rule.kind":           "transfer",
			"rule.ack_incomplete": "false",
		}, []string{"in"}, []string{"ack", "reject"}),
	}, nil)
	client := e.newFlowgraphClient()

	prepResp, err := client.PrepareFlowgraphRevision(e.ctx, &s4wave_flowgraph.PrepareFlowgraphRevisionRequest{
		PreparedId: "prep-port-drift",
		CallerId:   "rewrite",
		Summary:    "drops reject output port",
		Edit: &s4wave_flowgraph.UpdateFlowgraphRequest{
			ExpectedRevision: baseRev,
			SetNodes: map[string]*s4wave_flowgraph.FlowgraphNode{
				"transfer": ruleNode(map[string]string{
					"rule.kind":           "transfer",
					"rule.ack_incomplete": "false",
				}, []string{"in"}, []string{"ack"}),
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if prepResp.GetStale() {
		t.Fatalf("prepare unexpectedly stale")
	}

	// Previewing with RequirePortCompatibility flags the boundary port mismatch.
	prevResp, err := client.PreviewFlowgraphRuleOnRecording(e.ctx, &s4wave_flowgraph.PreviewFlowgraphRuleOnRecordingRequest{
		CandidateRevisionId:      "prep-port-drift",
		RequirePortCompatibility: true,
		Events: []*s4wave_flowgraph.FlowgraphRecordingEvent{
			{
				EventId:       "ok-1",
				SourceNode:    "transfer",
				Kind:          s4wave_flowgraph.FlowgraphRecordingEventKind_FLOWGRAPH_RECORDING_EVENT_KIND_SAMPLE,
				Payload:       []byte("hello"),
				ExpectedBytes: 5,
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if prevResp.GetPermitted() || prevResp.GetOutputsDispatched() != 0 {
		t.Fatalf("expected port mismatch rejection with 0 dispatched, got permitted=%v dispatched=%d",
			prevResp.GetPermitted(), prevResp.GetOutputsDispatched())
	}
	if len(prevResp.GetRejectionReasons()) == 0 || !strings.Contains(prevResp.GetRejectionReasons()[0], "boundary ports") {
		t.Fatalf("rejection_reasons = %v, want boundary port mismatch", prevResp.GetRejectionReasons())
	}

	// Withdrawing the prepared revision makes rule preview report it unavailable.
	if _, err := client.WithdrawFlowgraphPreparedRevision(e.ctx, &s4wave_flowgraph.WithdrawFlowgraphPreparedRevisionRequest{
		PreparedId: "prep-port-drift",
	}); err != nil {
		t.Fatal(err)
	}
	e.exec(func(ctx context.Context, tx world.WorldState) error {
		_, prevErr := flowgraph_run.PreviewRuleOnRecording(ctx, tx, e.tb.Bus, e.tb.EngineID, graphKey, &s4wave_flowgraph.PreviewFlowgraphRuleOnRecordingRequest{
			CandidateRevisionId: "prep-port-drift",
		})
		unavail, ok := errors.AsType[*s4wave_flowgraph.RevisionUnavailableError](prevErr)
		if !ok {
			t.Fatalf("err = %v, want *RevisionUnavailableError", prevErr)
		}
		if unavail.PreparedRevisionID != "prep-port-drift" || unavail.ActiveRevision != baseRev {
			t.Fatalf("unavailable = %+v, want prep-port-drift active=%d", unavail, baseRev)
		}
		return nil
	})
}
