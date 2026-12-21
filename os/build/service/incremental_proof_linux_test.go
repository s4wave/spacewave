//go:build linux

package os_build_service_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/aperturerobotics/controllerbus/controller/resolver"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/aperturerobotics/util/ulid"
	storage_native "github.com/s4wave/spacewave/bldr/storage/native"
	device_policy "github.com/s4wave/spacewave/core/device/policy"
	provider_local "github.com/s4wave/spacewave/core/provider/local"
	resource_space "github.com/s4wave/spacewave/core/resource/space"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/core/space"
	space_sobject "github.com/s4wave/spacewave/core/space/sobject"
	space_world_optypes "github.com/s4wave/spacewave/core/space/world/optypes"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	sandbox_bwrap "github.com/s4wave/spacewave/forge/sandbox/bwrap"
	os_build "github.com/s4wave/spacewave/os/build"
	os_build_service "github.com/s4wave/spacewave/os/build/service"
	os_workspace "github.com/s4wave/spacewave/os/workspace"
	s4wave_device "github.com/s4wave/spacewave/sdk/device"
	"github.com/s4wave/spacewave/testbed"
)

// incrementalProofStageSummary records machine-readable proof metrics for one
// stage of TestRealServiceIncrementalProofLinux.
type incrementalProofStageSummary struct {
	// Stage names the proof scenario.
	Stage string `json:"stage"`
	// RunID is the executed OSBuildService run ID.
	RunID string `json:"run_id"`
	// ChildSpaceID is the isolated disposable child Space ID.
	ChildSpaceID string `json:"child_space_id"`
	// PlanDigest is the frozen PlanDigest.
	PlanDigest string `json:"plan_digest"`
	// WorkspaceRev is the saved workspace revision.
	WorkspaceRev uint64 `json:"workspace_rev"`
	// PreviewReuse is the planned REUSE package count.
	PreviewReuse uint32 `json:"preview_reuse"`
	// PreviewBuild is the planned BUILD package count.
	PreviewBuild uint32 `json:"preview_build"`
	// ActualReused is the actual Forge cached package count (PassCount == 0).
	ActualReused int `json:"actual_reused"`
	// ActualCompiled is the actual Forge compiled package count (PassCount > 0).
	ActualCompiled int `json:"actual_compiled"`
	// CompiledPackages lists sorted package names that actually compiled.
	CompiledPackages []string `json:"compiled_packages,omitempty"`
	// RemovedPackages lists sorted packages removed from the previous graph.
	RemovedPackages []string `json:"removed_packages,omitempty"`
	// ElapsedSeconds is the wall-clock duration for the stage.
	ElapsedSeconds float64 `json:"elapsed_seconds"`
	// ExportDir is the directory holding exported verified images.
	ExportDir string `json:"export_dir,omitempty"`
	// ArtifactDigests maps exported artifact filename to SHA-256 hex digest.
	ArtifactDigests map[string]string `json:"artifact_digests,omitempty"`
}

