package os_build_service_test

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/fstest"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
	forge_lib_sandbox "github.com/s4wave/spacewave/forge/lib/sandbox"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	forge_target "github.com/s4wave/spacewave/forge/target"
	forge_task "github.com/s4wave/spacewave/forge/task"
	forge_value "github.com/s4wave/spacewave/forge/value"
	os_build "github.com/s4wave/spacewave/os/build"
	os_build_service "github.com/s4wave/spacewave/os/build/service"
	os_workspace "github.com/s4wave/spacewave/os/workspace"
)

// TestPP1OfflineDownloadsPinAndPerPackageSlicing verifies PP1 through real
// PlanBuild and StartBuild RPCs: fail-closed downloads_source_key/revision pin
// validation, read-only /tmp/in/dl mirroring to writable /tmp/work/dl in
// SandboxShowInfoEvaluator, linux.fragment vs linux.config contract, and
// per-package sliced /tmp/in/dl mounts in graph mode.
func TestPP1OfflineDownloadsPinAndPerPackageSlicing(t *testing.T) {
	// Capture SandboxShowInfoEvaluator and per-package Forge Task mounts/envs.
	var mu sync.Mutex
	var showInfoScript string
	var showInfoDLFiles []string
	var wholeCompileDLFiles []string
	pkgDLFiles := make(map[string][]string)
	assembleHadDL := false
	rt := newScriptedRuntime(func(
		ctx context.Context,
		req *forge_sandbox.StartRequest,
		inMounts map[string]string,
		outDir string,
	) (int, string, error) {
		// Record staged /tmp/in/dl contents for show-info, compile, package, and assemble steps.
		step := req.Spec.GetEnv()["SW_STEP"]
		if step == "solve" && outDir == "" {
			mu.Lock()
			showInfoScript = strings.Join(req.Spec.GetArgs(), "\n")
			showInfoDLFiles = listRelativeFiles(t, inMounts["/tmp/in/dl"])
			mu.Unlock()
			writeShowInfoResolvedConfig(t, req.Spec, inMounts["/tmp/in/cfg"])
			return 0, string(sampleShowInfoJSONWithSkeleton), nil
		}
		if step == "compile" {
			mu.Lock()
			wholeCompileDLFiles = listRelativeFiles(t, inMounts["/tmp/in/dl"])
			mu.Unlock()
		}
		if step == "package" {
			pkg := req.Spec.GetEnv()["SW_PKG_NAME"]
			mu.Lock()
			pkgDLFiles[pkg] = listRelativeFiles(t, inMounts["/tmp/in/dl"])
			mu.Unlock()
		}
		if step == "assemble" {
			if _, ok := inMounts["/tmp/in/dl"]; ok {
				mu.Lock()
				assembleHadDL = true
				mu.Unlock()
			}
		}
		return defaultWholeScriptedHandler(ctx, req, inMounts, outDir)
	})

	// Boot real Spacewave service harness with SandboxShowInfoEvaluator (showInfoEval=nil).
	h := newServiceHarness(t, rt, nil, false)
	brRef := h.seedUnixFSObject("os/sources/buildroot", sampleSourceFS("pp1-br"))
	dlRef := h.seedUnixFSObject("os/skiffos/dl", fstest.MapFS{
		"zlib":                           {Mode: fs.ModeDir | 0o755},
		"zlib/zlib-1.3.1.tar.xz":         {Data: []byte("zlib-archive-bytes"), Mode: 0o644},
		"busybox":                        {Mode: fs.ModeDir | 0o755},
		"busybox/busybox-1.38.0.tar.bz2": {Data: []byte("busybox-archive-bytes"), Mode: 0o644},
		"unrelated":                      {Mode: fs.ModeDir | 0o755},
		"unrelated/other-9.9.9.tar.gz":   {Data: []byte("unrelated-archive-bytes"), Mode: 0o644},
	})
	h.seedDevice("device/builder-1", h.approvedTestDevice("worker/builder-1"))

	// Verify fail-closed rejection for unpinned, dangling, host-path, and mismatched dl pins.
	baseWS := &os_workspace.SkiffOSWorkspace{
		Name:                  "PP1 Offline",
		Board:                 "intel/x64",
		BuildrootSourceKey:    "os/sources/buildroot",
		BuildrootRevision:     brRef,
		DraftRevision:         1,
		BuildrootConfigDigest: "1111111111111111111111111111111111111111111111111111111111111111",
		OverrideFragments: []*os_workspace.WorkspaceOverrideFragment{
			{Path: "buildroot/override", Content: "BR2_x86_64=y\nBR2_PACKAGE_ZLIB=y\nBR2_PACKAGE_BUSYBOX=y\n"},
		},
	}
	badCases := []struct {
		name string
		key  string
		rev  string
	}{
		{name: "missing_dl_revision", key: "os/skiffos/dl", rev: ""},
		{name: "dangling_dl_revision", key: "", rev: dlRef},
		{name: "host_path_dl_key", key: "/etc/passwd", rev: dlRef},
		{name: "mismatched_dl_pin", key: "os/skiffos/dl", rev: "0000000000000000000000000000000000000000000000000000000000000000"},
	}
	for _, tc := range badCases {
		bad := baseWS.CloneVT()
		bad.DownloadsSourceKey = tc.key
		bad.DownloadsRevision = tc.rev
		wsKey := "os/workspace/pp1-bad-" + tc.name
		h.seedWorkspace(wsKey, bad)
		if _, err := h.client.PlanBuild(h.ctx, &os_build_service.PlanBuildRequest{
			WorkspaceKey: wsKey,
			Mode:         os_build_service.BuildMode_BUILD_MODE_GRAPH,
			DeviceKey:    "device/builder-1",
		}); err == nil {
			t.Fatalf("case %s: expected PlanBuild to fail closed", tc.name)
		}
	}

	// Verify missing archive in pinned dl tree fails closed during graph PlanBuild.
	partialDLRef := h.seedUnixFSObject("os/skiffos/dl-partial", fstest.MapFS{
		"zlib":                   {Mode: fs.ModeDir | 0o755},
		"zlib/zlib-1.3.1.tar.xz": {Data: []byte("zlib-archive-bytes"), Mode: 0o644},
	})
	partialWS := baseWS.CloneVT()
	partialWS.DownloadsSourceKey = "os/skiffos/dl-partial"
	partialWS.DownloadsRevision = partialDLRef
	h.seedWorkspace("os/workspace/pp1-partial", partialWS)
	if _, err := h.client.PlanBuild(h.ctx, &os_build_service.PlanBuildRequest{
		WorkspaceKey: "os/workspace/pp1-partial",
		Mode:         os_build_service.BuildMode_BUILD_MODE_GRAPH,
		DeviceKey:    "device/builder-1",
	}); err == nil || !strings.Contains(err.Error(), "busybox-1.38.0.tar.bz2") {
		t.Fatalf("expected missing archive refusal for busybox tarball, got %v", err)
	}

	// Plan and run graph mode with the complete pinned dl tree.
	goodWS := baseWS.CloneVT()
	goodWS.DownloadsSourceKey = "os/skiffos/dl"
	goodWS.DownloadsRevision = dlRef
	h.seedWorkspace("os/workspace/pp1-good", goodWS)
	planResp, err := h.client.PlanBuild(h.ctx, &os_build_service.PlanBuildRequest{
		WorkspaceKey:    "os/workspace/pp1-good",
		Mode:            os_build_service.BuildMode_BUILD_MODE_GRAPH,
		DeviceKey:       "device/builder-1",
		RequiredOutputs: []string{"rootfs.cpio", "manifest.json"},
	})
	if err != nil {
		t.Fatalf("PlanBuild(pp1-good): %v", err)
	}
	if _, err := h.client.StartBuild(h.ctx, &os_build_service.StartBuildRequest{
		RunId:      planResp.GetSnapshot().GetRunId(),
		PlanDigest: planResp.GetSnapshot().GetPlanDigest(),
	}); err != nil {
		t.Fatalf("StartBuild(pp1-good): %v", err)
	}
	term := drainWatchToTerminal(t, h.ctx, h.client, &os_build_service.WatchBuildRunRequest{
		RunId: planResp.GetSnapshot().GetRunId(),
	})
	if term.GetPhase() != os_build_service.RunPhase_RUN_PHASE_SUCCEEDED || !term.GetOutputsVerified() {
		t.Fatalf("expected verified SUCCEEDED run, got phase=%s verified=%v reason=%s", term.GetPhase(), term.GetOutputsVerified(), term.GetFailureReason())
	}

	// Confirm SandboxShowInfoEvaluator mirrors /tmp/in/dl to writable /tmp/work/dl,
	// supports linux.fragment + linux.config, and enables BR2_PER_PACKAGE_DIRECTORIES=y.
	mu.Lock()
	defer mu.Unlock()
	if !strings.Contains(showInfoScript, "cp -as /tmp/in/dl/. /tmp/work/dl/") || !strings.Contains(showInfoScript, "BR2_DL_DIR=/tmp/work/dl") {
		t.Fatalf("expected defaultShowInfoScript to symlink-mirror /tmp/in/dl to /tmp/work/dl:\n%s", showInfoScript)
	}
	if strings.Contains(showInfoScript, `DL_DIR="/tmp/in/dl"`) {
		t.Fatalf("defaultShowInfoScript must never point BR2_DL_DIR directly at read-only /tmp/in/dl")
	}
	if !strings.Contains(showInfoScript, "/tmp/in/cfg/linux.fragment") || !strings.Contains(showInfoScript, "BR2_LINUX_KERNEL_CONFIG_FRAGMENT_FILES=") {
		t.Fatalf("expected defaultShowInfoScript to support /tmp/in/cfg/linux.fragment:\n%s", showInfoScript)
	}
	if !strings.Contains(showInfoScript, "BR2_PER_PACKAGE_DIRECTORIES=y") {
		t.Fatalf("expected defaultShowInfoScript to enable BR2_PER_PACKAGE_DIRECTORIES=y in graph mode")
	}
	if !strings.Contains(showInfoScript, "BR2_TARGET_OPTIMIZATION=${SW_TARGET_OPT}") {
		t.Fatalf("expected defaultShowInfoScript to propagate SW_TARGET_OPT to BR2_TARGET_OPTIMIZATION")
	}
	if len(showInfoDLFiles) != 3 {
		t.Fatalf("expected show-info to mount pinned /tmp/in/dl tree (3 archives), got %v", showInfoDLFiles)
	}

	// Confirm each package task mounted ONLY its own declared archives and assemble mounted no dl.
	if !slices.Equal(pkgDLFiles["zlib"], []string{"zlib/zlib-1.3.1.tar.xz"}) {
		t.Fatalf("zlib mounted unexpected dl files: %v", pkgDLFiles["zlib"])
	}
	if !slices.Equal(pkgDLFiles["busybox"], []string{"busybox/busybox-1.38.0.tar.bz2"}) {
		t.Fatalf("busybox mounted unexpected dl files: %v", pkgDLFiles["busybox"])
	}
	if len(pkgDLFiles["skeleton"]) != 0 {
		t.Fatalf("0-download package skeleton should mount no /tmp/in/dl, got %v", pkgDLFiles["skeleton"])
	}
	if assembleHadDL {
		t.Fatal("assemble task should not mount monolithic /tmp/in/dl")
	}

	// Plan and run whole mode with the same pinned dl tree and confirm /tmp/in/dl mounts all 3 archives.
	mu.Unlock()
	wholeResp, err := h.client.PlanBuild(h.ctx, &os_build_service.PlanBuildRequest{
		WorkspaceKey: "os/workspace/pp1-good",
		Mode:         os_build_service.BuildMode_BUILD_MODE_WHOLE,
		DeviceKey:    "device/builder-1",
	})
	if err != nil {
		t.Fatalf("PlanBuild(pp1-good whole): %v", err)
	}
	startAndWaitSucceeded(t, h, wholeResp.GetSnapshot())
	mu.Lock()
	if len(wholeCompileDLFiles) != 3 {
		t.Fatalf("expected whole compile to mount pinned /tmp/in/dl tree (3 archives), got %v", wholeCompileDLFiles)
	}
}

