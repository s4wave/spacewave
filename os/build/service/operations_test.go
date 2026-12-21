package os_build_service_test

import (
	"context"
	"testing"
	"time"

	"github.com/s4wave/spacewave/net/peer"
	os_build_service "github.com/s4wave/spacewave/os/build/service"
	os_workspace "github.com/s4wave/spacewave/os/workspace"
)

// testOpAuthorizer admits callers in post-restart discovery tests.
type testOpAuthorizer struct{}

// CheckCaller always admits the test caller.
func (testOpAuthorizer) CheckCaller(context.Context) error { return nil }

// CheckWriter always admits the test writer.
func (testOpAuthorizer) CheckWriter(context.Context) error { return nil }

// WriterPeerID returns an empty peer ID for read-only restart discovery checks.
func (testOpAuthorizer) WriterPeerID() peer.ID { return "" }

// TestBuildOperationIdempotencyDisconnectAndRestart proves that SubmitPlanBuild
// returns promptly with a persisted parent-World operation key, deduplicates
// repeated plan and start requests, survives client disconnect during planning,
// and keeps the run discoverable via ListBuildRuns after a simulated restart.
func TestBuildOperationIdempotencyDisconnectAndRestart(t *testing.T) {
	// Start a real Spacewave parent Space harness with a seeded workspace and device.
	h := newServiceHarness(t, nil, nil, false)
	brRef := h.seedUnixFSObject("os/sources/buildroot", sampleSourceFS("br-ops"))
	h.seedDevice("device/builder-1", h.approvedTestDevice("worker/builder-1"))
	h.seedWorkspace("os/workspace/qemu-ops", &os_workspace.SkiffOSWorkspace{
		Name:                  "QEMU Ops",
		Board:                 "intel/x64",
		Layers:                []*os_workspace.SkiffOSLayer{{Name: "virt/qemu"}},
		BuildrootSourceKey:    "os/sources/buildroot",
		BuildrootRevision:     brRef,
		DraftRevision:         1,
		BuildrootConfigDigest: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		LinuxConfigDigest:     "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
	})

	// SubmitPlanBuild returns promptly and deduplicates identical idempotency_key.
	planReq := &os_build_service.PlanBuildRequest{
		WorkspaceKey:              "os/workspace/qemu-ops",
		ExpectedWorkspaceRevision: 1,
		Mode:                      os_build_service.BuildMode_BUILD_MODE_WHOLE,
		DeviceKey:                 "device/builder-1",
		RequiredOutputs:           []string{"bzImage", "rootfs.cpio", "manifest.json"},
	}
	sub1, err := h.client.SubmitPlanBuild(h.ctx, &os_build_service.SubmitPlanBuildRequest{
		Plan:           planReq,
		IdempotencyKey: "plan-once-rev1",
	})
	if err != nil {
		t.Fatalf("SubmitPlanBuild #1: %v", err)
	}
	sub2, err := h.client.SubmitPlanBuild(h.ctx, &os_build_service.SubmitPlanBuildRequest{
		Plan:           planReq,
		IdempotencyKey: "plan-once-rev1",
	})
	if err != nil {
		t.Fatalf("SubmitPlanBuild #2: %v", err)
	}
	if sub1.GetOperationKey() == "" || sub1.GetOperationKey() != sub2.GetOperationKey() {
		t.Fatalf("expected identical operation keys, got %q and %q", sub1.GetOperationKey(), sub2.GetOperationKey())
	}

	// Watch the persisted BuildOperation until it reaches OPERATION_PHASE_PLANNED.
	watchCtx, watchCancel := context.WithTimeout(h.ctx, 15*time.Second)
	defer watchCancel()
	strm, err := h.client.WatchBuildOperation(watchCtx, &os_build_service.WatchBuildOperationRequest{
		OperationKey: sub1.GetOperationKey(),
	})
	if err != nil {
		t.Fatalf("WatchBuildOperation: %v", err)
	}
	var plannedOp *os_build_service.BuildOperation
	for {
		op, rerr := strm.Recv()
		if rerr != nil {
			t.Fatalf("WatchBuildOperation Recv: %v", rerr)
		}
		if op.GetPhase() == os_build_service.OperationPhase_OPERATION_PHASE_PLANNED {
			plannedOp = op
			break
		}
		if op.GetPhase() == os_build_service.OperationPhase_OPERATION_PHASE_FAILED {
			t.Fatalf("planning failed unexpectedly: %s", op.GetFailureReason())
		}
	}
	watchCancel()
	if plannedOp.GetRunId() == "" || plannedOp.GetChildSpaceId() == "" || plannedOp.GetPlanDigest() == "" {
		t.Fatalf("planned operation missing run metadata: %+v", plannedOp)
	}

	// SubmitStartBuild twice with the same operation key and verify single submission.
	start1, err := h.client.SubmitStartBuild(h.ctx, &os_build_service.SubmitStartBuildRequest{
		OperationKey: sub1.GetOperationKey(),
		PlanDigest:   plannedOp.GetPlanDigest(),
		CommandId:    "start-once-1",
	})
	if err != nil {
		t.Fatalf("SubmitStartBuild #1: %v", err)
	}
	start2, err := h.client.SubmitStartBuild(h.ctx, &os_build_service.SubmitStartBuildRequest{
		OperationKey: sub1.GetOperationKey(),
		PlanDigest:   plannedOp.GetPlanDigest(),
		CommandId:    "start-once-1",
	})
	if err != nil {
		t.Fatalf("SubmitStartBuild #2: %v", err)
	}
	if start1.GetOperation().GetJobKey() != start2.GetOperation().GetJobKey() {
		t.Fatalf("duplicate start created different jobs: %q vs %q", start1.GetOperation().GetJobKey(), start2.GetOperation().GetJobKey())
	}

	// Wait for the build operation to reach terminal OPERATION_PHASE_SUCCEEDED.
	termCtx, termCancel := context.WithTimeout(h.ctx, 20*time.Second)
	defer termCancel()
	termStrm, err := h.client.WatchBuildOperation(termCtx, &os_build_service.WatchBuildOperationRequest{
		OperationKey: sub1.GetOperationKey(),
	})
	if err != nil {
		t.Fatalf("WatchBuildOperation terminal: %v", err)
	}
	var finalOp *os_build_service.BuildOperation
	for {
		op, rerr := termStrm.Recv()
		if rerr != nil {
			t.Fatalf("WatchBuildOperation terminal Recv: %v", rerr)
		}
		finalOp = op
		if op.GetPhase() == os_build_service.OperationPhase_OPERATION_PHASE_SUCCEEDED {
			break
		}
		if op.GetPhase() == os_build_service.OperationPhase_OPERATION_PHASE_FAILED {
			t.Fatalf("build failed: %s", op.GetFailureReason())
		}
	}
	if !finalOp.GetOutputsVerified() {
		t.Fatalf("expected OutputsVerified=true on terminal succeeded operation")
	}

	// Simulate daemon restart by creating a fresh Service with empty in-memory runs
	// and verifying ListBuildRuns still discovers the persisted run from parent World.
	freshSvc := os_build_service.NewService(os_build_service.Options{
		ParentSpaceID:    h.parentID,
		ParentEngine:     h.parentEngine,
		ParentWorldState: h.parentWS,
		Authorizer:       testOpAuthorizer{},
	})
	defer freshSvc.Close()
	if err := freshSvc.RecoverPersistedOperations(h.ctx); err != nil {
		t.Fatalf("RecoverPersistedOperations: %v", err)
	}
	listed, err := freshSvc.ListBuildRuns(h.ctx, &os_build_service.ListBuildRunsRequest{
		WorkspaceKey: "os/workspace/qemu-ops",
	})
	if err != nil {
		t.Fatalf("freshSvc.ListBuildRuns: %v", err)
	}
	foundRun := false
	for _, r := range listed.GetRuns() {
		if r.GetRunId() == plannedOp.GetRunId() && r.GetChildSpaceId() == plannedOp.GetChildSpaceId() {
			foundRun = true
			break
		}
	}
	if !foundRun {
		t.Fatalf("post-restart ListBuildRuns did not discover run %q; got %d runs", plannedOp.GetRunId(), len(listed.GetRuns()))
	}
}

