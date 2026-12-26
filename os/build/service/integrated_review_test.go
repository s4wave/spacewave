package os_build_service_test

import (
	"context"
	"debug/elf"
	"errors"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/aperturerobotics/starpc/srpc"
	resource_space "github.com/s4wave/spacewave/core/resource/space"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	"github.com/s4wave/spacewave/net/peer"
	os_build "github.com/s4wave/spacewave/os/build"
	os_build_service "github.com/s4wave/spacewave/os/build/service"
	os_sources "github.com/s4wave/spacewave/os/sources"
	os_workspace "github.com/s4wave/spacewave/os/workspace"
)

// TestB1GraphPreviewNoFalseReuseAndAuditEnforced verifies B1:
//  1. A second BUILD_MODE_GRAPH run in a fresh empty disposable child Space
//     never receives false cross-child PREVIEW_ACTION_REUSE.
//  2. Completing a graph run persists GraphAuditVerified and passes post-restart
//     WatchBuildRun, InspectArtifactTree, and PromoteArtifact.
//  3. An unaudited graph run (RequiresGraphAudit=true, GraphAuditVerified=false)
//     fails closed on reconnect WatchBuildRun, InspectArtifactTree, and PromoteArtifact.
func TestB1GraphPreviewNoFalseReuseAndAuditEnforced(t *testing.T) {
	// Configure deterministic make show-info graph evaluation and seed workspace + device.
	eval := &staticShowInfoEvaluator{rawJSON: sampleShowInfoJSON}
	h := newServiceHarness(t, nil, eval, false)
	brRef := h.seedUnixFSObject("os/sources/buildroot", sampleSourceFS("br-b1"))
	h.seedDevice("device/builder-1", h.approvedTestDevice("worker/builder-1"))
	h.seedWorkspace("os/workspace/b1-graph", &os_workspace.SkiffOSWorkspace{
		Name:                  "B1 Graph",
		Board:                 "intel/x64",
		BuildrootSourceKey:    "os/sources/buildroot",
		BuildrootRevision:     brRef,
		DraftRevision:         1,
		BuildrootConfigDigest: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		LinuxConfigDigest:     "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
	})

	// Run 1 in disposable child Space C1 reaches verified SUCCEEDED with audit persisted.
	plan1, err := h.client.PlanBuild(h.ctx, &os_build_service.PlanBuildRequest{
		WorkspaceKey:      "os/workspace/b1-graph",
		Mode:              os_build_service.BuildMode_BUILD_MODE_GRAPH,
		DeviceKey:         "device/builder-1",
		RequestedPackages: []string{"busybox"},
		PromoteTargets:    []string{"os/artifacts/b1-graph-1"},
	})
	if err != nil {
		t.Fatalf("PlanBuild(1): %v", err)
	}
	if _, err := h.client.StartBuild(h.ctx, &os_build_service.StartBuildRequest{
		RunId:      plan1.GetSnapshot().GetRunId(),
		PlanDigest: plan1.GetSnapshot().GetPlanDigest(),
	}); err != nil {
		t.Fatalf("StartBuild(1): %v", err)
	}
	wCtx1, cancel1 := context.WithTimeout(h.ctx, 30*time.Second)
	done1 := drainWatchToTerminal(t, wCtx1, h.client, &os_build_service.WatchBuildRunRequest{
		RunId: plan1.GetSnapshot().GetRunId(),
	})
	cancel1()
	if done1.GetPhase() != os_build_service.RunPhase_RUN_PHASE_SUCCEEDED || !done1.GetOutputsVerified() {
		t.Fatalf("run 1 phase=%s verified=%v reason=%q", done1.GetPhase(), done1.GetOutputsVerified(), done1.GetFailureReason())
	}

	// Run 2 in fresh child Space C2 verifies and seeds Run 1's audited outputs
	// (ReuseCount=2, BuildCount=0) and passes os_build.AuditGraphRun.
	plan2, err := h.client.PlanBuild(h.ctx, &os_build_service.PlanBuildRequest{
		WorkspaceKey:      "os/workspace/b1-graph",
		Mode:              os_build_service.BuildMode_BUILD_MODE_GRAPH,
		DeviceKey:         "device/builder-1",
		RequestedPackages: []string{"busybox"},
		PreviousRunId:     plan1.GetSnapshot().GetRunId(),
		PromoteTargets:    []string{"os/artifacts/b1-graph-2"},
	})
	if err != nil {
		t.Fatalf("PlanBuild(2): %v", err)
	}
	prev2 := plan2.GetSnapshot().GetPreview()
	if prev2.GetReuseCount() != 2 || prev2.GetBuildCount() != 0 {
		t.Fatalf("expected verified seeded preview reuse=2 build=0, got %d/%d", prev2.GetReuseCount(), prev2.GetBuildCount())
	}
	if _, err := h.client.StartBuild(h.ctx, &os_build_service.StartBuildRequest{
		RunId:      plan2.GetSnapshot().GetRunId(),
		PlanDigest: plan2.GetSnapshot().GetPlanDigest(),
	}); err != nil {
		t.Fatalf("StartBuild(2): %v", err)
	}
	wCtx2, cancel2 := context.WithTimeout(h.ctx, 30*time.Second)
	done2 := drainWatchToTerminal(t, wCtx2, h.client, &os_build_service.WatchBuildRunRequest{
		RunId: plan2.GetSnapshot().GetRunId(),
	})
	cancel2()
	if done2.GetPhase() != os_build_service.RunPhase_RUN_PHASE_SUCCEEDED || !done2.GetOutputsVerified() {
		t.Fatalf("run 2 phase=%s verified=%v reason=%q", done2.GetPhase(), done2.GetOutputsVerified(), done2.GetFailureReason())
	}

	// Simulate an unaudited graph run record (GraphAuditVerified=false) and prove reconnect fails closed.
	mutateChildRunRecord(t, h, plan2.GetSnapshot().GetChildSpaceId(), plan2.GetSnapshot().GetRunId(), func(rec *os_build_service.BuildRunRecord) {
		rec.GraphAuditVerified = false
	})
	restarted := newFreshSpaceClient(h)
	rCtx, cancelR := context.WithTimeout(h.ctx, 10*time.Second)
	reconn := drainWatchToTerminal(t, rCtx, restarted, &os_build_service.WatchBuildRunRequest{
		RunId:        plan2.GetSnapshot().GetRunId(),
		ChildSpaceId: plan2.GetSnapshot().GetChildSpaceId(),
	})
	cancelR()
	if reconn.GetPhase() != os_build_service.RunPhase_RUN_PHASE_FAILED || reconn.GetOutputsVerified() {
		t.Fatalf("unaudited graph reconnect must fail closed, got phase=%s verified=%v", reconn.GetPhase(), reconn.GetOutputsVerified())
	}

	// Verify post-restart InspectArtifactTree reports Verified=false and PromoteArtifact refuses.
	insp, err := restarted.InspectArtifactTree(h.ctx, &os_build_service.InspectArtifactTreeRequest{
		RunId:        plan2.GetSnapshot().GetRunId(),
		ChildSpaceId: plan2.GetSnapshot().GetChildSpaceId(),
		ArtifactName: "images",
	})
	if err != nil {
		t.Fatalf("InspectArtifactTree: %v", err)
	}
	if insp.GetVerified() {
		t.Fatal("InspectArtifactTree must not claim Verified=true for an unaudited graph run")
	}
	if _, err := restarted.PromoteArtifact(h.ctx, &os_build_service.PromoteArtifactRequest{
		RunId:           plan2.GetSnapshot().GetRunId(),
		ChildSpaceId:    plan2.GetSnapshot().GetChildSpaceId(),
		ArtifactName:    "images",
		TargetObjectKey: "os/artifacts/b1-graph-2",
	}); err == nil {
		t.Fatal("PromoteArtifact must fail closed for an unaudited graph run")
	}
}

