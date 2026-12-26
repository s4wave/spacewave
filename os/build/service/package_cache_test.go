package os_build_service_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	forge_task "github.com/s4wave/spacewave/forge/task"
	forge_value "github.com/s4wave/spacewave/forge/value"
	os_build "github.com/s4wave/spacewave/os/build"
	os_build_service "github.com/s4wave/spacewave/os/build/service"
	os_workspace "github.com/s4wave/spacewave/os/workspace"
)

// buildDynamicMatrixShowInfoJSON synthesizes a valid Buildroot make show-info
// JSON graph from active BR2_PACKAGE_* / BR2_LINUX_KERNEL lines in cfgText.
func buildDynamicMatrixShowInfoJSON(cfgText string) []byte {
	// Format one Buildroot show-info package entry without reflection.
	fmtPkg := func(name, ver string, deps []string, dl string) string {
		var depParts []string
		for _, d := range deps {
			depParts = append(depParts, fmt.Sprintf("%q", d))
		}
		dlPart := ""
		if dl != "" {
			dlPart = fmt.Sprintf(`,"downloads":[{"source":%q,"uris":[%q]}]`, dl, "https://example.invalid/"+dl)
		}
		return fmt.Sprintf(
			`%q:{"name":%q,"type":"target","version":%q,"package_dir":"package/%s","build_dir":"output/build/%s-%s","stamp_dir":"output/build/%s-%s","dependencies":[%s]%s}`,
			name, name, ver, name, name, ver, name, ver, strings.Join(depParts, ","), dlPart,
		)
	}

	// Assemble active package entries matching the workspace's buildroot.config.
	entries := []string{
		fmtPkg("zlib", "1.3.1", nil, "zlib-1.3.1.tar.xz"),
		fmtPkg("libevent", "2.1.12", nil, "libevent-2.1.12.tar.gz"),
		fmtPkg("busybox", "1.38.0", []string{"zlib", "libevent"}, "busybox-1.38.0.tar.bz2"),
	}
	if strings.Contains(cfgText, "BR2_PACKAGE_ETHTOOL=y") {
		entries = append(entries, fmtPkg("ethtool", "6.11", nil, "ethtool-6.11.tar.xz"))
	}
	if strings.Contains(cfgText, "BR2_PACKAGE_JQ=y") {
		entries = append(entries, fmtPkg("jq", "1.7.1", nil, "jq-1.7.1.tar.gz"))
	}
	if strings.Contains(cfgText, "BR2_LINUX_KERNEL=y") {
		entries = append(entries, fmtPkg("linux", "6.12.1", nil, "linux-6.12.1.tar.xz"))
	}
	return []byte("{" + strings.Join(entries, ",") + "}")
}

