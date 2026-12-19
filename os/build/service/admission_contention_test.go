package os_build_service_test

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
	forge_execution "github.com/s4wave/spacewave/forge/execution"
	forge_pass "github.com/s4wave/spacewave/forge/pass"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	forge_task "github.com/s4wave/spacewave/forge/task"
	os_build_service "github.com/s4wave/spacewave/os/build/service"
	os_workspace "github.com/s4wave/spacewave/os/workspace"
	s4wave_device "github.com/s4wave/spacewave/sdk/device"
)

// contentionShowInfoJSON defines three independent parallel leaf packages
// (matching the Thumper host-xxhash / host-lzip fan-out) with zero inter-package
// dependencies so Forge schedules them concurrently against a 1-slot Worker.
var contentionShowInfoJSON = []byte(`{
  "host-xxhash": {
    "type": "host",
    "virtual": false,
    "version": "0.8.2",
    "package_dir": "package/xxhash",
    "build_dir": "build/host-xxhash-0.8.2",
    "dependencies": []
  },
  "host-lzip": {
    "type": "host",
    "virtual": false,
    "version": "1.24.1",
    "package_dir": "package/lzip",
    "build_dir": "build/host-lzip-1.24.1",
    "dependencies": []
  },
  "host-pkgconf": {
    "type": "host",
    "virtual": false,
    "version": "2.1.1",
    "package_dir": "package/pkgconf",
    "build_dir": "build/host-pkgconf-2.1.1",
    "dependencies": []
  }
}`)