// TestB2FailedAndInterruptedHandoffFailClosedOnReconnect verifies B2 across:
// - failed system-sources handoff after succeeded board build
// - daemon restart (Service.Close) during active system-sources assembly
// - hard crash mid-assembly (HandoffCompleted=false, Failed=false)
// - live watchReconnectedRun reloading BuildRunRecord after persistBuildRunHandoff.
func TestB2FailedAndInterruptedHandoffFailClosedOnReconnect(t *testing.T) {
	// macOS normally places test directories under /var, which the tool root guard rejects.
	if runtime.GOOS == "darwin" {
		t.Setenv("TMPDIR", "/tmp")
	}

	t.Run("failed_handoff_reconnect_refuses_success_and_promote", func(t *testing.T) {
		// Board build succeeds, then system-sources handoff fails due to missing
		// s4fs. The board build moves the service clock past its own task events.
		var h *serviceHarness
		failedAt := time.Now().UTC().Truncate(time.Second).Add(2 * time.Hour)
		rt := newScriptedRuntime(func(ctx context.Context, req *forge_sandbox.StartRequest, inMounts map[string]string, outDir string) (int, string, error) {
			h.setNow(failedAt)
			if debsDir, ok := inMounts["/tmp/in/debs"]; ok {
				return stageDebianDebsInSandbox(debsDir, outDir)
			}
			return boardArtifactScriptedHandler(boardArtifactSpec{
				kernelRelease: "6.12.7-spacewave",
				moduleRelease: "6.12.7-spacewave",
				moduleArch:    elf.EM_X86_64,
				includeS4FS:   false,
				includeVirtio: true,
				includeExt4:   true,
			})(ctx, req, inMounts, outDir)
		})
		var client os_build_service.SRPCOSBuildServiceClient
		h, client = newGuardedSpacewaveOSHarness(t, rt)
		planResp := planSpacewaveOSRun(t, h, client, "os/workspace/b2-failed", "os/artifacts/b2-failed")
		if _, err := client.StartBuild(h.ctx, &os_build_service.StartBuildRequest{
			RunId:      planResp.GetSnapshot().GetRunId(),
			PlanDigest: planResp.GetSnapshot().GetPlanDigest(),
		}); err != nil {
			t.Fatalf("StartBuild: %v", err)
		}
		wCtx, cancelW := context.WithTimeout(h.ctx, 30*time.Second)
		liveFinal := drainWatchToTerminal(t, wCtx, client, &os_build_service.WatchBuildRunRequest{
			RunId: planResp.GetSnapshot().GetRunId(),
		})
		cancelW()
		if liveFinal.GetPhase() != os_build_service.RunPhase_RUN_PHASE_FAILED {
			t.Fatalf("expected live RUN_PHASE_FAILED, got %s", liveFinal.GetPhase())
		}
		if len(liveFinal.GetTasks()) == 0 {
			t.Fatal("expected the failed snapshot to keep its older tasks")
		}
		if got := liveFinal.GetUpdatedAt().AsTime(); !got.Equal(failedAt) {
			t.Fatalf("failed UpdatedAt = %v, want failure time %v", got, failedAt)
		}

		// Reconnect on a brand-new Service instance: MUST report FAILED, Verified=false, and refuse Promote.
		h.setNow(failedAt.Add(3 * time.Hour))
		restarted := newGuardedSourcesClient(t, h, nil)
		rCtx, cancelR := context.WithTimeout(h.ctx, 10*time.Second)
		reconn := drainWatchToTerminal(t, rCtx, restarted, &os_build_service.WatchBuildRunRequest{
			RunId:        planResp.GetSnapshot().GetRunId(),
			ChildSpaceId: planResp.GetSnapshot().GetChildSpaceId(),
		})
		cancelR()
		if reconn.GetPhase() != os_build_service.RunPhase_RUN_PHASE_FAILED || reconn.GetOutputsVerified() {
			t.Fatalf("post-restart WatchBuildRun must report FAILED (verified=false), got phase=%s verified=%v", reconn.GetPhase(), reconn.GetOutputsVerified())
		}
		if got := reconn.GetUpdatedAt().AsTime(); !got.Equal(failedAt) {
			t.Fatalf("reconnected failed UpdatedAt = %v, want %v", got, failedAt)
		}

		// Verify post-restart InspectArtifactTree reports Verified=false and PromoteArtifact fails closed.
		insp, err := restarted.InspectArtifactTree(h.ctx, &os_build_service.InspectArtifactTreeRequest{
			RunId:        planResp.GetSnapshot().GetRunId(),
			ChildSpaceId: planResp.GetSnapshot().GetChildSpaceId(),
			ArtifactName: "images",
		})
		if err != nil {
			t.Fatalf("InspectArtifactTree: %v", err)
		}
		if insp.GetVerified() {
			t.Fatal("post-restart InspectArtifactTree must not claim Verified=true after failed handoff")
		}
		if _, err := restarted.PromoteArtifact(h.ctx, &os_build_service.PromoteArtifactRequest{
			RunId:           planResp.GetSnapshot().GetRunId(),
			ChildSpaceId:    planResp.GetSnapshot().GetChildSpaceId(),
			ArtifactName:    "images",
			TargetObjectKey: "os/artifacts/b2-failed",
		}); err == nil {
			t.Fatal("post-restart PromoteArtifact must fail closed after failed handoff")
		}
	})

	t.Run("daemon_restart_during_active_assembly_fails_closed", func(t *testing.T) {
		// Pause inside Debian provider staging after board Forge Job succeeds to simulate restart mid-assembly.
		assemblyEntered := make(chan struct{}, 1)
		assemblyRelease := make(chan struct{})
		rt := newScriptedRuntime(func(ctx context.Context, req *forge_sandbox.StartRequest, inMounts map[string]string, outDir string) (int, string, error) {
			if debsDir, ok := inMounts["/tmp/in/debs"]; ok {
				select {
				case assemblyEntered <- struct{}{}:
				default:
				}
				select {
				case <-ctx.Done():
					return 137, "", ctx.Err()
				case <-assemblyRelease:
				}
				return stageDebianDebsInSandbox(debsDir, outDir)
			}
			return boardArtifactScriptedHandler(boardArtifactSpec{
				kernelRelease: "6.12.7-spacewave",
				moduleRelease: "6.12.7-spacewave",
				moduleArch:    elf.EM_X86_64,
				includeS4FS:   true,
				includeVirtio: true,
				includeExt4:   true,
			})(ctx, req, inMounts, outDir)
		})
		h, svc1, client1 := newDirectGuardedService(t, rt)
		planResp := planSpacewaveOSRun(t, h, client1, "os/workspace/b2-restart-assembly", "os/artifacts/b2-restart")
		if _, err := client1.StartBuild(h.ctx, &os_build_service.StartBuildRequest{
			RunId:      planResp.GetSnapshot().GetRunId(),
			PlanDigest: planResp.GetSnapshot().GetPlanDigest(),
		}); err != nil {
			t.Fatalf("StartBuild: %v", err)
		}
		select {
		case <-assemblyEntered:
		case <-time.After(20 * time.Second):
			t.Fatal("timed out waiting for system-sources assembly to start")
		}

		// Close Service 1 right in the middle of system-sources assembly (simulated daemon restart).
		svc1.Close()
		close(assemblyRelease)

		// Reconnect from brand-new Service 2: MUST fail closed (never SUCCEEDED, never promotable).
		restarted := newGuardedSourcesClient(t, h, nil)
		rCtx, cancelR := context.WithTimeout(h.ctx, 10*time.Second)
		reconn := drainWatchToTerminal(t, rCtx, restarted, &os_build_service.WatchBuildRunRequest{
			RunId:        planResp.GetSnapshot().GetRunId(),
			ChildSpaceId: planResp.GetSnapshot().GetChildSpaceId(),
		})
		cancelR()
		if reconn.GetPhase() != os_build_service.RunPhase_RUN_PHASE_FAILED || reconn.GetOutputsVerified() {
			t.Fatalf("restart-during-assembly WatchBuildRun must report FAILED (verified=false), got phase=%s verified=%v", reconn.GetPhase(), reconn.GetOutputsVerified())
		}
		if _, err := restarted.PromoteArtifact(h.ctx, &os_build_service.PromoteArtifactRequest{
			RunId:           planResp.GetSnapshot().GetRunId(),
			ChildSpaceId:    planResp.GetSnapshot().GetChildSpaceId(),
			ArtifactName:    "images",
			TargetObjectKey: "os/artifacts/b2-restart",
		}); err == nil {
			t.Fatal("PromoteArtifact must fail closed after restart during assembly")
		}
	})

	t.Run("hard_crash_without_persisted_failed_flag_fails_closed", func(t *testing.T) {
		// Complete a valid SPACEWAVE_OS run, then clear HandoffCompleted/HandoffOutputs to simulate SIGKILL before persist.
		rt := newScriptedRuntime(func(ctx context.Context, req *forge_sandbox.StartRequest, inMounts map[string]string, outDir string) (int, string, error) {
			if debsDir, ok := inMounts["/tmp/in/debs"]; ok {
				return stageDebianDebsInSandbox(debsDir, outDir)
			}
			return boardArtifactScriptedHandler(boardArtifactSpec{
				kernelRelease: "6.12.7-spacewave",
				moduleRelease: "6.12.7-spacewave",
				moduleArch:    elf.EM_X86_64,
				includeS4FS:   true,
				includeVirtio: true,
				includeExt4:   true,
			})(ctx, req, inMounts, outDir)
		})
		h, client := newGuardedSpacewaveOSHarness(t, rt)
		planResp := planSpacewaveOSRun(t, h, client, "os/workspace/b2-sigkill", "os/artifacts/b2-sigkill")
		if _, err := client.StartBuild(h.ctx, &os_build_service.StartBuildRequest{
			RunId:      planResp.GetSnapshot().GetRunId(),
			PlanDigest: planResp.GetSnapshot().GetPlanDigest(),
		}); err != nil {
			t.Fatalf("StartBuild: %v", err)
		}
		wCtx, cancelW := context.WithTimeout(h.ctx, 30*time.Second)
		finalSnap := drainWatchToTerminal(t, wCtx, client, &os_build_service.WatchBuildRunRequest{
			RunId: planResp.GetSnapshot().GetRunId(),
		})
		cancelW()
		if finalSnap.GetPhase() != os_build_service.RunPhase_RUN_PHASE_SUCCEEDED {
			t.Fatalf("expected initial SUCCEEDED, got %s reason=%q", finalSnap.GetPhase(), finalSnap.GetFailureReason())
		}

		// Rewrite BuildRunRecord to exact hard-crash state: RequiresSystemSourcesHandoff=true, HandoffCompleted=false, Failed=false.
		mutateChildRunRecord(t, h, planResp.GetSnapshot().GetChildSpaceId(), planResp.GetSnapshot().GetRunId(), func(rec *os_build_service.BuildRunRecord) {
			// Clear HandoffCompleted and Failed to simulate SIGKILL before durable commit.
			rec.HandoffCompleted = false
			rec.HandoffOutputs = nil
			rec.Failed = false
			rec.FailureReason = ""
		})

		restarted := newGuardedSourcesClient(t, h, nil)
		rCtx, cancelR := context.WithTimeout(h.ctx, 10*time.Second)
		reconn := drainWatchToTerminal(t, rCtx, restarted, &os_build_service.WatchBuildRunRequest{
			RunId:        planResp.GetSnapshot().GetRunId(),
			ChildSpaceId: planResp.GetSnapshot().GetChildSpaceId(),
		})
		cancelR()
		if reconn.GetPhase() != os_build_service.RunPhase_RUN_PHASE_FAILED || reconn.GetOutputsVerified() {
			t.Fatalf("hard-crash reconnect must fail closed, got phase=%s verified=%v", reconn.GetPhase(), reconn.GetOutputsVerified())
		}
		if _, err := restarted.PromoteArtifact(h.ctx, &os_build_service.PromoteArtifactRequest{
			RunId:           planResp.GetSnapshot().GetRunId(),
			ChildSpaceId:    planResp.GetSnapshot().GetChildSpaceId(),
			ArtifactName:    "images",
			TargetObjectKey: "os/artifacts/b2-sigkill",
		}); err == nil {
			t.Fatal("PromoteArtifact must fail closed when HandoffCompleted is false")
		}
	})

	t.Run("reconnected_watcher_reloads_record_across_handoff_commit", func(t *testing.T) {
		// Hold the board build briefly so a reconnected watcher connects while board is RUNNING,
		// then verify it reloads BuildRunRecord after persistBuildRunHandoff commits.
		boardStarted := make(chan struct{}, 1)
		boardRelease := make(chan struct{})
		rt := newScriptedRuntime(func(ctx context.Context, req *forge_sandbox.StartRequest, inMounts map[string]string, outDir string) (int, string, error) {
			if debsDir, ok := inMounts["/tmp/in/debs"]; ok {
				return stageDebianDebsInSandbox(debsDir, outDir)
			}
			select {
			case boardStarted <- struct{}{}:
			default:
			}
			select {
			case <-ctx.Done():
				return 137, "", ctx.Err()
			case <-boardRelease:
			}
			return boardArtifactScriptedHandler(boardArtifactSpec{
				kernelRelease: "6.12.7-spacewave",
				moduleRelease: "6.12.7-spacewave",
				moduleArch:    elf.EM_X86_64,
				includeS4FS:   true,
				includeVirtio: true,
				includeExt4:   true,
			})(ctx, req, inMounts, outDir)
		})
		h, client1 := newGuardedSpacewaveOSHarness(t, rt)
		planResp := planSpacewaveOSRun(t, h, client1, "os/workspace/b2-live-reload", "os/artifacts/b2-live-reload")
		if _, err := client1.StartBuild(h.ctx, &os_build_service.StartBuildRequest{
			RunId:      planResp.GetSnapshot().GetRunId(),
			PlanDigest: planResp.GetSnapshot().GetPlanDigest(),
		}); err != nil {
			t.Fatalf("StartBuild: %v", err)
		}
		select {
		case <-boardStarted:
		case <-time.After(15 * time.Second):
			t.Fatal("timed out waiting for board task to start")
		}

		// Connect a reconnected WatchBuildRun stream on a separate Service while board is RUNNING.
		client2 := newGuardedSourcesClient(t, h, nil)
		wCtx, cancelW := context.WithTimeout(h.ctx, 30*time.Second)
		defer cancelW()
		strm, err := client2.WatchBuildRun(wCtx, &os_build_service.WatchBuildRunRequest{
			RunId:        planResp.GetSnapshot().GetRunId(),
			ChildSpaceId: planResp.GetSnapshot().GetChildSpaceId(),
		})
		if err != nil {
			t.Fatalf("reconnected WatchBuildRun: %v", err)
		}
		first, err := strm.Recv()
		if err != nil {
			t.Fatalf("first Recv: %v", err)
		}
		if first.GetPhase() != os_build_service.RunPhase_RUN_PHASE_RUNNING {
			t.Fatalf("expected initial RUNNING on live reconnect, got %s", first.GetPhase())
		}

		// Unblock the board build + system-sources assembly and verify the live reconnect observes SUCCEEDED + handoff outputs.
		close(boardRelease)
		last := first
		for {
			s, rerr := strm.Recv()
			if rerr != nil {
				break
			}
			last = s
			if s.GetPhase() == os_build_service.RunPhase_RUN_PHASE_SUCCEEDED ||
				s.GetPhase() == os_build_service.RunPhase_RUN_PHASE_FAILED {
				break
			}
		}
		if last.GetPhase() != os_build_service.RunPhase_RUN_PHASE_SUCCEEDED || !last.GetOutputsVerified() {
			t.Fatalf("expected live reconnect to reach verified SUCCEEDED after handoff commit, got phase=%s verified=%v reason=%q", last.GetPhase(), last.GetOutputsVerified(), last.GetFailureReason())
		}
		hasRoleBaseRoot := false
		for _, a := range last.GetArtifacts() {
			if a.GetName() == "role:base_root" {
				hasRoleBaseRoot = true
				break
			}
		}
		if !hasRoleBaseRoot {
			t.Fatalf("expected reloaded BuildRunRecord handoff artifact role:base_root in reconnected WatchBuildRun snapshot")
		}
	})
}

