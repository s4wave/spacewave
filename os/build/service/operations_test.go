package os_build_service_test

import (
	"context"
	"testing"
	"time"

	"github.com/aperturerobotics/starpc/srpc"
	resource_space "github.com/s4wave/spacewave/core/resource/space"
	"github.com/s4wave/spacewave/db/world"
	"github.com/s4wave/spacewave/net/peer"
	os_build "github.com/s4wave/spacewave/os/build"
	os_build_service "github.com/s4wave/spacewave/os/build/service"
	os_workspace "github.com/s4wave/spacewave/os/workspace"
)

// foreignHostAuthorizer simulates a writable mount on a different host peer ID.
type foreignHostAuthorizer struct {
	// peerID is the foreign host's peer ID.
	peerID peer.ID
}

// CheckCaller admits callers on the foreign host.
func (foreignHostAuthorizer) CheckCaller(context.Context) error { return nil }

// CheckWriter admits writers on the foreign host.
func (foreignHostAuthorizer) CheckWriter(context.Context) error { return nil }

// WriterPeerID returns the foreign host's peer ID.
func (a foreignHostAuthorizer) WriterPeerID() peer.ID { return a.peerID }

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

// TestRestartSettlesOrphanedRunningRunWithoutHanging proves that closing the
// OSBuildService while a Forge build task is RUNNING (stopping its ephemeral
// per-run worker and task_controller) causes a fresh OSBuildService on restart
// to settle the persisted BuildOperation to WORKER_LOST, report
// RUN_PHASE_WORKER_LOST immediately on WatchBuildRun reconnect instead of
// hanging in RUNNING, and allow CancelBuildRun to settle CANCELED without
// blocking on a dead task_controller.
func TestRestartSettlesOrphanedRunningRunWithoutHanging(t *testing.T) {
	// Start a harness with a blocking sandbox runtime so the run stays RUNNING across restart.
	blockCh := make(chan struct{})
	defer close(blockCh)
	startedCh := make(chan string, 4)
	rt := newScriptedRuntime(defaultWholeScriptedHandler)
	rt.blockCh = blockCh
	rt.startedCh = startedCh

	// Seed the workspace and approved build device in the parent Space.
	h := newServiceHarness(t, rt, nil, false)
	brRef := h.seedUnixFSObject("os/sources/buildroot", sampleSourceFS("br-restart-orphan"))
	h.seedDevice("device/builder-1", h.approvedTestDevice("worker/builder-1"))
	h.seedWorkspace("os/workspace/qemu-restart-orphan", &os_workspace.SkiffOSWorkspace{
		Name:                  "QEMU Restart Orphan",
		Board:                 "intel/x64",
		Layers:                []*os_workspace.SkiffOSLayer{{Name: "virt/qemu"}},
		BuildrootSourceKey:    "os/sources/buildroot",
		BuildrootRevision:     brRef,
		DraftRevision:         1,
		BuildrootConfigDigest: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		LinuxConfigDigest:     "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
	})

	// Submit a plan and wait for OPERATION_PHASE_PLANNED.
	subPlan, err := h.client.SubmitPlanBuild(h.ctx, &os_build_service.SubmitPlanBuildRequest{
		Plan: &os_build_service.PlanBuildRequest{
			WorkspaceKey:              "os/workspace/qemu-restart-orphan",
			ExpectedWorkspaceRevision: 1,
			Mode:                      os_build_service.BuildMode_BUILD_MODE_WHOLE,
			DeviceKey:                 "device/builder-1",
			RequiredOutputs:           []string{"bzImage", "rootfs.cpio", "manifest.json"},
		},
		IdempotencyKey: "plan-restart-orphan-1",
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

	// Start the build and wait until the sandbox task is actively RUNNING.
	if _, err := h.client.SubmitStartBuild(h.ctx, &os_build_service.SubmitStartBuildRequest{
		OperationKey: subPlan.GetOperationKey(),
		PlanDigest:   plannedOp.GetPlanDigest(),
		CommandId:    "start-restart-orphan-1",
	}); err != nil {
		t.Fatalf("SubmitStartBuild: %v", err)
	}
	select {
	case <-startedCh:
	case <-time.After(15 * time.Second):
		t.Fatalf("timed out waiting for task execution to start")
	}

	// Wait until the persisted BuildOperation reaches OPERATION_PHASE_RUNNING.
	runCtx, runCancel := context.WithTimeout(h.ctx, 15*time.Second)
	defer runCancel()
	runStrm, err := h.client.WatchBuildOperation(runCtx, &os_build_service.WatchBuildOperationRequest{
		OperationKey: subPlan.GetOperationKey(),
	})
	if err != nil {
		t.Fatalf("WatchBuildOperation(running): %v", err)
	}
	for {
		op, rerr := runStrm.Recv()
		if rerr != nil {
			t.Fatalf("WatchBuildOperation(running) Recv: %v", rerr)
		}
		if op.GetPhase() == os_build_service.OperationPhase_OPERATION_PHASE_RUNNING {
			break
		}
	}

	// Simulate a real daemon restart by closing the first SpaceResource and its OSBuildService,
	// which kills the ephemeral child Space Forge worker and task_controller.
	h.spaceRes.Close()

	// Mount a fresh SpaceResource + OSBuildService on the same parent Space.
	freshRes := resource_space.NewSpaceResourceWithSessionPeerID(
		h.tb.Logger,
		h.tb.Bus,
		h.parentSpace,
		h.tb.Volume.GetPeerID().String(),
	)
	t.Cleanup(freshRes.Close)
	restarted := os_build_service.NewSRPCOSBuildServiceClient(
		srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(freshRes.GetMux()))),
	)

	// Verify startup recovery settles the orphaned RUNNING operation to WORKER_LOST.
	recCtx, recCancel := context.WithTimeout(h.ctx, 10*time.Second)
	defer recCancel()
	recStrm, err := restarted.WatchBuildOperation(recCtx, &os_build_service.WatchBuildOperationRequest{
		OperationKey: subPlan.GetOperationKey(),
	})
	if err != nil {
		t.Fatalf("WatchBuildOperation(post-restart): %v", err)
	}
	var recoveredOp *os_build_service.BuildOperation
	for {
		op, rerr := recStrm.Recv()
		if rerr != nil {
			t.Fatalf("WatchBuildOperation(post-restart) Recv: %v", rerr)
		}
		if op.GetPhase() == os_build_service.OperationPhase_OPERATION_PHASE_WORKER_LOST {
			recoveredOp = op
			break
		}
	}
	if recoveredOp.GetRecoveryHint() == "" {
		t.Fatalf("expected non-empty recovery hint on WORKER_LOST operation")
	}

	// Verify WatchBuildRun reconnect on the orphaned child Space returns WORKER_LOST immediately.
	lostAt := time.Now().UTC().Truncate(time.Second).Add(2 * time.Hour)
	h.setNow(lostAt)
	wCtx, wCancel := context.WithTimeout(h.ctx, 10*time.Second)
	defer wCancel()
	reconnSnap := drainWatchToTerminal(t, wCtx, restarted, &os_build_service.WatchBuildRunRequest{
		RunId:        plannedOp.GetRunId(),
		ChildSpaceId: plannedOp.GetChildSpaceId(),
	})
	if reconnSnap.GetPhase() != os_build_service.RunPhase_RUN_PHASE_WORKER_LOST {
		t.Fatalf("post-restart WatchBuildRun phase=%s, want RUN_PHASE_WORKER_LOST", reconnSnap.GetPhase())
	}
	if reconnSnap.GetWorkerLost() == nil {
		t.Fatalf("expected RunOutcomeWorkerLost populated on post-restart snapshot")
	}
	if got := reconnSnap.GetUpdatedAt().AsTime(); !got.Equal(lostAt) {
		t.Fatalf("worker lost UpdatedAt = %v, want detection time %v", got, lostAt)
	}

	// Verify a later reconnect repeats the recorded loss time.
	h.setNow(lostAt.Add(3 * time.Hour))
	again := drainWatchToTerminal(t, wCtx, restarted, &os_build_service.WatchBuildRunRequest{
		RunId:        plannedOp.GetRunId(),
		ChildSpaceId: plannedOp.GetChildSpaceId(),
	})
	if got := again.GetUpdatedAt().AsTime(); again.GetPhase() != os_build_service.RunPhase_RUN_PHASE_WORKER_LOST || !got.Equal(lostAt) {
		t.Fatalf("second reconnect phase=%s UpdatedAt=%v, want WORKER_LOST at %v", again.GetPhase(), got, lostAt)
	}

	// Verify CancelBuildRun on the orphaned dead-worker run settles to CANCELED without hanging.
	cCtx, cCancel := context.WithTimeout(h.ctx, 10*time.Second)
	defer cCancel()
	canceled, err := restarted.CancelBuildRun(cCtx, &os_build_service.CancelBuildRunRequest{
		RunId:        plannedOp.GetRunId(),
		ChildSpaceId: plannedOp.GetChildSpaceId(),
		Reason:       "cancel orphaned run after restart",
	})
	if err != nil {
		t.Fatalf("post-restart CancelBuildRun(orphaned) failed: %v", err)
	}
	if canceled.GetSnapshot().GetPhase() != os_build_service.RunPhase_RUN_PHASE_CANCELED {
		t.Fatalf("post-restart CancelBuildRun(orphaned) phase=%s, want RUN_PHASE_CANCELED", canceled.GetSnapshot().GetPhase())
	}
	if got, want := canceled.GetSnapshot().GetUpdatedAt().AsTime(), h.now(); !got.Equal(want) {
		t.Fatalf("orphan cancel UpdatedAt = %v, want cancellation time %v", got, want)
	}
}