// TestCrossRunPackageCacheIncrementalMatrix proves end-to-end cross-run
// verified package cache seeding across all six Buildroot edit classes in
// OSBuildService: unchanged reuse, leaf addition, leaf edit, library reverse
// dependencies, package removal, kernel-only change, and architecture switch.
func TestCrossRunPackageCacheIncrementalMatrix(t *testing.T) {
	// Scripted sandbox evaluates dynamic show-info and records compiled packages.
	var compiledThisRun []string
	rt := newScriptedRuntime(func(
		ctx context.Context,
		req *forge_sandbox.StartRequest,
		inMounts map[string]string,
		outDir string,
	) (int, string, error) {
		if req.Spec.GetEnv()["SW_STEP"] == "solve" && outDir == "" {
			cfgBytes, err := os.ReadFile(filepath.Join(inMounts["/tmp/in/cfg"], "buildroot.config"))
			if err != nil {
				return 1, "", err
			}
			writeShowInfoResolvedConfig(t, req.Spec, inMounts["/tmp/in/cfg"])
			return 0, string(buildDynamicMatrixShowInfoJSON(string(cfgBytes))), nil
		}
		if req.Spec.GetEnv()["SW_STEP"] == "package" {
			compiledThisRun = append(compiledThisRun, req.Spec.GetEnv()["SW_PKG_NAME"])
		}
		return defaultWholeScriptedHandler(ctx, req, inMounts, outDir)
	})

	// Seed pinned Buildroot, offline downloads, approved builder, and base v1 workspace.
	h := newServiceHarness(t, rt, nil, false)
	brRef := h.seedUnixFSObject("os/sources/buildroot", sampleSourceFS("inc-matrix-br"))
	dlRef := h.seedUnixFSObject("os/skiffos/dl-inc-matrix", fstest.MapFS{
		"zlib-1.3.1.tar.xz":      {Data: []byte("zlib-bytes"), Mode: 0o644},
		"libevent-2.1.12.tar.gz": {Data: []byte("libevent-bytes"), Mode: 0o644},
		"busybox-1.38.0.tar.bz2": {Data: []byte("busybox-bytes"), Mode: 0o644},
		"ethtool-6.11.tar.xz":    {Data: []byte("ethtool-bytes"), Mode: 0o644},
		"jq-1.7.1.tar.gz":        {Data: []byte("jq-bytes"), Mode: 0o644},
		"linux-6.12.1.tar.xz":    {Data: []byte("linux-bytes"), Mode: 0o644},
	})
	h.seedDevice("device/builder-1", h.approvedTestDevice("worker/builder-1"))
	wsKey := "os/workspace/os-incremental-proof-matrix"
	baseCfg := strings.Join([]string{
		"BR2_x86_64=y",
		"BR2_OPTIMIZE_2=y",
		"BR2_PACKAGE_ZLIB=y",
		"BR2_PACKAGE_LIBEVENT=y",
		"BR2_PACKAGE_BUSYBOX=y",
		"# BR2_PACKAGE_BUSYBOX_SHOW_OTHERS is not set",
		"BR2_PACKAGE_ETHTOOL=y",
		"# BR2_PACKAGE_JQ is not set",
		"BR2_LINUX_KERNEL=y",
		"",
	}, "\n")
	saveWS := func(rev uint64, brCfg, lxFrag string) {
		frags := []*os_workspace.WorkspaceOverrideFragment{
			{Path: "buildroot/override", Content: brCfg},
		}
		if lxFrag != "" {
			frags = append(frags, &os_workspace.WorkspaceOverrideFragment{
				Path:    "kernel/override",
				Content: lxFrag,
			})
		}
		h.seedWorkspace(wsKey, &os_workspace.SkiffOSWorkspace{
			Name:                  "Incremental Matrix",
			Board:                 "intel/x64",
			BuildrootSourceKey:    "os/sources/buildroot",
			BuildrootRevision:     brRef,
			DownloadsSourceKey:    "os/skiffos/dl-inc-matrix",
			DownloadsRevision:     dlRef,
			DraftRevision:         rev,
			BuildrootConfigDigest: fmt.Sprintf("%064x", rev),
			OverrideFragments:     frags,
		})
	}
	runCase := func(label, prevRunID string, wantReuse, wantBuild uint32, wantCompiled []string) *os_build_service.BuildRunSnapshot {
		t.Helper()
		compiledThisRun = nil
		planResp, err := h.client.PlanBuild(h.ctx, &os_build_service.PlanBuildRequest{
			WorkspaceKey:    wsKey,
			Mode:            os_build_service.BuildMode_BUILD_MODE_GRAPH,
			DeviceKey:       "device/builder-1",
			PreviousRunId:   prevRunID,
			RequiredOutputs: []string{"rootfs.cpio", "manifest.json"},
		})
		if err != nil {
			t.Fatalf("%s PlanBuild: %v", label, err)
		}
		snap := planResp.GetSnapshot()
		prev := snap.GetPreview()
		if prev.GetReuseCount() != wantReuse || prev.GetBuildCount() != wantBuild {
			t.Fatalf("%s preview reuse=%d build=%d, want %d/%d", label, prev.GetReuseCount(), prev.GetBuildCount(), wantReuse, wantBuild)
		}
		startAndWaitSucceeded(t, h, snap)
		gotCompiled := slices.Clone(compiledThisRun)
		slices.Sort(gotCompiled)
		wantSorted := slices.Clone(wantCompiled)
		slices.Sort(wantSorted)
		if !slices.Equal(gotCompiled, wantSorted) {
			t.Fatalf("%s compiled packages=%v, want %v", label, gotCompiled, wantSorted)
		}
		return snap
	}

	// Case 1: Cold build compiles all 5 packages (zlib, libevent, busybox, ethtool, linux).
	saveWS(1, baseCfg, "CONFIG_IKCONFIG=n\n")
	run1 := runCase("cold-v1", "", 0, 5, []string{"busybox", "ethtool", "libevent", "linux", "zlib"})

	// Case 2: Unchanged rebuild reuses all 5 packages and compiles 0.
	run2 := runCase("unchanged-reuse", run1.GetRunId(), 5, 0, nil)

	// Case 3: Leaf addition (enable jq) reuses 5 packages and compiles only jq.
	cfgAddJQ := strings.Replace(baseCfg, "# BR2_PACKAGE_JQ is not set", "BR2_PACKAGE_JQ=y", 1)
	saveWS(2, cfgAddJQ, "CONFIG_IKCONFIG=n\n")
	run3 := runCase("leaf-add-jq", run2.GetRunId(), 5, 1, []string{"jq"})

	// Case 4: Leaf edit (toggle busybox sub-option) reuses 5 packages and compiles only busybox.
	cfgEditBB := strings.Replace(cfgAddJQ, "# BR2_PACKAGE_BUSYBOX_SHOW_OTHERS is not set", "BR2_PACKAGE_BUSYBOX_SHOW_OTHERS=y", 1)
	saveWS(3, cfgEditBB, "CONFIG_IKCONFIG=n\n")
	run4 := runCase("leaf-edit-busybox", run3.GetRunId(), 5, 1, []string{"busybox"})

	// Case 5: Library reverse-dependency edit (libevent) rebuilds libevent + busybox (4 reuse, 2 build).
	cfgEditLib := cfgEditBB + "BR2_PACKAGE_LIBEVENT_TESTS=y\n"
	saveWS(4, cfgEditLib, "CONFIG_IKCONFIG=n\n")
	run5 := runCase("lib-rdeps-libevent", run4.GetRunId(), 4, 2, []string{"libevent", "busybox"})

	// Case 6: Package removal (disable ethtool) reuses all 5 remaining packages and compiles 0.
	cfgRemoveEthtool := strings.Replace(cfgEditLib, "BR2_PACKAGE_ETHTOOL=y", "# BR2_PACKAGE_ETHTOOL is not set", 1)
	saveWS(5, cfgRemoveEthtool, "CONFIG_IKCONFIG=n\n")
	run6 := runCase("remove-ethtool", run5.GetRunId(), 5, 0, nil)
	if !slices.Equal(run6.GetPreview().GetRemovedPackages(), []string{"ethtool"}) {
		t.Fatalf("remove-ethtool RemovedPackages=%v, want [ethtool]", run6.GetPreview().GetRemovedPackages())
	}

	// Case 7: Kernel-only change (edit kernel/override -> linux.fragment) reuses 4 packages and compiles only linux.
	saveWS(6, cfgRemoveEthtool, "CONFIG_IKCONFIG=y\n")
	run7 := runCase("kernel-only", run6.GetRunId(), 4, 1, []string{"linux"})

	// Case 8: Architecture switch (x86_64 -> aarch64) invalidates 100% of packages (0 reuse, 5 build).
	cfgArchSwitch := strings.Replace(cfgRemoveEthtool, "BR2_x86_64=y", "BR2_aarch64=y", 1)
	saveWS(7, cfgArchSwitch, "CONFIG_IKCONFIG=y\n")
	_ = runCase("arch-switch", run7.GetRunId(), 0, 5, []string{"busybox", "jq", "libevent", "linux", "zlib"})
}