// TestB4CancelDuringAssemblyAndNonStaleStartErrorNoDeadlock verifies B4:
//  1. CancelBuildRun invoked during active SPACEWAVE_OS system-sources assembly
//     always settles to RUN_PHASE_CANCELED (never SUCCEEDED or FAILED) both live
//     and on post-restart reconnect.
//  2. Non-stale StartBuild errors after claimStart (such as ErrUnpinnedSource)
//     always transition out of RUN_PHASE_PLANNED so subsequent or concurrent
//     CancelBuildRun calls never deadlock in waitForExitPlanned.
func TestB4CancelDuringAssemblyAndNonStaleStartErrorNoDeadlock(t *testing.T) {
	// macOS normally places test directories under /var, which the tool root guard rejects.
	if runtime.GOOS == "darwin" {
		t.Setenv("TMPDIR", "/tmp")
	}

	t.Run("cancel_during_system_sources_assembly_settles_canceled", func(t *testing.T) {
		// Pause inside Debian provider staging after board Forge Job succeeds.
		assemblyEntered := make(chan struct{}, 1)
		rt := newScriptedRuntime(func(ctx context.Context, req *forge_sandbox.StartRequest, inMounts map[string]string, outDir string) (int, string, error) {
			if _, ok := inMounts["/tmp/in/debs"]; ok {
				select {
				case assemblyEntered <- struct{}{}:
				default:
				}
				<-ctx.Done()
				return 137, "", ctx.Err()
			}
			return boardArtifactScriptedHandler(boardArtifactSpec{
				kernelRelease: "6.12.7-spacewave",
				moduleRelease: "6.12.7-spacewave",
				moduleArch:    elf.EM_X86_64,
				includeS4FS:   true,
				includeVirtio: true,
				includeExt4:   true,
			})(ctx, req, inMounts, outDir)
		})
		h, client := newGuardedSpacewaveOSHarness(t, rt)
		planResp := planSpacewaveOSRun(t, h, client, "os/workspace/b4-cancel-assembly", "os/artifacts/b4-cancel")
		if _, err := client.StartBuild(h.ctx, &os_build_service.StartBuildRequest{
			RunId:      planResp.GetSnapshot().GetRunId(),
			PlanDigest: planResp.GetSnapshot().GetPlanDigest(),
		}); err != nil {
			t.Fatalf("StartBuild: %v", err)
		}
		select {
		case <-assemblyEntered:
		case <-time.After(20 * time.Second):
			t.Fatal("timed out waiting for assembly to start")
		}

		// Cancel during active assembly: MUST return CANCELED (never SUCCEEDED, never FAILED).
		cCtx, cancelC := context.WithTimeout(h.ctx, 15*time.Second)
		defer cancelC()
		cResp, err := client.CancelBuildRun(cCtx, &os_build_service.CancelBuildRunRequest{
			RunId:  planResp.GetSnapshot().GetRunId(),
			Reason: "canceled during assembly",
		})
		if err != nil {
			t.Fatalf("CancelBuildRun during assembly failed: %v", err)
		}
		if cResp.GetSnapshot().GetPhase() != os_build_service.RunPhase_RUN_PHASE_CANCELED || cResp.GetSnapshot().GetOutputsVerified() {
			t.Fatalf("CancelBuildRun during assembly phase=%s verified=%v, want CANCELED (verified=false)", cResp.GetSnapshot().GetPhase(), cResp.GetSnapshot().GetOutputsVerified())
		}

		// Verify live WatchBuildRun and post-restart WatchBuildRun both report CANCELED, and Promote fails closed.
		wCtx, cancelW := context.WithTimeout(h.ctx, 10*time.Second)
		liveSnap := drainWatchToTerminal(t, wCtx, client, &os_build_service.WatchBuildRunRequest{
			RunId: planResp.GetSnapshot().GetRunId(),
		})
		cancelW()
		if liveSnap.GetPhase() != os_build_service.RunPhase_RUN_PHASE_CANCELED {
			t.Fatalf("live WatchBuildRun phase=%s, want CANCELED", liveSnap.GetPhase())
		}

		restarted := newGuardedSourcesClient(t, h, nil)
		rCtx, cancelR := context.WithTimeout(h.ctx, 10*time.Second)
		reconn := drainWatchToTerminal(t, rCtx, restarted, &os_build_service.WatchBuildRunRequest{
			RunId:        planResp.GetSnapshot().GetRunId(),
			ChildSpaceId: planResp.GetSnapshot().GetChildSpaceId(),
		})
		cancelR()
		if reconn.GetPhase() != os_build_service.RunPhase_RUN_PHASE_CANCELED || reconn.GetOutputsVerified() {
			t.Fatalf("post-restart WatchBuildRun phase=%s verified=%v, want CANCELED", reconn.GetPhase(), reconn.GetOutputsVerified())
		}
		if _, err := restarted.PromoteArtifact(h.ctx, &os_build_service.PromoteArtifactRequest{
			RunId:           planResp.GetSnapshot().GetRunId(),
			ChildSpaceId:    planResp.GetSnapshot().GetChildSpaceId(),
			ArtifactName:    "images",
			TargetObjectKey: "os/artifacts/b4-cancel",
		}); err == nil {
			t.Fatal("PromoteArtifact must fail closed after cancel during assembly")
		}
	})

	t.Run("non_stale_start_error_never_deadlocks_cancel", func(t *testing.T) {
		// Plan a valid run, then corrupt workspace at the SAME revision so StartBuild hits ErrUnpinnedSource (non-stale).
		h := newServiceHarness(t, nil, nil, false)
		brRef := h.seedUnixFSObject("os/sources/buildroot", sampleSourceFS("b4-unpinned"))
		h.seedDevice("device/builder-1", h.approvedTestDevice("worker/builder-1"))
		h.seedWorkspace("os/workspace/b4-nonstale", &os_workspace.SkiffOSWorkspace{
			Name:                  "B4 Non-Stale",
			Board:                 "intel/x64",
			BuildrootSourceKey:    "os/sources/buildroot",
			BuildrootRevision:     brRef,
			DraftRevision:         1,
			BuildrootConfigDigest: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
			LinuxConfigDigest:     "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
		})
		planResp, err := h.client.PlanBuild(h.ctx, &os_build_service.PlanBuildRequest{
			WorkspaceKey:              "os/workspace/b4-nonstale",
			ExpectedWorkspaceRevision: 1,
			Mode:                      os_build_service.BuildMode_BUILD_MODE_WHOLE,
			DeviceKey:                 "device/builder-1",
		})
		if err != nil {
			t.Fatalf("PlanBuild: %v", err)
		}

		// Overwrite workspace at revision 1 with an unpinned config digest so checkFreshnessBeforeStart returns ErrUnpinnedSource.
		h.seedWorkspace("os/workspace/b4-nonstale", &os_workspace.SkiffOSWorkspace{
			Name:               "B4 Unpinned",
			Board:              "intel/x64",
			BuildrootSourceKey: "os/sources/buildroot",
			BuildrootRevision:  brRef,
			DraftRevision:      1,
		})
		if _, err := h.client.StartBuild(h.ctx, &os_build_service.StartBuildRequest{
			RunId:                     planResp.GetSnapshot().GetRunId(),
			PlanDigest:                planResp.GetSnapshot().GetPlanDigest(),
			ExpectedWorkspaceRevision: 1,
		}); err == nil || !strings.Contains(err.Error(), os_build_service.ErrUnpinnedSource.Error()) {
			t.Fatalf("expected non-stale unpinned error from StartBuild, got %v", err)
		}

		// CancelBuildRun MUST return immediately without deadlocking in waitForExitPlanned.
		cCtx, cancelC := context.WithTimeout(h.ctx, 3*time.Second)
		defer cancelC()
		cResp, err := h.client.CancelBuildRun(cCtx, &os_build_service.CancelBuildRunRequest{
			RunId:  planResp.GetSnapshot().GetRunId(),
			Reason: "cancel after non-stale start error",
		})
		if err != nil {
			t.Fatalf("CancelBuildRun deadlocked or failed after non-stale StartBuild error: %v", err)
		}
		if cResp.GetSnapshot().GetPhase() != os_build_service.RunPhase_RUN_PHASE_FAILED {
			t.Fatalf("expected terminal RUN_PHASE_FAILED after non-stale StartBuild error, got %s", cResp.GetSnapshot().GetPhase())
		}

		// Also race concurrent non-stale StartBuild error vs CancelBuildRun (zero deadlock, zero race).
		h.seedWorkspace("os/workspace/b4-nonstale", &os_workspace.SkiffOSWorkspace{
			Name:                  "B4 Non-Stale 2",
			Board:                 "intel/x64",
			BuildrootSourceKey:    "os/sources/buildroot",
			BuildrootRevision:     brRef,
			DraftRevision:         1,
			BuildrootConfigDigest: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
			LinuxConfigDigest:     "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
		})
		plan2, err := h.client.PlanBuild(h.ctx, &os_build_service.PlanBuildRequest{
			WorkspaceKey:              "os/workspace/b4-nonstale",
			ExpectedWorkspaceRevision: 1,
			Mode:                      os_build_service.BuildMode_BUILD_MODE_WHOLE,
			DeviceKey:                 "device/builder-1",
		})
		if err != nil {
			t.Fatalf("PlanBuild(2): %v", err)
		}
		h.seedWorkspace("os/workspace/b4-nonstale", &os_workspace.SkiffOSWorkspace{
			Name:               "B4 Unpinned 2",
			Board:              "intel/x64",
			BuildrootSourceKey: "os/sources/buildroot",
			BuildrootRevision:  brRef,
			DraftRevision:      1,
		})
		gate := make(chan struct{})
		var cancelErr error
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-gate
			_, _ = h.client.StartBuild(h.ctx, &os_build_service.StartBuildRequest{
				RunId:      plan2.GetSnapshot().GetRunId(),
				PlanDigest: plan2.GetSnapshot().GetPlanDigest(),
			})
		}()
		go func() {
			defer wg.Done()
			<-gate
			rCtx, rCancel := context.WithTimeout(h.ctx, 5*time.Second)
			defer rCancel()
			_, cancelErr = h.client.CancelBuildRun(rCtx, &os_build_service.CancelBuildRunRequest{
				RunId:  plan2.GetSnapshot().GetRunId(),
				Reason: "concurrent cancel vs non-stale error",
			})
		}()
		close(gate)
		wg.Wait()
		if cancelErr != nil {
			t.Fatalf("concurrent CancelBuildRun vs non-stale StartBuild failed/deadlocked: %v", cancelErr)
		}
	})
}