// TestSecondWritableMountAndForeignHostNeverClobberActiveWork proves that:
//  1. Mounting a second writable SpaceResource on the same Space while a
//     SubmitPlanBuild or SubmitStartBuild/RUNNING build is active never triggers
//     recovery or clobbers the active operation.
//  2. A foreign host (different peer ID) calling RecoverPersistedOperations
//     never mutates operations owned by another host.
//  3. A sibling Service in the same process watching a live run does not
//     falsely declare RUN_PHASE_WORKER_LOST.
func TestSecondWritableMountAndForeignHostNeverClobberActiveWork(t *testing.T) {
	// Start a harness with a blocking runtime so the run remains RUNNING during sibling mounts.
	blockCh := make(chan struct{})
	defer close(blockCh)
	startedCh := make(chan string, 4)
	rt := newScriptedRuntime(defaultWholeScriptedHandler)
	rt.blockCh = blockCh
	rt.startedCh = startedCh

	// Seed the workspace and approved build device in the parent Space.
	h := newServiceHarness(t, rt, nil, false)
	brRef := h.seedUnixFSObject("os/sources/buildroot", sampleSourceFS("br-multi-mount"))
	h.seedDevice("device/builder-1", h.approvedTestDevice("worker/builder-1"))
	h.seedWorkspace("os/workspace/qemu-multi-mount", &os_workspace.SkiffOSWorkspace{
		Name:                  "QEMU Multi Mount",
		Board:                 "intel/x64",
		Layers:                []*os_workspace.SkiffOSLayer{{Name: "virt/qemu"}},
		BuildrootSourceKey:    "os/sources/buildroot",
		BuildrootRevision:     brRef,
		DraftRevision:         1,
		BuildrootConfigDigest: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		LinuxConfigDigest:     "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
	})

	// Submit a plan and immediately mount a second writable SpaceResource while planning is in flight.
	subPlan, err := h.client.SubmitPlanBuild(h.ctx, &os_build_service.SubmitPlanBuildRequest{
		Plan: &os_build_service.PlanBuildRequest{
			WorkspaceKey:              "os/workspace/qemu-multi-mount",
			ExpectedWorkspaceRevision: 1,
			Mode:                      os_build_service.BuildMode_BUILD_MODE_WHOLE,
			DeviceKey:                 "device/builder-1",
			RequiredOutputs:           []string{"bzImage", "rootfs.cpio", "manifest.json"},
		},
		IdempotencyKey: "plan-multi-mount-1",
	})
	if err != nil {
		t.Fatalf("SubmitPlanBuild: %v", err)
	}
	secondRes := resource_space.NewSpaceResourceWithSessionPeerID(
		h.tb.Logger,
		h.tb.Bus,
		h.parentSpace,
		h.tb.Volume.GetPeerID().String(),
	)
	t.Cleanup(secondRes.Close)
	siblingClient := os_build_service.NewSRPCOSBuildServiceClient(
		srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(secondRes.GetMux()))),
	)

	// Verify the in-flight plan reaches PLANNED without being clobbered to FAILED.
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
		if op.GetPhase() == os_build_service.OperationPhase_OPERATION_PHASE_FAILED {
			t.Fatalf("second writable mount clobbered active plan: %s", op.GetFailureReason())
		}
		if op.GetPhase() == os_build_service.OperationPhase_OPERATION_PHASE_PLANNED {
			plannedOp = op
			break
		}
	}

	// Start the build and wait until the sandbox task is actively RUNNING.
	if _, err := h.client.SubmitStartBuild(h.ctx, &os_build_service.SubmitStartBuildRequest{
		OperationKey: subPlan.GetOperationKey(),
		PlanDigest:   plannedOp.GetPlanDigest(),
		CommandId:    "start-multi-mount-1",
	}); err != nil {
		t.Fatalf("SubmitStartBuild: %v", err)
	}
	select {
	case <-startedCh:
	case <-time.After(15 * time.Second):
		t.Fatalf("timed out waiting for running task to start")
	}

	// Mount a third writable SpaceResource while RUNNING and invoke foreign-host recovery.
	thirdRes := resource_space.NewSpaceResourceWithSessionPeerID(
		h.tb.Logger,
		h.tb.Bus,
		h.parentSpace,
		h.tb.Volume.GetPeerID().String(),
	)
	t.Cleanup(thirdRes.Close)
	foreignSvc := os_build_service.NewService(os_build_service.Options{
		ParentSpaceID:    h.parentID,
		ParentEngine:     h.parentEngine,
		ParentWorldState: h.parentWS,
		Authorizer:       foreignHostAuthorizer{peerID: peer.ID("foreign-host-peer")},
	})
	defer foreignSvc.Close()
	if err := foreignSvc.RecoverPersistedOperations(h.ctx); err != nil {
		t.Fatalf("foreignSvc.RecoverPersistedOperations: %v", err)
	}

	// Verify sibling WatchBuildRun sees RUNNING (not false WORKER_LOST) while service 1 owns the run.
	wCtx, wCancel := context.WithTimeout(h.ctx, 10*time.Second)
	defer wCancel()
	wStrm, err := siblingClient.WatchBuildRun(wCtx, &os_build_service.WatchBuildRunRequest{
		RunId:        plannedOp.GetRunId(),
		ChildSpaceId: plannedOp.GetChildSpaceId(),
	})
	if err != nil {
		t.Fatalf("sibling WatchBuildRun: %v", err)
	}
	firstSnap, err := wStrm.Recv()
	if err != nil {
		t.Fatalf("sibling WatchBuildRun Recv: %v", err)
	}
	if firstSnap.GetPhase() != os_build_service.RunPhase_RUN_PHASE_RUNNING {
		t.Fatalf("sibling WatchBuildRun phase=%s, want RUN_PHASE_RUNNING", firstSnap.GetPhase())
	}

	// Watch from a service whose first read of the run ends the build here. The
	// state it reads is from before the end, so the run is not lost.
	racing := os_build_service.NewService(os_build_service.Options{
		ParentSpaceID:    h.parentID,
		ParentEngine:     h.parentEngine,
		ParentWorldState: h.parentWS,
		Authorizer:       foreignHostAuthorizer{peerID: h.tb.Volume.GetPeerID()},
		Provisioner: endingProvisioner{
			SubSpaceProvisioner: os_build_service.NewSpacewaveSubSpaceProvisioner(h.tb.Logger, h.tb.Bus, h.parentSpace.GetWorldEngineID(), h.runtime, h.consent),
			end:                 func() { os_build_service.EndActiveRun(h.parentID, plannedOp.GetRunId()) },
		},
	})
	defer racing.Close()
	mux := srpc.NewMux()
	if err := os_build_service.SRPCRegisterOSBuildService(mux, racing); err != nil {
		t.Fatal(err)
	}
	racingClient := os_build_service.NewSRPCOSBuildServiceClient(srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(mux))))
	racingStrm, err := racingClient.WatchBuildRun(wCtx, &os_build_service.WatchBuildRunRequest{
		RunId:        plannedOp.GetRunId(),
		ChildSpaceId: plannedOp.GetChildSpaceId(),
	})
	if err != nil {
		t.Fatalf("racing WatchBuildRun: %v", err)
	}
	racingSnap, err := racingStrm.Recv()
	if err != nil {
		t.Fatalf("racing WatchBuildRun Recv: %v", err)
	}
	if racingSnap.GetPhase() != os_build_service.RunPhase_RUN_PHASE_RUNNING {
		t.Fatalf("racing WatchBuildRun phase=%s, want RUN_PHASE_RUNNING", racingSnap.GetPhase())
	}
}

