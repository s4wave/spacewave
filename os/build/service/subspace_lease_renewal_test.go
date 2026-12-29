package os_build_service_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/aperturerobotics/starpc/srpc"
	"github.com/s4wave/spacewave/db/world"
	forge_runtime "github.com/s4wave/spacewave/forge/runtime"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	os_build_service "github.com/s4wave/spacewave/os/build/service"
	os_workspace "github.com/s4wave/spacewave/os/workspace"
)

// TestOSBuildForgeRunPastLeaseRenewal runs a full Forge build through
// OSBuildService and SpacewaveSubSpaceProvisioner with a fast lease renewal
// interval, holding the sandbox build task active until WorkerAdmission
// completes at least two real World lease renewals before finishing the build.
func TestOSBuildForgeRunPastLeaseRenewal(t *testing.T) {
	// Gate the Forge build task on renewalDone so the build stays active past lease renewals.
	taskEntered := make(chan struct{}, 1)
	renewalDone := make(chan struct{})
	var enterOnce sync.Once
	rt := newScriptedRuntime(func(
		ctx context.Context,
		req *forge_sandbox.StartRequest,
		inMounts map[string]string,
		outDir string,
	) (int, string, error) {
		enterOnce.Do(func() { close(taskEntered) })
		select {
		case <-renewalDone:
		case <-ctx.Done():
			return 1, "", ctx.Err()
		}
		return defaultWholeScriptedHandler(ctx, req, inMounts, outDir)
	})

	// Boot a real Spacewave harness, seed inputs, and attach a fast-renewing provisioner.
	h := newServiceHarness(t, rt, nil, false)
	workerKey := "worker/build-lease-renew"
	brRef := h.seedUnixFSObject("os/sources/buildroot", sampleSourceFS("br-lease-v1"))
	h.seedDevice("device/builder-lease", h.approvedTestDevice(workerKey))
	h.seedWorkspace("os/workspace/qemu-lease", &os_workspace.SkiffOSWorkspace{
		Name:                  "QEMU Lease",
		Board:                 "intel/x64",
		Layers:                []*os_workspace.SkiffOSLayer{{Name: "virt/qemu"}},
		BuildrootSourceKey:    "os/sources/buildroot",
		BuildrootRevision:     brRef,
		DraftRevision:         1,
		BuildrootConfigDigest: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		LinuxConfigDigest:     "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
		OverrideFragments: []*os_workspace.WorkspaceOverrideFragment{
			{Path: "buildroot/override", Content: "BR2_PACKAGE_JQ=y\n"},
		},
	})
	prov := os_build_service.NewSpacewaveSubSpaceProvisioner(
		h.tb.Logger,
		h.tb.Bus,
		h.parentSpace.GetWorldEngineID(),
		rt,
		h.consent,
	)
	prov.SetRenewInterval(25 * time.Millisecond)
	svc := os_build_service.NewService(os_build_service.Options{
		ParentSpaceID:         h.parentID,
		ParentEngine:          h.parentEngine,
		ParentWorldState:      h.parentWS,
		Authorizer:            foreignHostAuthorizer{peerID: h.tb.Volume.GetPeerID()},
		Provisioner:           prov,
		Consent:               h.consent,
		DefaultBuildEnvDigest: "env-digest-test-v1",
		ToolRoot:              h.toolRoot,
	})
	t.Cleanup(svc.Close)
	mux := srpc.NewMux()
	if err := os_build_service.SRPCRegisterOSBuildService(mux, svc); err != nil {
		t.Fatal(err)
	}
	client := os_build_service.NewSRPCOSBuildServiceClient(srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(mux))))

	// Plan and start the real Forge build run inside the disposable child Space.
	runCtx, cancelRun := context.WithTimeout(h.ctx, 30*time.Second)
	defer cancelRun()
	planResp, err := client.PlanBuild(runCtx, &os_build_service.PlanBuildRequest{
		WorkspaceKey:              "os/workspace/qemu-lease",
		ExpectedWorkspaceRevision: 1,
		Mode:                      os_build_service.BuildMode_BUILD_MODE_WHOLE,
		DeviceKey:                 "device/builder-lease",
		RequiredOutputs:           []string{"bzImage", "rootfs.cpio", "manifest.json"},
		PromoteTargets:            []string{"os/artifacts/qemu-lease"},
	})
	if err != nil {
		t.Fatalf("PlanBuild: %v", err)
	}
	planSnap := planResp.GetSnapshot()
	startResp, err := client.StartBuild(runCtx, &os_build_service.StartBuildRequest{
		RunId:                     planSnap.GetRunId(),
		PlanDigest:                planSnap.GetPlanDigest(),
		ExpectedWorkspaceRevision: 1,
	})
	if err != nil {
		t.Fatalf("StartBuild: %v", err)
	}

	// Wait until the Forge build task is actively executing inside the child Space.
	select {
	case <-taskEntered:
	case <-runCtx.Done():
		t.Fatal("timed out waiting for Forge build task to enter sandbox")
	}

	// Open the child Space World and observe at least two real WorkerAdmission lease renewals.
	childWS := openChildWorldState(t, h, startResp.GetSnapshot().GetChildSpaceId())
	capKey := forge_runtime.BuildWorkerCapacityObjectKey(workerKey)
	initialCap, err := forge_runtime.LookupWorkerCapacity(runCtx, childWS, workerKey)
	if err != nil {
		t.Fatalf("LookupWorkerCapacity during build: %v", err)
	}
	lastExpiry := initialCap.GetOwnerLeaseExpiresAt().AsTime()
	renewals := 0
	for renewals < 2 {
		seen, err := world.GetObjectRoot(runCtx, childWS, capKey)
		if err != nil {
			t.Fatalf("GetObjectRoot: %v", err)
		}
		cur, err := forge_runtime.LookupWorkerCapacity(runCtx, childWS, workerKey)
		if err != nil {
			t.Fatalf("LookupWorkerCapacity: %v", err)
		}
		if exp := cur.GetOwnerLeaseExpiresAt().AsTime(); exp.After(lastExpiry) {
			lastExpiry = exp
			renewals++
			continue
		}
		if err := world.WaitObjectChange(runCtx, childWS, seen); err != nil {
			t.Fatalf("wait for Forge build lease renewal #%d: %v", renewals+1, err)
		}
	}

	// Release the Forge build task and verify the run completes successfully.
	close(renewalDone)
	done := drainWatchToTerminal(t, runCtx, client, &os_build_service.WatchBuildRunRequest{
		RunId: startResp.GetSnapshot().GetRunId(),
	})
	if done.GetPhase() != os_build_service.RunPhase_RUN_PHASE_SUCCEEDED {
		t.Fatalf("expected RUN_PHASE_SUCCEEDED after %d lease renewals, got %s (reason=%q)", renewals, done.GetPhase(), done.GetFailureReason())
	}
}