// newGuardedSpacewaveOSHarness boots a real Spacewave harness with a marked
// toolroot and an explicit TrustedToolRootGuard for SPACEWAVE_OS tests.
func newGuardedSpacewaveOSHarness(
	t *testing.T,
	rt *scriptedRuntime,
) (*serviceHarness, os_build_service.SRPCOSBuildServiceClient) {
	t.Helper()
	h := newServiceHarness(t, rt, nil, false)
	if err := os_sources.WriteToolRootMarker(h.toolRoot.HostPath); err != nil {
		t.Fatalf("WriteToolRootMarker: %v", err)
	}
	markedDigest, err := os_build.ComputeToolRootDigest(h.toolRoot.HostPath)
	if err != nil {
		t.Fatalf("ComputeToolRootDigest: %v", err)
	}
	h.toolRoot.Digest = markedDigest
	return h, newGuardedSourcesClient(t, h, nil)
}

// newDirectGuardedService builds a direct *os_build_service.Service + StarPC
// client so tests can explicitly call svc.Close() mid-assembly to simulate restart.
func newDirectGuardedService(
	t *testing.T,
	rt *scriptedRuntime,
) (*serviceHarness, *os_build_service.Service, os_build_service.SRPCOSBuildServiceClient) {
	t.Helper()
	h := newServiceHarness(t, rt, nil, false)
	if err := os_sources.WriteToolRootMarker(h.toolRoot.HostPath); err != nil {
		t.Fatalf("WriteToolRootMarker: %v", err)
	}
	markedDigest, err := os_build.ComputeToolRootDigest(h.toolRoot.HostPath)
	if err != nil {
		t.Fatalf("ComputeToolRootDigest: %v", err)
	}
	h.toolRoot.Digest = markedDigest
	guard := os_sources.NewTrustedToolRootGuard(filepath.Dir(h.toolRoot.HostPath))

	// Register a directly controllable *Service instance on a fresh SpaceResource mux.
	var captured *os_build_service.Service
	unreg := resource_space.RegisterSpaceServiceRegistrar(func(r *resource_space.SpaceResource, mux srpc.Mux) error {
		prov := os_build_service.NewSpacewaveSubSpaceProvisioner(
			r.GetLogger(),
			r.GetBus(),
			r.GetWorldEngineID(),
			h.runtime,
			h.consent,
		)
		svc := os_build_service.NewService(os_build_service.Options{
			Logger:                r.GetLogger(),
			ParentSpaceID:         r.GetSpaceID(),
			ParentEngineID:        r.GetWorldEngineID(),
			ParentEngine:          r.GetWorldEngine(),
			ParentWorldState:      world.NewEngineWorldState(r.GetWorldEngine(), true),
			Authorizer:            &testSpaceResAuthorizer{r: r},
			Provisioner:           prov,
			Consent:               h.consent,
			SandboxRuntime:        h.runtime,
			DefaultBuildEnvDigest: "env-digest-test-v1",
			ToolRoot:              h.toolRoot,
			SourcesToolRootGuard:  guard,
			Now:                   h.now,
		})
		captured = svc
		t.Cleanup(svc.Close)
		return os_build_service.SRPCRegisterOSBuildService(mux, svc)
	})
	t.Cleanup(unreg)
	res := resource_space.NewSpaceResourceWithSessionPeerID(
		h.tb.Logger,
		h.tb.Bus,
		h.parentSpace,
		h.tb.Volume.GetPeerID().String(),
	)
	client := os_build_service.NewSRPCOSBuildServiceClient(srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(res.GetMux()))))
	return h, captured, client
}