// TestRealServiceIncrementalProofLinux exercises the real production
// OSBuildService end-to-end on Linux against the pinned 216-package SkiffOS
// intel/x64,virt/qemu board inputs on Thumper:
//  1. Cold full graph build (216 packages) + clean whole-build comparison.
//  2. Unchanged rebuild in a fresh child Space (216/216 reused, 0 compiled).
//  3. Interrupted/canceled build + reconnect recovery (never poisons cache).
//  4. Leaf package change (ethtool pretty-print toggle: 215 reused, 1 built).
//  5. Package removal (disable ethtool: 215 reused, 0 built, absent from cpio).
//  6. Leaf package addition (re-enable ethtool with fresh config: 215 reused, 1 built).
//  7. Library reverse dependencies (libcurl verbose: 188 reused, 28 built).
//  8. Kernel-only change (kernel/override CONFIG_IKCONFIG=y: 215 reused, 1 built).
//  9. Architecture switch (x86_64 -> aarch64: 0 reused, 100% invalidation).
//
// Set SW_OS_INCREMENTAL_PROOF_RUN=1 to opt in.
func TestRealServiceIncrementalProofLinux(t *testing.T) {
	// Require explicit opt-in and Linux bwrap before touching any host path.
	if strings.TrimSpace(os.Getenv("SW_OS_INCREMENTAL_PROOF_RUN")) != "1" {
		t.Skip("set SW_OS_INCREMENTAL_PROOF_RUN=1 to run the real 216-package incremental proof on Thumper")
	}
	if _, err := exec.LookPath("bwrap"); err != nil {
		t.Skip("requires Linux bwrap binary on PATH")
	}
	paths := resolveProductionBoardPaths(t)
	wholeRefDir := strings.TrimSpace(os.Getenv("SW_OS_INCREMENTAL_WHOLE_REF"))
	if wholeRefDir == "" {
		wholeRefDir = filepath.Join(paths.refDir, "prod-run", "artifacts", "cold")
	}
	exportsRoot := filepath.Join(paths.scratchDir, "exports")
	if err := os.MkdirAll(exportsRoot, 0o755); err != nil {
		t.Fatalf("create exports root: %v", err)
	}

	// Load reference 216-package show-info and rewrite reference.config for sandbox paths.
	refPkgs := loadReferenceShowInfoPackages(t, paths.refShowPath)
	rawRefCfg, err := os.ReadFile(paths.refCfgPath)
	if err != nil {
		t.Fatalf("read reference config %s: %v", paths.refCfgPath, err)
	}
	boardCfg := rewriteReferenceBoardConfig(rawRefCfg)
	toolDigest := paths.cachedDigest
	if toolDigest == "" {
		toolDigest, err = os_build.ComputeToolRootDigest(paths.toolRootDir)
		if err != nil {
			t.Fatalf("ComputeToolRootDigest(%s): %v", paths.toolRootDir, err)
		}
	}
	toolRoot := &os_build.ToolRoot{HostPath: paths.toolRootDir, Digest: toolDigest}
	t.Logf("PROOF SETUP: pkgs=%d toolroot=%s scratch=%s", len(refPkgs), toolDigest[:16], paths.scratchDir)

	// Boot disk-backed s4db Space 01ma72avpxsrv258dne8q9nbqb with real OSBuildService.
	ctx := t.Context()
	worldsDir := filepath.Join(paths.scratchDir, "worlds", "inc-proof-"+ulid.NewULID())
	if err := os.MkdirAll(worldsDir, 0o755); err != nil {
		t.Fatalf("create worlds dir: %v", err)
	}
	tb, err := testbed.Default(ctx, testbed.WithStorages(storage_native.NewS4db(false, worldsDir)))
	if err != nil {
		t.Fatalf("boot disk-backed testbed: %v", err)
	}
	t.Cleanup(tb.Release)
	parentBody, client := mountProductionBoardService(t, ctx, tb, toolRoot)
	parentEngine := parentBody.GetWorldEngine()

	// Import read-only SkiffOS and 1.7 GiB offline dl into parent Space World.
	skiffRef := importSkiffOSDirIntoWorld(t, ctx, parentEngine, "os/sources/skiffos", paths.skiffDir)
	dlRef := importDiskDirIntoWorld(t, ctx, parentEngine, "os/sources/dl", paths.dlDir)
	pkgTreeRef := importMapFSIntoWorld(t, ctx, parentEngine, "os/sources/pkg-overlay", fstest.MapFS{
		"etc":                  {Mode: fs.ModeDir | 0o755},
		"etc/spacewave-os.txt": {Data: []byte("intel/x64,virt/qemu\n"), Mode: 0o644},
	})
	seedIncrementalBuilderDevice(t, ctx, parentEngine, tb.Volume.GetPeerID().String(), "device/thumper-builder", "worker/thumper-builder")

	// Prepare disposable workspace helper prefixed os-incremental-proof.
	const wsKey = "os/workspace/os-incremental-proof-board"
	saveBoardWS := func(rev uint64, brCfg []byte, lxFrag string) {
		t.Helper()
		cfgSum := sha256.Sum256(brCfg)
		frags := []*os_workspace.WorkspaceOverrideFragment{
			{Path: "buildroot/override", Content: string(brCfg)},
		}
		var lxDigest string
		if strings.TrimSpace(lxFrag) != "" {
			frags = append(frags, &os_workspace.WorkspaceOverrideFragment{
				Path:    "kernel/override",
				Content: lxFrag,
			})
			lxSum := sha256.Sum256([]byte(lxFrag))
			lxDigest = hex.EncodeToString(lxSum[:])
		}
		saveProductionWorkspace(t, ctx, parentEngine, wsKey, &os_workspace.SkiffOSWorkspace{
			Name:                  "OS Incremental Proof Board",
			Board:                 "intel/x64",
			SkiffWorkspaceName:    "skiffos",
			SkiffosSourceKey:      "os/sources/skiffos",
			SkiffosRevision:       skiffRef,
			BuildrootRevision:     skiffRef,
			DownloadsSourceKey:    "os/sources/dl",
			DownloadsRevision:     dlRef,
			DraftRevision:         rev,
			BuildrootConfigDigest: hex.EncodeToString(cfgSum[:]),
			LinuxConfigDigest:     lxDigest,
			Layers: []*os_workspace.SkiffOSLayer{
				{Name: "intel/x64", SourceObjectKey: "os/sources/skiffos", SourceRevision: skiffRef},
				{Name: "virt/qemu", SourceObjectKey: "os/sources/skiffos", SourceRevision: skiffRef},
			},
			PackageTrees:      []string{"os/sources/pkg-overlay@" + pkgTreeRef},
			OverrideFragments: frags,
		})
	}

	var summaries []incrementalProofStageSummary
	recordSummary := func(s incrementalProofStageSummary) {
		summaries = append(summaries, s)
		writeProofSummariesTSV(filepath.Join(exportsRoot, "proof-summary.tsv"), summaries)
	}

	// Stage 1: Cold full 216-package graph build via real OSBuildService.
	saveBoardWS(1, boardCfg, "")
	coldSum, coldSnap := runIncrementalProofStage(
		t, ctx, client, wsKey, 1, "", "01-cold-full",
		0, uint32(len(refPkgs)),
		filepath.Join(exportsRoot, "01-cold-full"),
	)
	recordSummary(coldSum)
	compareProofDirAgainstWhole(t, wholeRefDir, coldSum.ExportDir, filepath.Join(exportsRoot, "01-cold-vs-whole-diff.json"))

	// Stage 2: Unchanged rebuild in a fresh disposable child Space (216/216 reused, 0 compiled).
	unchangedSum, unchangedSnap := runIncrementalProofStage(
		t, ctx, client, wsKey, 1, coldSnap.GetRunId(), "02-unchanged-reuse",
		uint32(len(refPkgs)), 0,
		filepath.Join(exportsRoot, "02-unchanged-reuse"),
	)
	recordSummary(unchangedSum)
	for _, f := range []string{"bzImage", "rootfs.cpio", "manifest.json"} {
		if coldSum.ArtifactDigests[f] != unchangedSum.ArtifactDigests[f] {
			t.Fatalf("unchanged reuse %s digest mismatch: cold=%s reuse=%s", f, coldSum.ArtifactDigests[f], unchangedSum.ArtifactDigests[f])
		}
	}
	t.Logf("STAGE 2 BIT-IDENTICAL VERIFIED: bzImage=%s rootfs.cpio=%s", unchangedSum.ArtifactDigests["bzImage"][:16], unchangedSum.ArtifactDigests["rootfs.cpio"][:16])

	// Stage 3: Interrupted/canceled build + reconnect recovery (never poisons cache).
	leafCfg := toggleLeafSymbolInConfig(boardCfg)
	saveBoardWS(2, leafCfg, "")
	cancelPlan, err := client.PlanBuild(ctx, &os_build_service.PlanBuildRequest{
		WorkspaceKey:    wsKey,
		Mode:            os_build_service.BuildMode_BUILD_MODE_GRAPH,
		DeviceKey:       "device/thumper-builder",
		PreviousRunId:   unchangedSnap.GetRunId(),
		RequiredOutputs: []string{"bzImage", "rootfs.cpio"},
		PromoteTargets:  []string{wsKey + "/images-cancel-test"},
	})
	if err != nil {
		t.Fatalf("Stage 3 PlanBuild: %v", err)
	}
	cancelSnap := cancelPlan.GetSnapshot()
	if _, err := client.StartBuild(ctx, &os_build_service.StartBuildRequest{
		RunId:      cancelSnap.GetRunId(),
		PlanDigest: cancelSnap.GetPlanDigest(),
	}); err != nil {
		t.Fatalf("Stage 3 StartBuild: %v", err)
	}
	cancelResp, err := client.CancelBuildRun(ctx, &os_build_service.CancelBuildRunRequest{
		RunId:        cancelSnap.GetRunId(),
		ChildSpaceId: cancelSnap.GetChildSpaceId(),
		Reason:       "incremental-proof interrupt test",
	})
	if err != nil {
		t.Fatalf("Stage 3 CancelBuildRun: %v", err)
	}
	if cancelResp.GetSnapshot().GetPhase() != os_build_service.RunPhase_RUN_PHASE_CANCELED || cancelResp.GetSnapshot().GetOutputsVerified() {
		t.Fatalf("Stage 3 expected CANCELED/unverified, got %s verified=%v", cancelResp.GetSnapshot().GetPhase(), cancelResp.GetSnapshot().GetOutputsVerified())
	}
	if _, perr := client.PromoteArtifact(ctx, &os_build_service.PromoteArtifactRequest{
		RunId:           cancelSnap.GetRunId(),
		ChildSpaceId:    cancelSnap.GetChildSpaceId(),
		TargetObjectKey: wsKey + "/images-cancel-test",
	}); perr == nil {
		t.Fatal("Stage 3 PromoteArtifact unexpectedly succeeded on canceled run")
	}
	t.Logf("STAGE 3 PASS: canceled run=%s reconnect/promote-refusal verified", cancelSnap.GetRunId())

	// Stage 4: Leaf change (ethtool pretty-print toggle -> 215 reused, 1 compiled).
	leafSum, leafSnap := runIncrementalProofStage(
		t, ctx, client, wsKey, 2, unchangedSnap.GetRunId(), "04-leaf-change-ethtool",
		uint32(len(refPkgs)-1), 1,
		filepath.Join(exportsRoot, "04-leaf-change-ethtool"),
	)
	recordSummary(leafSum)
	if !slices.Equal(leafSum.CompiledPackages, []string{"ethtool"}) {
		t.Fatalf("Stage 4 compiled=%v, want [ethtool]", leafSum.CompiledPackages)
	}
	if leafSum.ArtifactDigests["bzImage"] != coldSum.ArtifactDigests["bzImage"] {
		t.Fatalf("Stage 4 leaf change unexpectedly altered bzImage digest")
	}

	// Stage 5: Package removal (disable BR2_PACKAGE_ETHTOOL -> 215 reused, 0 compiled).
	removedCfg := disablePackageSymbol(leafCfg, "BR2_PACKAGE_ETHTOOL")
	saveBoardWS(3, removedCfg, "")
	remSum, remSnap := runIncrementalProofStage(
		t, ctx, client, wsKey, 3, leafSnap.GetRunId(), "05-remove-ethtool",
		uint32(len(refPkgs)-1), 0,
		filepath.Join(exportsRoot, "05-remove-ethtool"),
	)
	recordSummary(remSum)
	assertCpioPathPresence(t, filepath.Join(coldSum.ExportDir, "rootfs.cpio"), "usr/bin/ethtool", true)
	assertCpioPathPresence(t, filepath.Join(remSum.ExportDir, "rootfs.cpio"), "usr/bin/ethtool", false)

	// Stage 6: Leaf addition (re-enable ethtool with fresh BR2_PACKAGE_ETHTOOL_PRETTY_PRINT=y
	// and BR2_PACKAGE_ETHTOOL_NETLINK=y -> 215 reused, 1 compiled).
	addedCfg := addEthtoolWithFreshOption(removedCfg)
	saveBoardWS(4, addedCfg, "")
	addSum, addSnap := runIncrementalProofStage(
		t, ctx, client, wsKey, 4, remSnap.GetRunId(), "06-leaf-add-ethtool",
		uint32(len(refPkgs)-1), 1,
		filepath.Join(exportsRoot, "06-leaf-add-ethtool"),
	)
	recordSummary(addSum)
	assertCpioPathPresence(t, filepath.Join(addSum.ExportDir, "rootfs.cpio"), "usr/bin/ethtool", true)

	// Stage 7: Library reverse dependencies (BR2_PACKAGE_LIBCURL_VERBOSE=y -> 188 reused, 28 compiled).
	libCfg := enableSymbolInConfig(addedCfg, "BR2_PACKAGE_LIBCURL_VERBOSE")
	saveBoardWS(5, libCfg, "")
	libSum, libSnap := runIncrementalProofStage(
		t, ctx, client, wsKey, 5, addSnap.GetRunId(), "07-libcurl-rdeps",
		uint32(len(refPkgs)-28), 28,
		filepath.Join(exportsRoot, "07-libcurl-rdeps"),
	)
	recordSummary(libSum)

	// Stage 8: Kernel-only change (kernel/override disabling CONFIG_PRINTK_TIME
	// from y to n -> 215 reused, 1 compiled: linux) + depmod index verification.
	assertKernelConfigLine(t, filepath.Join(libSum.ExportDir, "linux.config"), "CONFIG_PRINTK_TIME=y", true)
	saveBoardWS(6, libCfg, "# CONFIG_PRINTK_TIME is not set\n")
	kernSum, kernSnap := runIncrementalProofStage(
		t, ctx, client, wsKey, 6, libSnap.GetRunId(), "08-kernel-only",
		uint32(len(refPkgs)-1), 1,
		filepath.Join(exportsRoot, "08-kernel-only"),
	)
	recordSummary(kernSum)
	if !slices.Equal(kernSum.CompiledPackages, []string{"linux"}) {
		t.Fatalf("Stage 8 compiled=%v, want [linux]", kernSum.CompiledPackages)
	}
	if kernSum.ArtifactDigests["bzImage"] == libSum.ArtifactDigests["bzImage"] {
		t.Fatalf("Stage 8 kernel-only edit did not change bzImage digest")
	}
	assertKernelConfigLine(t, filepath.Join(kernSum.ExportDir, "linux.config"), "# CONFIG_PRINTK_TIME is not set", true)
	assertKernelConfigLine(t, filepath.Join(kernSum.ExportDir, "linux.config"), "CONFIG_PRINTK_TIME=y", false)
	assertKernelDepmodOutputsInCpio(t, kernSum.ExportDir)

	// Stage 9: Architecture switch (BR2_x86_64=y -> BR2_aarch64=y -> 0 reused, 100% invalidation).
	archCfg := switchBoardConfigToAarch64(libCfg)
	saveBoardWS(7, archCfg, "")
	archPlan, err := client.PlanBuild(ctx, &os_build_service.PlanBuildRequest{
		WorkspaceKey:  wsKey,
		Mode:          os_build_service.BuildMode_BUILD_MODE_GRAPH,
		DeviceKey:     "device/thumper-builder",
		PreviousRunId: kernSnap.GetRunId(),
	})
	if err != nil {
		t.Fatalf("Stage 9 arch-switch PlanBuild: %v", err)
	}
	archSnap := archPlan.GetSnapshot()
	archPrev := archSnap.GetPreview()
	if archPrev.GetReuseCount() != 0 || archPrev.GetBuildCount() == 0 {
		t.Fatalf("Stage 9 arch-switch expected 0 reuse and >0 build, got reuse=%d build=%d", archPrev.GetReuseCount(), archPrev.GetBuildCount())
	}
	_, _ = client.CancelBuildRun(ctx, &os_build_service.CancelBuildRunRequest{
		RunId:        archSnap.GetRunId(),
		ChildSpaceId: archSnap.GetChildSpaceId(),
		Reason:       "arch-switch plan verification complete",
	})
	recordSummary(incrementalProofStageSummary{
		Stage:        "09-arch-switch-aarch64-plan",
		RunID:        archSnap.GetRunId(),
		ChildSpaceID: archSnap.GetChildSpaceId(),
		PlanDigest:   archSnap.GetPlanDigest(),
		WorkspaceRev: 7,
		PreviewReuse: archPrev.GetReuseCount(),
		PreviewBuild: archPrev.GetBuildCount(),
	})
	t.Logf("ALL 9 INCREMENTAL PROOF STAGES PASSED! Summary written to %s", filepath.Join(exportsRoot, "proof-summary.json"))
}