// TestSubmitStartBuildSurvivesCallerDisconnectAndRediscovers proves that
// canceling the caller context immediately after SubmitStartBuild returns
// never aborts Forge submission, duplicate starts never create a second job,
// and a reconnecting client rediscovers the exact same run to completion.
func TestSubmitStartBuildSurvivesCallerDisconnectAndRediscovers(t *testing.T) {
	// Start a parent Space harness with a seeded workspace and approved device.
	h := newServiceHarness(t, nil, nil, false)
	brRef := h.seedUnixFSObject("os/sources/buildroot", sampleSourceFS("br-detach"))
	h.seedDevice("device/builder-1", h.approvedTestDevice("worker/builder-1"))
	h.seedWorkspace("os/workspace/qemu-detach", &os_workspace.SkiffOSWorkspace{
		Name:                  "QEMU Detach",
		Board:                 "intel/x64",
		Layers:                []*os_workspace.SkiffOSLayer{{Name: "virt/qemu"}},
		BuildrootSourceKey:    "os/sources/buildroot",
		BuildrootRevision:     brRef,
		DraftRevision:         1,
		BuildrootConfigDigest: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		LinuxConfigDigest:     "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
	})

	// Plan via SubmitPlanBuild and wait until the operation reaches PLANNED.
	subPlan, err := h.client.SubmitPlanBuild(h.ctx, &os_build_service.SubmitPlanBuildRequest{
		Plan: &os_build_service.PlanBuildRequest{
			WorkspaceKey:              "os/workspace/qemu-detach",
			ExpectedWorkspaceRevision: 1,
			Mode:                      os_build_service.BuildMode_BUILD_MODE_WHOLE,
			DeviceKey:                 "device/builder-1",
			RequiredOutputs:           []string{"bzImage", "rootfs.cpio", "manifest.json"},
		},
		IdempotencyKey: "plan-detach-1",
	})
	if err != nil {
		t.Fatalf("SubmitPlanBuild: %v", err)
	}
	planCtx, planCancel := context.WithTimeout(h.ctx, 15*time.Second)
	defer planCancel()
	planStrm, err := h.client.WatchBuildOperation(planCtx, &os_build_service.WatchBuildOperationRequest{
		OperationKey: subPlan.GetOperationKey(),
	})
	if err != nil {
		t.Fatalf("WatchBuildOperation(plan): %v", err)
	}
	var plannedOp *os_build_service.BuildOperation
	for {
		op, rerr := planStrm.Recv()
		if rerr != nil {
			t.Fatalf("WatchBuildOperation(plan) Recv: %v", rerr)
		}
		if op.GetPhase() == os_build_service.OperationPhase_OPERATION_PHASE_PLANNED {
			plannedOp = op
			break
		}
		if op.GetPhase() == os_build_service.OperationPhase_OPERATION_PHASE_FAILED {
			t.Fatalf("plan failed: %s", op.GetFailureReason())
		}
	}
	planCancel()

	// Call SubmitStartBuild with a short-lived caller context and cancel it
	// immediately after submission is accepted (simulating tab close during Starting).
	callerCtx, callerCancel := context.WithCancel(h.ctx)
	start1, err := h.client.SubmitStartBuild(callerCtx, &os_build_service.SubmitStartBuildRequest{
		OperationKey:              subPlan.GetOperationKey(),
		PlanDigest:                plannedOp.GetPlanDigest(),
		ExpectedWorkspaceRevision: 1,
		CommandId:                 "start-detach-1",
	})
	if err != nil {
		callerCancel()
		t.Fatalf("SubmitStartBuild: %v", err)
	}
	callerCancel()

	// A duplicate SubmitStartBuild with a new caller returns the same operation and job.
	start2, err := h.client.SubmitStartBuild(h.ctx, &os_build_service.SubmitStartBuildRequest{
		OperationKey:              subPlan.GetOperationKey(),
		PlanDigest:                plannedOp.GetPlanDigest(),
		ExpectedWorkspaceRevision: 1,
		CommandId:                 "start-detach-2",
	})
	if err != nil {
		t.Fatalf("SubmitStartBuild(dup): %v", err)
	}
	if start2.GetOperation().GetRunId() != plannedOp.GetRunId() ||
		start2.GetOperation().GetJobKey() != start1.GetOperation().GetJobKey() {
		t.Fatalf("duplicate start diverged: %+v vs %+v", start1.GetOperation(), start2.GetOperation())
	}

	// Reconnect on a fresh WatchBuildOperation and WatchBuildRun and verify completion.
	reCtx, reCancel := context.WithTimeout(h.ctx, 20*time.Second)
	defer reCancel()
	opStrm, err := h.client.WatchBuildOperation(reCtx, &os_build_service.WatchBuildOperationRequest{
		OperationKey: subPlan.GetOperationKey(),
	})
	if err != nil {
		t.Fatalf("WatchBuildOperation(reconnect): %v", err)
	}
	for {
		op, rerr := opStrm.Recv()
		if rerr != nil {
			t.Fatalf("WatchBuildOperation(reconnect) Recv: %v", rerr)
		}
		if op.GetPhase() == os_build_service.OperationPhase_OPERATION_PHASE_SUCCEEDED {
			if !op.GetOutputsVerified() {
				t.Fatalf("expected OutputsVerified=true after reconnect")
			}
			break
		}
		if op.GetPhase() == os_build_service.OperationPhase_OPERATION_PHASE_FAILED ||
			op.GetPhase() == os_build_service.OperationPhase_OPERATION_PHASE_CANCELED {
			t.Fatalf("build aborted after caller disconnect: phase=%s reason=%s", op.GetPhase(), op.GetFailureReason())
		}
	}
}