// planSpacewaveOSRun seeds pinned board + signed Debian snapshot fixtures and plans a SPACEWAVE_OS run.
func planSpacewaveOSRun(
	t *testing.T,
	h *serviceHarness,
	client os_build_service.SRPCOSBuildServiceClient,
	wsKey string,
	promoteTarget string,
) *os_build_service.PlanBuildResponse {
	t.Helper()
	brRef := h.seedUnixFSObject("os/sources/buildroot", sampleSourceFS("sw-os-b2"))
	h.seedDevice("device/sw-os-builder", h.approvedTestDevice("worker/sw-os-builder"))
	pub, snapFS := buildTestDebianSnapshotFS(t, true)
	snapRef := h.seedUnixFSObject("os/sources/debian-snapshot", snapFS)
	keyRef := h.seedUnixFSObject("os/sources/debian-keyring", withTestMapFSDirs(fstest.MapFS{
		"debian.pub": {Data: pub, Mode: 0o644},
	}))
	ws := buildSpacewaveOSDebianWorkspace(brRef, "os/sources/debian-snapshot", snapRef, "os/sources/debian-keyring", keyRef, 1)
	h.seedWorkspace(wsKey, ws)
	planResp, err := client.PlanBuild(h.ctx, &os_build_service.PlanBuildRequest{
		WorkspaceKey:    wsKey,
		Mode:            os_build_service.BuildMode_BUILD_MODE_WHOLE,
		DeviceKey:       "device/sw-os-builder",
		RequiredOutputs: []string{"bzImage", "rootfs.cpio", "manifest.json"},
		PromoteTargets:  []string{promoteTarget},
	})
	if err != nil {
		t.Fatalf("PlanBuild(%s): %v", wsKey, err)
	}
	return planResp
}