// TestPP3ResourceScalingAndReproducibleAndShowInfoFlags verifies PP3: CPU and
// memory reservations scale from approved Device capacity (above 512 MiB, with
// 16 GiB whole-board default), SandboxShowInfoEvaluator carries production env
// and scaled limits, and BR2_REPRODUCIBLE is gated on .config / DisableReproducible.
func TestPP3ResourceScalingAndReproducibleAndShowInfoFlags(t *testing.T) {
	// Capture SandboxShowInfoEvaluator specs to verify resources and env.
	var mu sync.Mutex
	var showInfoSpec *forge_sandbox.SandboxSpec
	rt := newScriptedRuntime(func(
		ctx context.Context,
		req *forge_sandbox.StartRequest,
		inMounts map[string]string,
		outDir string,
	) (int, string, error) {
		if req.Spec.GetEnv()["SW_STEP"] == "solve" && outDir == "" {
			mu.Lock()
			showInfoSpec = req.Spec.CloneVT()
			mu.Unlock()
			writeShowInfoResolvedConfig(t, req.Spec, inMounts["/tmp/in/cfg"])
			return 0, string(sampleShowInfoJSON), nil
		}
		return defaultWholeScriptedHandler(ctx, req, inMounts, outDir)
	})

	// Seed a workspace without BR2_REPRODUCIBLE=y and three Devices with distinct capacities.
	h := newServiceHarness(t, rt, nil, false)
	brRef := h.seedUnixFSObject("os/sources/buildroot", sampleSourceFS("pp3-br"))
	h.seedDevice("device/default-cap", h.approvedTestDevice("worker/default-cap"))
	zeroCapDev := h.approvedTestDevice("worker/zero-cap")
	zeroCapDev.Capabilities[0].WorkerDeclaration.MilliCpu = 0
	zeroCapDev.Capabilities[0].WorkerDeclaration.MemoryBytes = 0
	h.seedDevice("device/zero-cap", zeroCapDev)
	h.seedWorkspace("os/workspace/pp3-norepro", &os_workspace.SkiffOSWorkspace{
		Name:                  "PP3 No Repro",
		Board:                 "intel/x64",
		BuildrootSourceKey:    "os/sources/buildroot",
		BuildrootRevision:     brRef,
		DraftRevision:         1,
		BuildrootConfigDigest: "2222222222222222222222222222222222222222222222222222222222222222",
		OverrideFragments: []*os_workspace.WorkspaceOverrideFragment{
			{Path: "buildroot/override", Content: "BR2_x86_64=y\nBR2_PACKAGE_BUSYBOX=y\n"},
		},
	})

	// Plan and start whole mode against zero-cap Device -> must scale to 4000 mCPU / 16 GiB
	// (above 512 MiB and old 8 GiB cap).
	wholePlan, err := h.client.PlanBuild(h.ctx, &os_build_service.PlanBuildRequest{
		WorkspaceKey: "os/workspace/pp3-norepro",
		Mode:         os_build_service.BuildMode_BUILD_MODE_WHOLE,
		DeviceKey:    "device/zero-cap",
	})
	if err != nil {
		t.Fatalf("PlanBuild(whole zero-cap): %v", err)
	}
	startAndWaitSucceeded(t, h, wholePlan.GetSnapshot())
	wholeChildWS := openChildWorldState(t, h, wholePlan.GetSnapshot().GetChildSpaceId())
	compileSpec := loadTaskSandboxSpec(t, h.ctx, wholeChildWS, wholePlan.GetSnapshot().GetRunId(), "compile")
	if compileSpec.GetMilliCpu() != 4000 || compileSpec.GetMemoryBytes() != 16<<30 {
		t.Fatalf("whole compile resources = (%d mCPU, %d B), want (4000, %d)", compileSpec.GetMilliCpu(), compileSpec.GetMemoryBytes(), uint64(16<<30))
	}
	if compileSpec.GetEnv()["SW_REPRODUCIBLE"] != "false" {
		t.Fatalf("expected SW_REPRODUCIBLE=false when .config omits BR2_REPRODUCIBLE=y, got %q", compileSpec.GetEnv()["SW_REPRODUCIBLE"])
	}

	// Plan and start graph mode against 4000 mCPU / 8 GiB Device -> 2000 mCPU / 6 GiB per package + show-info.
	graphPlan, err := h.client.PlanBuild(h.ctx, &os_build_service.PlanBuildRequest{
		WorkspaceKey:    "os/workspace/pp3-norepro",
		Mode:            os_build_service.BuildMode_BUILD_MODE_GRAPH,
		DeviceKey:       "device/default-cap",
		RequiredOutputs: []string{"rootfs.cpio", "manifest.json"},
	})
	if err != nil {
		t.Fatalf("PlanBuild(graph default-cap): %v", err)
	}
	startAndWaitSucceeded(t, h, graphPlan.GetSnapshot())
	graphChildWS := openChildWorldState(t, h, graphPlan.GetSnapshot().GetChildSpaceId())
	pkgSpec := loadTaskSandboxSpec(t, h.ctx, graphChildWS, graphPlan.GetSnapshot().GetRunId(), "pkg-zlib")
	if pkgSpec.GetMilliCpu() != 2000 || pkgSpec.GetMemoryBytes() != 6<<30 {
		t.Fatalf("graph package resources = (%d mCPU, %d B), want (2000, %d)", pkgSpec.GetMilliCpu(), pkgSpec.GetMemoryBytes(), uint64(6<<30))
	}
	if pkgSpec.GetEnv()["SW_JLEVEL"] != "2" {
		t.Fatalf("expected SW_JLEVEL=2 for 2000 mCPU graph package task, got %q", pkgSpec.GetEnv()["SW_JLEVEL"])
	}
	mu.Lock()
	si := showInfoSpec
	mu.Unlock()
	if si == nil || si.GetMilliCpu() != 2000 || si.GetMemoryBytes() != 6<<30 {
		t.Fatalf("expected show-info resources (2000 mCPU, 6 GiB), got %+v", si)
	}
	if si.GetEnv()["HOME"] != "/tmp/work/home" || si.GetEnv()["USER"] != "spacewave" || si.GetEnv()["TERM"] != "dumb" || si.GetEnv()["BR2_CCACHE_DIR"] != "/tmp/work/ccache" || si.GetEnv()["SW_BUILD_MODE"] != "graph" {
		t.Fatalf("show-info missing required production env vars: %+v", si.GetEnv())
	}

	// Verify BR2_REPRODUCIBLE=y in .config enables SW_REPRODUCIBLE=true unless DisableReproducible=true.
	h.seedWorkspace("os/workspace/pp3-repro", &os_workspace.SkiffOSWorkspace{
		Name:                  "PP3 Repro",
		Board:                 "intel/x64",
		BuildrootSourceKey:    "os/sources/buildroot",
		BuildrootRevision:     brRef,
		DraftRevision:         1,
		BuildrootConfigDigest: "3333333333333333333333333333333333333333333333333333333333333333",
		OverrideFragments: []*os_workspace.WorkspaceOverrideFragment{
			{Path: "buildroot/override", Content: "BR2_x86_64=y\nBR2_REPRODUCIBLE=y\nBR2_PACKAGE_BUSYBOX=y\n"},
		},
	})
	reproPlan, err := h.client.PlanBuild(h.ctx, &os_build_service.PlanBuildRequest{
		WorkspaceKey: "os/workspace/pp3-repro",
		Mode:         os_build_service.BuildMode_BUILD_MODE_WHOLE,
		DeviceKey:    "device/default-cap",
	})
	if err != nil {
		t.Fatalf("PlanBuild(repro): %v", err)
	}
	startAndWaitSucceeded(t, h, reproPlan.GetSnapshot())
	reproSpec := loadTaskSandboxSpec(t, h.ctx, openChildWorldState(t, h, reproPlan.GetSnapshot().GetChildSpaceId()), reproPlan.GetSnapshot().GetRunId(), "compile")
	if reproSpec.GetEnv()["SW_REPRODUCIBLE"] != "true" {
		t.Fatalf("expected SW_REPRODUCIBLE=true when .config enables BR2_REPRODUCIBLE=y, got %q", reproSpec.GetEnv()["SW_REPRODUCIBLE"])
	}
	disabledPlan, err := h.client.PlanBuild(h.ctx, &os_build_service.PlanBuildRequest{
		WorkspaceKey:        "os/workspace/pp3-repro",
		Mode:                os_build_service.BuildMode_BUILD_MODE_WHOLE,
		DeviceKey:           "device/default-cap",
		DisableReproducible: true,
	})
	if err != nil {
		t.Fatalf("PlanBuild(disable repro): %v", err)
	}
	startAndWaitSucceeded(t, h, disabledPlan.GetSnapshot())
	disabledSpec := loadTaskSandboxSpec(t, h.ctx, openChildWorldState(t, h, disabledPlan.GetSnapshot().GetChildSpaceId()), disabledPlan.GetSnapshot().GetRunId(), "compile")
	if disabledSpec.GetEnv()["SW_REPRODUCIBLE"] != "false" {
		t.Fatalf("expected SW_REPRODUCIBLE=false when DisableReproducible=true, got %q", disabledSpec.GetEnv()["SW_REPRODUCIBLE"])
	}
}