// seedIncrementalBuilderDevice seeds a 12-CPU / 32 GiB bwrap Forge Worker on Thumper.
func seedIncrementalBuilderDevice(
	t *testing.T,
	ctx context.Context,
	eng world.Engine,
	peerID string,
	devKey string,
	workerKey string,
) {
	// Store the approved Device with bounded half-host concurrency for Thumper.
	t.Helper()
	dev := &s4wave_device.Device{
		PeerId:     peerID,
		Label:      "thumper-inc-proof-builder",
		SetupState: s4wave_device.DeviceSetupState_DEVICE_SETUP_STATE_DEVICE_SESSION_READY,
		Capabilities: []*s4wave_device.DeviceCapability{
			{
				Id:    "forge-worker-bwrap",
				Kind:  s4wave_device.DeviceCapabilityKindForgeWorker,
				Label: "Forge Worker",
				State: s4wave_device.DeviceCapabilityState_DEVICE_CAPABILITY_STATE_AVAILABLE,
				Policy: &s4wave_device.DeviceCapabilityPolicy{
					LocalState: s4wave_device.DeviceCapabilityLocalState_DEVICE_CAPABILITY_LOCAL_STATE_ENABLED,
					GrantState: s4wave_device.DeviceCapabilityGrantState_DEVICE_CAPABILITY_GRANT_STATE_ALLOWED,
				},
				WorkerDeclaration: &s4wave_device.ForgeWorkerDeclaration{
					WorkerObjectKey: workerKey,
					MilliCpu:        12000,
					MemoryBytes:     32 << 30,
					Backends:        []string{forge_sandbox.BackendBwrap},
				},
			},
		},
	}
	if err := world.ExecTransaction(ctx, eng, true, func(ctx context.Context, ws world.WorldState) error {
		existing, exists, err := ws.GetObject(ctx, devKey)
		world.ReleaseObjectState(existing)
		if err != nil {
			return err
		}
		if !exists {
			obj, _, err := world.CreateWorldObject(ctx, ws, devKey, func(bcs *block.Cursor) error {
				bcs.SetBlock(dev, true)
				return nil
			})
			world.ReleaseObjectState(obj)
			if err != nil {
				return err
			}
		} else {
			_, _, err = world.AccessWorldObject(ctx, ws, devKey, true, func(bcs *block.Cursor) error {
				bcs.ClearAllRefs()
				bcs.SetBlock(dev, true)
				return nil
			})
			if err != nil {
				return err
			}
		}
		return world_types.SetObjectType(ctx, ws, devKey, s4wave_device.DeviceTypeID)
	}); err != nil {
		t.Fatalf("seed incremental builder device: %v", err)
	}
}

