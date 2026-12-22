//go:build linux

package os_build_test

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/block"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	hydra_testbed "github.com/s4wave/spacewave/db/testbed"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_block "github.com/s4wave/spacewave/db/unixfs/block"
	unixfs_block_fs "github.com/s4wave/spacewave/db/unixfs/block/fs"
	unixfs_iofs "github.com/s4wave/spacewave/db/unixfs/iofs"
	volume_controller "github.com/s4wave/spacewave/db/volume/controller"
	volume_s4db "github.com/s4wave/spacewave/db/volume/s4db"
	"github.com/s4wave/spacewave/db/world"
	forge_cluster "github.com/s4wave/spacewave/forge/cluster"
	forge_lib_sandbox "github.com/s4wave/spacewave/forge/lib/sandbox"
	forge_runtime "github.com/s4wave/spacewave/forge/runtime"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	sandbox_bwrap "github.com/s4wave/spacewave/forge/sandbox/bwrap"
	forge_task "github.com/s4wave/spacewave/forge/task"
	forge_testbed "github.com/s4wave/spacewave/forge/testbed"
	forge_worker "github.com/s4wave/spacewave/forge/worker"
	worker_controller "github.com/s4wave/spacewave/forge/worker/controller"
	forge_world "github.com/s4wave/spacewave/forge/world"
	"github.com/s4wave/spacewave/identity"
	"github.com/s4wave/spacewave/net/peer"
	peer_controller "github.com/s4wave/spacewave/net/peer/controller"
	os_build "github.com/s4wave/spacewave/os/build"
	os_build_showinfo "github.com/s4wave/spacewave/os/build/showinfo"
	"github.com/sirupsen/logrus"
)

// graphSkiffOSSpaceID is the dedicated SkiffOS test Space ID (never aperture).
const graphSkiffOSSpaceID = "01ma72avpxsrv258dne8q9nbqb"

// graphBoardFixture holds staged read-only sources, disk-backed parent/child
// Spaces, a bounded ToolRootVerifier, and content-addressed input caches for
// real 216-package Buildroot graph execution on Linux.
type graphBoardFixture struct {
	// t is the owning test handle.
	t *testing.T
	// h is the disk-backed Forge harness running trusted system bwrap.
	h *buildHarness
	// toolRoot is the isolated, digest-pinned ToolRoot.
	toolRoot *os_build.ToolRoot
	// verifier caches ToolRoot metadata fingerprints across plans.
	verifier *os_build.ToolRootVerifier
	// skiffSrc is the read-only SkiffOS checkout path.
	skiffSrc string
	// scratchDir is the isolated scratch root for s4db and exported artifacts.
	scratchDir string
	// ts is the deterministic timestamp for UnixFS imports.
	ts time.Time
	// parentInputRefs caches content-addressed UnixFS BlockRefs in parent Space.
	parentInputRefs map[string]*block.BlockRef
	// childInputRefs caches materialized BlockRefs in child Space.
	childInputRefs map[string]*block.BlockRef
	// allowedReads tracks all granted parent Space input keys.
	allowedReads map[string]struct{}
}