// TestPP6GraphBuildConfigPinsAndLeafEditReuse verifies PP6 through real
// PlanBuild and StartBuild RPCs: SandboxShowInfoEvaluator reads back
// olddefconfig-normalized .config, BuildConfigPins keeps GlobalConfigDigest
// stable across leaf-package edits, unaffected packages retain their keys
// and ReuseIgnoreInputs=["cfg"] with identical Forge reuse digests, assembly
// never ignores "cfg", and global edits invalidate 100% of packages.
func TestPP6GraphBuildConfigPinsAndLeafEditReuse(t *testing.T) {
	// Scripted SandboxShowInfoEvaluator normalizes buildroot.config into /tmp/showinfo-out/resolved.config.
	rt := newScriptedRuntime(func(
		ctx context.Context,
		req *forge_sandbox.StartRequest,
		inMounts map[string]string,
		outDir string,
	) (int, string, error) {
		if req.Spec.GetEnv()["SW_STEP"] == "solve" && outDir == "" {
			writeShowInfoResolvedConfig(t, req.Spec, inMounts["/tmp/in/cfg"])
			return 0, string(sampleShowInfoJSON), nil
		}
		return defaultWholeScriptedHandler(ctx, req, inMounts, outDir)
	})

	// Seed Buildroot tree, pinned offline downloads tree, and workspace v1 (zlib -> busybox).
	h := newServiceHarness(t, rt, nil, false)
	brRef := h.seedUnixFSObject("os/sources/buildroot", sampleSourceFS("pp6-br"))
	dlRef := h.seedUnixFSObject("os/skiffos/dl-pp6", fstest.MapFS{
		"zlib-1.3.1.tar.xz":      {Data: []byte("zlib-bytes"), Mode: 0o644},
		"busybox-1.38.0.tar.bz2": {Data: []byte("busybox-bytes"), Mode: 0o644},
	})
	h.seedDevice("device/builder-1", h.approvedTestDevice("worker/builder-1"))
	wsKey := "os/workspace/pp6-graph"
	wsV1 := &os_workspace.SkiffOSWorkspace{
		Name:                  "PP6 Graph",
		Board:                 "intel/x64",
		BuildrootSourceKey:    "os/sources/buildroot",
		BuildrootRevision:     brRef,
		DownloadsSourceKey:    "os/skiffos/dl-pp6",
		DownloadsRevision:     dlRef,
		DraftRevision:         1,
		BuildrootConfigDigest: "4444444444444444444444444444444444444444444444444444444444444444",
		OverrideFragments: []*os_workspace.WorkspaceOverrideFragment{
			{Path: "buildroot/override", Content: "BR2_x86_64=y\nBR2_OPTIMIZE_2=y\nBR2_PACKAGE_ZLIB=y\nBR2_PACKAGE_BUSYBOX=y\n# BR2_PACKAGE_BUSYBOX_SHOW_OTHERS is not set\n"},
		},
	}
	h.seedWorkspace(wsKey, wsV1)

	// Run 1: plan, start, and complete to populate verifiedCache.
	p1, err := h.client.PlanBuild(h.ctx, &os_build_service.PlanBuildRequest{
		WorkspaceKey:    wsKey,
		Mode:            os_build_service.BuildMode_BUILD_MODE_GRAPH,
		DeviceKey:       "device/builder-1",
		RequiredOutputs: []string{"rootfs.cpio", "manifest.json"},
	})
	if err != nil {
		t.Fatalf("PlanBuild(v1): %v", err)
	}
	run1ID := p1.GetSnapshot().GetRunId()
	if _, err := h.client.StartBuild(h.ctx, &os_build_service.StartBuildRequest{
		RunId:      run1ID,
		PlanDigest: p1.GetSnapshot().GetPlanDigest(),
	}); err != nil {
		t.Fatalf("StartBuild(v1): %v", err)
	}
	term1 := drainWatchToTerminal(t, h.ctx, h.client, &os_build_service.WatchBuildRunRequest{RunId: run1ID})
	if term1.GetPhase() != os_build_service.RunPhase_RUN_PHASE_SUCCEEDED || !term1.GetOutputsVerified() {
		t.Fatalf("run1 terminal phase=%s verified=%v", term1.GetPhase(), term1.GetOutputsVerified())
	}
	ws1Child := openChildWorldState(t, h, p1.GetSnapshot().GetChildSpaceId())
	zlibTarget1 := loadTaskTarget(t, h.ctx, ws1Child, run1ID, "pkg-zlib")
	bbTarget1 := loadTaskTarget(t, h.ctx, ws1Child, run1ID, "pkg-busybox")
	asmTarget1 := loadTaskTarget(t, h.ctx, ws1Child, run1ID, "assemble")
	if !slices.Equal(zlibTarget1.GetExec().GetReuseIgnoreInputs(), []string{"cfg"}) {
		t.Fatalf("expected pkg-zlib ReuseIgnoreInputs=[cfg], got %v", zlibTarget1.GetExec().GetReuseIgnoreInputs())
	}
	if len(asmTarget1.GetExec().GetReuseIgnoreInputs()) != 0 {
		t.Fatalf("assemble must never ignore cfg, got %v", asmTarget1.GetExec().GetReuseIgnoreInputs())
	}

	// Run 2: edit ONLY leaf symbol BR2_PACKAGE_BUSYBOX_SHOW_OTHERS=y.
	wsV2 := wsV1.CloneVT()
	wsV2.DraftRevision = 2
	wsV2.BuildrootConfigDigest = "5555555555555555555555555555555555555555555555555555555555555555"
	wsV2.OverrideFragments = []*os_workspace.WorkspaceOverrideFragment{
		{Path: "buildroot/override", Content: "BR2_x86_64=y\nBR2_OPTIMIZE_2=y\nBR2_PACKAGE_ZLIB=y\nBR2_PACKAGE_BUSYBOX=y\nBR2_PACKAGE_BUSYBOX_SHOW_OTHERS=y\n"},
	}
	h.seedWorkspace(wsKey, wsV2)
	p2, err := h.client.PlanBuild(h.ctx, &os_build_service.PlanBuildRequest{
		WorkspaceKey:    wsKey,
		Mode:            os_build_service.BuildMode_BUILD_MODE_GRAPH,
		DeviceKey:       "device/builder-1",
		PreviousRunId:   run1ID,
		RequiredOutputs: []string{"rootfs.cpio", "manifest.json"},
	})
	if err != nil {
		t.Fatalf("PlanBuild(v2 leaf edit): %v", err)
	}
	prev2 := p2.GetSnapshot().GetPreview()
	// Run 2 verifies and seeds unchanged zlib from Run 1 into its fresh child
	// Space while scheduling edited busybox to rebuild (reuse=1, build=1).
	if p2.GetSnapshot().GetChildSpaceId() == p1.GetSnapshot().GetChildSpaceId() {
		t.Fatal("expected a fresh child Space for the edited workspace")
	}
	if prev2.GetReuseCount() != 1 || prev2.GetBuildCount() != 1 {
		t.Fatalf("expected seeded leaf-edit preview reuse=1 build=1, got reuse=%d build=%d", prev2.GetReuseCount(), prev2.GetBuildCount())
	}
	for _, node := range prev2.GetNodes() {
		switch node.GetName() {
		case "zlib":
			if node.GetAction() != os_build_service.PreviewAction_PREVIEW_ACTION_REUSE {
				t.Fatalf("expected zlib REUSE after busybox leaf edit, got %s (%v)", node.GetAction(), node.GetReasons())
			}
		case "busybox":
			if node.GetAction() != os_build_service.PreviewAction_PREVIEW_ACTION_BUILD {
				t.Fatalf("expected busybox BUILD after busybox leaf edit, got %s", node.GetAction())
			}
		}
	}

	// Start Run 2 so Forge Tasks materialize in Run 2's child Space, then inspect Targets:
	// zlib must keep identical global/input/reuse digests, while busybox changes.
	startAndWaitSucceeded(t, h, p2.GetSnapshot())
	ws2Child := openChildWorldState(t, h, p2.GetSnapshot().GetChildSpaceId())
	zlibTarget2 := loadTaskTarget(t, h.ctx, ws2Child, p2.GetSnapshot().GetRunId(), "pkg-zlib")
	bbTarget2 := loadTaskTarget(t, h.ctx, ws2Child, p2.GetSnapshot().GetRunId(), "pkg-busybox")
	zlibEnv1 := decodeTargetSandboxSpec(t, zlibTarget1).GetEnv()
	zlibEnv2 := decodeTargetSandboxSpec(t, zlibTarget2).GetEnv()
	bbEnv1 := decodeTargetSandboxSpec(t, bbTarget1).GetEnv()
	bbEnv2 := decodeTargetSandboxSpec(t, bbTarget2).GetEnv()
	if zlibEnv1["SW_GLOBAL_CFG_DIGEST"] != zlibEnv2["SW_GLOBAL_CFG_DIGEST"] {
		t.Fatalf("leaf edit changed SW_GLOBAL_CFG_DIGEST: %q vs %q", zlibEnv1["SW_GLOBAL_CFG_DIGEST"], zlibEnv2["SW_GLOBAL_CFG_DIGEST"])
	}
	if zlibEnv1["SW_PKG_REUSE_KEY"] != zlibEnv2["SW_PKG_REUSE_KEY"] || zlibEnv1["SW_PKG_INPUT_DIGEST"] != zlibEnv2["SW_PKG_INPUT_DIGEST"] {
		t.Fatalf("leaf edit invalidated unaffected zlib reuse/input digest")
	}
	if bbEnv1["SW_PKG_REUSE_KEY"] == bbEnv2["SW_PKG_REUSE_KEY"] || bbEnv1["SW_PKG_INPUT_DIGEST"] == bbEnv2["SW_PKG_INPUT_DIGEST"] {
		t.Fatalf("leaf edit failed to invalidate busybox reuse/input digest")
	}
	if !slices.Equal(zlibTarget2.GetExec().GetReuseIgnoreInputs(), []string{"cfg"}) {
		t.Fatalf("expected Run 2 pkg-zlib ReuseIgnoreInputs=[cfg], got %v", zlibTarget2.GetExec().GetReuseIgnoreInputs())
	}

	// Run 3: global option edit must invalidate 100% of packages (reuse=0, build=2).
	wsV3 := wsV1.CloneVT()
	wsV3.DraftRevision = 3
	wsV3.BuildrootConfigDigest = "6666666666666666666666666666666666666666666666666666666666666666"
	wsV3.OverrideFragments = []*os_workspace.WorkspaceOverrideFragment{
		{Path: "buildroot/override", Content: "BR2_x86_64=y\nBR2_OPTIMIZE_S=y\nBR2_PACKAGE_ZLIB=y\nBR2_PACKAGE_BUSYBOX=y\n"},
	}
	h.seedWorkspace(wsKey, wsV3)
	p3, err := h.client.PlanBuild(h.ctx, &os_build_service.PlanBuildRequest{
		WorkspaceKey:  wsKey,
		Mode:          os_build_service.BuildMode_BUILD_MODE_GRAPH,
		DeviceKey:     "device/builder-1",
		PreviousRunId: run1ID,
	})
	if err != nil {
		t.Fatalf("PlanBuild(v3 global edit): %v", err)
	}
	if p3.GetSnapshot().GetPreview().GetReuseCount() != 0 || p3.GetSnapshot().GetPreview().GetBuildCount() != 2 {
		t.Fatalf("expected global edit preview reuse=0 build=2, got reuse=%d build=%d", p3.GetSnapshot().GetPreview().GetReuseCount(), p3.GetSnapshot().GetPreview().GetBuildCount())
	}
}