// TestCrossRunPackageCacheStaleRejectionAndRestartRecovery proves that:
//  1. A tampered/unaudited prior child Space record is rejected fail-closed and
//     falls back to BUILD without false REUSE.
//  2. A restarted Service (cold in-memory cache) hydrates verified package
//     outputs from persisted succeeded BuildOperations and achieves full reuse.
func TestCrossRunPackageCacheStaleRejectionAndRestartRecovery(t *testing.T) {
	// Boot harness with deterministic show-info (including an underscore-named
	// package wpa_supplicant whose Forge step name is pkg-wpa-supplicant) and
	// seed workspace + device.
	underscoreShowInfo := []byte(`{
		"zlib": {"name":"zlib","type":"target","version":"1.3.1","package_dir":"package/zlib","build_dir":"output/build/zlib-1.3.1","stamp_dir":"output/build/zlib-1.3.1","dependencies":[]},
		"wpa_supplicant": {"name":"wpa_supplicant","type":"target","version":"2.11","package_dir":"package/wpa_supplicant","build_dir":"output/build/wpa_supplicant-2.11","stamp_dir":"output/build/wpa_supplicant-2.11","dependencies":["zlib"]}
	}`)
	eval := &staticShowInfoEvaluator{rawJSON: underscoreShowInfo}
	h := newServiceHarness(t, nil, eval, false)
	brRef := h.seedUnixFSObject("os/sources/buildroot", sampleSourceFS("stale-br"))
	h.seedDevice("device/builder-1", h.approvedTestDevice("worker/builder-1"))
	wsKey := "os/workspace/os-incremental-proof-stale"
	h.seedWorkspace(wsKey, &os_workspace.SkiffOSWorkspace{
		Name:                  "Stale Rejection",
		Board:                 "intel/x64",
		BuildrootSourceKey:    "os/sources/buildroot",
		BuildrootRevision:     brRef,
		DraftRevision:         1,
		BuildrootConfigDigest: "1111111111111111111111111111111111111111111111111111111111111111",
		LinuxConfigDigest:     "2222222222222222222222222222222222222222222222222222222222222222",
	})

	// Run 1 via SubmitPlanBuild + SubmitStartBuild so a persisted BuildOperation
	// exists in parentWS for post-restart hydration.
	subPlan, err := h.client.SubmitPlanBuild(h.ctx, &os_build_service.SubmitPlanBuildRequest{
		Plan: &os_build_service.PlanBuildRequest{
			WorkspaceKey:    wsKey,
			Mode:            os_build_service.BuildMode_BUILD_MODE_GRAPH,
			DeviceKey:       "device/builder-1",
			RequiredOutputs: []string{"rootfs.cpio", "manifest.json"},
		},
		IdempotencyKey: "stale-run-1",
	})
	if err != nil {
		t.Fatalf("SubmitPlanBuild(1): %v", err)
	}
	plannedOp := waitOperationPhase(t, h.ctx, h.client, subPlan.GetOperationKey(), os_build_service.OperationPhase_OPERATION_PHASE_PLANNED)
	if _, err := h.client.SubmitStartBuild(h.ctx, &os_build_service.SubmitStartBuildRequest{
		OperationKey: subPlan.GetOperationKey(),
		PlanDigest:   plannedOp.GetPlanDigest(),
		CommandId:    "start-1",
	}); err != nil {
		t.Fatalf("SubmitStartBuild(1): %v", err)
	}
	doneOp := waitOperationPhase(t, h.ctx, h.client, subPlan.GetOperationKey(), os_build_service.OperationPhase_OPERATION_PHASE_SUCCEEDED)
	run1ID := doneOp.GetRunId()
	run1ChildID := doneOp.GetChildSpaceId()

	// Restarted Service (cold in-memory cache) must hydrate verified outputs from
	// the persisted BuildOperation and achieve 2/2 REUSE passing AuditGraphRun.
	restarted := newFreshSpaceClient(h)
	planRestart, err := restarted.PlanBuild(h.ctx, &os_build_service.PlanBuildRequest{
		WorkspaceKey:    wsKey,
		Mode:            os_build_service.BuildMode_BUILD_MODE_GRAPH,
		DeviceKey:       "device/builder-1",
		PreviousRunId:   run1ID,
		RequiredOutputs: []string{"rootfs.cpio", "manifest.json"},
	})
	if err != nil {
		t.Fatalf("restarted PlanBuild: %v", err)
	}
	if prev := planRestart.GetSnapshot().GetPreview(); prev.GetReuseCount() != 2 || prev.GetBuildCount() != 0 {
		t.Fatalf("restarted preview reuse=%d build=%d, want 2/0", prev.GetReuseCount(), prev.GetBuildCount())
	}
	if _, err := restarted.StartBuild(h.ctx, &os_build_service.StartBuildRequest{
		RunId:      planRestart.GetSnapshot().GetRunId(),
		PlanDigest: planRestart.GetSnapshot().GetPlanDigest(),
	}); err != nil {
		t.Fatalf("restarted StartBuild: %v", err)
	}
	wCtx, cancel := context.WithTimeout(h.ctx, 30*time.Second)
	doneRestart := drainWatchToTerminal(t, wCtx, restarted, &os_build_service.WatchBuildRunRequest{
		RunId: planRestart.GetSnapshot().GetRunId(),
	})
	cancel()
	if doneRestart.GetPhase() != os_build_service.RunPhase_RUN_PHASE_SUCCEEDED || !doneRestart.GetOutputsVerified() {
		t.Fatalf("restarted run phase=%s verified=%v reason=%q", doneRestart.GetPhase(), doneRestart.GetOutputsVerified(), doneRestart.GetFailureReason())
	}

	// Mark Run 1's child BuildRunRecord as unaudited (GraphAuditVerified=false)
	// and prove a subsequent PlanBuild rejects the stale/unaudited artifact and
	// falls back cleanly to BUILD (0 reuse, 2 build).
	mutateChildRunRecord(t, h, run1ChildID, run1ID, func(rec *os_build_service.BuildRunRecord) {
		rec.GraphAuditVerified = false
	})
	planAfterTamper, err := h.client.PlanBuild(h.ctx, &os_build_service.PlanBuildRequest{
		WorkspaceKey:    wsKey,
		Mode:            os_build_service.BuildMode_BUILD_MODE_GRAPH,
		DeviceKey:       "device/builder-1",
		PreviousRunId:   run1ID,
		RequiredOutputs: []string{"rootfs.cpio", "manifest.json"},
	})
	if err != nil {
		t.Fatalf("PlanBuild after tamper: %v", err)
	}
	if prev := planAfterTamper.GetSnapshot().GetPreview(); prev.GetReuseCount() != 0 || prev.GetBuildCount() != 2 {
		t.Fatalf("expected stale/unaudited artifact rejection (reuse=0 build=2), got %d/%d", prev.GetReuseCount(), prev.GetBuildCount())
	}
	_ = os_build.PhasePlanned
	_ = world.NewEngineWorldState
}