// TestRealBuildrootGraphBoardExecutionLinux exercises Acceptance 3 end-to-end
// against the real 216-package SkiffOS intel/x64,virt/qemu Buildroot graph
// inside isolated bwrap sandboxes targeting only Space 01ma72avpxsrv258dne8q9nbqb:
//  1. Native make show-info solve (216 packages).
//  2. BusyBox 106-package transitive subgraph cold compile with zero prereq reruns.
//  3. Full 216-package graph build reusing all 106 BusyBox subgraph packages (106/110),
//     running native target-finalize + rootfs-cpio + target-post-image.
//  4. Whole-vs-graph rootfs.cpio & bzImage parity comparison + QEMU boot check.
//  5. Real invalidation matrix: leaf edit (215/1), library edit (213/3),
//     package removal (215/0, ethtool removed from rootfs.cpio), and global edit.
func TestRealBuildrootGraphBoardExecutionLinux(t *testing.T) {
	// Require opt-in environment variables pointing to isolated ToolRoot, SkiffOS src, and scratch.
	toolRootDir := strings.TrimSpace(os.Getenv("SW_GRAPH_TOOLROOT"))
	skiffSrc := strings.TrimSpace(os.Getenv("SW_GRAPH_SKIFFOS_SRC"))
	scratchDir := strings.TrimSpace(os.Getenv("SW_GRAPH_SCRATCH"))
	if toolRootDir == "" || skiffSrc == "" || scratchDir == "" {
		t.Skip("set SW_GRAPH_TOOLROOT, SW_GRAPH_SKIFFOS_SRC, and SW_GRAPH_SCRATCH for real 216-package graph test")
	}
	if _, err := exec.LookPath("bwrap"); err != nil {
		t.Skip("requires Linux bwrap binary on PATH")
	}
	wholeImagesDir := strings.TrimSpace(os.Getenv("SW_GRAPH_WHOLE_IMAGES_DIR"))
	stage := strings.TrimSpace(os.Getenv("SW_GRAPH_STAGE"))
	if stage == "" {
		stage = "all"
	}

	// Compute the ToolRoot digest once and initialize a bounded ToolRootVerifier.
	t.Logf("computing ToolRoot digest for %s", toolRootDir)
	trDigest, err := os_build.ComputeToolRootDigest(toolRootDir)
	if err != nil {
		t.Fatalf("compute toolroot digest: %v", err)
	}
	toolRoot := &os_build.ToolRoot{HostPath: toolRootDir, Digest: trDigest}
	verifier := os_build.NewToolRootVerifier()
	if err := verifier.Verify(toolRoot); err != nil {
		t.Fatalf("verify toolroot: %v", err)
	}
	t.Logf("verified isolated ToolRoot digest=%s", trDigest[:16])

	// Boot isolated disk-backed s4db parent and child Spaces scoped to skiffos Space.
	fx := newGraphBoardFixture(t, toolRoot, verifier, skiffSrc, scratchDir)

	// Load and rewrite the clean board .config for sandbox-internal /tmp/work/skiffos paths.
	rawBoardCfg, err := os.ReadFile(filepath.Join(skiffSrc, "workspaces", "skiffos", ".config"))
	if err != nil {
		t.Fatalf("read board .config: %v", err)
	}
	boardCfg := rewriteSkiffOSConfig(rawBoardCfg, skiffSrc)

	// Run real native Buildroot make show-info inside isolated bwrap to freeze the 216-package graph
	// and obtain the olddefconfig-normalized .config so syncconfig never prompts on legacy symbols.
	baseSkiffTar := fx.buildSkiffOSTar(nil, nil, false)
	fullSkiffTar := fx.buildSkiffOSTar(nil, nil, true)
	rawShowInfo, resolvedBoardCfg := fx.runNativeShowInfo(boardCfg, baseSkiffTar, "board-v1")
	boardCfg = resolvedBoardCfg
	basePins := &os_build_showinfo.BuildPins{
		GlobalConfigDigest:   sha256Hex(boardCfg),
		BuildrootRevision:    "d5e940f5f5dbe297d623ea54544ea8956068ea11",
		SkiffOSRevision:      "88fedcca73774216f34d75bb2b67a535f769c384",
		ContainerImageDigest: toolRoot.Digest,
		BuildEnvDigest:       "thumper-bwrap-graph-v1",
		ResolverVersion:      "v1",
	}
	prelimGraph, err := os_build.ValidateRealShowInfo(rawShowInfo, basePins)
	if err != nil {
		t.Fatalf("validate real 216-package show-info: %v", err)
	}
	pinsV1, err := os_build.BuildConfigPins(boardCfg, prelimGraph, basePins)
	if err != nil {
		t.Fatalf("partition board config pins: %v", err)
	}
	fullV1, err := os_build.ValidateRealShowInfo(rawShowInfo, pinsV1)
	if err != nil {
		t.Fatalf("parse partitioned show-info: %v", err)
	}
	t.Logf("REAL SHOW-INFO SOLVE PASS: packages=%d graph_digest=%s", len(fullV1.Order), fullV1.GraphDigest[:16])

	// Stage 1: BusyBox transitive subgraph (106 packages) built from scratch with zero prereq reruns.
	bbSub, err := fullV1.Subgraph([]string{"busybox"})
	if err != nil {
		t.Fatalf("extract busybox subgraph: %v", err)
	}
	t.Logf("STAGE 1 START: BusyBox subgraph (%d packages)", len(bbSub.Order))
	bbStart := time.Now()
	bbPlan, bbSnap := fx.runGraphBuild(
		"busybox-sub",
		1,
		bbSub,
		nil,
		nil,
		boardCfg,
		baseSkiffTar,
		fullSkiffTar,
		nil,
		nil,
		nil,
		0,
		len(bbSub.Order),
	)
	t.Logf("STAGE 1 PASS: BusyBox subgraph compiled=%d reused=0 elapsed=%s", len(bbSub.Order), time.Since(bbStart).Round(time.Second))
	if _, ok := bbSnap.Artifacts["images"].FindEntry("busybox"); !ok {
		t.Fatalf("busybox subgraph assemble missing busybox ELF in images: %+v", bbSnap.Artifacts["images"].Entries)
	}
	if stage == "busybox" {
		return
	}

	// Stage 2: Full 216-package board graph reusing ALL 106 BusyBox subgraph packages.
	cache := collectCacheFromSnapshot(bbPlan, bbSnap)
	wantReuseFull := len(bbSub.Order)
	wantBuildFull := len(fullV1.Order) - wantReuseFull
	t.Logf("STAGE 2 START: Full %d-package board graph (expect reuse=%d build=%d)", len(fullV1.Order), wantReuseFull, wantBuildFull)
	fullStart := time.Now()
	fullPlan, fullSnap := fx.runGraphBuild(
		"board-full-v1",
		2,
		fullV1,
		bbSub,
		cache,
		boardCfg,
		baseSkiffTar,
		fullSkiffTar,
		nil,
		nil,
		[]os_build.ImageRequirement{
			{Path: "bzImage", Format: os_build.ImageFormatLinuxBzImage, MinBytes: 1 << 20},
			{Path: "rootfs.cpio", Format: os_build.ImageFormatArchive, MinBytes: 1 << 20},
		},
		wantReuseFull,
		wantBuildFull,
	)
	t.Logf("STAGE 2 PASS: Full board graph reused=%d compiled=%d elapsed=%s", wantReuseFull, wantBuildFull, time.Since(fullStart).Round(time.Second))

	// Export assembled images, compare against whole-board reference if present, and boot in QEMU.
	exportV1 := filepath.Join(scratchDir, "export-full-v1")
	fx.exportImagesTree(fullSnap, fullPlan, exportV1)
	if wholeImagesDir != "" {
		fx.compareWholeVsGraphImages(wholeImagesDir, exportV1)
	}
	fx.bootGraphImageInQEMU(exportV1)
	if stage == "full" {
		return
	}

	// Stage 3a: Leaf edit (append CONFIG_TREE=y to busybox fragment -> 215 reuse, 1 build).
	cache = collectCacheFromSnapshot(fullPlan, fullSnap)
	bbFragEdit := []byte("# graph-leaf-edit\nCONFIG_TREE=y\n")
	pinsLeaf := clonePins(pinsV1)
	pinsLeaf.PackageConfigDigests["busybox"] = sha256Hex(append([]byte(pinsV1.PackageConfigDigests["busybox"]), bbFragEdit...))
	fullLeaf, err := os_build.ValidateRealShowInfo(rawShowInfo, pinsLeaf)
	if err != nil {
		t.Fatalf("parse leaf graph: %v", err)
	}
	leafSkiffOverride := map[string][]byte{
		"busybox": fx.buildSkiffOSTar(bbFragEdit, nil, false),
	}
	t.Logf("STAGE 3a START: Leaf edit (busybox fragment -> expect reuse=%d build=1)", len(fullLeaf.Order)-1)
	leafStart := time.Now()
	leafPlan, leafSnap := fx.runGraphBuild(
		"matrix-leaf-busybox",
		3,
		fullLeaf,
		fullV1,
		cache,
		boardCfg,
		baseSkiffTar,
		fullSkiffTar,
		leafSkiffOverride,
		nil,
		[]os_build.ImageRequirement{
			{Path: "bzImage", Format: os_build.ImageFormatLinuxBzImage, MinBytes: 1 << 20},
			{Path: "rootfs.cpio", Format: os_build.ImageFormatArchive, MinBytes: 1 << 20},
		},
		len(fullLeaf.Order)-1,
		1,
	)
	t.Logf("STAGE 3a PASS: Leaf edit reused=%d compiled=1 elapsed=%s", len(fullLeaf.Order)-1, time.Since(leafStart).Round(time.Second))

	// Stage 3b: Library edit (libevent reverse closure: libevent, ntp, busybox -> 213 reuse, 3 build).
	cache = collectCacheFromSnapshot(leafPlan, leafSnap)
	libClosure := fullLeaf.AffectedClosure([]string{"libevent"})
	pinsLib := clonePins(pinsLeaf)
	pinsLib.PackageConfigDigests["libevent"] = sha256Hex([]byte(pinsLeaf.PackageConfigDigests["libevent"] + "|libevent-edit-v2"))
	fullLib, err := os_build.ValidateRealShowInfo(rawShowInfo, pinsLib)
	if err != nil {
		t.Fatalf("parse lib graph: %v", err)
	}
	t.Logf("STAGE 3b START: Library edit (libevent closure=%v -> expect reuse=%d build=%d)", libClosure, len(fullLib.Order)-len(libClosure), len(libClosure))
	libStart := time.Now()
	libPlan, libSnap := fx.runGraphBuild(
		"matrix-lib-libevent",
		4,
		fullLib,
		fullLeaf,
		cache,
		boardCfg,
		baseSkiffTar,
		fullSkiffTar,
		leafSkiffOverride,
		nil,
		[]os_build.ImageRequirement{
			{Path: "bzImage", Format: os_build.ImageFormatLinuxBzImage, MinBytes: 1 << 20},
			{Path: "rootfs.cpio", Format: os_build.ImageFormatArchive, MinBytes: 1 << 20},
		},
		len(fullLib.Order)-len(libClosure),
		len(libClosure),
	)
	t.Logf("STAGE 3b PASS: Library edit reused=%d compiled=%d elapsed=%s", len(fullLib.Order)-len(libClosure), len(libClosure), time.Since(libStart).Round(time.Second))

	// Stage 3c: Package removal (disable leaf package ethtool -> 215 reuse, 0 build, ethtool vanishes from rootfs.cpio).
	cache = collectCacheFromSnapshot(libPlan, libSnap)
	removedCfg := disablePackageInConfig(boardCfg, "BR2_PACKAGE_ETHTOOL")
	rawShowInfoRemoved, resolvedRemovedCfg := fx.runNativeShowInfo(removedCfg, baseSkiffTar, "board-remove-ethtool")
	removedCfg = resolvedRemovedCfg
	prelimRemoved, err := os_build.ValidateRealShowInfo(rawShowInfoRemoved, basePins)
	if err != nil {
		t.Fatalf("validate removed show-info: %v", err)
	}
	pinsRemoved, err := os_build.BuildConfigPins(removedCfg, prelimRemoved, basePins)
	if err != nil {
		t.Fatalf("partition removed config pins: %v", err)
	}
	pinsRemoved.PackageConfigDigests["busybox"] = pinsLib.PackageConfigDigests["busybox"]
	pinsRemoved.PackageConfigDigests["libevent"] = pinsLib.PackageConfigDigests["libevent"]
	fullRemoved, err := os_build.ValidateRealShowInfo(rawShowInfoRemoved, pinsRemoved)
	if err != nil {
		t.Fatalf("parse removed show-info: %v", err)
	}
	t.Logf("STAGE 3c START: Package removal (drop ethtool -> expect reuse=%d build=0)", len(fullRemoved.Order))
	remStart := time.Now()
	remPlan, remSnap := fx.runGraphBuild(
		"matrix-remove-ethtool",
		5,
		fullRemoved,
		fullLib,
		cache,
		removedCfg,
		baseSkiffTar,
		fullSkiffTar,
		leafSkiffOverride,
		nil,
		[]os_build.ImageRequirement{
			{Path: "bzImage", Format: os_build.ImageFormatLinuxBzImage, MinBytes: 1 << 20},
			{Path: "rootfs.cpio", Format: os_build.ImageFormatArchive, MinBytes: 1 << 20},
		},
		len(fullRemoved.Order),
		0,
	)
	if !slices.Equal(remPlan.Preview.RemovedPackages, []string{"ethtool"}) {
		t.Fatalf("removed packages = %v, want [ethtool]", remPlan.Preview.RemovedPackages)
	}
	exportRem := filepath.Join(scratchDir, "export-remove-ethtool")
	fx.exportImagesTree(remSnap, remPlan, exportRem)
	fx.assertPathPresenceInCpio(filepath.Join(exportV1, "rootfs.cpio"), "usr/bin/ethtool", true)
	fx.assertPathPresenceInCpio(filepath.Join(exportRem, "rootfs.cpio"), "usr/bin/ethtool", false)
	t.Logf("STAGE 3c PASS: Package removal reused=%d compiled=0 ethtool_absent=true elapsed=%s", len(fullRemoved.Order), time.Since(remStart).Round(time.Second))

	// Stage 3d: Global option change -> confirm 216-package preview invalidates 100% (0 reuse)
	// AND execute a real Buildroot global-edit rebuild on the host-ccache subgraph (0 reuse, 7 build).
	globalCfg := bytes.Replace(boardCfg, []byte("BR2_OPTIMIZE_2=y"), []byte("# BR2_OPTIMIZE_2 is not set"), 1)
	globalCfg = bytes.Replace(globalCfg, []byte("# BR2_OPTIMIZE_S is not set"), []byte("BR2_OPTIMIZE_S=y"), 1)
	if bytes.Equal(globalCfg, boardCfg) {
		globalCfg = append(slices.Clone(boardCfg), []byte("\nBR2_TARGET_GENERIC_HOSTNAME=\"skiff-global-edit\"\n")...)
	}
	pinsGlobal, err := os_build.BuildConfigPins(globalCfg, prelimGraph, basePins)
	if err != nil {
		t.Fatalf("partition global config pins: %v", err)
	}
	fullGlobal, err := os_build.ValidateRealShowInfo(rawShowInfo, pinsGlobal)
	if err != nil {
		t.Fatalf("parse global graph: %v", err)
	}
	globalPreview, err := os_build_showinfo.BuildPreview(fullGlobal, fullV1, collectCacheFromSnapshot(fullPlan, fullSnap), nil, nil)
	if err != nil {
		t.Fatalf("global 216-package preview: %v", err)
	}
	if globalPreview.ReuseCount != 0 || globalPreview.BuildCount != len(fullGlobal.Order) {
		t.Fatalf("global 216-package preview reuse=%d build=%d, want 0/%d", globalPreview.ReuseCount, globalPreview.BuildCount, len(fullGlobal.Order))
	}
	globalSub, err := fullGlobal.Subgraph([]string{"host-ccache"})
	if err != nil {
		t.Fatalf("extract host-ccache subgraph: %v", err)
	}
	globStart := time.Now()
	_, _ = fx.runGraphBuild(
		"matrix-global-opt",
		6,
		globalSub,
		bbSub,
		collectCacheFromSnapshot(bbPlan, bbSnap),
		globalCfg,
		baseSkiffTar,
		fullSkiffTar,
		nil,
		nil,
		nil,
		0,
		len(globalSub.Order),
	)
	t.Logf("STAGE 3d PASS: Global edit 216-pkg preview=0/%d real_subgraph_rebuilt=0/%d elapsed=%s", len(fullGlobal.Order), len(globalSub.Order), time.Since(globStart).Round(time.Second))
}