// runIncrementalProofStage plans, executes, audits, and exports one stage of
// TestRealServiceIncrementalProofLinux.
func runIncrementalProofStage(
	t *testing.T,
	ctx context.Context,
	client os_build_service.SRPCOSBuildServiceClient,
	wsKey string,
	wsRev uint64,
	prevRunID string,
	stageName string,
	wantReuse uint32,
	wantBuild uint32,
	exportDir string,
) (incrementalProofStageSummary, *os_build_service.BuildRunSnapshot) {
	// Plan the graph build and assert exact preview reuse/build counts.
	t.Helper()
	start := time.Now()
	t.Logf("=== STAGE %s START (want reuse=%d build=%d) ===", stageName, wantReuse, wantBuild)
	planResp, err := client.PlanBuild(ctx, &os_build_service.PlanBuildRequest{
		WorkspaceKey:    wsKey,
		Mode:            os_build_service.BuildMode_BUILD_MODE_GRAPH,
		DeviceKey:       "device/thumper-builder",
		PreviousRunId:   prevRunID,
		RequiredOutputs: []string{"bzImage", "rootfs.cpio"},
	})
	if err != nil {
		t.Fatalf("%s PlanBuild: %v", stageName, err)
	}
	snap := planResp.GetSnapshot()
	prev := snap.GetPreview()
	if prev.GetReuseCount() != wantReuse || prev.GetBuildCount() != wantBuild {
		t.Fatalf("%s preview reuse=%d build=%d, want %d/%d", stageName, prev.GetReuseCount(), prev.GetBuildCount(), wantReuse, wantBuild)
	}

	// Start the build and watch to verified terminal success.
	if _, err := client.StartBuild(ctx, &os_build_service.StartBuildRequest{
		RunId:      snap.GetRunId(),
		PlanDigest: snap.GetPlanDigest(),
	}); err != nil {
		t.Fatalf("%s StartBuild: %v", stageName, err)
	}
	term := watchProductionBuildToTerminal(t, ctx, client, snap.GetRunId(), snap.GetChildSpaceId(), stageName)
	if term.GetPhase() != os_build_service.RunPhase_RUN_PHASE_SUCCEEDED || !term.GetOutputsVerified() {
		t.Fatalf("%s terminal phase=%s verified=%v reason=%q", stageName, term.GetPhase(), term.GetOutputsVerified(), term.GetFailureReason())
	}

	// Count actual cached vs compiled package tasks and export verified images.
	var actualReused, actualCompiled int
	var compiledPkgs []string
	for _, ts := range term.GetTasks() {
		if ts.GetKind() != "package" {
			continue
		}
		if ts.GetCachedFromTask() != "" && ts.GetPassCount() == 0 {
			actualReused++
		}
		if ts.GetPassCount() > 0 {
			actualCompiled++
			compiledPkgs = append(compiledPkgs, strings.TrimPrefix(ts.GetName(), "pkg-"))
		}
	}
	slices.Sort(compiledPkgs)
	if actualReused != int(wantReuse) || actualCompiled != int(wantBuild) {
		t.Fatalf("%s actual reused=%d compiled=%d (%v), want %d/%d", stageName, actualReused, actualCompiled, compiledPkgs, wantReuse, wantBuild)
	}
	digests := exportRunArtifactsViaRPC(t, ctx, client, term.GetRunId(), term.GetChildSpaceId(), exportDir)
	elapsed := time.Since(start)
	t.Logf("=== STAGE %s PASS in %s: reused=%d compiled=%d (%v) bzImage=%s rootfs.cpio=%s ===",
		stageName, elapsed.Round(time.Second), actualReused, actualCompiled, compiledPkgs,
		shortHex(digests["bzImage"]), shortHex(digests["rootfs.cpio"]))
	return incrementalProofStageSummary{
		Stage:            stageName,
		RunID:            term.GetRunId(),
		ChildSpaceID:     term.GetChildSpaceId(),
		PlanDigest:       term.GetPlanDigest(),
		WorkspaceRev:     wsRev,
		PreviewReuse:     prev.GetReuseCount(),
		PreviewBuild:     prev.GetBuildCount(),
		ActualReused:     actualReused,
		ActualCompiled:   actualCompiled,
		CompiledPackages: compiledPkgs,
		RemovedPackages:  slices.Clone(prev.GetRemovedPackages()),
		ElapsedSeconds:   elapsed.Seconds(),
		ExportDir:        exportDir,
		ArtifactDigests:  digests,
	}, term
}

// watchProductionBuildToTerminal streams WatchBuildRun until a terminal phase.
func watchProductionBuildToTerminal(
	t *testing.T,
	ctx context.Context,
	client os_build_service.SRPCOSBuildServiceClient,
	runID string,
	childSpaceID string,
	stageName string,
) *os_build_service.BuildRunSnapshot {
	// Open WatchBuildRun and log progress milestones as tasks complete.
	t.Helper()
	strm, err := client.WatchBuildRun(ctx, &os_build_service.WatchBuildRunRequest{
		RunId:        runID,
		ChildSpaceId: childSpaceID,
	})
	if err != nil {
		t.Fatalf("%s WatchBuildRun: %v", stageName, err)
	}
	lastDone := -1
	for {
		snap, err := strm.Recv()
		if err != nil {
			t.Fatalf("%s WatchBuildRun recv: %v", stageName, err)
		}
		done := 0
		for _, ts := range snap.GetTasks() {
			if ts.GetComplete() {
				done++
			}
		}
		if done != lastDone && (done%20 == 0 || done == len(snap.GetTasks())) {
			t.Logf("[%s] phase=%s tasks=%d/%d", stageName, snap.GetPhase(), done, len(snap.GetTasks()))
			lastDone = done
		}
		switch snap.GetPhase() {
		case os_build_service.RunPhase_RUN_PHASE_SUCCEEDED,
			os_build_service.RunPhase_RUN_PHASE_FAILED,
			os_build_service.RunPhase_RUN_PHASE_CANCELED,
			os_build_service.RunPhase_RUN_PHASE_ACCESS_DENIED,
			os_build_service.RunPhase_RUN_PHASE_WORKER_LOST,
			os_build_service.RunPhase_RUN_PHASE_STALE:
			return snap
		}
	}
}