// TestPP9SharedToolRootVerifierNoMtimeTrust verifies PP9: repeated graph
// PlanBuild calls reuse the service's shared ToolRootVerifier metadata cache
// across SandboxShowInfoEvaluator and PlanGraphBuild, and an in-place same-size
// file tamper with backdated mtime still triggers full re-verification and
// fails closed with ErrToolRootDigestMismatch (never trusting mtime alone).
func TestPP9SharedToolRootVerifierNoMtimeTrust(t *testing.T) {
	// Boot harness with SandboxShowInfoEvaluator (nil showInfoEval) so both
	// SandboxShowInfoEvaluator and PlanGraphBuild share Service.toolRootVerifier.
	rt := newScriptedRuntime(func(
		ctx context.Context,
		req *forge_sandbox.StartRequest,
		inMounts map[string]string,
		outDir string,
	) (int, string, error) {
		if req.Spec.GetEnv()["SW_STEP"] == "solve" && outDir == "" {
			writeShowInfoResolvedConfig(t, req.Spec, inMounts["/tmp/in/cfg"])
			return 0, string(sampleShowInfoJSON), nil
		}
		return defaultWholeScriptedHandler(ctx, req, inMounts, outDir)
	})
	h := newServiceHarness(t, rt, nil, false)
	brRef := h.seedUnixFSObject("os/sources/buildroot", sampleSourceFS("pp9-br"))
	h.seedDevice("device/builder-1", h.approvedTestDevice("worker/builder-1"))
	h.seedWorkspace("os/workspace/pp9", &os_workspace.SkiffOSWorkspace{
		Name:                  "PP9 Verifier",
		Board:                 "intel/x64",
		BuildrootSourceKey:    "os/sources/buildroot",
		BuildrootRevision:     brRef,
		DraftRevision:         1,
		BuildrootConfigDigest: "7777777777777777777777777777777777777777777777777777777777777777",
		OverrideFragments: []*os_workspace.WorkspaceOverrideFragment{
			{Path: "buildroot/override", Content: "BR2_x86_64=y\nBR2_PACKAGE_ZLIB=y\nBR2_PACKAGE_BUSYBOX=y\n"},
		},
	})

	// First and second PlanBuild succeed on the verified unchanged ToolRoot.
	for i := range 2 {
		if _, err := h.client.PlanBuild(h.ctx, &os_build_service.PlanBuildRequest{
			WorkspaceKey: "os/workspace/pp9",
			Mode:         os_build_service.BuildMode_BUILD_MODE_GRAPH,
			DeviceKey:    "device/builder-1",
		}); err != nil {
			t.Fatalf("PlanBuild(%d): %v", i, err)
		}
	}

	// Tamper with a ToolRoot file in-place using the EXACT SAME SIZE and restore
	// its original mtime; ctime change must invalidate cache and fail closed.
	targetFile := filepath.Join(h.toolRoot.HostPath, "bin", "tool-marker")
	origInfo, err := os.Stat(targetFile)
	if err != nil {
		t.Fatalf("stat toolroot file: %v", err)
	}
	origBytes, err := os.ReadFile(targetFile)
	if err != nil {
		t.Fatalf("read toolroot file: %v", err)
	}
	tampered := slices.Clone(origBytes)
	tampered[len(tampered)-1] ^= 0x01
	if err := os.WriteFile(targetFile, tampered, origInfo.Mode().Perm()); err != nil {
		t.Fatalf("tamper toolroot file: %v", err)
	}
	if err := os.Chtimes(targetFile, origInfo.ModTime(), origInfo.ModTime()); err != nil {
		t.Fatalf("backdate toolroot mtime: %v", err)
	}
	if _, err := h.client.PlanBuild(h.ctx, &os_build_service.PlanBuildRequest{
		WorkspaceKey: "os/workspace/pp9",
		Mode:         os_build_service.BuildMode_BUILD_MODE_GRAPH,
		DeviceKey:    "device/builder-1",
	}); err == nil || !strings.Contains(err.Error(), os_build.ErrToolRootDigestMismatch.Error()) {
		t.Fatalf("expected same-size backdated-mtime tamper to fail closed with %v, got %v", os_build.ErrToolRootDigestMismatch, err)
	}
}