// TestGraphBuildContentionWaitsOnWorkerCapacity proves that parallel Forge
// package tasks (host-xxhash, host-lzip, host-pkgconf) competing for a tightly
// bounded 1-slot Worker wait cleanly on capacity object root changes via
// official WorkerAdmission, record CapacityWaiting on the waiting Execution,
// never exceed declared CPU/memory bounds, and complete with verified outputs.
func TestGraphBuildContentionWaitsOnWorkerCapacity(t *testing.T) {
	// Boot the real Spacewave harness with a 3-leaf graph and 1-slot approved Device.
	h := newServiceHarness(t, nil, &staticShowInfoEvaluator{rawJSON: contentionShowInfoJSON}, false)
	brRef := h.seedUnixFSObject("os/sources/buildroot", sampleSourceFS("contention-br"))
	h.seedDevice("device/tight-builder", boundedOneSlotDevice(h, "worker/tight-builder"))
	h.seedWorkspace("os/workspace/tight-graph", &os_workspace.SkiffOSWorkspace{
		Name:                  "Tight Capacity Graph",
		Board:                 "intel/x64",
		BuildrootSourceKey:    "os/sources/buildroot",
		BuildrootRevision:     brRef,
		DraftRevision:         1,
		BuildrootConfigDigest: "1111111111111111111111111111111111111111111111111111111111111111",
		OverrideFragments: []*os_workspace.WorkspaceOverrideFragment{
			{Path: "buildroot/override", Content: "BR2_x86_64=y\n"},
		},
	})

	// Track concurrent active package sandboxes and hold the first package until
	// a sibling leaf Execution records CapacityWaiting in the child Space World.
	var active atomic.Int32
	var maxActive atomic.Int32
	var builtMu sync.Mutex
	builtPkgs := make(map[string]int)
	firstEntered := make(chan struct{})
	releaseFirst := make(chan struct{})
	var holdOnce sync.Once
	h.runtime.handler = func(ctx context.Context, req *forge_sandbox.StartRequest, inMounts map[string]string, outDir string) (int, string, error) {
		// Enforce concurrency accounting and hold the first package task on releaseFirst.
		if req.Spec.GetEnv()["SW_STEP"] == "package" {
			cur := active.Add(1)
			defer active.Add(-1)
			recordMaxInt32(&maxActive, cur)
			pkg := req.Spec.GetEnv()["SW_PKG_NAME"]
			builtMu.Lock()
			builtPkgs[pkg]++
			builtMu.Unlock()
			holdOnce.Do(func() {
				close(firstEntered)
				select {
				case <-releaseFirst:
				case <-ctx.Done():
				}
			})
		}
		return defaultWholeScriptedHandler(ctx, req, inMounts, outDir)
	}

	// Plan and start the 3-leaf graph build on the bounded 1-slot Worker.
	planResp, err := h.client.PlanBuild(h.ctx, &os_build_service.PlanBuildRequest{
		WorkspaceKey:    "os/workspace/tight-graph",
		Mode:            os_build_service.BuildMode_BUILD_MODE_GRAPH,
		DeviceKey:       "device/tight-builder",
		RequiredOutputs: []string{"rootfs.cpio", "manifest.json"},
	})
	if err != nil {
		t.Fatalf("PlanBuild(contention graph) failed: %v", err)
	}
	childWS := openChildWorldState(t, h, planResp.GetSnapshot().GetChildSpaceId())
	taskKeys := loadPlannedTaskKeys(t, h.ctx, childWS, planResp.GetSnapshot().GetRunId())
	if _, err := h.client.StartBuild(h.ctx, &os_build_service.StartBuildRequest{
		RunId:      planResp.GetSnapshot().GetRunId(),
		PlanDigest: planResp.GetSnapshot().GetPlanDigest(),
	}); err != nil {
		t.Fatalf("StartBuild(contention graph) failed: %v", err)
	}

	// Wait deterministically for the first package to hold the sole Worker slot
	// and for a contending sibling Execution to report CapacityWaiting via World watch.
	waitCtx, cancelWait := context.WithTimeout(h.ctx, 30*time.Second)
	defer cancelWait()
	select {
	case <-firstEntered:
	case <-waitCtx.Done():
		t.Fatal("timed out waiting for first package task to start")
	}
	waitingExecKey, err := waitForCapacityWaiting(waitCtx, childWS, taskKeys, "worker/tight-builder")
	if err != nil {
		close(releaseFirst)
		t.Fatalf("expected contending sibling Execution to report CapacityWaiting: %v", err)
	}
	t.Logf("observed CapacityWaiting on %s while first package held 1-slot Worker", waitingExecKey)
	close(releaseFirst)

	// Drain WatchBuildRun to terminal and verify bounded concurrency + full success.
	done := drainWatchToTerminal(t, waitCtx, h.client, &os_build_service.WatchBuildRunRequest{
		RunId: planResp.GetSnapshot().GetRunId(),
	})
	if done.GetPhase() != os_build_service.RunPhase_RUN_PHASE_SUCCEEDED || !done.GetOutputsVerified() {
		t.Fatalf("contention graph build failed: phase=%s verified=%v reason=%q", done.GetPhase(), done.GetOutputsVerified(), done.GetFailureReason())
	}
	if got := maxActive.Load(); got != 1 {
		t.Fatalf("bounded 1-slot Worker exceeded capacity: max concurrent packages = %d, want 1", got)
	}
	builtMu.Lock()
	defer builtMu.Unlock()
	for _, pkg := range []string{"host-xxhash", "host-lzip", "host-pkgconf"} {
		if builtPkgs[pkg] != 1 {
			t.Fatalf("expected package %s built once, got %d (all=%v)", pkg, builtPkgs[pkg], builtPkgs)
		}
	}
}