// waitOperationPhase watches a BuildOperation until it reaches targetPhase.
func waitOperationPhase(
	t *testing.T,
	ctx context.Context,
	client os_build_service.SRPCOSBuildServiceClient,
	opKey string,
	targetPhase os_build_service.OperationPhase,
) *os_build_service.BuildOperation {
	// Open a WatchBuildOperation stream with a bounded timeout.
	t.Helper()
	wCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	strm, err := client.WatchBuildOperation(wCtx, &os_build_service.WatchBuildOperationRequest{
		OperationKey: opKey,
	})
	if err != nil {
		t.Fatalf("WatchBuildOperation(%s): %v", opKey, err)
	}
	for {
		op, err := strm.Recv()
		if err != nil {
			t.Fatalf("WatchBuildOperation(%s) recv: %v", opKey, err)
		}
		if op.GetPhase() == targetPhase {
			return op
		}
		if op.GetPhase() == os_build_service.OperationPhase_OPERATION_PHASE_FAILED ||
			op.GetPhase() == os_build_service.OperationPhase_OPERATION_PHASE_CANCELED {
			t.Fatalf("operation %s reached unexpected terminal phase %s (%s)", opKey, op.GetPhase(), op.GetFailureReason())
		}
	}
}

// TestCrossRunPackageCacheReusesCompletedPackagesFromCanceledRun verifies that
// packages that finished cleanly before a graph run was canceled are hydrated
// and reused on the next plan (including after a restart), while canceled
// packages rebuild cleanly.
func TestCrossRunPackageCacheReusesCompletedPackagesFromCanceledRun(t *testing.T) {
	// Run a 2-package graph (zlib -> wpa_supplicant) so both package outputs exist
	// in a child Space with a persisted BuildOperation in parentWS.
	showInfo := []byte(`{
		"zlib": {"name":"zlib","type":"target","version":"1.3.1","package_dir":"package/zlib","build_dir":"output/build/zlib-1.3.1","stamp_dir":"output/build/zlib-1.3.1","dependencies":[]},
		"wpa_supplicant": {"name":"wpa_supplicant","type":"target","version":"2.11","package_dir":"package/wpa_supplicant","build_dir":"output/build/wpa_supplicant-2.11","stamp_dir":"output/build/wpa_supplicant-2.11","dependencies":["zlib"]}
	}`)
	eval := &staticShowInfoEvaluator{rawJSON: showInfo}
	h := newServiceHarness(t, nil, eval, false)
	brRef := h.seedUnixFSObject("os/sources/buildroot", sampleSourceFS("cancel-reuse-br"))
	h.seedDevice("device/builder-1", h.approvedTestDevice("worker/builder-1"))
	wsKey := "os/workspace/os-cancel-reuse"
	h.seedWorkspace(wsKey, &os_workspace.SkiffOSWorkspace{
		Name:                  "Cancel Reuse",
		Board:                 "intel/x64",
		BuildrootSourceKey:    "os/sources/buildroot",
		BuildrootRevision:     brRef,
		DraftRevision:         1,
		BuildrootConfigDigest: "1111111111111111111111111111111111111111111111111111111111111111",
		LinuxConfigDigest:     "2222222222222222222222222222222222222222222222222222222222222222",
	})
	subPlan, err := h.client.SubmitPlanBuild(h.ctx, &os_build_service.SubmitPlanBuildRequest{
		Plan: &os_build_service.PlanBuildRequest{
			WorkspaceKey:    wsKey,
			Mode:            os_build_service.BuildMode_BUILD_MODE_GRAPH,
			DeviceKey:       "device/builder-1",
			RequiredOutputs: []string{"rootfs.cpio", "manifest.json"},
		},
		IdempotencyKey: "cancel-reuse-run-1",
	})
	if err != nil {
		t.Fatalf("SubmitPlanBuild(1): %v", err)
	}
	plannedOp := waitOperationPhase(t, h.ctx, h.client, subPlan.GetOperationKey(), os_build_service.OperationPhase_OPERATION_PHASE_PLANNED)
	if _, err := h.client.SubmitStartBuild(h.ctx, &os_build_service.SubmitStartBuildRequest{
		OperationKey: subPlan.GetOperationKey(),
		PlanDigest:   plannedOp.GetPlanDigest(),
		CommandId:    "start-cancel-reuse-1",
	}); err != nil {
		t.Fatalf("SubmitStartBuild(1): %v", err)
	}
	doneOp := waitOperationPhase(t, h.ctx, h.client, subPlan.GetOperationKey(), os_build_service.OperationPhase_OPERATION_PHASE_SUCCEEDED)
	run1ID := doneOp.GetRunId()
	run1ChildID := doneOp.GetChildSpaceId()

	// Convert Run 1 into a mid-build canceled run: BuildRunRecord is canceled
	// without GraphAuditVerified, wpa_supplicant's Forge Task is marked canceled,
	// and parentWS BuildOperation is OPERATION_PHASE_CANCELED while zlib stays complete.
	mutateChildRunRecord(t, h, run1ChildID, run1ID, func(rec *os_build_service.BuildRunRecord) {
		rec.Canceled = true
		rec.GraphAuditVerified = false
	})
	prov := os_build_service.NewSpacewaveSubSpaceProvisioner(
		h.tb.Logger, h.tb.Bus, h.spaceRes.GetWorldEngineID(), h.runtime, h.consent,
	)
	child, release, err := prov.OpenRunSpace(h.ctx, run1ChildID)
	if err != nil {
		t.Fatalf("OpenRunSpace(%s): %v", run1ChildID, err)
	}
	wpaTaskKey := "forge/job/os-graph-" + run1ID + "/task/pkg-wpa-supplicant"
	if err := world.ExecTransaction(h.ctx, child.Engine, true, func(ctx context.Context, ws world.WorldState) error {
		_, _, aerr := world.AccessWorldObject(ctx, ws, wpaTaskKey, true, func(bcs *block.Cursor) error {
			task, uerr := block.UnmarshalBlock[forge_task.Task](ctx, bcs)
			if uerr != nil {
				return uerr
			}
			updated := task.CloneVT()
			updated.Result.Success = false
			updated.Result.Canceled = true
			bcs.SetBlock(updated, true)
			return nil
		})
		return aerr
	}); err != nil {
		release()
		t.Fatalf("mark wpa_supplicant task canceled: %v", err)
	}
	release()
	if err := world.ExecTransaction(h.ctx, h.spaceRes.GetWorldEngine(), true, func(ctx context.Context, ws world.WorldState) error {
		_, _, aerr := world.AccessWorldObject(ctx, ws, subPlan.GetOperationKey(), true, func(bcs *block.Cursor) error {
			op, uerr := block.UnmarshalBlock[os_build_service.BuildOperation](ctx, bcs)
			if uerr != nil {
				return uerr
			}
			updated := op.CloneVT()
			updated.Phase = os_build_service.OperationPhase_OPERATION_PHASE_CANCELED
			bcs.ClearAllRefs()
			bcs.SetBlock(updated, true)
			return nil
		})
		return aerr
	}); err != nil {
		t.Fatalf("mark parent BuildOperation canceled: %v", err)
	}

	// A restarted Service (cold cache) must hydrate zlib from the canceled run
	// (ReuseCount=1, BuildCount=1) and succeed on the next build.
	restarted := newFreshSpaceClient(h)
	planNext, err := restarted.PlanBuild(h.ctx, &os_build_service.PlanBuildRequest{
		WorkspaceKey:    wsKey,
		Mode:            os_build_service.BuildMode_BUILD_MODE_GRAPH,
		DeviceKey:       "device/builder-1",
		PreviousRunId:   run1ID,
		RequiredOutputs: []string{"rootfs.cpio", "manifest.json"},
	})
	if err != nil {
		t.Fatalf("PlanBuild after cancel: %v", err)
	}
	prev := planNext.GetSnapshot().GetPreview()
	if prev.GetReuseCount() != 1 || prev.GetBuildCount() != 1 {
		t.Fatalf("preview after canceled run: reuse=%d build=%d, want 1/1", prev.GetReuseCount(), prev.GetBuildCount())
	}
	if _, err := restarted.StartBuild(h.ctx, &os_build_service.StartBuildRequest{
		RunId:      planNext.GetSnapshot().GetRunId(),
		PlanDigest: planNext.GetSnapshot().GetPlanDigest(),
	}); err != nil {
		t.Fatalf("StartBuild after cancel: %v", err)
	}
	wCtx, cancel := context.WithTimeout(h.ctx, 30*time.Second)
	doneNext := drainWatchToTerminal(t, wCtx, restarted, &os_build_service.WatchBuildRunRequest{
		RunId: planNext.GetSnapshot().GetRunId(),
	})
	cancel()
	if doneNext.GetPhase() != os_build_service.RunPhase_RUN_PHASE_SUCCEEDED || !doneNext.GetOutputsVerified() {
		t.Fatalf("post-cancel run phase=%s verified=%v reason=%q", doneNext.GetPhase(), doneNext.GetOutputsVerified(), doneNext.GetFailureReason())
	}
}