// sampleShowInfoJSONWithSkeleton extends sampleShowInfoJSON with a 0-download
// skeleton package so per-package dl slicing proves zero-download packages
// receive no /tmp/in/dl mount.
var sampleShowInfoJSONWithSkeleton = []byte(`{
  "skeleton": {
    "type": "target",
    "virtual": true,
    "version": "",
    "package_dir": "package/skeleton",
    "build_dir": "build/skeleton",
    "dependencies": []
  },
  "zlib": {
    "type": "target",
    "virtual": false,
    "version": "1.3.1",
    "dl_dir": "zlib",
    "package_dir": "package/zlib",
    "build_dir": "build/zlib-1.3.1",
    "dependencies": ["skeleton"],
    "downloads": [{"source": "zlib-1.3.1.tar.xz", "uris": ["https://example.invalid/zlib-1.3.1.tar.xz"]}]
  },
  "busybox": {
    "type": "target",
    "virtual": false,
    "version": "1.38.0",
    "dl_dir": "busybox",
    "package_dir": "package/busybox",
    "build_dir": "build/busybox-1.38.0",
    "dependencies": ["zlib"],
    "downloads": [{"source": "busybox-1.38.0.tar.bz2", "uris": ["https://example.invalid/busybox-1.38.0.tar.bz2"]}]
  }
}`)

// writeShowInfoResolvedConfig writes a normalized buildroot.config into the
// /tmp/showinfo-out mount so SandboxShowInfoEvaluator exercises olddefconfig readback.
func writeShowInfoResolvedConfig(t *testing.T, spec *forge_sandbox.SandboxSpec, cfgDir string) {
	// Locate the writable /tmp/showinfo-out host bind directory on spec.
	t.Helper()
	var outDir string
	for _, m := range spec.GetMounts() {
		if m.GetKind() == forge_sandbox.MountKind_MOUNT_KIND_HOST_BIND && !m.GetReadOnly() && m.GetTarget() == "/tmp/showinfo-out" {
			outDir = m.GetSource()
			break
		}
	}
	if outDir == "" {
		t.Fatal("expected writable /tmp/showinfo-out mount on SandboxShowInfoEvaluator spec")
	}
	raw, err := os.ReadFile(filepath.Join(cfgDir, "buildroot.config"))
	if err != nil {
		t.Fatalf("read staged buildroot.config: %v", err)
	}
	normalized := append(slices.Clone(raw), []byte("# normalized-by-olddefconfig\n")...)
	if err := os.WriteFile(filepath.Join(outDir, "resolved.config"), normalized, 0o644); err != nil {
		t.Fatalf("write resolved.config: %v", err)
	}
}

// listRelativeFiles returns sorted slash-separated file paths under dir, or nil when empty.
func listRelativeFiles(t *testing.T, dir string) []string {
	// Return nil when no host directory was mounted for this input.
	t.Helper()
	if strings.TrimSpace(dir) == "" {
		return nil
	}
	var files []string
	if err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, rerr := filepath.Rel(dir, p)
		if rerr != nil {
			return rerr
		}
		files = append(files, filepath.ToSlash(rel))
		return nil
	}); err != nil {
		t.Fatalf("walk staged dir %s: %v", dir, err)
	}
	slices.Sort(files)
	return files
}