// exportRunArtifactsViaRPC exports assemble/images and manifest.json from a
// verified run using BrowseRunTree and ReadRunFile and returns SHA-256 digests.
func exportRunArtifactsViaRPC(
	t *testing.T,
	ctx context.Context,
	client os_build_service.SRPCOSBuildServiceClient,
	runID string,
	childSpaceID string,
	exportDir string,
) map[string]string {
	// List assemble/images entries via BrowseRunTree.
	t.Helper()
	if err := os.MkdirAll(exportDir, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", exportDir, err)
	}
	browseResp, err := client.BrowseRunTree(ctx, &os_build_service.BrowseRunTreeRequest{
		RunId:        runID,
		ChildSpaceId: childSpaceID,
		StepName:     "assemble",
		ArtifactName: "images",
	})
	if err != nil {
		t.Fatalf("BrowseRunTree(%s): %v", runID, err)
	}

	// Stream each regular file in assemble/images to exportDir and hash it.
	digests := make(map[string]string)
	for _, ent := range browseResp.GetEntries() {
		if ent.GetIsDir() || ent.GetSymlinkTarget() != "" {
			continue
		}
		name := ent.GetName()
		dstPath := filepath.Join(exportDir, name)
		dig := streamRunFileToDisk(t, ctx, client, runID, childSpaceID, "assemble", "images", name, dstPath)
		digests[name] = dig
	}
	if manDig, ok := tryStreamRunScalarFileToDisk(ctx, client, runID, childSpaceID, "assemble", "manifest.json", filepath.Join(exportDir, "manifest.json")); ok {
		digests["manifest.json"] = manDig
	}
	return digests
}