// endingProvisioner opens child Spaces whose World calls end when a watcher
// starts to read a run's state.
type endingProvisioner struct {
	os_build_service.SubSpaceProvisioner
	end func()
}

// OpenRunSpace opens the child Space and wraps its World.
func (p endingProvisioner) OpenRunSpace(ctx context.Context, childSpaceID string) (*os_build.ChildSpace, func(), error) {
	child, release, err := p.SubSpaceProvisioner.OpenRunSpace(ctx, childSpaceID)
	if err != nil {
		return nil, nil, err
	}
	wrapped := *child
	wrapped.WorldState = endingWorld{WorldState: child.WorldState, end: p.end}
	return &wrapped, release, nil
}

// endingWorld calls end before it returns its sequence number.
type endingWorld struct {
	world.WorldState
	end func()
}

// GetSeqno ends the build and returns the sequence number.
func (w endingWorld) GetSeqno(ctx context.Context) (uint64, error) {
	w.end()
	return w.WorldState.GetSeqno(ctx)
}

// TestDurableDiscoveryReconcilesOrphanedAndCanceledRuns proves that ListBuildRuns
// (spacewave os runs) reports CANCELED after live CancelBuildRun and reconciles
// orphaned runs started via unary StartBuild to RUN_PHASE_WORKER_LOST after restart.
func TestDurableDiscoveryReconcilesOrphanedAndCanceledRuns(t *testing.T) {
	// Start a harness with a blocking runtime so active runs stay RUNNING until canceled or restarted.
	blockCh := make(chan struct{})
	defer close(blockCh)
	startedCh := make(chan string, 4)
	rt := newScriptedRuntime(defaultWholeScriptedHandler)
	rt.blockCh = blockCh
	rt.startedCh = startedCh

	// Seed the workspace and approved build device in the parent Space.
	h := newServiceHarness(t, rt, nil, false)
	brRef := h.seedUnixFSObject("os/sources/buildroot", sampleSourceFS("br-discovery"))
	h.seedDevice("device/builder-1", h.approvedTestDevice("worker/builder-1"))
	h.seedWorkspace("os/workspace/qemu-discovery", &os_workspace.SkiffOSWorkspace{
		Name:                  "QEMU Discovery",
		Board:                 "intel/x64",
		Layers:                []*os_workspace.SkiffOSLayer{{Name: "virt/qemu"}},
		BuildrootSourceKey:    "os/sources/buildroot",
		BuildrootRevision:     brRef,
		DraftRevision:         1,
		BuildrootConfigDigest: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		LinuxConfigDigest:     "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
	})

	// Helper that plans a run via SubmitPlanBuild and waits for PLANNED.
	planRun := func(idemKey string) *os_build_service.BuildOperation {
		t.Helper()

		// Submit the plan and wait for OPERATION_PHASE_PLANNED.
		sub, err := h.client.SubmitPlanBuild(h.ctx, &os_build_service.SubmitPlanBuildRequest{
			Plan: &os_build_service.PlanBuildRequest{
				WorkspaceKey:              "os/workspace/qemu-discovery",
				ExpectedWorkspaceRevision: 1,
				Mode:                      os_build_service.BuildMode_BUILD_MODE_WHOLE,
				DeviceKey:                 "device/builder-1",
				RequiredOutputs:           []string{"bzImage", "rootfs.cpio", "manifest.json"},
			},
			IdempotencyKey: idemKey,
		})
		if err != nil {
			t.Fatalf("SubmitPlanBuild(%s): %v", idemKey, err)
		}
		pCtx, pCancel := context.WithTimeout(h.ctx, 15*time.Second)
		defer pCancel()
		strm, err := h.client.WatchBuildOperation(pCtx, &os_build_service.WatchBuildOperationRequest{
			OperationKey: sub.GetOperationKey(),
		})
		if err != nil {
			t.Fatalf("WatchBuildOperation(%s): %v", idemKey, err)
		}
		for {
			op, rerr := strm.Recv()
			if rerr != nil {
				t.Fatalf("WatchBuildOperation(%s) Recv: %v", idemKey, rerr)
			}
			if op.GetPhase() == os_build_service.OperationPhase_OPERATION_PHASE_PLANNED {
				return op
			}
			if op.GetPhase() == os_build_service.OperationPhase_OPERATION_PHASE_FAILED {
				t.Fatalf("plan %s failed: %s", idemKey, op.GetFailureReason())
			}
		}
	}

	// Run 1: start via unary StartBuild, cancel while active, and verify CANCELED persists.
	op1 := planRun("plan-discovery-cancel")
	if _, err := h.client.StartBuild(h.ctx, &os_build_service.StartBuildRequest{
		RunId:                     op1.GetRunId(),
		PlanDigest:                op1.GetPlanDigest(),
		ExpectedWorkspaceRevision: 1,
	}); err != nil {
		t.Fatalf("StartBuild(op1): %v", err)
	}
	select {
	case <-startedCh:
	case <-time.After(15 * time.Second):
		t.Fatalf("timed out waiting for op1 task start")
	}
	if _, err := h.client.CancelBuildRun(h.ctx, &os_build_service.CancelBuildRunRequest{
		RunId:        op1.GetRunId(),
		ChildSpaceId: op1.GetChildSpaceId(),
		Reason:       "canceled active run",
	}); err != nil {
		t.Fatalf("CancelBuildRun(op1): %v", err)
	}

	// Run 2: start via unary StartBuild and simulate daemon crash while RUNNING.
	op2 := planRun("plan-discovery-orphan")
	if _, err := h.client.StartBuild(h.ctx, &os_build_service.StartBuildRequest{
		RunId:                     op2.GetRunId(),
		PlanDigest:                op2.GetPlanDigest(),
		ExpectedWorkspaceRevision: 1,
	}); err != nil {
		t.Fatalf("StartBuild(op2): %v", err)
	}
	select {
	case <-startedCh:
	case <-time.After(15 * time.Second):
		t.Fatalf("timed out waiting for op2 task start")
	}

	// Simulate real daemon restart and verify ListBuildRuns reports CANCELED and WORKER_LOST.
	h.spaceRes.Close()
	freshRes := resource_space.NewSpaceResourceWithSessionPeerID(
		h.tb.Logger,
		h.tb.Bus,
		h.parentSpace,
		h.tb.Volume.GetPeerID().String(),
	)
	t.Cleanup(freshRes.Close)
	restarted := os_build_service.NewSRPCOSBuildServiceClient(
		srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(freshRes.GetMux()))),
	)

	// Verify ListBuildRuns reports CANCELED for op1 and WORKER_LOST for op2.
	listed, err := restarted.ListBuildRuns(h.ctx, &os_build_service.ListBuildRunsRequest{
		WorkspaceKey: "os/workspace/qemu-discovery",
	})
	if err != nil {
		t.Fatalf("restarted.ListBuildRuns: %v", err)
	}
	phases := make(map[string]os_build_service.RunPhase, len(listed.GetRuns()))
	for _, r := range listed.GetRuns() {
		phases[r.GetRunId()] = r.GetPhase()
	}
	if phases[op1.GetRunId()] != os_build_service.RunPhase_RUN_PHASE_CANCELED {
		t.Fatalf("op1 ListBuildRuns phase=%s, want RUN_PHASE_CANCELED", phases[op1.GetRunId()])
	}
	if phases[op2.GetRunId()] != os_build_service.RunPhase_RUN_PHASE_WORKER_LOST {
		t.Fatalf("op2 ListBuildRuns phase=%s, want RUN_PHASE_WORKER_LOST", phases[op2.GetRunId()])
	}
}