// loadTaskTarget reads the planned Forge Task Target for stepName in runID from childWS.
func loadTaskTarget(
	t *testing.T,
	ctx context.Context,
	childWS world.WorldState,
	runID string,
	stepName string,
) *forge_target.Target {
	// Load BuildRunRecord to locate the exact Forge Task key for stepName.
	t.Helper()
	obj, exists, err := childWS.GetObject(ctx, "os/build/run/"+runID)
	defer world.ReleaseObjectState(obj)
	if err != nil || !exists || obj == nil {
		t.Fatalf("GetObject(os/build/run/%s): exists=%v err=%v", runID, exists, err)
	}
	var rec *os_build_service.BuildRunRecord
	if _, _, err := world.AccessObjectState(ctx, obj, false, func(bcs *block.Cursor) error {
		var uerr error
		rec, uerr = block.UnmarshalBlock[os_build_service.BuildRunRecord](ctx, bcs)
		return uerr
	}); err != nil {
		t.Fatalf("UnmarshalBlock(BuildRunRecord): %v", err)
	}
	var taskKey string
	for _, s := range rec.GetSteps() {
		if s.GetName() == stepName {
			taskKey = s.GetTaskKey()
			break
		}
	}
	if taskKey == "" {
		t.Fatalf("step %q not found in BuildRunRecord for %s", stepName, runID)
	}

	// Read the Forge Task's TargetRef block from childWS.
	tObj, tExists, err := childWS.GetObject(ctx, taskKey)
	defer world.ReleaseObjectState(tObj)
	if err != nil || !tExists || tObj == nil {
		t.Fatalf("GetObject(%s): exists=%v err=%v", taskKey, tExists, err)
	}
	var target *forge_target.Target
	if _, _, err := world.AccessObjectState(ctx, tObj, false, func(bcs *block.Cursor) error {
		task, uerr := block.UnmarshalBlock[forge_task.Task](ctx, bcs)
		if uerr != nil {
			return uerr
		}
		if task.GetTargetRef().GetEmpty() {
			return os.ErrNotExist
		}
		target, _, uerr = task.FollowTargetRef(ctx, bcs)
		return uerr
	}); err != nil {
		t.Fatalf("UnmarshalBlock(Task/Target %s): %v", taskKey, err)
	}
	return target
}

// loadTaskSandboxSpec decodes the SandboxSpec embedded inside stepName's Forge Task.
func loadTaskSandboxSpec(
	t *testing.T,
	ctx context.Context,
	childWS world.WorldState,
	runID string,
	stepName string,
) *forge_sandbox.SandboxSpec {
	return decodeTargetSandboxSpec(t, loadTaskTarget(t, ctx, childWS, runID, stepName))
}

// decodeTargetSandboxSpec unmarshals the forge_sandbox.SandboxSpec from target.
func decodeTargetSandboxSpec(t *testing.T, target *forge_target.Target) *forge_sandbox.SandboxSpec {
	// Decode the canonical JSON forge/lib/sandbox.Config from target.Exec.Controller.
	t.Helper()
	raw := target.GetExec().GetController().GetConfig()
	if len(raw) == 0 {
		t.Fatalf("empty controller config in target %+v", target)
	}
	cfg := new(forge_lib_sandbox.Config)
	if err := cfg.UnmarshalJSON(raw); err != nil {
		t.Fatalf("UnmarshalJSON(forge/lib/sandbox.Config): %v", err)
	}
	if cfg.GetSpec().SizeVT() == 0 {
		t.Fatalf("empty SandboxSpec in target %+v", target)
	}
	return cfg.GetSpec()
}

// startAndWaitSucceeded starts a planned build and asserts it reaches verified RUN_PHASE_SUCCEEDED.
func startAndWaitSucceeded(t *testing.T, h *serviceHarness, snap *os_build_service.BuildRunSnapshot) {
	// Submit the frozen plan and drain WatchBuildRun until terminal verification.
	t.Helper()
	if _, err := h.client.StartBuild(h.ctx, &os_build_service.StartBuildRequest{
		RunId:      snap.GetRunId(),
		PlanDigest: snap.GetPlanDigest(),
	}); err != nil {
		t.Fatalf("StartBuild(%s): %v", snap.GetRunId(), err)
	}
	term := drainWatchToTerminal(t, h.ctx, h.client, &os_build_service.WatchBuildRunRequest{
		RunId: snap.GetRunId(),
	})
	if term.GetPhase() != os_build_service.RunPhase_RUN_PHASE_SUCCEEDED || !term.GetOutputsVerified() {
		t.Fatalf("run %s terminal phase=%s verified=%v reason=%s", snap.GetRunId(), term.GetPhase(), term.GetOutputsVerified(), term.GetFailureReason())
	}
}