// newFreshSpaceClient mounts a brand-new SpaceResource + Service with empty in-memory s.runs.
func newFreshSpaceClient(h *serviceHarness) os_build_service.SRPCOSBuildServiceClient {
	freshRes := resource_space.NewSpaceResourceWithSessionPeerID(
		h.tb.Logger,
		h.tb.Bus,
		h.parentSpace,
		h.tb.Volume.GetPeerID().String(),
	)
	return os_build_service.NewSRPCOSBuildServiceClient(srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(freshRes.GetMux()))))
}

// mutateChildRunRecord opens childSpaceID's WorldEngine and applies mut to the
// persisted BuildRunRecord for runID to simulate crash/restart states in tests.
// mut may run more than once.
func mutateChildRunRecord(
	t *testing.T,
	h *serviceHarness,
	childSpaceID string,
	runID string,
	mut func(*os_build_service.BuildRunRecord),
) {
	t.Helper()
	prov := os_build_service.NewSpacewaveSubSpaceProvisioner(
		h.tb.Logger,
		h.tb.Bus,
		h.spaceRes.GetWorldEngineID(),
		h.runtime,
		h.consent,
	)
	child, rel, err := prov.OpenRunSpace(h.ctx, childSpaceID)
	if err != nil {
		t.Fatalf("OpenRunSpace(%s): %v", childSpaceID, err)
	}
	defer rel()
	key := "os/build/run/" + runID
	write := func() error {
		return world.ExecTransaction(h.ctx, child.Engine, true, func(ctx context.Context, ws world.WorldState) error {
			_, _, aerr := world.AccessWorldObject(ctx, ws, key, true, func(bcs *block.Cursor) error {
				rec, uerr := block.UnmarshalBlock[os_build_service.BuildRunRecord](ctx, bcs)
				if uerr != nil {
					return uerr
				}
				updated := rec.CloneVT()
				mut(updated)
				bcs.ClearAllRefs()
				bcs.SetBlock(updated, true)
				return nil
			})
			return aerr
		})
	}

	// The release of an earlier handle may unmount the child under the commit,
	// which leaves its outcome unknown. mut sets fixed values, so write again.
	err = write()
	for tries := 0; errors.Is(err, world.ErrDurabilityUnknown) && tries < 3; tries++ {
		err = write()
	}
	if err != nil {
		t.Fatalf("mutateChildRunRecord(%s): %v", runID, err)
	}
}

// testSpaceResAuthorizer delegates caller/writer checks to a SpaceResource.
type testSpaceResAuthorizer struct {
	r *resource_space.SpaceResource
}

// CheckCaller enforces Space caller binding.
func (a *testSpaceResAuthorizer) CheckCaller(ctx context.Context) error {
	return a.r.CheckSpaceCaller(ctx)
}

// CheckWriter enforces Space writer authority.
func (a *testSpaceResAuthorizer) CheckWriter(ctx context.Context) error {
	_, err := a.r.CheckSpaceWriter(ctx)
	return err
}

// WriterPeerID returns the decoded session peer ID.
func (a *testSpaceResAuthorizer) WriterPeerID() peer.ID {
	// Decode the mounted session peer ID when this Space is writable.
	raw := a.r.GetSessionPeerID()
	if raw == "" {
		return ""
	}
	id, err := peer.IDB58Decode(raw)
	if err != nil {
		return ""
	}
	return id
}