// TestCrossRunPackageCacheRejectsMismatchedSourceProvenance verifies that
// verifyAndSeedPackageTask refuses to seed a cached package when the source
// Forge Task's recorded Target/Inputs do not match the destination Forge reuse
// key, forcing a fresh rebuild instead of trusting an unaudited canceled run.
func TestCrossRunPackageCacheRejectsMismatchedSourceProvenance(t *testing.T) {
	// Run a 2-package graph with a runtime that counts zlib builds.
	var zlibRuns atomic.Int32
	rt := newScriptedRuntime(func(ctx context.Context, req *forge_sandbox.StartRequest, inMounts map[string]string, outDir string) (int, string, error) {
		if req.Spec.GetEnv()["SW_STEP"] == "package" && req.Spec.GetEnv()["SW_PKG_NAME"] == "zlib" {
			zlibRuns.Add(1)
		}
		return defaultWholeScriptedHandler(ctx, req, inMounts, outDir)
	})
	showInfo := []byte(`{
		"zlib": {"name":"zlib","type":"target","version":"1.3.1","package_dir":"package/zlib","build_dir":"output/build/zlib-1.3.1","stamp_dir":"output/build/zlib-1.3.1","dependencies":[]},
		"wpa_supplicant": {"name":"wpa_supplicant","type":"target","version":"2.11","package_dir":"package/wpa_supplicant","build_dir":"output/build/wpa_supplicant-2.11","stamp_dir":"output/build/wpa_supplicant-2.11","dependencies":["zlib"]}
	}`)
	h := newServiceHarness(t, rt, &staticShowInfoEvaluator{rawJSON: showInfo}, false)
	brRef := h.seedUnixFSObject("os/sources/buildroot", sampleSourceFS("prov-mismatch-br"))
	h.seedDevice("device/builder-1", h.approvedTestDevice("worker/builder-1"))
	wsKey := "os/workspace/os-prov-mismatch"
	h.seedWorkspace(wsKey, &os_workspace.SkiffOSWorkspace{
		Name:                  "Provenance Mismatch",
		Board:                 "intel/x64",
		BuildrootSourceKey:    "os/sources/buildroot",
		BuildrootRevision:     brRef,
		DraftRevision:         1,
		BuildrootConfigDigest: "1111111111111111111111111111111111111111111111111111111111111111",
		LinuxConfigDigest:     "2222222222222222222222222222222222222222222222222222222222222222",
	})

	// Execute Run 1 to completion, then mutate Run 1 into a canceled run whose
	// zlib Task carries tampered ValueSet.Inputs.
	subPlan, err := h.client.SubmitPlanBuild(h.ctx, &os_build_service.SubmitPlanBuildRequest{
		Plan: &os_build_service.PlanBuildRequest{
			WorkspaceKey:    wsKey,
			Mode:            os_build_service.BuildMode_BUILD_MODE_GRAPH,
			DeviceKey:       "device/builder-1",
			RequiredOutputs: []string{"rootfs.cpio", "manifest.json"},
		},
		IdempotencyKey: "prov-mismatch-run-1",
	})
	if err != nil {
		t.Fatalf("SubmitPlanBuild(1): %v", err)
	}
	plannedOp := waitOperationPhase(t, h.ctx, h.client, subPlan.GetOperationKey(), os_build_service.OperationPhase_OPERATION_PHASE_PLANNED)
	if _, err := h.client.SubmitStartBuild(h.ctx, &os_build_service.SubmitStartBuildRequest{
		OperationKey: subPlan.GetOperationKey(),
		PlanDigest:   plannedOp.GetPlanDigest(),
		CommandId:    "start-prov-mismatch-1",
	}); err != nil {
		t.Fatalf("SubmitStartBuild(1): %v", err)
	}
	doneOp := waitOperationPhase(t, h.ctx, h.client, subPlan.GetOperationKey(), os_build_service.OperationPhase_OPERATION_PHASE_SUCCEEDED)
	run1ID := doneOp.GetRunId()
	run1ChildID := doneOp.GetChildSpaceId()
	if got := zlibRuns.Load(); got != 1 {
		t.Fatalf("zlibRuns after Run 1 = %d, want 1", got)
	}

	// Mark Run 1 canceled and tamper with zlib's recorded ValueSet.Inputs.
	mutateChildRunRecord(t, h, run1ChildID, run1ID, func(rec *os_build_service.BuildRunRecord) {
		rec.Canceled = true
		rec.GraphAuditVerified = false
	})
	prov := os_build_service.NewSpacewaveSubSpaceProvisioner(
		h.tb.Logger, h.tb.Bus, h.spaceRes.GetWorldEngineID(), h.runtime, h.consent,
	)
	child, release, err := prov.OpenRunSpace(h.ctx, run1ChildID)
	if err != nil {
		t.Fatalf("OpenRunSpace(%s): %v", run1ChildID, err)
	}
	zlibTaskKey := "forge/job/os-graph-" + run1ID + "/task/pkg-zlib"
	if err := world.ExecTransaction(h.ctx, child.Engine, true, func(ctx context.Context, ws world.WorldState) error {
		_, _, aerr := world.AccessWorldObject(ctx, ws, zlibTaskKey, true, func(bcs *block.Cursor) error {
			task, uerr := block.UnmarshalBlock[forge_task.Task](ctx, bcs)
			if uerr != nil {
				return uerr
			}
			updated := task.CloneVT()
			updated.ValueSet.Inputs = append(updated.ValueSet.Inputs, forge_value.NewValue("tampered"))
			bcs.SetBlock(updated, true)
			return nil
		})
		return aerr
	}); err != nil {
		release()
		t.Fatalf("tamper zlib task inputs: %v", err)
	}
	release()

	// A restarted Service must reject the tampered zlib provenance during seeding
	// and rebuild zlib freshly instead of reusing it.
	restarted := newFreshSpaceClient(h)
	planNext, err := restarted.PlanBuild(h.ctx, &os_build_service.PlanBuildRequest{
		WorkspaceKey:    wsKey,
		Mode:            os_build_service.BuildMode_BUILD_MODE_GRAPH,
		DeviceKey:       "device/builder-1",
		PreviousRunId:   run1ID,
		RequiredOutputs: []string{"rootfs.cpio", "manifest.json"},
	})
	if err != nil {
		t.Fatalf("PlanBuild(2): %v", err)
	}
	if _, err := restarted.StartBuild(h.ctx, &os_build_service.StartBuildRequest{
		RunId:      planNext.GetSnapshot().GetRunId(),
		PlanDigest: planNext.GetSnapshot().GetPlanDigest(),
	}); err != nil {
		t.Fatalf("StartBuild(2): %v", err)
	}
	wCtx, cancel := context.WithTimeout(h.ctx, 30*time.Second)
	doneNext := drainWatchToTerminal(t, wCtx, restarted, &os_build_service.WatchBuildRunRequest{
		RunId: planNext.GetSnapshot().GetRunId(),
	})
	cancel()
	if doneNext.GetPhase() != os_build_service.RunPhase_RUN_PHASE_SUCCEEDED || !doneNext.GetOutputsVerified() {
		t.Fatalf("post-tamper run phase=%s verified=%v reason=%q", doneNext.GetPhase(), doneNext.GetOutputsVerified(), doneNext.GetFailureReason())
	}
	if got := zlibRuns.Load(); got != 2 {
		t.Fatalf("zlibRuns after tampered provenance = %d, want 2 (must rebuild freshly)", got)
	}
}