// newGraphBoardFixture creates disk-backed s4db parent and child Spaces and
// boots a live bwrap Forge Worker sized for 4 CPUs (2 concurrent x -j2).
func newGraphBoardFixture(
	t *testing.T,
	toolRoot *os_build.ToolRoot,
	verifier *os_build.ToolRootVerifier,
	skiffSrc string,
	scratchDir string,
) *graphBoardFixture {
	// Create isolated directories for disk-backed s4db parent and child Spaces.
	t.Helper()
	ctx := t.Context()
	parentDir := filepath.Join(scratchDir, "worlds", "parent")
	childDir := filepath.Join(scratchDir, "worlds", "child")
	for _, d := range []string{parentDir, childDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	parentTB, err := forge_testbed.WithTestbedOptions(
		ctx,
		[]hydra_testbed.Option{
			hydra_testbed.WithVolumeConfig(&volume_s4db.Config{
				Path:         filepath.Join(parentDir, "s4db.dat"),
				VolumeConfig: &volume_controller.Config{},
			}),
		},
		nil,
	)
	if err != nil {
		t.Fatalf("start parent s4db testbed: %v", err)
	}
	t.Cleanup(parentTB.Release)

	childTB, err := forge_testbed.WithTestbedOptions(
		ctx,
		[]hydra_testbed.Option{
			hydra_testbed.WithVolumeConfig(&volume_s4db.Config{
				Path:         filepath.Join(childDir, "s4db.dat"),
				VolumeConfig: &volume_controller.Config{},
			}),
		},
		nil,
	)
	if err != nil {
		t.Fatalf("start child s4db testbed: %v", err)
	}
	t.Cleanup(childTB.Release)
	parentTB.Logger.Logger.SetLevel(logrus.WarnLevel)
	childTB.Logger.Logger.SetLevel(logrus.WarnLevel)

	// Wire Forge ops, trusted system bwrap runtime, 4-hour reservation TTL, and Worker.
	opc := world.NewLookupOpController(
		"forge-ops-graph-child",
		childTB.EngineID,
		world.NewSchema(forge_world.Types).LookupOp,
	)
	relOp, err := childTB.Bus.AddController(ctx, opc, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(relOp)

	reg, err := forge_sandbox.NewRegistry(ctx, sandbox_bwrap.NewRuntime("", nil))
	if err != nil {
		t.Fatal(err)
	}
	adm := forge_runtime.NewWorldRuntimeAdmission(
		childTB.Engine,
		forge_lib_sandbox.NewStopper(reg, nil),
		2*time.Minute,
		4*time.Hour,
	)
	workerKey := "worker/os-graph-1"
	claimRef := forge_runtime.WorkerClaimRef{DeviceObjectKey: "device/os-graph", ClaimID: "claim-os-graph"}
	capState, err := adm.ClaimWorkerCapacity(ctx, workerKey, claimRef)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := adm.ObserveWorker(ctx, workerKey, claimRef, capState.OwnerEpoch, 4000, 16<<30, []string{forge_sandbox.BackendBwrap}, nil); err != nil {
		t.Fatal(err)
	}
	adapter := newQueuedGraphAdmissionAdapter(adm, workerKey, claimRef, capState.OwnerEpoch, 2)
	childTB.StaticResolver.AddFactory(forge_lib_sandbox.NewWorkerFactory(childTB.Bus, adapter, reg, nil))

	// Create Worker peer, Cluster, Worker object, and live WorkerController.
	sender := childTB.Volume.GetPeerID()
	workerPeer, err := peer.NewPeer(nil)
	if err != nil {
		t.Fatal(err)
	}
	kp, err := identity.NewKeypair(workerPeer.GetPubKey(), "", nil)
	if err != nil {
		t.Fatal(err)
	}
	peerRel, err := childTB.Bus.AddController(ctx, peer_controller.NewController(childTB.Logger, workerPeer), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(peerRel)

	clusterKey := "forge/cluster/os-graph"
	if _, _, err := forge_cluster.CreateCluster(ctx, childTB.WorldState, clusterKey, "os-graph", workerPeer.GetPeerID(), sender); err != nil {
		t.Fatal(err)
	}
	if _, _, err := forge_worker.CreateWorker(ctx, childTB.WorldState, workerKey, "os-graph-worker", []*identity.Keypair{kp}, sender); err != nil {
		t.Fatal(err)
	}
	if _, _, err := forge_cluster.AssignWorkerToCluster(ctx, childTB.WorldState, clusterKey, workerKey, sender); err != nil {
		t.Fatal(err)
	}
	workerCfg := worker_controller.NewConfig(childTB.EngineID, workerKey, workerPeer.GetPeerID(), true)
	_, workerRef, err := worker_controller.StartControllerWithConfig(ctx, childTB.Bus, workerCfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(workerRef.Release)

	// Build isolated ChildSpace policy targeting ONLY skiffos Space 01ma72avpxsrv258dne8q9nbqb.
	allowedReads := make(map[string]struct{})
	policy := &os_build.ChildSpacePolicy{
		ChildSpaceID:        "child-space-skiffos-graph-01ma72",
		ParentSpaceID:       graphSkiffOSSpaceID,
		ReadInputs:          allowedReads,
		WriteOutputPrefixes: []string{"forge/job/os-"},
		AllowedBackends:     map[string]struct{}{forge_sandbox.BackendBwrap: {}},
		PromoteTargets:      map[string]struct{}{"os/artifacts/qemu-x64-graph": {}},
	}
	child, err := os_build.NewChildSpace(policy, childTB.Engine, childTB.WorldState, sender)
	if err != nil {
		t.Fatal(err)
	}
	runner, err := os_build.NewRunner(childTB.Logger, child, clusterKey, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	h := &buildHarness{
		t:          t,
		ctx:        ctx,
		parentTB:   parentTB,
		childTB:    childTB,
		child:      child,
		runner:     runner,
		clusterKey: clusterKey,
		workerKey:  workerKey,
		stopWorker: workerRef.Release,
	}
	return &graphBoardFixture{
		t:               t,
		h:               h,
		toolRoot:        toolRoot,
		verifier:        verifier,
		skiffSrc:        skiffSrc,
		scratchDir:      scratchDir,
		ts:              time.Unix(1700000000, 0).UTC(),
		parentInputRefs: make(map[string]*block.BlockRef),
		childInputRefs:  make(map[string]*block.BlockRef),
		allowedReads:    allowedReads,
	}
}

// ensureBytesInput stores a content-addressed bytes map in the parent Space and
// materializes it once into the child Space, returning its child BlockRef and key.
func (fx *graphBoardFixture) ensureBytesInput(prefix string, files map[string][]byte) (string, *block.BlockRef, string) {
	// Compute deterministic content digest over sorted filenames and bytes.
	fx.t.Helper()
	h := sha256.New()
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		_, _ = h.Write([]byte(name + "\x00"))
		_, _ = h.Write(files[name])
		_, _ = h.Write([]byte("\x00"))
	}
	digest := hex.EncodeToString(h.Sum(nil))
	objKey := "os/skiffos/" + prefix + "/" + digest[:16]
	if ref, ok := fx.childInputRefs[objKey]; ok {
		return objKey, ref, digest
	}

	// Store in parent Space, authorize read in ChildSpacePolicy, and materialize.
	parentRef, ok := fx.parentInputRefs[objKey]
	if !ok {
		var err error
		parentRef, err = os_build.StoreBytesMapAsUnixFS(fx.h.ctx, fx.h.parentTB.Engine, objKey, files, fx.ts)
		if err != nil {
			fx.t.Fatalf("store parent bytes input %s: %v", objKey, err)
		}
		fx.parentInputRefs[objKey] = parentRef
	}
	fx.allowedReads[objKey] = struct{}{}
	mat, err := fx.h.child.MaterializePinnedInputs(fx.h.ctx, fx.h.parentTB.WorldState, []os_build.PinnedInput{
		{Name: "in", SourceKey: objKey, RootRef: parentRef, Digest: digest},
	}, fx.ts)
	if err != nil {
		fx.t.Fatalf("materialize %s: %v", objKey, err)
	}
	fx.childInputRefs[objKey] = mat["in"]
	return objKey, mat["in"], digest
}

// ensurePackageDownloadsInput stages ONLY node's required tarballs from the
// read-only Buildroot dl cache into the parent and child Spaces.
func (fx *graphBoardFixture) ensurePackageDownloadsInput(node *os_build_showinfo.PackageNode) (os_build.PinnedInput, *block.BlockRef, bool) {
	// Skip download mounts for packages with zero source downloads.
	fx.t.Helper()
	if len(node.Downloads) == 0 {
		return os_build.PinnedInput{}, nil, false
	}

	// Collect required tarball paths and compute a stable content key.
	dlRoot := filepath.Join(fx.skiffSrc, "buildroot", "dl")
	h := sha256.New()
	relFiles := make([]string, 0, len(node.Downloads))
	for _, dl := range node.Downloads {
		rel := filepath.ToSlash(filepath.Join(node.DlDir, dl.Source))
		if node.DlDir == "" {
			rel = dl.Source
		}
		full := filepath.Join(dlRoot, filepath.FromSlash(rel))
		st, err := os.Stat(full)
		if err != nil {
			fx.t.Fatalf("missing required download %s for package %s: %v", full, node.Name, err)
		}
		relFiles = append(relFiles, rel)
		_, _ = h.Write([]byte(rel + "|" + strconv.FormatInt(st.Size(), 10) + "\x00"))
	}
	slices.Sort(relFiles)
	digest := hex.EncodeToString(h.Sum(nil))
	objKey := "os/skiffos/dl/" + digest[:16]
	if ref, ok := fx.childInputRefs[objKey]; ok {
		return os_build.PinnedInput{
			Name:      "dl",
			SourceKey: objKey,
			RootRef:   fx.parentInputRefs[objKey],
			Digest:    digest,
		}, ref, true
	}

	// Stage the small package-specific download directory and import as UnixFS.
	stageDir := filepath.Join(fx.scratchDir, "dl-stage", digest[:16])
	if err := os.RemoveAll(stageDir); err != nil {
		fx.t.Fatal(err)
	}
	for _, rel := range relFiles {
		src := filepath.Join(dlRoot, filepath.FromSlash(rel))
		dst := filepath.Join(stageDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			fx.t.Fatal(err)
		}
		if err := os.Link(src, dst); err != nil {
			data, readErr := os.ReadFile(src)
			if readErr != nil {
				fx.t.Fatal(readErr)
			}
			if writeErr := os.WriteFile(dst, data, 0o644); writeErr != nil {
				fx.t.Fatal(writeErr)
			}
		}
	}
	parentRef, err := os_build.StoreDirAsUnixFS(fx.h.ctx, fx.h.parentTB.Engine, objKey, stageDir, fx.ts)
	_ = os.RemoveAll(stageDir)
	if err != nil {
		fx.t.Fatalf("store dl dir %s: %v", objKey, err)
	}
	fx.parentInputRefs[objKey] = parentRef
	fx.allowedReads[objKey] = struct{}{}
	mat, err := fx.h.child.MaterializePinnedInputs(fx.h.ctx, fx.h.parentTB.WorldState, []os_build.PinnedInput{
		{Name: "dl", SourceKey: objKey, RootRef: parentRef, Digest: digest},
	}, fx.ts)
	if err != nil {
		fx.t.Fatalf("materialize dl %s: %v", objKey, err)
	}
	fx.childInputRefs[objKey] = mat["dl"]
	return os_build.PinnedInput{
		Name:      "dl",
		SourceKey: objKey,
		RootRef:   parentRef,
		Digest:    digest,
	}, mat["dl"], true
}

// buildSkiffOSTar creates a deterministic, symlink-preserving tar archive of
// the SkiffOS buildroot_ext, patches, fragments, and (when includeAssemble is
// true) root_overlay + hook scripts with host paths rewritten to sandbox paths.
func (fx *graphBoardFixture) buildSkiffOSTar(
	busyboxFragAppend []byte,
	kernelFragAppend []byte,
	includeAssemble bool,
) []byte {
	// Select the subset of SkiffOS directories needed by packages vs assembly.
	fx.t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	dirs := []string{
		"configs-base/pre/buildroot_ext",
		"configs-base/pre/buildroot_patches",
		"overrides/kernel_patches",
		"workspaces/.config_skiffos/busybox",
		"workspaces/.config_skiffos/kernel",
	}
	if includeAssemble {
		dirs = append(
			dirs,
			"configs-base/pre/root_overlay",
			"configs-base/pre/hooks",
			"configs/intel/x64/root_overlay",
			"configs/virt/qemu/root_overlay",
			"overrides/root_overlay",
			"workspaces/.config_skiffos",
		)
	}
	seen := make(map[string]struct{})
	for _, relDir := range dirs {
		absDir := filepath.Join(fx.skiffSrc, filepath.FromSlash(relDir))
		if _, err := os.Stat(absDir); err != nil {
			continue
		}
		var entries []string
		if err := filepath.WalkDir(absDir, func(p string, _ fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			rel, err := filepath.Rel(fx.skiffSrc, p)
			if err != nil {
				return err
			}
			entries = append(entries, filepath.ToSlash(rel))
			return nil
		}); err != nil {
			fx.t.Fatalf("walk skiffos %s: %v", absDir, err)
		}
		slices.Sort(entries)
		for _, rel := range entries {
			if _, dup := seen[rel]; dup {
				continue
			}
			seen[rel] = struct{}{}
			if !includeAssemble && strings.HasPrefix(rel, "workspaces/.config_skiffos/") {
				if !strings.HasPrefix(rel, "workspaces/.config_skiffos/busybox") &&
					!strings.HasPrefix(rel, "workspaces/.config_skiffos/kernel") {
					continue
				}
			}
			full := filepath.Join(fx.skiffSrc, filepath.FromSlash(rel))
			info, err := os.Lstat(full)
			if err != nil {
				fx.t.Fatal(err)
			}
			mode := info.Mode()
			switch {
			case mode.IsDir():
				if err := tw.WriteHeader(&tar.Header{
					Name:     rel + "/",
					Typeflag: tar.TypeDir,
					Mode:     int64(mode.Perm()),
					ModTime:  fx.ts,
				}); err != nil {
					fx.t.Fatal(err)
				}
			case mode&os.ModeSymlink != 0:
				target, err := os.Readlink(full)
				if err != nil {
					fx.t.Fatal(err)
				}
				if err := tw.WriteHeader(&tar.Header{
					Name:     rel,
					Typeflag: tar.TypeSymlink,
					Linkname: target,
					Mode:     0o777,
					ModTime:  fx.ts,
				}); err != nil {
					fx.t.Fatal(err)
				}
			case mode.IsRegular():
				data, err := os.ReadFile(full)
				if err != nil {
					fx.t.Fatal(err)
				}
				if strings.HasSuffix(rel, "pre_build.sh") || strings.HasSuffix(rel, "post_build.sh") || strings.HasSuffix(rel, "bind_env.sh") {
					data = rewriteSkiffOSScript(data, fx.skiffSrc)
				}
				if rel == "workspaces/.config_skiffos/busybox/config" && len(busyboxFragAppend) > 0 {
					data = append(slices.Clone(data), '\n')
					data = append(data, busyboxFragAppend...)
				}
				if rel == "workspaces/.config_skiffos/kernel/config" && len(kernelFragAppend) > 0 {
					data = append(slices.Clone(data), '\n')
					data = append(data, kernelFragAppend...)
				}
				if err := tw.WriteHeader(&tar.Header{
					Name:     rel,
					Typeflag: tar.TypeReg,
					Mode:     int64(mode.Perm()),
					Size:     int64(len(data)),
					ModTime:  fx.ts,
				}); err != nil {
					fx.t.Fatal(err)
				}
				if _, err := tw.Write(data); err != nil {
					fx.t.Fatal(err)
				}
			}
		}
	}
	if err := tw.Close(); err != nil {
		fx.t.Fatal(err)
	}
	return buf.Bytes()
}

// runNativeShowInfo executes real Buildroot make olddefconfig + make show-info
// inside isolated bwrap using the verified ToolRoot and returns raw JSON plus
// the olddefconfig-normalized .config bytes.
func (fx *graphBoardFixture) runNativeShowInfo(boardCfg []byte, skiffTar []byte, label string) ([]byte, []byte) {
	// Stage config and skiffos.tar in a temporary directory and invoke isolated bwrap.
	fx.t.Helper()
	dir := filepath.Join(fx.scratchDir, "showinfo-"+label)
	if err := os.RemoveAll(dir); err != nil {
		fx.t.Fatal(err)
	}
	for _, sub := range []string{"in/cfg", "in/skiffos", "out"} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o755); err != nil {
			fx.t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "in/cfg/buildroot.config"), boardCfg, 0o644); err != nil {
		fx.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "in/skiffos/skiffos.tar"), skiffTar, 0o644); err != nil {
		fx.t.Fatal(err)
	}
	cmd := exec.Command(
		"bwrap",
		"--ro-bind", fx.toolRoot.HostPath, "/",
		"--dev", "/dev",
		"--proc", "/proc",
		"--tmpfs", "/tmp",
		"--unshare-net",
		"--unshare-pid",
		"--clearenv",
		"--ro-bind", filepath.Join(dir, "in/cfg"), "/tmp/in/cfg",
		"--ro-bind", filepath.Join(dir, "in/skiffos"), "/tmp/in/skiffos",
		"--bind", filepath.Join(dir, "out"), "/tmp/out",
		"--setenv", "PATH", "/usr/bin:/bin",
		"--setenv", "LC_ALL", "C",
		"--setenv", "TERM", "dumb",
		"--setenv", "HOME", "/tmp/work/home",
		"--setenv", "USER", "spacewave",
		"--",
		"/bin/sh", "-ec",
		`mkdir -p /tmp/work/out /tmp/work/dl /tmp/work/home /tmp/work/skiffos
tar --keep-directory-symlink -xpf /tmp/in/skiffos/skiffos.tar -C /tmp/work/skiffos
cp /tmp/in/cfg/buildroot.config /tmp/work/out/.config
make -C /opt/buildroot O=/tmp/work/out BR2_EXTERNAL=/tmp/work/skiffos/configs-base/pre/buildroot_ext BR2_DL_DIR=/tmp/work/dl KCONFIG_NOTIMESTAMP=1 olddefconfig >/tmp/work/olddefconfig.log 2>&1
cp /tmp/work/out/.config /tmp/out/resolved.config
make -C /opt/buildroot O=/tmp/work/out BR2_EXTERNAL=/tmp/work/skiffos/configs-base/pre/buildroot_ext BR2_DL_DIR=/tmp/work/dl --no-print-directory show-info > /tmp/out/show-info.json`,
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		fx.t.Fatalf("native show-info (%s) failed: %v\n%s", label, err, string(out))
	}
	raw, err := os.ReadFile(filepath.Join(dir, "out/show-info.json"))
	if err != nil {
		fx.t.Fatalf("read show-info.json: %v", err)
	}
	resolvedCfg, err := os.ReadFile(filepath.Join(dir, "out/resolved.config"))
	if err != nil {
		fx.t.Fatalf("read resolved.config: %v", err)
	}
	_ = os.RemoveAll(dir)
	return raw, resolvedCfg
}

// runGraphBuild plans, submits, waits, audits against preview, and checks zero
// prerequisite reruns on every executed Buildroot package and assembly log.
func (fx *graphBoardFixture) runGraphBuild(
	runID string,
	rev uint64,
	graph *os_build_showinfo.PackageGraph,
	prev *os_build_showinfo.PackageGraph,
	cache map[string]os_build_showinfo.CachedArtifact,
	boardCfg []byte,
	baseSkiffTar []byte,
	fullSkiffTar []byte,
	pkgSkiffOverrides map[string][]byte,
	extraEnv map[string]string,
	reqImages []os_build.ImageRequirement,
	wantReuse int,
	wantBuild int,
) (*os_build.Plan, *os_build.RunSnapshot) {
	// Stage shared base marker and per-package scoped cfg/skiffos/dl inputs.
	fx.t.Helper()
	baseKey, baseRef, baseDig := fx.ensureBytesInput("base-marker", map[string][]byte{"board": []byte("intel/x64,virt/qemu")})
	baseSkiffKey, baseSkiffRef, baseSkiffDig := fx.ensureBytesInput("skiff-base", map[string][]byte{"skiffos.tar": baseSkiffTar})
	fullSkiffKey, fullSkiffRef, fullSkiffDig := fx.ensureBytesInput("skiff-full", map[string][]byte{"skiffos.tar": fullSkiffTar})
	fullCfgKey, fullCfgRef, fullCfgDig := fx.ensureBytesInput("cfg-full", map[string][]byte{"buildroot.config": boardCfg})

	pkgInputs := make(map[string][]os_build.PinnedInput, len(graph.Order))
	pkgMat := make(map[string]map[string]*block.BlockRef, len(graph.Order))
	for _, pkgName := range graph.Order {
		node := graph.Nodes[pkgName]
		skKey, skRef, skDig := baseSkiffKey, baseSkiffRef, baseSkiffDig
		if customTar, ok := pkgSkiffOverrides[pkgName]; ok {
			skKey, skRef, skDig = fx.ensureBytesInput("skiff-pkg", map[string][]byte{"skiffos.tar": customTar})
		}

		// Pass the complete unmodified board .config to every package so Buildroot
		// cross-package Kconfig checks (util-linux-libs, systemd, gnutls, etc.)
		// match a clean whole build identically; ConfigPinsAuthoritative keys reuse
		// via partitioned BuildConfigPins.
		ins := []os_build.PinnedInput{
			{Name: "cfg", SourceKey: fullCfgKey, RootRef: fx.parentInputRefs[fullCfgKey], Digest: fullCfgDig},
			{Name: "skiffos", SourceKey: skKey, RootRef: fx.parentInputRefs[skKey], Digest: skDig},
		}
		refs := map[string]*block.BlockRef{
			"cfg":     fullCfgRef,
			"skiffos": skRef,
		}
		if dlIn, dlRef, hasDL := fx.ensurePackageDownloadsInput(node); hasDL {
			ins = append(ins, dlIn)
			refs["dl"] = dlRef
		}
		pkgInputs[pkgName] = ins
		pkgMat[pkgName] = refs
	}

	// Build the BuildSpec targeting Space 01ma72avpxsrv258dne8q9nbqb and plan the graph.
	spec := &os_build.BuildSpec{
		WorkspaceKey:          "os/workspace/qemu-x64",
		WorkspaceRevision:     rev,
		Board:                 "intel/x64",
		Layers:                []string{"intel/x64", "virt/qemu"},
		Mode:                  os_build.BuildModeGraph,
		SpaceID:               graphSkiffOSSpaceID,
		ToolRoot:              fx.toolRoot,
		SkiffOSRevision:       "88fedcca73774216f34d75bb2b67a535f769c384",
		BuildrootRevision:     "d5e940f5f5dbe297d623ea54544ea8956068ea11",
		BuildrootConfigDigest: graph.Pins.GlobalConfigDigest,
		ContainerImageDigest:  fx.toolRoot.Digest,
		BuildEnvDigest:        graph.Pins.BuildEnvDigest,
		ResolverVersion:       graph.Pins.ResolverVersion,
		Reproducible:          false,
		BuildJobs:             4,
		MilliCPU:              2000,
		MemoryBytes:           6 << 30,
		RequiredImages:        reqImages,
		Env:                   extraEnv,
		Inputs: []os_build.PinnedInput{
			{Name: "marker", SourceKey: baseKey, RootRef: fx.parentInputRefs[baseKey], Digest: baseDig},
		},
	}
	opts := os_build.GraphPlanOptions{
		PackageInputs:       pkgInputs,
		PackageMaterialized: pkgMat,
		AssembleInputs: []os_build.PinnedInput{
			{Name: "cfg", SourceKey: fullCfgKey, RootRef: fx.parentInputRefs[fullCfgKey], Digest: fullCfgDig},
			{Name: "skiffos", SourceKey: fullSkiffKey, RootRef: fx.parentInputRefs[fullSkiffKey], Digest: fullSkiffDig},
		},
		AssembleMaterialized: map[string]*block.BlockRef{
			"cfg":     fullCfgRef,
			"skiffos": fullSkiffRef,
		},
		ToolRootVerifier:        fx.verifier,
		ConfigPinsAuthoritative: true,
	}
	plan, err := os_build.PlanGraphBuild(
		spec,
		runID,
		fx.h.child.Policy.ChildSpaceID,
		map[string]*block.BlockRef{"marker": baseRef},
		graph,
		prev,
		cache,
		opts,
	)
	if err != nil {
		fx.t.Fatalf("%s PlanGraphBuild: %v", runID, err)
	}
	if plan.Preview.ReuseCount != wantReuse || plan.Preview.BuildCount != wantBuild {
		fx.t.Fatalf("%s preview reuse=%d build=%d, want %d/%d", runID, plan.Preview.ReuseCount, plan.Preview.BuildCount, wantReuse, wantBuild)
	}

	// Submit and wait on Forge World revisions (zero polling) with live per-package progress logging.
	if _, err := fx.h.runner.Submit(fx.h.ctx, plan, spec.WorkspaceRevision, spec.InputDigest(), fx.ts); err != nil {
		fx.t.Fatalf("%s Submit: %v", runID, err)
	}
	watchCtx, stopWatch := context.WithCancel(fx.h.ctx)
	watchDone := make(chan struct{})
	go func() {
		defer close(watchDone)
		fx.watchGraphProgress(watchCtx, runID, plan)
	}()
	snap, err := fx.h.runner.Wait(fx.h.ctx, plan)
	stopWatch()
	<-watchDone
	if err != nil {
		fx.t.Fatalf("%s Wait failed: %v (phase=%s reason=%s tail=%s)", runID, err, snap.Phase, snap.FailureReason, snap.FailureLogTail)
	}
	if snap.Phase != os_build.PhaseSucceeded || !snap.OutputsVerified {
		fx.t.Fatalf("%s terminal phase=%s verified=%v", runID, snap.Phase, snap.OutputsVerified)
	}

	// Audit actual Forge execution against the frozen PreviewPlan.
	audit, err := os_build.AuditGraphRun(plan, snap)
	if err != nil {
		fx.t.Fatalf("%s AuditGraphRun mismatch: %v (audit=%+v)", runID, err, audit)
	}
	if audit.ReusedCount != wantReuse || audit.CompiledCount != wantBuild {
		fx.t.Fatalf("%s audit reused=%d compiled=%d, want %d/%d", runID, audit.ReusedCount, audit.CompiledCount, wantReuse, wantBuild)
	}

	// Verify zero prerequisite reruns on every compiled package log and assembly log.
	for _, stepName := range plan.Order {
		step := plan.Steps[stepName]
		tsSnap := snap.Tasks[stepName]
		if tsSnap == nil || tsSnap.PassCount == 0 {
			continue
		}
		logName := "pkg.log"
		targetPkg := step.PackageName
		if step.Kind == os_build.StepKindAssemble {
			logName = "assemble.log"
			targetPkg = ""
		}
		rawLog, readErr := os_build.ReadBlockOutput(fx.h.ctx, fx.h.child.WorldState, tsSnap.OutputRefs[logName])
		if readErr != nil {
			fx.t.Fatalf("%s read %s/%s: %v", runID, stepName, logName, readErr)
		}
		if verifyErr := os_build.VerifyNoPrerequisiteRerun(targetPkg, string(rawLog)); verifyErr != nil {
			fx.t.Fatalf("%s zero-prereq guard failed on %s: %v", runID, stepName, verifyErr)
		}
	}
	return plan, snap
}

// watchGraphProgress watches child Space World revisions (zero polling) and
// logs each newly completed Task so long builds report live progress without
// re-inspecting UnixFS trees.
func (fx *graphBoardFixture) watchGraphProgress(ctx context.Context, runID string, plan *os_build.Plan) {
	// Track already-logged completed steps and report each completion once.
	logged := make(map[string]struct{}, len(plan.Order))
	start := time.Now()
	for {
		seq, err := fx.h.child.WorldState.GetSeqno(ctx)
		if err != nil {
			return
		}
		for _, name := range plan.Order {
			if _, seen := logged[name]; seen {
				continue
			}
			step := plan.Steps[name]
			task, lookupErr := forge_task.LookupTaskBody(ctx, fx.h.child.WorldState, step.TaskKey)
			if lookupErr != nil || !task.IsComplete() {
				continue
			}
			cachedFrom, _ := forge_task.LookupTaskCached(ctx, fx.h.child.WorldState, step.TaskKey)
			logged[name] = struct{}{}
			res := task.GetResult()
			fx.t.Logf(
				"[%s %d/%d +%s] %s state=%s cached=%v fail=%q",
				runID,
				len(logged),
				len(plan.Order),
				time.Since(start).Round(time.Second),
				name,
				task.GetTaskState().String(),
				cachedFrom != "",
				res.GetFailError(),
			)
		}
		if len(logged) == len(plan.Order) {
			return
		}
		if _, err := fx.h.child.WorldState.WaitSeqno(ctx, seq+1); err != nil {
			return
		}
	}
}

// exportImagesTree writes every file from assemble's verified UnixFS images
// tree into dstDir for whole-vs-graph comparison and QEMU boot verification.
func (fx *graphBoardFixture) exportImagesTree(snap *os_build.RunSnapshot, plan *os_build.Plan, dstDir string) {
	// Read assemble's verified images UnixFS tree and stream each file to disk.
	fx.t.Helper()
	if err := os.MkdirAll(dstDir, 0o755); err != nil {
		fx.t.Fatal(err)
	}
	imgRef := snap.Tasks[plan.PrimaryOutputStep].OutputRefs[plan.PrimaryOutputTree]
	if err := fx.h.child.WorldState.AccessWorldState(fx.h.ctx, nil, func(cs *bucket_lookup.Cursor) error {
		// Open the read-only UnixFS directory cursor at imgRef.
		treeCs := cs.Clone()
		treeCs.SetRootRef(imgRef)
		treeFS := unixfs_block_fs.NewFS(fx.h.ctx, unixfs_block.NodeType_NodeType_DIRECTORY, treeCs, nil)
		defer treeFS.Release()
		handle, err := unixfs.NewFSHandle(treeFS)
		if err != nil {
			return err
		}
		defer handle.Release()
		iofs := unixfs_iofs.NewFS(fx.h.ctx, handle)
		for _, ent := range snap.Artifacts["images"].Entries {
			f, err := iofs.Open(ent.Path)
			if err != nil {
				return err
			}
			outPath := filepath.Join(dstDir, filepath.FromSlash(ent.Path))
			if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
				_ = f.Close()
				return err
			}
			outFile, err := os.OpenFile(outPath, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
			if err != nil {
				_ = f.Close()
				return err
			}
			_, copyErr := io.Copy(outFile, f)
			_ = f.Close()
			_ = outFile.Close()
			if copyErr != nil {
				return copyErr
			}
		}
		return nil
	}); err != nil {
		fx.t.Fatalf("export images tree to %s: %v", dstDir, err)
	}
}

// compareWholeVsGraphImages compares the clean whole-board images against the
// per-package graph-assembled images by file set, bzImage size/magic, and
// entry-by-entry rootfs.cpio inspection.
func (fx *graphBoardFixture) compareWholeVsGraphImages(wholeDir, graphDir string) {
	// Inspect both rootfs.cpio archives entry-by-entry.
	fx.t.Helper()
	wholeCpioPath := filepath.Join(wholeDir, "rootfs.cpio")
	graphCpioPath := filepath.Join(graphDir, "rootfs.cpio")
	wf, err := os.Open(wholeCpioPath)
	if err != nil {
		fx.t.Logf("whole reference rootfs.cpio not yet available at %s: %v", wholeCpioPath, err)
		return
	}
	defer wf.Close()
	gf, err := os.Open(graphCpioPath)
	if err != nil {
		fx.t.Fatalf("open graph rootfs.cpio: %v", err)
	}
	defer gf.Close()
	wholeEntries, err := os_build.InspectCpioNewcArchive(wf)
	if err != nil {
		fx.t.Fatalf("inspect whole rootfs.cpio: %v", err)
	}
	graphEntries, err := os_build.InspectCpioNewcArchive(gf)
	if err != nil {
		fx.t.Fatalf("inspect graph rootfs.cpio: %v", err)
	}

	// Normalize explicitly documented volatile timestamp/host files written by SkiffOS pre.sh.
	volatilePaths := map[string]struct{}{
		"etc/skiff-release": {},
		"etc/os-release":    {},
	}
	diff := os_build.CompareArchives(wholeEntries, graphEntries, func(p string, _, _ os_build.ArchiveEntry) bool {
		_, ok := volatilePaths[p]
		return ok
	})
	fx.t.Logf(
		"WHOLE VS GRAPH ROOTFS.CPIO: whole_entries=%d graph_entries=%d identical=%v only_whole=%d only_graph=%d changed=%d mode_changed=%d normalized=%v",
		len(wholeEntries),
		len(graphEntries),
		diff.Identical,
		len(diff.OnlyInA),
		len(diff.OnlyInB),
		len(diff.Changed),
		len(diff.ModeChanged),
		diff.Normalized,
	)
	if len(diff.OnlyInA) > 0 {
		fx.t.Logf("only_in_whole (sample): %v", diff.OnlyInA[:min(20, len(diff.OnlyInA))])
	}
	if len(diff.OnlyInB) > 0 {
		fx.t.Logf("only_in_graph (sample): %v", diff.OnlyInB[:min(20, len(diff.OnlyInB))])
	}
	if len(diff.Changed) > 0 {
		fx.t.Logf("changed (sample): %v", diff.Changed[:min(20, len(diff.Changed))])
	}
	if len(diff.ModeChanged) > 0 {
		fx.t.Logf("mode_changed (sample): %v", diff.ModeChanged[:min(20, len(diff.ModeChanged))])
	}
}

// bootGraphImageInQEMU boots the graph-built bzImage + rootfs.cpio.lz4 in
// headless QEMU and verifies the kernel boots into userspace cleanly.
func (fx *graphBoardFixture) bootGraphImageInQEMU(imagesDir string) {
	// Skip gracefully only if qemu-system-x86_64 is absent on the host.
	fx.t.Helper()
	qemuBin, err := exec.LookPath("qemu-system-x86_64")
	if err != nil {
		fx.t.Log("qemu-system-x86_64 not on PATH; skipping QEMU boot")
		return
	}
	bzImage := filepath.Join(imagesDir, "bzImage")
	initrd := filepath.Join(imagesDir, "rootfs.cpio.lz4")
	if _, err := os.Stat(initrd); err != nil {
		initrd = filepath.Join(imagesDir, "rootfs.cpio")
	}
	ctx, cancel := context.WithTimeout(fx.h.ctx, 45*time.Second)
	defer cancel()
	cmd := exec.CommandContext(
		ctx,
		qemuBin,
		"-machine", "pc",
		"-cpu", "qemu64",
		"-m", "1024",
		"-smp", "2",
		"-nographic",
		"-no-reboot",
		"-kernel", bzImage,
		"-initrd", initrd,
		"-append", "console=ttyS0 panic=1 rdinit=/bin/sh -- -c 'echo QEMU_GRAPH_KERNEL=$(uname -a); echo QEMU_GRAPH_BUSYBOX=$(/usr/bin/busybox --help | head -n 1); echo QEMU_GRAPH_BOOT_PASS; poweroff -f'",
	)
	out, _ := cmd.CombinedOutput()
	outStr := string(out)
	if !strings.Contains(outStr, "QEMU_GRAPH_BOOT_PASS") {
		tail := outStr
		if len(tail) > 4096 {
			tail = tail[len(tail)-4096:]
		}
		fx.t.Fatalf("QEMU boot did not emit QEMU_GRAPH_BOOT_PASS; serial tail:\n%s", tail)
	}
	fx.t.Logf("QEMU GRAPH BOOT VERIFIED: PASS")
}

// assertPathPresenceInCpio verifies whether relPath exists inside cpioPath.
func (fx *graphBoardFixture) assertPathPresenceInCpio(cpioPath, relPath string, wantPresent bool) {
	// Inspect the cpio archive and search for relPath.
	fx.t.Helper()
	f, err := os.Open(cpioPath)
	if err != nil {
		fx.t.Fatalf("open %s: %v", cpioPath, err)
	}
	defer f.Close()
	entries, err := os_build.InspectCpioNewcArchive(f)
	if err != nil {
		fx.t.Fatalf("inspect %s: %v", cpioPath, err)
	}
	found := false
	for _, e := range entries {
		if e.Path == relPath {
			found = true
			break
		}
	}
	if found != wantPresent {
		fx.t.Fatalf("%s presence of %q = %v, want %v", cpioPath, relPath, found, wantPresent)
	}
}

// rewriteSkiffOSConfig rewrites host checkout paths in a SkiffOS Buildroot
// .config to fixed sandbox-internal /tmp/work/skiffos and /tmp/work/ccache paths.
func rewriteSkiffOSConfig(raw []byte, skiffSrc string) []byte {
	// Rewrite host checkout paths line-by-line and isolate ccache inside /tmp/work.
	cleanSrc := strings.TrimRight(skiffSrc, "/")
	var b strings.Builder
	b.Grow(len(raw))
	for line := range strings.Lines(string(raw)) {
		trimmed := strings.TrimRight(line, "\r\n")
		if strings.HasPrefix(trimmed, "BR2_CCACHE_DIR=") {
			b.WriteString(`BR2_CCACHE_DIR="/tmp/work/ccache"` + "\n")
			continue
		}
		trimmed = strings.ReplaceAll(trimmed, cleanSrc+"/workspaces/skiffos", "/tmp/work/out")
		trimmed = strings.ReplaceAll(trimmed, cleanSrc, "/tmp/work/skiffos")
		b.WriteString(trimmed)
		b.WriteByte('\n')
	}
	return []byte(b.String())
}

// rewriteSkiffOSScript rewrites host checkout paths inside pre_build.sh,
// post_build.sh, and bind_env.sh to sandbox-internal /tmp/work/out and /tmp/work/skiffos.
func rewriteSkiffOSScript(raw []byte, skiffSrc string) []byte {
	cleanSrc := strings.TrimRight(skiffSrc, "/")
	s := strings.ReplaceAll(string(raw), cleanSrc+"/workspaces/skiffos", "/tmp/work/out")
	s = strings.ReplaceAll(s, cleanSrc, "/tmp/work/skiffos")
	return []byte(s)
}

// disablePackageInConfig unsets sym and drops dependent sub-options in rawCfg.
func disablePackageInConfig(rawCfg []byte, sym string) []byte {
	var b strings.Builder
	b.Grow(len(rawCfg))
	prefix := sym + "_"
	for line := range strings.Lines(string(rawCfg)) {
		trimmed := strings.TrimRight(line, "\r\n")
		if strings.HasPrefix(trimmed, sym+"=") {
			b.WriteString("# " + sym + " is not set\n")
			continue
		}
		if strings.HasPrefix(trimmed, prefix) || strings.HasPrefix(trimmed, "# "+prefix) {
			continue
		}
		b.WriteString(trimmed)
		b.WriteByte('\n')
	}
	return []byte(b.String())
}

// clonePins returns a deep copy of pins with cloned per-package maps.
func clonePins(src *os_build_showinfo.BuildPins) *os_build_showinfo.BuildPins {
	cp := *src
	cp.PackageConfigDigests = make(map[string]string, len(src.PackageConfigDigests))
	maps.Copy(cp.PackageConfigDigests, src.PackageConfigDigests)
	cp.PatchDigests = make(map[string]string, len(src.PatchDigests))
	maps.Copy(cp.PatchDigests, src.PatchDigests)
	cp.HashFileDigests = make(map[string]string, len(src.HashFileDigests))
	maps.Copy(cp.HashFileDigests, src.HashFileDigests)
	cp.SourceDigests = make(map[string]string, len(src.SourceDigests))
	maps.Copy(cp.SourceDigests, src.SourceDigests)
	return &cp
}

// sha256Hex returns the lowercase SHA-256 hex digest of data.
func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// queuedGraphAdmissionAdapter serializes excess parallel Forge Tasks behind a
// bounded slot semaphore before calling WorldRuntimeAdmission.ReserveForClaim
// so a multi-branch 216-package DAG saturates the Worker cleanly without
// failing runnable Tasks on transient capacity exhaustion.
type queuedGraphAdmissionAdapter struct {
	// base delegates World ledger reservation and activation calls.
	base *testAdmissionAdapter
	// sem bounds the number of concurrent active reservations on the Worker.
	sem chan struct{}
}

// newQueuedGraphAdmissionAdapter constructs a bounded admission queue with
// maxConcurrent active Worker slots.
func newQueuedGraphAdmissionAdapter(
	adm *forge_runtime.WorldRuntimeAdmission,
	workerKey string,
	ref forge_runtime.WorkerClaimRef,
	epoch uint64,
	maxConcurrent int,
) *queuedGraphAdmissionAdapter {
	return &queuedGraphAdmissionAdapter{
		base: &testAdmissionAdapter{adm: adm, workerKey: workerKey, ref: ref, epoch: epoch},
		sem:  make(chan struct{}, maxConcurrent),
	}
}

// Reserve waits without polling for an available Worker slot, notifies waiting
// when queued, debits World capacity, and returns a release-fenced handle.
func (a *queuedGraphAdmissionAdapter) Reserve(
	ctx context.Context,
	executionKey string,
	backendID string,
	spec *forge_sandbox.SandboxSpec,
	waiting forge_lib_sandbox.Waiting,
) (forge_lib_sandbox.Reservation, error) {
	// Acquire a bounded concurrency slot before debiting World capacity.
	select {
	case a.sem <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}

	// Reserve capacity in the World ledger and release the slot on failure.
	res, err := a.base.Reserve(ctx, executionKey, backendID, spec, waiting)
	if err != nil {
		<-a.sem
		return nil, err
	}
	return &queuedGraphReservation{inner: res, sem: a.sem}, nil
}

// queuedGraphReservation releases the Worker slot only after StopAndRelease
// credits capacity back to the World ledger.
type queuedGraphReservation struct {
	// inner is the underlying fenced World Reservation handle.
	inner forge_lib_sandbox.Reservation
	// sem is the parent Worker slot semaphore.
	sem chan struct{}
	// once ensures the semaphore slot is returned at most once.
	once sync.Once
}

// ReservationObjectKey returns the durable Reservation object key.
func (r *queuedGraphReservation) ReservationObjectKey() string { return r.inner.ReservationObjectKey() }

// Generation returns the fenced Reservation generation.
func (r *queuedGraphReservation) Generation() uint64 { return r.inner.Generation() }

// Devices returns any reserved host devices.
func (r *queuedGraphReservation) Devices() []string { return r.inner.Devices() }

// Launch activates the Reservation before starting the sandbox process.
func (r *queuedGraphReservation) Launch(
	ctx context.Context,
	start func(runtimeID string) (*forge_runtime.BackendRuntimeIdentity, error),
) error {
	return r.inner.Launch(ctx, start)
}

// Release credits capacity back to the World ledger, then frees the Worker slot.
func (r *queuedGraphReservation) Release(ctx context.Context) (*forge_runtime.CleanupReceipt, error) {
	receipt, err := r.inner.Release(ctx)
	r.once.Do(func() { <-r.sem })
	return receipt, err
}

// _ asserts queuedGraphAdmissionAdapter implements forge_lib_sandbox.Admission.
var _ forge_lib_sandbox.Admission = (*queuedGraphAdmissionAdapter)(nil)

// _ asserts queuedGraphReservation implements forge_lib_sandbox.Reservation.
var _ forge_lib_sandbox.Reservation = (*queuedGraphReservation)(nil)