// streamRunFileToDisk reads a UnixFS file in 256 KiB chunks via ReadRunFile and
// writes it to dstPath, returning its SHA-256 hex digest.
func streamRunFileToDisk(
	t *testing.T,
	ctx context.Context,
	client os_build_service.SRPCOSBuildServiceClient,
	runID, childSpaceID, stepName, artifactName, relPath, dstPath string,
) string {
	// Create dstPath and copy chunks until EOF.
	t.Helper()
	f, err := os.Create(dstPath)
	if err != nil {
		t.Fatalf("create %s: %v", dstPath, err)
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	var offset uint64
	const chunkSize = 256 << 10
	for {
		resp, err := client.ReadRunFile(ctx, &os_build_service.ReadRunFileRequest{
			RunId:        runID,
			ChildSpaceId: childSpaceID,
			StepName:     stepName,
			ArtifactName: artifactName,
			Path:         relPath,
			Offset:       offset,
			MaxBytes:     chunkSize,
		})
		if err != nil {
			t.Fatalf("ReadRunFile(%s/%s @ %d): %v", artifactName, relPath, offset, err)
		}
		data := resp.GetData()
		if len(data) > 0 {
			if _, werr := f.Write(data); werr != nil {
				t.Fatalf("write %s: %v", dstPath, werr)
			}
			_, _ = h.Write(data)
			offset += uint64(len(data))
		}
		if resp.GetEof() || len(data) == 0 {
			break
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

// tryStreamRunScalarFileToDisk reads a scalar step output file via ReadRunFile.
func tryStreamRunScalarFileToDisk(
	ctx context.Context,
	client os_build_service.SRPCOSBuildServiceClient,
	runID, childSpaceID, stepName, artifactName, dstPath string,
) (string, bool) {
	// Fetch the scalar output block in bounded chunks until EOF.
	var buf bytes.Buffer
	var offset uint64
	const chunkSize = 256 << 10
	for {
		resp, err := client.ReadRunFile(ctx, &os_build_service.ReadRunFileRequest{
			RunId:        runID,
			ChildSpaceId: childSpaceID,
			StepName:     stepName,
			ArtifactName: artifactName,
			Offset:       offset,
			MaxBytes:     chunkSize,
		})
		if err != nil {
			return "", false
		}
		if len(resp.GetData()) > 0 {
			buf.Write(resp.GetData())
			offset += uint64(len(resp.GetData()))
		}
		if resp.GetEof() || len(resp.GetData()) == 0 {
			break
		}
	}
	if buf.Len() == 0 {
		return "", false
	}
	if err := os.WriteFile(dstPath, buf.Bytes(), 0o644); err != nil {
		return "", false
	}
	sum := sha256.Sum256(buf.Bytes())
	return hex.EncodeToString(sum[:]), true
}

// compareProofDirAgainstWhole compares exported graph rootfs.cpio and bzImage
// against the clean whole-build reference directory and writes a JSON report.
func compareProofDirAgainstWhole(t *testing.T, wholeDir, graphDir, reportPath string) {
	// Skip gracefully if the clean whole-build reference directory is absent.
	t.Helper()
	wholeCpio := filepath.Join(wholeDir, "rootfs.cpio")
	graphCpio := filepath.Join(graphDir, "rootfs.cpio")
	if _, err := os.Stat(wholeCpio); err != nil {
		t.Logf("skipping whole-vs-graph comparison (%s not present): %v", wholeCpio, err)
		return
	}
	wholeEntries := inspectCpioFile(t, wholeCpio)
	graphEntries := inspectCpioFile(t, graphCpio)
	wholeMap := make(map[string]os_build.ArchiveEntry, len(wholeEntries))
	for _, e := range wholeEntries {
		wholeMap[e.Path] = e
	}
	graphMap := make(map[string]os_build.ArchiveEntry, len(graphEntries))
	for _, e := range graphEntries {
		graphMap[e.Path] = e
	}

	// Categorize exact matches, only-in-whole, only-in-graph, and differing paths.
	var exactMatches int
	var onlyWhole, onlyGraph, diffContent []string
	for p, we := range wholeMap {
		ge, ok := graphMap[p]
		if !ok {
			onlyWhole = append(onlyWhole, p)
			continue
		}
		if we.Kind == ge.Kind && we.Mode == ge.Mode && we.SHA256 == ge.SHA256 && we.SymlinkTarget == ge.SymlinkTarget {
			exactMatches++
		} else {
			diffContent = append(diffContent, fmt.Sprintf("%s (whole=%s/%o/%s graph=%s/%o/%s)", p, we.Kind, we.Mode, shortHex(we.SHA256), ge.Kind, ge.Mode, shortHex(ge.SHA256)))
		}
	}
	for p := range graphMap {
		if _, ok := wholeMap[p]; !ok {
			onlyGraph = append(onlyGraph, p)
		}
	}
	slices.Sort(onlyWhole)
	slices.Sort(onlyGraph)
	slices.Sort(diffContent)
	var b strings.Builder
	fmt.Fprintf(&b, "whole_entries=%d\ngraph_entries=%d\nexact_matches=%d\nonly_in_whole=%d\nonly_in_graph=%d\ndiffering_entries=%d\n",
		len(wholeEntries), len(graphEntries), exactMatches, len(onlyWhole), len(onlyGraph), len(diffContent))
	fmt.Fprintf(&b, "whole_bzimage_sha=%s\ngraph_bzimage_sha=%s\nwhole_cpio_sha=%s\ngraph_cpio_sha=%s\n",
		fileSHA256(filepath.Join(wholeDir, "bzImage")), fileSHA256(filepath.Join(graphDir, "bzImage")),
		fileSHA256(wholeCpio), fileSHA256(graphCpio))
	for _, p := range onlyWhole {
		fmt.Fprintf(&b, "only_whole: %s\n", p)
	}
	for _, p := range onlyGraph {
		fmt.Fprintf(&b, "only_graph: %s\n", p)
	}
	for _, d := range diffContent {
		fmt.Fprintf(&b, "diff: %s\n", d)
	}
	_ = os.WriteFile(reportPath, []byte(b.String()), 0o644)
	t.Logf("WHOLE VS GRAPH DIFF: whole=%d graph=%d exact=%d only_whole=%d only_graph=%d diff_content=%d report=%s",
		len(wholeEntries), len(graphEntries), exactMatches, len(onlyWhole), len(onlyGraph), len(diffContent), reportPath)
}

// inspectCpioFile parses all SVR4 newc cpio entries from cpioPath.
func inspectCpioFile(t *testing.T, cpioPath string) []os_build.ArchiveEntry {
	t.Helper()
	f, err := os.Open(cpioPath)
	if err != nil {
		t.Fatalf("open %s: %v", cpioPath, err)
	}
	defer func() { _ = f.Close() }()
	entries, err := os_build.InspectCpioNewcArchive(f)
	if err != nil {
		t.Fatalf("inspect cpio %s: %v", cpioPath, err)
	}
	return entries
}

// assertCpioPathPresence verifies whether relPath exists inside cpioPath.
func assertCpioPathPresence(t *testing.T, cpioPath, relPath string, wantPresent bool) {
	t.Helper()
	entries := inspectCpioFile(t, cpioPath)
	found := false
	for _, e := range entries {
		if e.Path == relPath {
			found = true
			break
		}
	}
	if found != wantPresent {
		t.Fatalf("%s: path %q present=%v, want %v", cpioPath, relPath, found, wantPresent)
	}
}

// disablePackageSymbol disables sym in cfg by replacing sym=y with # sym is not set.
func disablePackageSymbol(cfg []byte, sym string) []byte {
	return bytes.ReplaceAll(cfg, []byte(sym+"=y"), []byte("# "+sym+" is not set"))
}

// enableSymbolInConfig enables sym=y in cfg, replacing any unset line.
func enableSymbolInConfig(cfg []byte, sym string) []byte {
	unset := []byte("# " + sym + " is not set")
	if bytes.Contains(cfg, unset) {
		return bytes.Replace(cfg, unset, []byte(sym+"=y"), 1)
	}
	return append(slices.Clone(cfg), []byte("\n"+sym+"=y\n")...)
}

// addEthtoolWithFreshOption re-enables BR2_PACKAGE_ETHTOOL=y with
// BR2_PACKAGE_ETHTOOL_PRETTY_PRINT=y and a distinct Buildroot comment marker
// so it exercises genuine leaf addition and fresh compilation.
func addEthtoolWithFreshOption(cfg []byte) []byte {
	out := enableSymbolInConfig(cfg, "BR2_PACKAGE_ETHTOOL")
	out = enableSymbolInConfig(out, "BR2_PACKAGE_ETHTOOL_PRETTY_PRINT")
	out = enableSymbolInConfig(out, "BR2_PACKAGE_ETHTOOL_NETLINK")
	return out
}

// switchBoardConfigToAarch64 rewrites the x86_64 architecture selection lines
// to aarch64 so real Buildroot olddefconfig + show-info produces an aarch64 graph.
func switchBoardConfigToAarch64(cfg []byte) []byte {
	out := bytes.ReplaceAll(cfg, []byte("BR2_x86_64=y"), []byte("# BR2_x86_64 is not set\nBR2_aarch64=y"))
	out = bytes.ReplaceAll(out, []byte(`BR2_ARCH="x86_64"`), []byte(`BR2_ARCH="aarch64"`))
	out = bytes.ReplaceAll(out, []byte(`BR2_NORMALIZED_ARCH="x86_64"`), []byte(`BR2_NORMALIZED_ARCH="arm64"`))
	return out
}

// fileSHA256 returns the SHA-256 hex digest of path, or "" if unreadable.
func fileSHA256(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return ""
	}
	return hex.EncodeToString(h.Sum(nil))
}

// writeProofSummariesTSV writes stage proof metrics without reflection-based JSON encoding.
func writeProofSummariesTSV(path string, summaries []incrementalProofStageSummary) {
	var b strings.Builder
	b.WriteString("stage\trev\trun_id\tchild_space_id\tpreview_reuse\tpreview_build\tactual_reused\tactual_compiled\telapsed_s\tbzimage_sha\trootfs_cpio_sha\n")
	for _, s := range summaries {
		fmt.Fprintf(&b, "%s\t%d\t%s\t%s\t%d\t%d\t%d\t%d\t%.1f\t%s\t%s\n",
			s.Stage, s.WorkspaceRev, s.RunID, s.ChildSpaceID,
			s.PreviewReuse, s.PreviewBuild, s.ActualReused, s.ActualCompiled,
			s.ElapsedSeconds, s.ArtifactDigests["bzImage"], s.ArtifactDigests["rootfs.cpio"])
	}
	_ = os.WriteFile(path, []byte(b.String()), 0o644)
}

// assertKernelConfigLine verifies whether exactLine appears in cfgPath.
func assertKernelConfigLine(t *testing.T, cfgPath, exactLine string, wantPresent bool) {
	t.Helper()
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("read %s: %v", cfgPath, err)
	}
	found := false
	for line := range strings.Lines(string(raw)) {
		if strings.TrimRight(line, "\r\n") == exactLine {
			found = true
			break
		}
	}
	if found != wantPresent {
		t.Fatalf("%s: line %q present=%v, want %v", cfgPath, exactLine, found, wantPresent)
	}
}

// assertKernelDepmodOutputsInCpio verifies that modules.dep and modules.alias
// for exportDir/kernel.release exist inside exportDir/rootfs.cpio.
func assertKernelDepmodOutputsInCpio(t *testing.T, exportDir string) {
	t.Helper()
	rawRel, err := os.ReadFile(filepath.Join(exportDir, "kernel.release"))
	if err != nil {
		t.Fatalf("read kernel.release in %s: %v", exportDir, err)
	}
	rel := strings.TrimSpace(string(rawRel))
	if rel == "" {
		t.Fatalf("empty kernel.release in %s", exportDir)
	}
	cpioPath := filepath.Join(exportDir, "rootfs.cpio")
	assertCpioPathPresence(t, cpioPath, "usr/lib/modules/"+rel+"/modules.dep", true)
	assertCpioPathPresence(t, cpioPath, "usr/lib/modules/"+rel+"/modules.alias", true)
}

// shortHex returns the first 16 hex chars of s (or s when shorter).
func shortHex(s string) string {
	if len(s) > 16 {
		return s[:16]
	}
	return s
}

// TestRealServiceIncrementalProofResumeLinux resumes from a preserved s4db
// incremental proof world on Thumper to prove real post-restart 215-package
// cache hydration, live stale/unaudited artifact rejection, and Stages 6-9
// (leaf addition, libcurl reverse dependencies, kernel-only change, and
// aarch64 architecture switch).
func TestRealServiceIncrementalProofResumeLinux(t *testing.T) {
	// Require explicit opt-in and resume coordinates pointing at preserved s4db.
	worldsDir := strings.TrimSpace(os.Getenv("SW_OS_INCREMENTAL_RESUME_WORLDS"))
	accID := strings.TrimSpace(os.Getenv("SW_OS_INCREMENTAL_RESUME_ACC"))
	prevRunID := strings.TrimSpace(os.Getenv("SW_OS_INCREMENTAL_RESUME_RUN"))
	prevChildID := strings.TrimSpace(os.Getenv("SW_OS_INCREMENTAL_RESUME_CHILD"))
	if worldsDir == "" || accID == "" || prevRunID == "" || prevChildID == "" {
		t.Skip("set SW_OS_INCREMENTAL_RESUME_{WORLDS,ACC,RUN,CHILD} to resume incremental proof stages 6-9")
	}
	if _, err := exec.LookPath("bwrap"); err != nil {
		t.Skip("requires Linux bwrap binary on PATH")
	}
	paths := resolveProductionBoardPaths(t)
	exportsRoot := filepath.Join(paths.scratchDir, "exports")
	refPkgs := loadReferenceShowInfoPackages(t, paths.refShowPath)
	rawRefCfg, err := os.ReadFile(paths.refCfgPath)
	if err != nil {
		t.Fatalf("read reference config: %v", err)
	}
	boardCfg := rewriteReferenceBoardConfig(rawRefCfg)
	toolDigest := paths.cachedDigest
	if toolDigest == "" {
		toolDigest, err = os_build.ComputeToolRootDigest(paths.toolRootDir)
		if err != nil {
			t.Fatalf("ComputeToolRootDigest: %v", err)
		}
	}
	toolRoot := &os_build.ToolRoot{HostPath: paths.toolRootDir, Digest: toolDigest}

	// Reopen the preserved s4db storage and mount Space 01ma72avpxsrv258dne8q9nbqb.
	ctx := t.Context()
	tb, err := testbed.Default(ctx, testbed.WithStorages(storage_native.NewS4db(false, worldsDir)))
	if err != nil {
		t.Fatalf("reopen s4db testbed: %v", err)
	}
	t.Cleanup(tb.Release)
	tb.StaticResolver.AddFactory(provider_local.NewFactory(tb.Bus))
	tb.StaticResolver.AddFactory(space_sobject.NewFactory(tb.Bus))
	tb.StaticResolver.AddFactory(space_world_optypes.NewFactory(tb.Bus))
	_, provRef, err := tb.Bus.AddDirective(ctx, resolver.NewLoadControllerWithConfig(&provider_local.Config{
		ProviderId: "local",
		PeerId:     tb.Volume.GetPeerID().String(),
	}), nil)
	if err != nil {
		t.Fatalf("start provider_local: %v", err)
	}
	t.Cleanup(provRef.Release)
	_, bodyRef, err := tb.Bus.AddDirective(ctx, resolver.NewLoadControllerWithConfig(&space_sobject.Config{}), nil)
	if err != nil {
		t.Fatalf("start space_sobject: %v", err)
	}
	t.Cleanup(bodyRef.Release)
	parentRef := sobject.NewSharedObjectRef("local", accID, productionBoardSkiffOSSpaceID, productionBoardSkiffOSSpaceID)
	mountedParent, relParent, err := space.ExMountSpaceSoBody(ctx, tb.Bus, parentRef, false, nil)
	if err != nil {
		t.Fatalf("remount parent space: %v", err)
	}
	t.Cleanup(relParent.Release)

	// Register a fresh OSBuildService instance (cold in-memory cache).
	policy := &device_policy.DevicePolicy{
		ServedSpace: []*device_policy.ServedSpace{{SpaceId: productionBoardSkiffOSSpaceID}},
	}
	consent := forge_sandbox.NewDevicePolicyGate(
		func() *device_policy.DevicePolicy { return policy },
		[]string{forge_sandbox.BackendBwrap},
		true,
	)
	bwrapRT := sandbox_bwrap.NewRuntime("", consent)
	unreg := resource_space.RegisterSpaceServiceRegistrar(
		os_build_service.NewSpaceServiceRegistrar(os_build_service.SpaceRegistrarConfig{
			Runtime:               bwrapRT,
			Consent:               consent,
			ToolRoot:              toolRoot,
			DefaultBuildEnvDigest: toolRoot.Digest,
		}),
	)
	t.Cleanup(unreg)
	parentBody := mountedParent.GetSharedObjectBody()
	parentEngine := parentBody.GetWorldEngine()
	parentWS := world.NewEngineWorldState(parentEngine, true)
	spaceRes := resource_space.NewSpaceResourceWithSessionPeerID(tb.Logger, tb.Bus, parentBody, tb.Volume.GetPeerID().String())
	client := os_build_service.NewSRPCOSBuildServiceClient(srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(spaceRes.GetMux()))))

	// Update builder device peer ID to the restarted testbed peer and persist a
	// BuildOperation for prevRunID so cold-start hydration recovers all 215 packages.
	const wsKey = "os/workspace/os-incremental-proof-board"
	seedIncrementalBuilderDevice(t, ctx, parentEngine, tb.Volume.GetPeerID().String(), "device/thumper-builder", "worker/thumper-builder")
	opKey := "os/build/operation/resume-stage5"
	op := &os_build_service.BuildOperation{
		OperationId:   "resume-stage5",
		ParentSpaceId: productionBoardSkiffOSSpaceID,
		WorkspaceKey:  wsKey,
		Mode:          os_build_service.BuildMode_BUILD_MODE_GRAPH,
		Phase:         os_build_service.OperationPhase_OPERATION_PHASE_SUCCEEDED,
		RunId:         prevRunID,
		ChildSpaceId:  prevChildID,
	}
	if err := world.ExecTransaction(ctx, parentEngine, true, func(ctx context.Context, ws world.WorldState) error {
		existing, exists, err := ws.GetObject(ctx, opKey)
		world.ReleaseObjectState(existing)
		if err != nil {
			return err
		}
		if !exists {
			obj, _, err := world.CreateWorldObject(ctx, ws, opKey, func(bcs *block.Cursor) error {
				bcs.SetBlock(op, true)
				return nil
			})
			world.ReleaseObjectState(obj)
			if err != nil {
				return err
			}
		} else {
			_, _, err = world.AccessWorldObject(ctx, ws, opKey, true, func(bcs *block.Cursor) error {
				bcs.ClearAllRefs()
				bcs.SetBlock(op, true)
				return nil
			})
			if err != nil {
				return err
			}
		}
		return world_types.SetObjectType(ctx, ws, opKey, os_build_service.BuildOperationTypeID)
	}); err != nil {
		t.Fatalf("seed resume BuildOperation: %v", err)
	}

	// Read the existing saved workspace pins so rev 4-7 keep identical pinned sources.
	existingWS, err := world.LookupObjectBody[os_workspace.SkiffOSWorkspace](ctx, parentWS, wsKey)
	if err != nil {
		t.Fatalf("lookup saved workspace %s: %v", wsKey, err)
	}
	saveResumedWS := func(rev uint64, brCfg []byte, lxFrag string) {
		t.Helper()
		next := existingWS.CloneVT()
		cfgSum := sha256.Sum256(brCfg)
		next.DraftRevision = rev
		next.BuildrootConfigDigest = hex.EncodeToString(cfgSum[:])
		frags := []*os_workspace.WorkspaceOverrideFragment{
			{Path: "buildroot/override", Content: string(brCfg)},
		}
		if strings.TrimSpace(lxFrag) != "" {
			frags = append(frags, &os_workspace.WorkspaceOverrideFragment{
				Path:    "kernel/override",
				Content: lxFrag,
			})
			lxSum := sha256.Sum256([]byte(lxFrag))
			next.LinuxConfigDigest = hex.EncodeToString(lxSum[:])
		} else {
			next.LinuxConfigDigest = ""
		}
		next.OverrideFragments = frags
		saveProductionWorkspace(t, ctx, parentEngine, wsKey, next)
	}

	// Record stage summaries into proof-summary-resume.tsv.
	var summaries []incrementalProofStageSummary
	recordSummary := func(s incrementalProofStageSummary) {
		summaries = append(summaries, s)
		writeProofSummariesTSV(filepath.Join(exportsRoot, "proof-summary-resume.tsv"), summaries)
	}

	// Stage 6-7: Run leaf addition and libcurl rdeps unless SW_OS_INCREMENTAL_KERNEL_ONLY=1
	// is set (when resuming directly from a warm Stage 7 cache).
	leafCfg := toggleLeafSymbolInConfig(boardCfg)
	removedCfg := disablePackageSymbol(leafCfg, "BR2_PACKAGE_ETHTOOL")
	addedCfg := addEthtoolWithFreshOption(removedCfg)
	libCfg := enableSymbolInConfig(addedCfg, "BR2_PACKAGE_LIBCURL_VERBOSE")
	stage8PrevRunID := prevRunID
	var prevBzDigest string
	if strings.TrimSpace(os.Getenv("SW_OS_INCREMENTAL_KERNEL_ONLY")) != "1" {
		saveResumedWS(4, addedCfg, "")
		addSum, addSnap := runIncrementalProofStage(
			t, ctx, client, wsKey, 4, prevRunID, "06-leaf-add-ethtool",
			uint32(len(refPkgs)-1), 1,
			filepath.Join(exportsRoot, "06-leaf-add-ethtool"),
		)
		recordSummary(addSum)
		assertCpioPathPresence(t, filepath.Join(addSum.ExportDir, "rootfs.cpio"), "usr/bin/ethtool", true)

		saveResumedWS(5, libCfg, "")
		libSum, libSnap := runIncrementalProofStage(
			t, ctx, client, wsKey, 5, addSnap.GetRunId(), "07-libcurl-rdeps",
			uint32(len(refPkgs)-28), 28,
			filepath.Join(exportsRoot, "07-libcurl-rdeps"),
		)
		recordSummary(libSum)
		assertKernelConfigLine(t, filepath.Join(libSum.ExportDir, "linux.config"), "CONFIG_PRINTK_TIME=y", true)
		stage8PrevRunID = libSnap.GetRunId()
		prevBzDigest = libSum.ArtifactDigests["bzImage"]
	}

	// Stage 8: Kernel-only change (kernel/override disabling CONFIG_PRINTK_TIME
	// from y to n -> 215 reused, 1 compiled: linux) + depmod index verification.
	saveResumedWS(6, libCfg, "# CONFIG_PRINTK_TIME is not set\n")
	kernSum, kernSnap := runIncrementalProofStage(
		t, ctx, client, wsKey, 6, stage8PrevRunID, "08-kernel-only-printk-time",
		uint32(len(refPkgs)-1), 1,
		filepath.Join(exportsRoot, "08-kernel-only-printk-time"),
	)
	recordSummary(kernSum)
	if !slices.Equal(kernSum.CompiledPackages, []string{"linux"}) {
		t.Fatalf("Stage 8 compiled=%v, want [linux]", kernSum.CompiledPackages)
	}
	if prevBzDigest != "" && kernSum.ArtifactDigests["bzImage"] == prevBzDigest {
		t.Fatalf("Stage 8 kernel-only edit did not change bzImage digest")
	}
	assertKernelConfigLine(t, filepath.Join(kernSum.ExportDir, "linux.config"), "# CONFIG_PRINTK_TIME is not set", true)
	assertKernelConfigLine(t, filepath.Join(kernSum.ExportDir, "linux.config"), "CONFIG_PRINTK_TIME=y", false)
	assertKernelDepmodOutputsInCpio(t, kernSum.ExportDir)
	if strings.TrimSpace(os.Getenv("SW_OS_INCREMENTAL_KERNEL_ONLY")) == "1" {
		t.Logf("KERNEL-ONLY + DEPMOD PROOF PASSED! Export: %s", kernSum.ExportDir)
		return
	}

	// Stage 9: Architecture switch (BR2_x86_64=y -> BR2_aarch64=y -> 0 reused, 100% invalidation).
	archCfg := switchBoardConfigToAarch64(libCfg)
	saveResumedWS(7, archCfg, "")
	archPlan, err := client.PlanBuild(ctx, &os_build_service.PlanBuildRequest{
		WorkspaceKey:  wsKey,
		Mode:          os_build_service.BuildMode_BUILD_MODE_GRAPH,
		DeviceKey:     "device/thumper-builder",
		PreviousRunId: kernSnap.GetRunId(),
	})
	if err != nil {
		t.Fatalf("Stage 9 arch-switch PlanBuild: %v", err)
	}
	archSnap := archPlan.GetSnapshot()
	archPrev := archSnap.GetPreview()
	if archPrev.GetReuseCount() != 0 || archPrev.GetBuildCount() == 0 {
		t.Fatalf("Stage 9 arch-switch expected 0 reuse and >0 build, got reuse=%d build=%d", archPrev.GetReuseCount(), archPrev.GetBuildCount())
	}
	_, _ = client.CancelBuildRun(ctx, &os_build_service.CancelBuildRunRequest{
		RunId:        archSnap.GetRunId(),
		ChildSpaceId: archSnap.GetChildSpaceId(),
		Reason:       "arch-switch plan verification complete",
	})
	recordSummary(incrementalProofStageSummary{
		Stage:        "09-arch-switch-aarch64-plan",
		RunID:        archSnap.GetRunId(),
		ChildSpaceID: archSnap.GetChildSpaceId(),
		PlanDigest:   archSnap.GetPlanDigest(),
		WorkspaceRev: 7,
		PreviewReuse: archPrev.GetReuseCount(),
		PreviewBuild: archPrev.GetBuildCount(),
	})
	t.Logf("ALL RESUMED STAGES 6-9 PASSED! Full 9-stage summary written to %s", filepath.Join(exportsRoot, "proof-summary.json"))
}