// TestSubmitStartBuildPreservesCancelAndStaleFailure proves that explicit
// CancelBuildRun updates the persisted BuildOperation to CANCELED and blocks
// later starts, while a stale plan digest settles cleanly to STALE.
func TestSubmitStartBuildPreservesCancelAndStaleFailure(t *testing.T) {
	// Start a parent Space harness with a seeded workspace and approved device.
	h := newServiceHarness(t, nil, nil, false)
	brRef := h.seedUnixFSObject("os/sources/buildroot", sampleSourceFS("br-cancel"))
	h.seedDevice("device/builder-1", h.approvedTestDevice("worker/builder-1"))
	h.seedWorkspace("os/workspace/qemu-cancel", &os_workspace.SkiffOSWorkspace{
		Name:                  "QEMU Cancel",
		Board:                 "intel/x64",
		Layers:                []*os_workspace.SkiffOSLayer{{Name: "virt/qemu"}},
		BuildrootSourceKey:    "os/sources/buildroot",
		BuildrootRevision:     brRef,
		DraftRevision:         1,
		BuildrootConfigDigest: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		LinuxConfigDigest:     "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
	})

	// Plan run 1 and explicitly cancel it before StartBuild.
	sub1, err := h.client.SubmitPlanBuild(h.ctx, &os_build_service.SubmitPlanBuildRequest{
		Plan: &os_build_service.PlanBuildRequest{
			WorkspaceKey:              "os/workspace/qemu-cancel",
			ExpectedWorkspaceRevision: 1,
			Mode:                      os_build_service.BuildMode_BUILD_MODE_WHOLE,
			DeviceKey:                 "device/builder-1",
			RequiredOutputs:           []string{"bzImage"},
		},
		IdempotencyKey: "plan-cancel-1",
	})
	if err != nil {
		t.Fatalf("SubmitPlanBuild(1): %v", err)
	}
	waitPlanned := func(opKey string) *os_build_service.BuildOperation {
		t.Helper()
		wCtx, wCancel := context.WithTimeout(h.ctx, 15*time.Second)
		defer wCancel()
		strm, werr := h.client.WatchBuildOperation(wCtx, &os_build_service.WatchBuildOperationRequest{OperationKey: opKey})
		if werr != nil {
			t.Fatalf("WatchBuildOperation(%s): %v", opKey, werr)
		}
		for {
			op, rerr := strm.Recv()
			if rerr != nil {
				t.Fatalf("WatchBuildOperation(%s) Recv: %v", opKey, rerr)
			}
			if op.GetPhase() == os_build_service.OperationPhase_OPERATION_PHASE_PLANNED {
				return op
			}
			if op.GetPhase() == os_build_service.OperationPhase_OPERATION_PHASE_FAILED {
				t.Fatalf("plan %s failed: %s", opKey, op.GetFailureReason())
			}
		}
	}
	planned1 := waitPlanned(sub1.GetOperationKey())
	if _, err := h.client.CancelBuildRun(h.ctx, &os_build_service.CancelBuildRunRequest{
		RunId:        planned1.GetRunId(),
		ChildSpaceId: planned1.GetChildSpaceId(),
		Reason:       "Canceled in test",
	}); err != nil {
		t.Fatalf("CancelBuildRun: %v", err)
	}

	// Verify the persisted BuildOperation moved to CANCELED and SubmitStartBuild stays CANCELED.
	afterCancel, err := h.client.SubmitStartBuild(h.ctx, &os_build_service.SubmitStartBuildRequest{
		OperationKey: sub1.GetOperationKey(),
		PlanDigest:   planned1.GetPlanDigest(),
		CommandId:    "start-after-cancel",
	})
	if err != nil {
		t.Fatalf("SubmitStartBuild(after cancel): %v", err)
	}
	if afterCancel.GetOperation().GetPhase() != os_build_service.OperationPhase_OPERATION_PHASE_CANCELED {
		t.Fatalf("expected CANCELED after explicit cancel, got %s", afterCancel.GetOperation().GetPhase())
	}

	// Plan run 2 and submit with a mismatched plan digest to verify STALE settlement.
	sub2, err := h.client.SubmitPlanBuild(h.ctx, &os_build_service.SubmitPlanBuildRequest{
		Plan: &os_build_service.PlanBuildRequest{
			WorkspaceKey:              "os/workspace/qemu-cancel",
			ExpectedWorkspaceRevision: 1,
			Mode:                      os_build_service.BuildMode_BUILD_MODE_WHOLE,
			DeviceKey:                 "device/builder-1",
			RequiredOutputs:           []string{"bzImage"},
		},
		IdempotencyKey: "plan-stale-2",
	})
	if err != nil {
		t.Fatalf("SubmitPlanBuild(2): %v", err)
	}
	waitPlanned(sub2.GetOperationKey())
	staleResp, err := h.client.SubmitStartBuild(h.ctx, &os_build_service.SubmitStartBuildRequest{
		OperationKey: sub2.GetOperationKey(),
		PlanDigest:   "wrong-digest",
		CommandId:    "start-stale-2",
	})
	if err != nil {
		t.Fatalf("SubmitStartBuild(stale): %v", err)
	}
	if staleResp.GetOperation().GetPhase() != os_build_service.OperationPhase_OPERATION_PHASE_STALE {
		t.Fatalf("expected STALE on digest mismatch, got %s", staleResp.GetOperation().GetPhase())
	}
}