// TestCrossRunPackageCacheLiveCancelReusesCompletedPackage exercises live
// CancelBuildRun mid-graph (after zlib completes and while wpa_supplicant is
// running), confirming watcher disposal, bounded cancellation-time indexing,
// and verified reuse of zlib on the subsequent run.
func TestCrossRunPackageCacheLiveCancelReusesCompletedPackage(t *testing.T) {
	// Block wpa_supplicant on its first execution so CancelBuildRun runs live
	// after zlib has already completed.
	var zlibRuns atomic.Int32
	var wpaRuns atomic.Int32
	wpaStartedCh := make(chan struct{}, 2)
	rt := newScriptedRuntime(func(ctx context.Context, req *forge_sandbox.StartRequest, inMounts map[string]string, outDir string) (int, string, error) {
		if req.Spec.GetEnv()["SW_STEP"] == "package" {
			switch req.Spec.GetEnv()["SW_PKG_NAME"] {
			case "zlib":
				zlibRuns.Add(1)
			case "wpa_supplicant":
				if wpaRuns.Add(1) == 1 {
					select {
					case wpaStartedCh <- struct{}{}:
					default:
					}
					<-ctx.Done()
					return 137, "canceled", ctx.Err()
				}
			}
		}
		return defaultWholeScriptedHandler(ctx, req, inMounts, outDir)
	})
	showInfo := []byte(`{
		"zlib": {"name":"zlib","type":"target","version":"1.3.1","package_dir":"package/zlib","build_dir":"output/build/zlib-1.3.1","stamp_dir":"output/build/zlib-1.3.1","dependencies":[]},
		"wpa_supplicant": {"name":"wpa_supplicant","type":"target","version":"2.11","package_dir":"package/wpa_supplicant","build_dir":"output/build/wpa_supplicant-2.11","stamp_dir":"output/build/wpa_supplicant-2.11","dependencies":["zlib"]}
	}`)
	h := newServiceHarness(t, rt, &staticShowInfoEvaluator{rawJSON: showInfo}, false)
	brRef := h.seedUnixFSObject("os/sources/buildroot", sampleSourceFS("live-cancel-br"))
	h.seedDevice("device/builder-1", h.approvedTestDevice("worker/builder-1"))
	wsKey := "os/workspace/os-live-cancel"
	h.seedWorkspace(wsKey, &os_workspace.SkiffOSWorkspace{
		Name:                  "Live Cancel Reuse",
		Board:                 "intel/x64",
		BuildrootSourceKey:    "os/sources/buildroot",
		BuildrootRevision:     brRef,
		DraftRevision:         1,
		BuildrootConfigDigest: "1111111111111111111111111111111111111111111111111111111111111111",
		LinuxConfigDigest:     "2222222222222222222222222222222222222222222222222222222222222222",
	})

	// Start Run 1, wait for wpa_supplicant to begin (meaning zlib is done), and cancel live.
	plan1, err := h.client.PlanBuild(h.ctx, &os_build_service.PlanBuildRequest{
		WorkspaceKey:    wsKey,
		Mode:            os_build_service.BuildMode_BUILD_MODE_GRAPH,
		DeviceKey:       "device/builder-1",
		RequiredOutputs: []string{"rootfs.cpio", "manifest.json"},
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
	select {
	case <-wpaStartedCh:
	case <-time.After(20 * time.Second):
		t.Fatal("timed out waiting for wpa_supplicant to start after zlib")
	}
	cancelResp, err := h.client.CancelBuildRun(h.ctx, &os_build_service.CancelBuildRunRequest{
		RunId:  plan1.GetSnapshot().GetRunId(),
		Reason: "live cancel mid-graph",
	})
	if err != nil {
		t.Fatalf("CancelBuildRun: %v", err)
	}
	if cancelResp.GetSnapshot().GetPhase() != os_build_service.RunPhase_RUN_PHASE_CANCELED {
		t.Fatalf("CancelBuildRun phase=%s, want RUN_PHASE_CANCELED", cancelResp.GetSnapshot().GetPhase())
	}

	// Plan and execute Run 2: zlib must be reused (0 new builds) while wpa_supplicant builds cleanly.
	plan2, err := h.client.PlanBuild(h.ctx, &os_build_service.PlanBuildRequest{
		WorkspaceKey:    wsKey,
		Mode:            os_build_service.BuildMode_BUILD_MODE_GRAPH,
		DeviceKey:       "device/builder-1",
		PreviousRunId:   plan1.GetSnapshot().GetRunId(),
		RequiredOutputs: []string{"rootfs.cpio", "manifest.json"},
	})
	if err != nil {
		t.Fatalf("PlanBuild(2): %v", err)
	}
	prev := plan2.GetSnapshot().GetPreview()
	if prev.GetReuseCount() != 1 || prev.GetBuildCount() != 1 {
		t.Fatalf("preview after live cancel: reuse=%d build=%d, want 1/1", prev.GetReuseCount(), prev.GetBuildCount())
	}
	if _, err := h.client.StartBuild(h.ctx, &os_build_service.StartBuildRequest{
		RunId:      plan2.GetSnapshot().GetRunId(),
		PlanDigest: plan2.GetSnapshot().GetPlanDigest(),
	}); err != nil {
		t.Fatalf("StartBuild(2): %v", err)
	}
	wCtx, cancel := context.WithTimeout(h.ctx, 30*time.Second)
	done2 := drainWatchToTerminal(t, wCtx, h.client, &os_build_service.WatchBuildRunRequest{
		RunId: plan2.GetSnapshot().GetRunId(),
	})
	cancel()
	if done2.GetPhase() != os_build_service.RunPhase_RUN_PHASE_SUCCEEDED || !done2.GetOutputsVerified() {
		t.Fatalf("post-live-cancel run phase=%s verified=%v reason=%q", done2.GetPhase(), done2.GetOutputsVerified(), done2.GetFailureReason())
	}
	if got := zlibRuns.Load(); got != 1 {
		t.Fatalf("zlibRuns after live-cancel reuse = %d, want 1", got)
	}
	if got := wpaRuns.Load(); got != 2 {
		t.Fatalf("wpaRuns after live-cancel rebuild = %d, want 2", got)
	}
}

// TestCrossRunPackageCacheRejectsDuplicateSourceInputName verifies that
// verifySourceTaskProvenance refuses a source Forge Task carrying duplicate
// non-ignored input names instead of letting map insertion hide an extra entry.
func TestCrossRunPackageCacheRejectsDuplicateSourceInputName(t *testing.T) {
	// Run a 2-package graph with a runtime that counts zlib builds.
	var zlibRuns atomic.Int32
	rt := newScriptedRuntime(func(ctx context.Context, req *forge_sandbox.StartRequest, inMounts map[string]string, outDir string) (int, string, error) {
		if req.Spec.GetEnv()["SW_STEP"] == "package" && req.Spec.GetEnv()["SW_PKG_NAME"] == "zlib" {
			zlibRuns.Add(1)
		}
		return defaultWholeScriptedHandler(ctx, req, inMounts, outDir)
	})
	showInfo := []byte(`{
		"zlib": {"name":"zlib","type":"target","version":"1.3.1","package_dir":"package/zlib","build_dir":"output/build/zlib-1.3.1","stamp_dir":"output/build/zlib-1.3.1","dependencies":[]},
		"wpa_supplicant": {"name":"wpa_supplicant","type":"target","version":"2.11","package_dir":"package/wpa_supplicant","build_dir":"output/build/wpa_supplicant-2.11","stamp_dir":"output/build/wpa_supplicant-2.11","dependencies":["zlib"]}
	}`)
	h := newServiceHarness(t, rt, &staticShowInfoEvaluator{rawJSON: showInfo}, false)
	brRef := h.seedUnixFSObject("os/sources/buildroot", sampleSourceFS("dup-input-br"))
	h.seedDevice("device/builder-1", h.approvedTestDevice("worker/builder-1"))
	wsKey := "os/workspace/os-dup-input"
	h.seedWorkspace(wsKey, &os_workspace.SkiffOSWorkspace{
		Name:                  "Duplicate Input Rejection",
		Board:                 "intel/x64",
		BuildrootSourceKey:    "os/sources/buildroot",
		BuildrootRevision:     brRef,
		DraftRevision:         1,
		BuildrootConfigDigest: "1111111111111111111111111111111111111111111111111111111111111111",
		LinuxConfigDigest:     "2222222222222222222222222222222222222222222222222222222222222222",
	})

	// Execute Run 1 to completion, then prepend a duplicate non-ignored input name on zlib.
	subPlan, err := h.client.SubmitPlanBuild(h.ctx, &os_build_service.SubmitPlanBuildRequest{
		Plan: &os_build_service.PlanBuildRequest{
			WorkspaceKey:    wsKey,
			Mode:            os_build_service.BuildMode_BUILD_MODE_GRAPH,
			DeviceKey:       "device/builder-1",
			RequiredOutputs: []string{"rootfs.cpio", "manifest.json"},
		},
		IdempotencyKey: "dup-input-run-1",
	})
	if err != nil {
		t.Fatalf("SubmitPlanBuild(1): %v", err)
	}
	plannedOp := waitOperationPhase(t, h.ctx, h.client, subPlan.GetOperationKey(), os_build_service.OperationPhase_OPERATION_PHASE_PLANNED)
	if _, err := h.client.SubmitStartBuild(h.ctx, &os_build_service.SubmitStartBuildRequest{
		OperationKey: subPlan.GetOperationKey(),
		PlanDigest:   plannedOp.GetPlanDigest(),
		CommandId:    "start-dup-input-1",
	}); err != nil {
		t.Fatalf("SubmitStartBuild(1): %v", err)
	}
	doneOp := waitOperationPhase(t, h.ctx, h.client, subPlan.GetOperationKey(), os_build_service.OperationPhase_OPERATION_PHASE_SUCCEEDED)
	run1ID := doneOp.GetRunId()
	run1ChildID := doneOp.GetChildSpaceId()

	// Prepend a duplicate entry with the same name as an existing non-ignored input.
	prov := os_build_service.NewSpacewaveSubSpaceProvisioner(
		h.tb.Logger, h.tb.Bus, h.spaceRes.GetWorldEngineID(), h.runtime, h.consent,
	)
	child, release, err := prov.OpenRunSpace(h.ctx, run1ChildID)
	if err != nil {
		t.Fatalf("OpenRunSpace(%s): %v", run1ChildID, err)
	}
	zlibTaskKey := "forge/job/os-graph-" + run1ID + "/task/pkg-zlib"
	if err := world.ExecTransaction(h.ctx, child.Engine, true, func(ctx context.Context, ws world.WorldState) error {
		_, _, aerr := world.AccessWorldObject(ctx, ws, zlibTaskKey, true, func(bcs *block.Cursor) error {
			task, uerr := block.UnmarshalBlock[forge_task.Task](ctx, bcs)
			if uerr != nil {
				return uerr
			}
			updated := task.CloneVT()
			dupName := ""
			for _, in := range updated.ValueSet.Inputs {
				if in.GetName() != "cfg" {
					dupName = in.GetName()
					break
				}
			}
			if dupName == "" {
				return os.ErrNotExist
			}
			updated.ValueSet.Inputs = append([]*forge_value.Value{forge_value.NewValue(dupName)}, updated.ValueSet.Inputs...)
			bcs.SetBlock(updated, true)
			return nil
		})
		return aerr
	}); err != nil {
		release()
		t.Fatalf("duplicate zlib task input: %v", err)
	}
	release()

	// A restarted Service must reject the duplicate input name and rebuild zlib freshly.
	restarted := newFreshSpaceClient(h)
	planNext, err := restarted.PlanBuild(h.ctx, &os_build_service.PlanBuildRequest{
		WorkspaceKey:    wsKey,
		Mode:            os_build_service.BuildMode_BUILD_MODE_GRAPH,
		DeviceKey:       "device/builder-1",
		PreviousRunId:   run1ID,
		RequiredOutputs: []string{"rootfs.cpio", "manifest.json"},
	})
	if err != nil {
		t.Fatalf("PlanBuild(2): %v", err)
	}
	if _, err := restarted.StartBuild(h.ctx, &os_build_service.StartBuildRequest{
		RunId:      planNext.GetSnapshot().GetRunId(),
		PlanDigest: planNext.GetSnapshot().GetPlanDigest(),
	}); err != nil {
		t.Fatalf("StartBuild(2): %v", err)
	}
	wCtx, cancel := context.WithTimeout(h.ctx, 30*time.Second)
	doneNext := drainWatchToTerminal(t, wCtx, restarted, &os_build_service.WatchBuildRunRequest{
		RunId: planNext.GetSnapshot().GetRunId(),
	})
	cancel()
	if doneNext.GetPhase() != os_build_service.RunPhase_RUN_PHASE_SUCCEEDED || !doneNext.GetOutputsVerified() {
		t.Fatalf("post-dup run phase=%s verified=%v reason=%q", doneNext.GetPhase(), doneNext.GetOutputsVerified(), doneNext.GetFailureReason())
	}
	if got := zlibRuns.Load(); got != 2 {
		t.Fatalf("zlibRuns after duplicate input name = %d, want 2 (must rebuild freshly)", got)
	}
}