// TestPP6GraphKernelEditInvalidationAndForgeReuse verifies D1 on PP6 fixtures
// through real PlanBuild and StartBuild RPCs: editing kernel/override
// (linux.fragment) or linux.config while keeping Buildroot .config and
// ws.LinuxConfigDigest identical invalidates linux and its reverse-dependency
// closure (kmod-sensor) in both BuildPreview and Forge reuse keys while
// preserving unaffected packages (zlib, busybox), and an unrelated leaf edit
// preserves linux's Forge reuse key.
func TestPP6GraphKernelEditInvalidationAndForgeReuse(t *testing.T) {
	// Scripted SandboxShowInfoEvaluator emits a 4-package graph (zlib -> busybox, linux -> kmod-sensor)
	// and normalizes buildroot.config into /tmp/showinfo-out/resolved.config.
	const pp6KernelShowInfoJSON = `{
		"zlib": {
			"type": "target",
			"version": "1.3.1",
			"package_dir": "package/zlib",
			"stamp_dir": "build/zlib-1.3.1",
			"dl_dir": "zlib",
			"dependencies": [],
			"downloads": [{"source": "zlib-1.3.1.tar.xz", "uris": ["https://example.invalid/zlib-1.3.1.tar.xz"]}],
			"install_target": true,
			"install_staging": true
		},
		"busybox": {
			"type": "target",
			"version": "1.38.0",
			"package_dir": "package/busybox",
			"stamp_dir": "build/busybox-1.38.0",
			"dl_dir": "busybox",
			"dependencies": ["zlib"],
			"downloads": [{"source": "busybox-1.38.0.tar.bz2", "uris": ["https://example.invalid/busybox-1.38.0.tar.bz2"]}],
			"install_target": true
		},
		"linux": {
			"type": "target",
			"version": "6.12.1",
			"package_dir": "linux",
			"stamp_dir": "build/linux-6.12.1",
			"dl_dir": "linux",
			"dependencies": [],
			"downloads": [{"source": "linux-6.12.1.tar.xz", "uris": ["https://example.invalid/linux-6.12.1.tar.xz"]}],
			"install_images": true
		},
		"kmod-sensor": {
			"type": "target",
			"version": "1.0.0",
			"package_dir": "package/kmod-sensor",
			"stamp_dir": "build/kmod-sensor-1.0.0",
			"dependencies": ["linux"],
			"install_target": true
		}
	}`
	rt := newScriptedRuntime(func(
		ctx context.Context,
		req *forge_sandbox.StartRequest,
		inMounts map[string]string,
		outDir string,
	) (int, string, error) {
		if req.Spec.GetEnv()["SW_STEP"] == "solve" && outDir == "" {
			writeShowInfoResolvedConfig(t, req.Spec, inMounts["/tmp/in/cfg"])
			return 0, pp6KernelShowInfoJSON, nil
		}
		return defaultWholeScriptedHandler(ctx, req, inMounts, outDir)
	})

	// Seed Buildroot, offline downloads, and workspace v1 with kernel/override (linux.fragment).
	h := newServiceHarness(t, rt, nil, false)
	brRef := h.seedUnixFSObject("os/sources/buildroot", sampleSourceFS("pp6-kernel-br"))
	dlRef := h.seedUnixFSObject("os/skiffos/dl-pp6-kernel", fstest.MapFS{
		"zlib-1.3.1.tar.xz":      {Data: []byte("zlib-bytes"), Mode: 0o644},
		"busybox-1.38.0.tar.bz2": {Data: []byte("busybox-bytes"), Mode: 0o644},
		"linux-6.12.1.tar.xz":    {Data: []byte("linux-bytes"), Mode: 0o644},
	})
	h.seedDevice("device/builder-1", h.approvedTestDevice("worker/builder-1"))
	wsKey := "os/workspace/pp6-kernel-graph"
	baseBRConfig := strings.Join([]string{
		"BR2_x86_64=y",
		"BR2_OPTIMIZE_2=y",
		"BR2_PACKAGE_ZLIB=y",
		"BR2_PACKAGE_BUSYBOX=y",
		"# BR2_PACKAGE_BUSYBOX_SHOW_OTHERS is not set",
		"BR2_LINUX_KERNEL=y",
		"BR2_LINUX_KERNEL_USE_DEFCONFIG=y",
		"BR2_PACKAGE_KMOD_SENSOR=y",
	}, "\n") + "\n"
	wsV1 := &os_workspace.SkiffOSWorkspace{
		Name:                  "PP6 Kernel Graph",
		Board:                 "intel/x64",
		BuildrootSourceKey:    "os/sources/buildroot",
		BuildrootRevision:     brRef,
		DownloadsSourceKey:    "os/skiffos/dl-pp6-kernel",
		DownloadsRevision:     dlRef,
		DraftRevision:         1,
		BuildrootConfigDigest: "4444444444444444444444444444444444444444444444444444444444444444",
		OverrideFragments: []*os_workspace.WorkspaceOverrideFragment{
			{Path: "buildroot/override", Content: baseBRConfig},
			{Path: "kernel/override", Content: "CONFIG_S4FS=y\n"},
		},
	}
	h.seedWorkspace(wsKey, wsV1)

	// Run 1: plan, start, and capture materialized Forge Targets and reuse keys.
	p1, err := h.client.PlanBuild(h.ctx, &os_build_service.PlanBuildRequest{
		WorkspaceKey:    wsKey,
		Mode:            os_build_service.BuildMode_BUILD_MODE_GRAPH,
		DeviceKey:       "device/builder-1",
		RequiredOutputs: []string{"rootfs.cpio", "manifest.json"},
	})
	if err != nil {
		t.Fatalf("PlanBuild(v1): %v", err)
	}
	startAndWaitSucceeded(t, h, p1.GetSnapshot())
	ws1Child := openChildWorldState(t, h, p1.GetSnapshot().GetChildSpaceId())
	run1ID := p1.GetSnapshot().GetRunId()
	zlibT1 := loadTaskTarget(t, h.ctx, ws1Child, run1ID, "pkg-zlib")
	bbT1 := loadTaskTarget(t, h.ctx, ws1Child, run1ID, "pkg-busybox")
	linuxT1 := loadTaskTarget(t, h.ctx, ws1Child, run1ID, "pkg-linux")
	kmodT1 := loadTaskTarget(t, h.ctx, ws1Child, run1ID, "pkg-kmod-sensor")
	asmT1 := loadTaskTarget(t, h.ctx, ws1Child, run1ID, "assemble")

	// Helper to compute Forge reuse key for a Target with fixed non-cfg inputs and varying cfg payload.
	forgeReuseKey := func(tgt *forge_target.Target, cfgPayload string, extra ...*forge_value.Value) string {
		t.Helper()
		vals := forge_value.ValueSlice{
			{Name: "buildroot", ValueType: forge_value.ValueType_ValueType_WORLD_OBJECT_SNAPSHOT, WorldObjectSnapshot: &forge_value.WorldObjectSnapshot{Key: "br-1", Rev: 1}},
			{Name: "dl", ValueType: forge_value.ValueType_ValueType_WORLD_OBJECT_SNAPSHOT, WorldObjectSnapshot: &forge_value.WorldObjectSnapshot{Key: "dl-1", Rev: 1}},
			{Name: "cfg", ValueType: forge_value.ValueType_ValueType_WORLD_OBJECT_SNAPSHOT, WorldObjectSnapshot: &forge_value.WorldObjectSnapshot{Key: cfgPayload, Rev: 1}},
		}
		vals = append(vals, extra...)
		rk, rkErr := forge_task.NewReuseKey(tgt, vals)
		if rkErr != nil {
			t.Fatalf("forge_task.NewReuseKey: %v", rkErr)
		}
		return rk
	}

	// Run 2: edit ONLY kernel/override (CONFIG_S4FS=m) with identical Buildroot .config and empty ws.LinuxConfigDigest.
	wsV2 := wsV1.CloneVT()
	wsV2.DraftRevision = 2
	wsV2.OverrideFragments = []*os_workspace.WorkspaceOverrideFragment{
		{Path: "buildroot/override", Content: baseBRConfig},
		{Path: "kernel/override", Content: "CONFIG_S4FS=m\n"},
	}
	h.seedWorkspace(wsKey, wsV2)
	p2, err := h.client.PlanBuild(h.ctx, &os_build_service.PlanBuildRequest{
		WorkspaceKey:    wsKey,
		Mode:            os_build_service.BuildMode_BUILD_MODE_GRAPH,
		DeviceKey:       "device/builder-1",
		PreviousRunId:   run1ID,
		RequiredOutputs: []string{"rootfs.cpio", "manifest.json"},
	})
	if err != nil {
		t.Fatalf("PlanBuild(v2 kernel fragment edit): %v", err)
	}
	for _, node := range p2.GetSnapshot().GetPreview().GetNodes() {
		switch node.GetName() {
		case "linux":
			if !slices.Contains(node.GetReasons(), os_build_service.InvalidationReason_INVALIDATION_REASON_PACKAGE_INPUT_CHANGED) {
				t.Fatalf("expected linux preview reason package_input_changed, got %v", node.GetReasons())
			}
		case "kmod-sensor":
			if !slices.Contains(node.GetReasons(), os_build_service.InvalidationReason_INVALIDATION_REASON_PREDECESSOR_CHANGED) {
				t.Fatalf("expected kmod-sensor preview reason predecessor_changed, got %v", node.GetReasons())
			}
		case "zlib", "busybox":
			if slices.Contains(node.GetReasons(), os_build_service.InvalidationReason_INVALIDATION_REASON_GLOBAL_CONFIG_CHANGED) ||
				slices.Contains(node.GetReasons(), os_build_service.InvalidationReason_INVALIDATION_REASON_PACKAGE_INPUT_CHANGED) {
				t.Fatalf("kernel edit invalidated unaffected %s preview reasons: %v", node.GetName(), node.GetReasons())
			}
		}
	}
	startAndWaitSucceeded(t, h, p2.GetSnapshot())
	ws2Child := openChildWorldState(t, h, p2.GetSnapshot().GetChildSpaceId())
	run2ID := p2.GetSnapshot().GetRunId()
	zlibT2 := loadTaskTarget(t, h.ctx, ws2Child, run2ID, "pkg-zlib")
	bbT2 := loadTaskTarget(t, h.ctx, ws2Child, run2ID, "pkg-busybox")
	linuxT2 := loadTaskTarget(t, h.ctx, ws2Child, run2ID, "pkg-linux")
	kmodT2 := loadTaskTarget(t, h.ctx, ws2Child, run2ID, "pkg-kmod-sensor")
	asmT2 := loadTaskTarget(t, h.ctx, ws2Child, run2ID, "assemble")

	// Verify Run 1 vs Run 2 env digests and Forge reuse keys.
	linuxEnv1 := decodeTargetSandboxSpec(t, linuxT1).GetEnv()
	linuxEnv2 := decodeTargetSandboxSpec(t, linuxT2).GetEnv()
	kmodEnv1 := decodeTargetSandboxSpec(t, kmodT1).GetEnv()
	kmodEnv2 := decodeTargetSandboxSpec(t, kmodT2).GetEnv()
	bbEnv1 := decodeTargetSandboxSpec(t, bbT1).GetEnv()
	bbEnv2 := decodeTargetSandboxSpec(t, bbT2).GetEnv()
	zlibEnv1 := decodeTargetSandboxSpec(t, zlibT1).GetEnv()
	zlibEnv2 := decodeTargetSandboxSpec(t, zlibT2).GetEnv()
	asmEnv1 := decodeTargetSandboxSpec(t, asmT1).GetEnv()
	asmEnv2 := decodeTargetSandboxSpec(t, asmT2).GetEnv()
	if linuxEnv1["SW_LINUX_CFG_DIGEST"] == "" || linuxEnv2["SW_LINUX_CFG_DIGEST"] == "" || linuxEnv1["SW_LINUX_CFG_DIGEST"] == linuxEnv2["SW_LINUX_CFG_DIGEST"] {
		t.Fatalf("expected distinct non-empty SW_LINUX_CFG_DIGEST on pkg-linux: %q vs %q", linuxEnv1["SW_LINUX_CFG_DIGEST"], linuxEnv2["SW_LINUX_CFG_DIGEST"])
	}
	if _, leaked := bbEnv1["SW_LINUX_CFG_DIGEST"]; leaked {
		t.Fatal("SW_LINUX_CFG_DIGEST must not be set on unrelated pkg-busybox")
	}
	if linuxEnv1["SW_PKG_REUSE_KEY"] == linuxEnv2["SW_PKG_REUSE_KEY"] || linuxEnv1["SW_PKG_INPUT_DIGEST"] == linuxEnv2["SW_PKG_INPUT_DIGEST"] {
		t.Fatal("kernel/override edit failed to change linux ReuseKey and InputDigest")
	}
	if kmodEnv1["SW_PKG_REUSE_KEY"] == kmodEnv2["SW_PKG_REUSE_KEY"] {
		t.Fatal("kernel/override edit failed to change dependent kmod-sensor ReuseKey")
	}
	if bbEnv1["SW_GLOBAL_CFG_DIGEST"] != bbEnv2["SW_GLOBAL_CFG_DIGEST"] ||
		bbEnv1["SW_PKG_REUSE_KEY"] != bbEnv2["SW_PKG_REUSE_KEY"] ||
		bbEnv1["SW_PKG_INPUT_DIGEST"] != bbEnv2["SW_PKG_INPUT_DIGEST"] {
		t.Fatal("kernel/override edit perturbed unaffected busybox digests")
	}
	if zlibEnv1["SW_PKG_REUSE_KEY"] != zlibEnv2["SW_PKG_REUSE_KEY"] {
		t.Fatal("kernel/override edit perturbed unaffected zlib ReuseKey")
	}
	if asmEnv1["SW_GRAPH_DIGEST"] == asmEnv2["SW_GRAPH_DIGEST"] {
		t.Fatal("kernel/override edit failed to update assemble SW_GRAPH_DIGEST")
	}
	if forgeReuseKey(linuxT1, "cfg-v1") == forgeReuseKey(linuxT2, "cfg-v2") {
		t.Fatal("Forge reuse key for pkg-linux did not change on kernel/override edit")
	}
	if forgeReuseKey(kmodT1, "cfg-v1") == forgeReuseKey(kmodT2, "cfg-v2") {
		t.Fatal("Forge reuse key for pkg-kmod-sensor did not change on kernel/override edit")
	}
	if forgeReuseKey(bbT1, "cfg-v1") != forgeReuseKey(bbT2, "cfg-v2") {
		t.Fatal("Forge reuse key for unaffected pkg-busybox changed on kernel/override edit")
	}
	if forgeReuseKey(zlibT1, "cfg-v1") != forgeReuseKey(zlibT2, "cfg-v2") {
		t.Fatal("Forge reuse key for unaffected pkg-zlib changed on kernel/override edit")
	}

	// Run 3: edit full linux.config while keeping Buildroot .config identical; verify linux invalidates and busybox stays reusable.
	wsV3 := wsV2.CloneVT()
	wsV3.DraftRevision = 3
	wsV3.OverrideFragments = []*os_workspace.WorkspaceOverrideFragment{
		{Path: "buildroot/override", Content: baseBRConfig},
		{Path: "linux.config", Content: "CONFIG_S4FS=y\nCONFIG_VIRTIO_BLK=y\n"},
	}
	h.seedWorkspace(wsKey, wsV3)
	p3, err := h.client.PlanBuild(h.ctx, &os_build_service.PlanBuildRequest{
		WorkspaceKey:    wsKey,
		Mode:            os_build_service.BuildMode_BUILD_MODE_GRAPH,
		DeviceKey:       "device/builder-1",
		PreviousRunId:   run2ID,
		RequiredOutputs: []string{"rootfs.cpio", "manifest.json"},
	})
	if err != nil {
		t.Fatalf("PlanBuild(v3 linux.config edit): %v", err)
	}
	startAndWaitSucceeded(t, h, p3.GetSnapshot())
	ws3Child := openChildWorldState(t, h, p3.GetSnapshot().GetChildSpaceId())
	run3ID := p3.GetSnapshot().GetRunId()
	linuxT3 := loadTaskTarget(t, h.ctx, ws3Child, run3ID, "pkg-linux")
	bbT3 := loadTaskTarget(t, h.ctx, ws3Child, run3ID, "pkg-busybox")
	if forgeReuseKey(linuxT2, "cfg-v2") == forgeReuseKey(linuxT3, "cfg-v3") {
		t.Fatal("Forge reuse key for pkg-linux did not change on linux.config edit")
	}
	if forgeReuseKey(bbT2, "cfg-v2") != forgeReuseKey(bbT3, "cfg-v3") {
		t.Fatal("Forge reuse key for unaffected pkg-busybox changed on linux.config edit")
	}

	// Run 4: edit unrelated leaf busybox option while keeping linux.config identical; verify pkg-linux Forge reuse stays intact.
	wsV4 := wsV3.CloneVT()
	wsV4.DraftRevision = 4
	wsV4.OverrideFragments = []*os_workspace.WorkspaceOverrideFragment{
		{Path: "buildroot/override", Content: strings.Replace(baseBRConfig, "# BR2_PACKAGE_BUSYBOX_SHOW_OTHERS is not set", "BR2_PACKAGE_BUSYBOX_SHOW_OTHERS=y", 1)},
		{Path: "linux.config", Content: "CONFIG_S4FS=y\nCONFIG_VIRTIO_BLK=y\n"},
	}
	h.seedWorkspace(wsKey, wsV4)
	p4, err := h.client.PlanBuild(h.ctx, &os_build_service.PlanBuildRequest{
		WorkspaceKey:    wsKey,
		Mode:            os_build_service.BuildMode_BUILD_MODE_GRAPH,
		DeviceKey:       "device/builder-1",
		PreviousRunId:   run3ID,
		RequiredOutputs: []string{"rootfs.cpio", "manifest.json"},
	})
	if err != nil {
		t.Fatalf("PlanBuild(v4 busybox leaf edit): %v", err)
	}
	startAndWaitSucceeded(t, h, p4.GetSnapshot())
	ws4Child := openChildWorldState(t, h, p4.GetSnapshot().GetChildSpaceId())
	run4ID := p4.GetSnapshot().GetRunId()
	linuxT4 := loadTaskTarget(t, h.ctx, ws4Child, run4ID, "pkg-linux")
	bbT4 := loadTaskTarget(t, h.ctx, ws4Child, run4ID, "pkg-busybox")
	if forgeReuseKey(linuxT3, "cfg-v3") != forgeReuseKey(linuxT4, "cfg-v4") {
		t.Fatal("unrelated busybox leaf edit broke Forge reuse for pkg-linux")
	}
	if forgeReuseKey(bbT3, "cfg-v3") == forgeReuseKey(bbT4, "cfg-v4") {
		t.Fatal("busybox leaf edit failed to invalidate Forge reuse for pkg-busybox")
	}
}