// TestGraphBuildContentionCancelsCleanlyWhileWaiting proves that canceling a
// build while a contending package is blocked in WorkerAdmission Reserve
// waiting on capacity root change unblocks cleanly into RUN_PHASE_CANCELED.
func TestGraphBuildContentionCancelsCleanlyWhileWaiting(t *testing.T) {
	// Seed a 1-slot Worker and parallel leaf graph workspace.
	h := newServiceHarness(t, nil, &staticShowInfoEvaluator{rawJSON: contentionShowInfoJSON}, false)
	brRef := h.seedUnixFSObject("os/sources/buildroot", sampleSourceFS("contention-cancel"))
	h.seedDevice("device/tight-cancel", boundedOneSlotDevice(h, "worker/tight-cancel"))
	h.seedWorkspace("os/workspace/tight-cancel", &os_workspace.SkiffOSWorkspace{
		Name:                  "Tight Capacity Cancel",
		Board:                 "intel/x64",
		BuildrootSourceKey:    "os/sources/buildroot",
		BuildrootRevision:     brRef,
		DraftRevision:         1,
		BuildrootConfigDigest: "2222222222222222222222222222222222222222222222222222222222222222",
		OverrideFragments: []*os_workspace.WorkspaceOverrideFragment{
			{Path: "buildroot/override", Content: "BR2_x86_64=y\n"},
		},
	})

	// Hold the first package until cancellation while the sibling waits on capacity.
	firstEntered := make(chan struct{})
	var holdOnce sync.Once
	h.runtime.handler = func(ctx context.Context, req *forge_sandbox.StartRequest, inMounts map[string]string, outDir string) (int, string, error) {
		// Block the first running package task until the sandbox context cancels.
		if req.Spec.GetEnv()["SW_STEP"] == "package" {
			holdOnce.Do(func() { close(firstEntered) })
			<-ctx.Done()
			return 137, "canceled", ctx.Err()
		}
		return defaultWholeScriptedHandler(ctx, req, inMounts, outDir)
	}

	// Plan and start the contended graph build.
	planResp, err := h.client.PlanBuild(h.ctx, &os_build_service.PlanBuildRequest{
		WorkspaceKey:    "os/workspace/tight-cancel",
		Mode:            os_build_service.BuildMode_BUILD_MODE_GRAPH,
		DeviceKey:       "device/tight-cancel",
		RequiredOutputs: []string{"rootfs.cpio", "manifest.json"},
	})
	if err != nil {
		t.Fatalf("PlanBuild(contention cancel) failed: %v", err)
	}
	childWS := openChildWorldState(t, h, planResp.GetSnapshot().GetChildSpaceId())
	taskKeys := loadPlannedTaskKeys(t, h.ctx, childWS, planResp.GetSnapshot().GetRunId())
	if _, err := h.client.StartBuild(h.ctx, &os_build_service.StartBuildRequest{
		RunId:      planResp.GetSnapshot().GetRunId(),
		PlanDigest: planResp.GetSnapshot().GetPlanDigest(),
	}); err != nil {
		t.Fatalf("StartBuild(contention cancel) failed: %v", err)
	}

	// Wait until a contending sibling Execution is blocked in CapacityWaiting, then cancel.
	waitCtx, cancelWait := context.WithTimeout(h.ctx, 30*time.Second)
	defer cancelWait()
	select {
	case <-firstEntered:
	case <-waitCtx.Done():
		t.Fatal("timed out waiting for first package to occupy Worker slot")
	}
	if _, err := waitForCapacityWaiting(waitCtx, childWS, taskKeys, "worker/tight-cancel"); err != nil {
		t.Fatalf("expected contending Execution to enter CapacityWaiting before cancel: %v", err)
	}
	if _, err := h.client.CancelBuildRun(waitCtx, &os_build_service.CancelBuildRunRequest{
		RunId:  planResp.GetSnapshot().GetRunId(),
		Reason: "operator canceled contended build",
	}); err != nil {
		t.Fatalf("CancelBuildRun failed: %v", err)
	}

	// Verify the run drains cleanly to RUN_PHASE_CANCELED without hanging.
	done := drainWatchToTerminal(t, waitCtx, h.client, &os_build_service.WatchBuildRunRequest{
		RunId: planResp.GetSnapshot().GetRunId(),
	})
	if done.GetPhase() != os_build_service.RunPhase_RUN_PHASE_CANCELED {
		t.Fatalf("expected RUN_PHASE_CANCELED, got %s (reason=%q)", done.GetPhase(), done.GetFailureReason())
	}
}

// openChildWorldState mounts childSpaceID read-only through the real Spacewave
// sub-Space provisioner and registers cleanup on t.
func openChildWorldState(t *testing.T, h *serviceHarness, childSpaceID string) world.WorldState {
	t.Helper()
	prov := os_build_service.NewSpacewaveSubSpaceProvisioner(
		h.tb.Logger,
		h.tb.Bus,
		h.parentSpace.GetWorldEngineID(),
		h.runtime,
		h.consent,
	)
	child, release, err := prov.OpenRunSpace(h.ctx, childSpaceID)
	if err != nil {
		t.Fatalf("OpenRunSpace(%s): %v", childSpaceID, err)
	}
	t.Cleanup(release)
	return child.WorldState
}

// boundedOneSlotDevice returns an approved bwrap Device sized to admit exactly
// one 1000m CPU / 512 MiB Forge package task at a time.
func boundedOneSlotDevice(h *serviceHarness, workerKey string) *s4wave_device.Device {
	dev := h.approvedTestDevice(workerKey)
	dev.Capabilities[0].WorkerDeclaration.MilliCpu = 1000
	dev.Capabilities[0].WorkerDeclaration.MemoryBytes = 512 << 20
	return dev
}

// loadPlannedTaskKeys reads the persisted BuildRunRecord inside childWS and
// returns every planned Forge Task object key.
func loadPlannedTaskKeys(t *testing.T, ctx context.Context, childWS world.WorldState, runID string) []string {
	// Read the persisted BuildRunRecord block from the child Space World.
	t.Helper()
	obj, exists, err := childWS.GetObject(ctx, "os/build/run/"+runID)
	defer world.ReleaseObjectState(obj)
	if err != nil || !exists || obj == nil {
		t.Fatalf("GetObject(os/build/run/%s): exists=%v err=%v", runID, exists, err)
	}
	var rec *os_build_service.BuildRunRecord
	_, _, err = world.AccessObjectState(ctx, obj, false, func(bcs *block.Cursor) error {
		var uerr error
		rec, uerr = block.UnmarshalBlock[os_build_service.BuildRunRecord](ctx, bcs)
		return uerr
	})
	if err != nil {
		t.Fatalf("UnmarshalBlock(BuildRunRecord): %v", err)
	}

	// Collect non-empty Forge Task object keys across every planned step.
	keys := make([]string, 0, len(rec.GetSteps()))
	for _, step := range rec.GetSteps() {
		if k := strings.TrimSpace(step.GetTaskKey()); k != "" {
			keys = append(keys, k)
		}
	}
	if len(keys) == 0 {
		t.Fatalf("expected planned Forge task keys in BuildRunRecord for %s", runID)
	}
	return keys
}

// waitForCapacityWaiting watches childWS via WaitSeqno (zero polling) until at
// least one Forge Execution under taskKeys records CapacityWaiting for workerKey.
func waitForCapacityWaiting(
	ctx context.Context,
	childWS world.WorldState,
	taskKeys []string,
	workerKey string,
) (string, error) {
	// Scan current child Space executions and block on WaitSeqno after each revision.
	for {
		seq, err := childWS.GetSeqno(ctx)
		if err != nil {
			return "", err
		}
		if execKey := findCapacityWaitingExecution(ctx, childWS, taskKeys, workerKey); execKey != "" {
			return execKey, nil
		}
		if _, err := childWS.WaitSeqno(ctx, seq+1); err != nil {
			return "", err
		}
	}
}

// findCapacityWaitingExecution scans taskKeys' Pass Executions and returns the
// first Execution currently reporting CapacityWaiting on workerKey.
func findCapacityWaitingExecution(
	ctx context.Context,
	childWS world.WorldState,
	taskKeys []string,
	workerKey string,
) string {
	// Inspect every Pass and Execution under the planned Task keys.
	for _, taskKey := range taskKeys {
		passKeys, err := forge_task.ListTaskPasses(ctx, childWS, taskKey)
		if err != nil {
			continue
		}
		for _, passKey := range passKeys {
			execKeys, err := forge_pass.ListPassExecutions(ctx, childWS, passKey)
			if err != nil {
				continue
			}
			for _, execKey := range execKeys {
				execBody, execObj, err := forge_execution.LookupExecution(ctx, childWS, execKey)
				world.ReleaseObjectState(execObj)
				if err != nil || execBody == nil {
					continue
				}
				if execBody.GetWaiting().GetCapacity().GetWorkerObjectKey() == workerKey {
					return execKey
				}
			}
		}
	}
	return ""
}

// recordMaxInt32 updates dst to max(dst, candidate) atomically.
func recordMaxInt32(dst *atomic.Int32, candidate int32) {
	for {
		prev := dst.Load()
		if candidate <= prev || dst.CompareAndSwap(prev, candidate) {
			return
		}
	}
}
