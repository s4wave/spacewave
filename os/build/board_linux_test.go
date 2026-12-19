//go:build linux

package os_build_test

import (
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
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
	forge_testbed "github.com/s4wave/spacewave/forge/testbed"
	forge_worker "github.com/s4wave/spacewave/forge/worker"
	worker_controller "github.com/s4wave/spacewave/forge/worker/controller"
	forge_world "github.com/s4wave/spacewave/forge/world"
	"github.com/s4wave/spacewave/identity"
	"github.com/s4wave/spacewave/net/peer"
	peer_controller "github.com/s4wave/spacewave/net/peer/controller"
	os_build "github.com/s4wave/spacewave/os/build"
)

// skiffosTestSpaceID is the isolated Space ID used by all live SkiffOS OS
// build tests (never aperture).
const skiffosTestSpaceID = "01ma72avpxsrv258dne8q9nbqb"

// newDiskBackedBoardHarness creates or reopens isolated disk-backed s4db parent
// and child Space Worlds under scratchDir and starts a live Forge Worker using
// trusted system bwrap with no host "/" fallback.
func newDiskBackedBoardHarness(t *testing.T, scratchDir, workerSuffix string, policy *os_build.ChildSpacePolicy) *buildHarness {
	// Create isolated disk-backed s4db Volumes for parent and child Spaces.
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

	// Attach Forge World operation handlers, admission ledger, and bwrap Worker.
	opc := world.NewLookupOpController(
		"forge-ops-board-child",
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
		time.Minute,
		4*time.Hour,
	)
	workerKey := "worker/os-board-" + workerSuffix
	claimRef := forge_runtime.WorkerClaimRef{DeviceObjectKey: "device/os-board-" + workerSuffix, ClaimID: "claim-os-board-" + workerSuffix}
	capState, err := adm.ClaimWorkerCapacity(ctx, workerKey, claimRef)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := adm.ObserveWorker(
		ctx,
		workerKey,
		claimRef,
		capState.OwnerEpoch,
		4000,
		32<<30,
		[]string{forge_sandbox.BackendBwrap},
		nil,
	); err != nil {
		t.Fatal(err)
	}
	adapter := &testAdmissionAdapter{adm: adm, workerKey: workerKey, ref: claimRef, epoch: capState.OwnerEpoch}
	childTB.StaticResolver.AddFactory(forge_lib_sandbox.NewWorkerFactory(childTB.Bus, adapter, reg, nil))

	// Register Cluster and Worker objects and start WorkerController in child Space.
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

	clusterKey := "forge/cluster/os-board-" + workerSuffix
	if _, _, err := forge_cluster.CreateCluster(ctx, childTB.WorldState, clusterKey, "os-board-"+workerSuffix, workerPeer.GetPeerID(), sender); err != nil {
		t.Fatal(err)
	}
	if _, _, err := forge_worker.CreateWorker(ctx, childTB.WorldState, workerKey, "os-board-worker-"+workerSuffix, []*identity.Keypair{kp}, sender); err != nil {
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
	stopped := false
	stopWorker := func() {
		if !stopped {
			stopped = true
			workerRef.Release()
		}
	}
	t.Cleanup(stopWorker)

	// Construct the ChildSpace grant boundary and build Runner.
	child, err := os_build.NewChildSpace(policy, childTB.Engine, childTB.WorldState, sender)
	if err != nil {
		t.Fatal(err)
	}
	runner, err := os_build.NewRunner(childTB.Logger, child, clusterKey, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	return &buildHarness{
		t:          t,
		ctx:        ctx,
		parentTB:   parentTB,
		childTB:    childTB,
		child:      child,
		runner:     runner,
		clusterKey: clusterKey,
		workerKey:  workerKey,
		stopWorker: stopWorker,
	}
}

// exportUnixFSTreeToDir writes every regular file from a verified UnixFS tree
// into dstDir for durable preservation and QEMU boot testing.
func exportUnixFSTreeToDir(
	t *testing.T,
	h *buildHarness,
	manifest *os_build.TreeManifest,
	rootRef *os_build.RunSnapshot,
	stepName string,
	treeName string,
	dstDir string,
) {
	// Resolve the output tree root BlockRef from the verified Task snapshot.
	t.Helper()
	taskSnap := rootRef.Tasks[stepName]
	if taskSnap == nil {
		t.Fatalf("missing task %q in snapshot", stepName)
	}
	treeRef := taskSnap.OutputRefs[treeName]
	if treeRef == nil || treeRef.GetEmpty() {
		t.Fatalf("missing output tree %q on task %q", treeName, stepName)
	}
	if err := os.MkdirAll(dstDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// Stream each verified regular file out of the child Space World to dstDir.
	if err := h.child.WorldState.AccessWorldState(h.ctx, nil, func(cs *bucket_lookup.Cursor) error {
		treeCs := cs.Clone()
		treeCs.SetRootRef(treeRef)
		treeFS := unixfs_block_fs.NewFS(h.ctx, unixfs_block.NodeType_NodeType_DIRECTORY, treeCs, nil)
		defer treeFS.Release()
		handle, err := unixfs.NewFSHandle(treeFS)
		if err != nil {
			return err
		}
		defer handle.Release()
		iofs := unixfs_iofs.NewFS(h.ctx, handle)
		for _, ent := range manifest.Entries {
			if !ent.Mode.IsRegular() {
				continue
			}
			f, err := iofs.Open(ent.Path)
			if err != nil {
				return err
			}
			outPath := filepath.Join(dstDir, filepath.FromSlash(ent.Path))
			if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
				_ = f.Close()
				return err
			}
			outFile, err := os.OpenFile(outPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, ent.Mode.Perm())
			if err != nil {
				_ = f.Close()
				return err
			}
			_, copyErr := io.Copy(outFile, f)
			_ = f.Close()
			closeErr := outFile.Close()
			if copyErr != nil {
				return copyErr
			}
			if closeErr != nil {
				return closeErr
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("export verified unixfs tree %q: %v", treeName, err)
	}
}

// TestRealWholeBoardBuildAndQEMULinux runs the opt-in full cold SkiffOS whole
// board build (216 packages, Linux 7.3.9) through PlanWholeBuild's unmodified
// native scripts inside a real Forge Worker Bubblewrap sandbox with UnixFS
// inputs and outputs, verifies terminal truth, reconnect, promotion, QEMU boot
// of the unmodified image, and zero-pass Forge cache hit on repeat.
func TestRealWholeBoardBuildAndQEMULinux(t *testing.T) {
	// Require explicit opt-in and isolated non-root ToolRoot + detached sources.
	if strings.TrimSpace(os.Getenv("SW_REAL_BOARD_RUN")) != "1" {
		t.Skip("opt-in real whole board harness; set SW_REAL_BOARD_RUN=1")
	}
	toolRoot := requireBwrapAndToolRoot(t)
	skiffSrc := strings.TrimSpace(os.Getenv("SW_REAL_SKIFFOS_SRC"))
	cfgPath := strings.TrimSpace(os.Getenv("SW_REAL_BOARD_CONFIG"))
	dlDir := strings.TrimSpace(os.Getenv("SW_REAL_BOARD_DL"))
	scratchDir := strings.TrimSpace(os.Getenv("SW_REAL_BOARD_SCRATCH"))
	showInfoPath := strings.TrimSpace(os.Getenv("SW_REAL_BOARD_SHOWINFO"))
	if skiffSrc == "" || cfgPath == "" || dlDir == "" || scratchDir == "" {
		t.Skip("set SW_REAL_TOOLROOT, SW_REAL_SKIFFOS_SRC, SW_REAL_BOARD_CONFIG, SW_REAL_BOARD_DL, SW_REAL_BOARD_SCRATCH")
	}
	jobs := 4
	if rawJobs := strings.TrimSpace(os.Getenv("SW_REAL_BOARD_JOBS")); rawJobs != "" {
		if parsed, err := strconv.Atoi(rawJobs); err == nil && parsed > 0 {
			jobs = parsed
		}
	}
	makeTarget := strings.TrimSpace(os.Getenv("SW_REAL_BOARD_TARGET"))
	if makeTarget == "" {
		makeTarget = "all"
	}

	// Prepare clean sandbox-internal board inputs without touching read-only sources.
	prepStart := time.Now()
	prepRes, err := os_build.PrepareBoardInputs(&os_build.BoardPrepRequest{
		SkiffOSDir:          skiffSrc,
		BuildrootConfigPath: cfgPath,
		DownloadsDir:        dlDir,
		ShowInfoPath:        showInfoPath,
		OutputDir:           filepath.Join(scratchDir, "prepared", "cold"),
	})
	if err != nil {
		t.Fatalf("PrepareBoardInputs failed: %v", err)
	}
	t.Logf(
		"BOARD INPUTS PREPARED in %s: cfg_digest=%s skiff_digest=%s dl_digest=%s downloads=%d (%d MiB) overlay_symlinks=%d",
		time.Since(prepStart).Round(time.Millisecond),
		prepRes.BuildrootConfigDigest[:16],
		prepRes.SkiffOSDigest[:16],
		prepRes.DownloadsDigest[:16],
		prepRes.DownloadCount,
		prepRes.DownloadBytes/(1024*1024),
		len(prepRes.OverlaySymlinks),
	)

	// Start isolated disk-backed s4db parent and child Spaces with a live bwrap Worker.
	ts := time.Unix(1700000000, 0).UTC()
	h := newDiskBackedBoardHarness(t, scratchDir, "1", &os_build.ChildSpacePolicy{
		ChildSpaceID:  "child-space-skiffos-full-01ma72",
		ParentSpaceID: skiffosTestSpaceID,
		ReadInputs: map[string]struct{}{
			"os/skiffos/cfg": {},
			"os/skiffos/src": {},
			"os/skiffos/dl":  {},
		},
		WriteOutputPrefixes: []string{"forge/job/os-"},
		AllowedBackends:     map[string]struct{}{forge_sandbox.BackendBwrap: {}},
		PromoteTargets:      map[string]struct{}{"os/artifacts/qemu-x64-full": {}},
	})

	// Import pinned cfg, skiffos, and offline downloads into parent Space UnixFS.
	importStart := time.Now()
	cfgRef, err := os_build.StoreDirAsUnixFS(h.ctx, h.parentTB.Engine, "os/skiffos/cfg", prepRes.CfgDir, ts)
	if err != nil {
		t.Fatalf("store cfg unixfs: %v", err)
	}
	skiffRef, err := os_build.StoreDirAsUnixFS(h.ctx, h.parentTB.Engine, "os/skiffos/src", prepRes.SkiffOSDir, ts)
	if err != nil {
		t.Fatalf("store skiffos unixfs: %v", err)
	}
	dlRef, err := os_build.StoreDirAsUnixFS(h.ctx, h.parentTB.Engine, "os/skiffos/dl", prepRes.DownloadsDir, ts)
	if err != nil {
		t.Fatalf("store downloads unixfs: %v", err)
	}
	t.Logf("UNIXFS IMPORT DONE in %s", time.Since(importStart).Round(time.Millisecond))

	// Configure the whole-board BuildSpec targeting real Buildroot + Linux 7.3.9.
	spec, err := (&os_build.BoardSpecParams{
		WorkspaceKey:      "os/workspace/qemu-x64-full",
		WorkspaceRevision: 1,
		SpaceID:           skiffosTestSpaceID,
		ToolRoot:          toolRoot,
		Prep:              prepRes,
		CfgRef:            cfgRef,
		SkiffOSRef:        skiffRef,
		DownloadsRef:      dlRef,
		BuildJobs:         jobs,
		MakeTarget:        makeTarget,
		BuildEnvDigest:    "thumper-board-toolroot-bwrap-v1",
	}).BuildWholeBoardSpec()
	if err != nil {
		t.Fatalf("BuildWholeBoardSpec failed: %v", err)
	}

	// Materialize pinned inputs into isolated child Space and freeze the whole-board Plan.
	matStart := time.Now()
	matInputs, err := h.child.MaterializePinnedInputs(h.ctx, h.parentTB.WorldState, spec.Inputs, ts)
	if err != nil {
		t.Fatalf("MaterializePinnedInputs failed: %v", err)
	}
	t.Logf("CHILD SPACE MATERIALIZED in %s", time.Since(matStart).Round(time.Millisecond))

	plan1, err := os_build.PlanWholeBuild(spec, "board-whole-cold-1", h.child.Policy.ChildSpaceID, matInputs)
	if err != nil {
		t.Fatalf("PlanWholeBuild failed: %v", err)
	}
	submitSnap, err := h.runner.Submit(h.ctx, plan1, spec.WorkspaceRevision, spec.InputDigest(), ts)
	if err != nil {
		t.Fatalf("Submit cold board build failed: %v", err)
	}
	if submitSnap.Phase != os_build.PhaseRunning || submitSnap.OutputsVerified {
		t.Fatalf("Submit returned phase=%s verified=%v, want running/false", submitSnap.Phase, submitSnap.OutputsVerified)
	}
	t.Logf(
		"COLD BOARD SUBMITTED: job=%s plan_digest=%s toolroot_digest=%s jobs=%d target=%s",
		plan1.JobKey,
		plan1.PlanDigest[:16],
		toolRoot.Digest[:16],
		jobs,
		makeTarget,
	)

	// Wait for terminal Forge completion (no polling) and verify outputs.
	buildStart := time.Now()
	snap1, err := h.runner.Wait(h.ctx, plan1)
	buildDur := time.Since(buildStart).Round(time.Second)
	if err != nil {
		if snap1 != nil && snap1.FailureLogTail != "" {
			t.Logf("FAILURE LOG TAIL:\n%s", snap1.FailureLogTail)
		}
		for _, step := range plan1.Order {
			if tsSnap := snap1.Tasks[step]; tsSnap != nil {
				t.Logf("STEP %s state=%s failed=%v err=%q log_tail=%q", step, tsSnap.State, tsSnap.Failed, tsSnap.FailError, tsSnap.LogTail)
			}
		}
		t.Fatalf("cold whole board build failed after %s: %v (phase=%s reason=%s)", buildDur, err, snap1.Phase, snap1.FailureReason)
	}
	if snap1.Phase != os_build.PhaseSucceeded || !snap1.OutputsVerified {
		t.Fatalf("cold board phase=%s verified=%v, want succeeded/true", snap1.Phase, snap1.OutputsVerified)
	}

	// Verify real show-info.json from solve step reports the full 216-package Linux 7.3.9 graph.
	rawSI, err := os_build.ReadBlockOutput(h.ctx, h.child.WorldState, snap1.Tasks["solve"].OutputRefs["show-info.json"])
	if err != nil {
		t.Fatalf("read solve show-info.json: %v", err)
	}
	graph, err := os_build.ValidateRealShowInfo(rawSI, plan1.ShowInfoPins)
	if err != nil {
		t.Fatalf("validate real show-info.json: %v", err)
	}
	if len(graph.Order) < 200 {
		t.Fatalf("expected >=200 packages from solve show-info.json, got %d", len(graph.Order))
	}
	linuxNode, hasLinux := graph.Nodes["linux"]
	if !hasLinux || linuxNode.Version != "7.3.9" {
		t.Fatalf("expected linux 7.3.9 in show-info graph, got present=%v node=%+v", hasLinux, linuxNode)
	}

	// Verify ledger-only Reconnect and parent Space PromoteVerifiedOutputs parity.
	reconn, err := h.runner.Reconnect(h.ctx, plan1)
	if err != nil || reconn.Phase != os_build.PhaseSucceeded || !reconn.OutputsVerified {
		t.Fatalf("Reconnect failed: phase=%v verified=%v err=%v", reconn.Phase, reconn.OutputsVerified, err)
	}
	img1 := snap1.Artifacts["images"]
	promotedRef, err := h.child.PromoteVerifiedOutputs(h.ctx, h.parentTB.Engine, snap1, "images", "os/artifacts/qemu-x64-full", ts)
	if err != nil {
		t.Fatalf("PromoteVerifiedOutputs failed: %v", err)
	}
	promotedManifest, err := os_build.InspectUnixFSTree(h.ctx, h.parentTB.WorldState, "images", promotedRef)
	if err != nil {
		t.Fatalf("InspectUnixFSTree promoted failed: %v", err)
	}
	if promotedManifest.Digest != img1.Digest {
		t.Fatalf("promoted digest %s != child digest %s", promotedManifest.Digest, img1.Digest)
	}

	// Export verified images, show-info.json, and compile build.log for preservation and QEMU boot.
	artDir := filepath.Join(scratchDir, "artifacts", "cold")
	exportUnixFSTreeToDir(t, h, img1, snap1, "assemble", "images", artDir)
	if err := os.WriteFile(filepath.Join(artDir, "show-info.json"), rawSI, 0o644); err != nil {
		t.Fatal(err)
	}
	if buildLogRef, ok := snap1.Tasks["compile"].OutputRefs["build.log"]; ok {
		if rawLog, logErr := os_build.ReadBlockOutput(h.ctx, h.child.WorldState, buildLogRef); logErr == nil {
			_ = os.WriteFile(filepath.Join(artDir, "build.log"), rawLog, 0o644)
		}
	}
	t.Logf(
		"COLD WHOLE BOARD SUCCEEDED in %s: packages=%d graph_digest=%s images_digest=%s entries=%d total_bytes=%d",
		buildDur,
		len(graph.Order),
		graph.GraphDigest[:16],
		img1.Digest[:16],
		img1.EntryCount,
		img1.TotalBytes,
	)
	for _, ent := range img1.Entries {
		t.Logf("ARTIFACT %s size=%d sha256=%s", ent.Path, ent.Size, ent.SHA256)
	}

	// Boot the unmodified exported bzImage + rootfs.cpio.lz4 (or rootfs.cpio) in QEMU (TCG, no /dev/kvm).
	if makeTarget == "all" {
		initrdPath := filepath.Join(artDir, "rootfs.cpio.lz4")
		if info, statErr := os.Stat(initrdPath); statErr != nil || !info.Mode().IsRegular() || info.Size() == 0 {
			initrdPath = filepath.Join(artDir, "rootfs.cpio")
		}
		bootRes, bootErr := os_build.VerifyQEMUBoot(h.ctx, &os_build.QEMUBootSpec{
			KernelPath:              filepath.Join(artDir, "bzImage"),
			InitrdPath:              initrdPath,
			MemoryMB:                3072,
			SMP:                     2,
			Timeout:                 300 * time.Second,
			ExpectedKernelSubstring: "Linux version 7.3.9",
			ExpectedUserspaceMarkers: []string{
				"Finished SkiffOS early-init.",
				"SkiffOS",
				"SPACEWAVE_BOARD_QEMU_USERSPACE_OK",
			},
			ConsoleLogPath: filepath.Join(artDir, "qemu-boot.log"),
		})
		if bootErr != nil {
			t.Fatalf("QEMU boot verification failed: %v (kernel=%q sawLogin=%v)", bootErr, bootRes.KernelBanner, bootRes.SawLoginPrompt)
		}
		t.Logf(
			"QEMU BOOT VERIFIED in %s: initrd=%s kernel=%q saw_login=%v exited_cleanly=%v markers=%v",
			bootRes.Duration.Round(time.Millisecond),
			filepath.Base(initrdPath),
			bootRes.KernelBanner,
			bootRes.SawLoginPrompt,
			bootRes.ExitedCleanly,
			bootRes.MatchedMarkers,
		)
	}

	// Repeat with identical inputs and verify real Forge zero-pass cache hit across all steps.
	cacheStart := time.Now()
	plan2, err := os_build.PlanWholeBuild(spec, "board-whole-cold-2-cached", h.child.Policy.ChildSpaceID, matInputs)
	if err != nil {
		t.Fatalf("PlanWholeBuild repeat failed: %v", err)
	}
	if _, err := h.runner.Submit(h.ctx, plan2, spec.WorkspaceRevision, spec.InputDigest(), ts); err != nil {
		t.Fatalf("Submit cached repeat failed: %v", err)
	}
	snap2, err := h.runner.Wait(h.ctx, plan2)
	if err != nil {
		t.Fatalf("Wait cached repeat failed: %v", err)
	}
	for _, stepName := range plan2.Order {
		tsSnap := snap2.Tasks[stepName]
		if tsSnap.PassCount != 0 || tsSnap.CachedFromTask == "" {
			t.Fatalf("repeat step %s did not hit cache: passes=%d cachedFrom=%q", stepName, tsSnap.PassCount, tsSnap.CachedFromTask)
		}
	}
	if snap2.Artifacts["images"].Digest != img1.Digest {
		t.Fatalf("cached repeat digest %s != cold digest %s", snap2.Artifacts["images"].Digest, img1.Digest)
	}
	t.Logf(
		"ZERO-PASS CACHE HIT VERIFIED in %s: solve=%s compile=%s assemble=%s",
		time.Since(cacheStart).Round(time.Millisecond),
		snap2.Tasks["solve"].CachedFromTask,
		snap2.Tasks["compile"].CachedFromTask,
		snap2.Tasks["assemble"].CachedFromTask,
	)
}

// TestRealWholeBoardReopenQEMUAndCacheHitLinux reopens persisted disk-backed
// s4db parent and child Worlds from a completed cold whole-board build to
// verify cross-process Runner.Reconnect, full interactive TCG QEMU boot of the
// unmodified bzImage + rootfs.cpio.lz4, and cross-process zero-pass Forge cache
// hit across solve, compile, and assemble.
func TestRealWholeBoardReopenQEMUAndCacheHitLinux(t *testing.T) {
	// Require explicit opt-in and existing persisted Worlds + ToolRoot.
	if strings.TrimSpace(os.Getenv("SW_REAL_BOARD_REOPEN_RUN")) != "1" {
		t.Skip("opt-in reopened whole board verification; set SW_REAL_BOARD_REOPEN_RUN=1")
	}
	toolRoot := requireBwrapAndToolRoot(t)
	skiffSrc := strings.TrimSpace(os.Getenv("SW_REAL_SKIFFOS_SRC"))
	cfgPath := strings.TrimSpace(os.Getenv("SW_REAL_BOARD_CONFIG"))
	dlDir := strings.TrimSpace(os.Getenv("SW_REAL_BOARD_DL"))
	scratchDir := strings.TrimSpace(os.Getenv("SW_REAL_BOARD_SCRATCH"))
	showInfoPath := strings.TrimSpace(os.Getenv("SW_REAL_BOARD_SHOWINFO"))
	if skiffSrc == "" || cfgPath == "" || dlDir == "" || scratchDir == "" {
		t.Skip("set SW_REAL_TOOLROOT, SW_REAL_SKIFFOS_SRC, SW_REAL_BOARD_CONFIG, SW_REAL_BOARD_DL, SW_REAL_BOARD_SCRATCH")
	}
	jobs := 4
	if rawJobs := strings.TrimSpace(os.Getenv("SW_REAL_BOARD_JOBS")); rawJobs != "" {
		if parsed, err := strconv.Atoi(rawJobs); err == nil && parsed > 0 {
			jobs = parsed
		}
	}

	// Recompute deterministic staged input digests against existing cold prep.
	prepRes, err := os_build.PrepareBoardInputs(&os_build.BoardPrepRequest{
		SkiffOSDir:          skiffSrc,
		BuildrootConfigPath: cfgPath,
		DownloadsDir:        dlDir,
		ShowInfoPath:        showInfoPath,
		OutputDir:           filepath.Join(scratchDir, "prepared", "cold"),
	})
	if err != nil {
		t.Fatalf("PrepareBoardInputs failed: %v", err)
	}

	// Reopen persisted disk-backed s4db parent and child Worlds with a fresh Worker.
	ts := time.Unix(1700000000, 0).UTC()
	h := newDiskBackedBoardHarness(t, scratchDir, "reopen", &os_build.ChildSpacePolicy{
		ChildSpaceID:  "child-space-skiffos-full-01ma72",
		ParentSpaceID: skiffosTestSpaceID,
		ReadInputs: map[string]struct{}{
			"os/skiffos/cfg": {},
			"os/skiffos/src": {},
			"os/skiffos/dl":  {},
		},
		WriteOutputPrefixes: []string{"forge/job/os-"},
		AllowedBackends:     map[string]struct{}{forge_sandbox.BackendBwrap: {}},
		PromoteTargets:      map[string]struct{}{"os/artifacts/qemu-x64-full": {}},
	})

	// Resolve existing pinned UnixFS roots without rewriting stored inputs.
	resolveRoot := func(ws world.WorldState, key string) *block.BlockRef {
		obj, err := world.MustGetObject(h.ctx, ws, key)
		if err != nil {
			t.Fatalf("resolve persisted object %q: %v", key, err)
		}
		defer world.ReleaseObjectState(obj)
		objRef, _, err := obj.GetRootRef(h.ctx)
		if err != nil {
			t.Fatalf("get root ref for %q: %v", key, err)
		}
		return objRef.GetRootRef()
	}
	cfgRoot := resolveRoot(h.parentTB.WorldState, "os/skiffos/cfg")
	skiffRoot := resolveRoot(h.parentTB.WorldState, "os/skiffos/src")
	dlRoot := resolveRoot(h.parentTB.WorldState, "os/skiffos/dl")
	matInputs := map[string]*block.BlockRef{
		"cfg":     resolveRoot(h.child.WorldState, "os-build/input/cfg"),
		"skiffos": resolveRoot(h.child.WorldState, "os-build/input/skiffos"),
		"dl":      resolveRoot(h.child.WorldState, "os-build/input/dl"),
	}

	// Reconstruct the frozen cold BuildSpec and verify cross-process Runner.Reconnect.
	spec, err := (&os_build.BoardSpecParams{
		WorkspaceKey:      "os/workspace/qemu-x64-full",
		WorkspaceRevision: 1,
		SpaceID:           skiffosTestSpaceID,
		ToolRoot:          toolRoot,
		Prep:              prepRes,
		CfgRef:            cfgRoot,
		SkiffOSRef:        skiffRoot,
		DownloadsRef:      dlRoot,
		BuildJobs:         jobs,
		MakeTarget:        "all",
		BuildEnvDigest:    "thumper-board-toolroot-bwrap-v1",
	}).BuildWholeBoardSpec()
	if err != nil {
		t.Fatalf("BuildWholeBoardSpec failed: %v", err)
	}
	plan1, err := os_build.PlanWholeBuild(spec, "board-whole-cold-1", h.child.Policy.ChildSpaceID, matInputs)
	if err != nil {
		t.Fatalf("PlanWholeBuild cold-1 failed: %v", err)
	}
	reconn, err := h.runner.Reconnect(h.ctx, plan1)
	if err != nil || reconn.Phase != os_build.PhaseSucceeded || !reconn.OutputsVerified {
		t.Fatalf("cross-process Reconnect failed: phase=%v verified=%v err=%v", reconn.Phase, reconn.OutputsVerified, err)
	}
	img1 := reconn.Artifacts["images"]
	t.Logf("CROSS-PROCESS RECONNECT VERIFIED: job=%s images_digest=%s entries=%d total_bytes=%d", plan1.JobKey, img1.Digest[:16], img1.EntryCount, img1.TotalBytes)

	// Boot the unmodified Forge-built bzImage + rootfs.cpio.lz4 in pure TCG QEMU.
	artDir := filepath.Join(scratchDir, "artifacts", "cold")
	initrdPath := filepath.Join(artDir, "rootfs.cpio.lz4")
	if info, statErr := os.Stat(initrdPath); statErr != nil || !info.Mode().IsRegular() || info.Size() == 0 {
		initrdPath = filepath.Join(artDir, "rootfs.cpio")
	}
	bootRes, bootErr := os_build.VerifyQEMUBoot(h.ctx, &os_build.QEMUBootSpec{
		KernelPath:              filepath.Join(artDir, "bzImage"),
		InitrdPath:              initrdPath,
		MemoryMB:                3072,
		SMP:                     2,
		Timeout:                 300 * time.Second,
		ExpectedKernelSubstring: "Linux version 7.3.9",
		ExpectedUserspaceMarkers: []string{
			"Finished SkiffOS early-init.",
			"SkiffOS",
			"SPACEWAVE_BOARD_QEMU_USERSPACE_OK",
		},
		ConsoleLogPath: filepath.Join(artDir, "qemu-boot-verified.log"),
	})
	if bootErr != nil {
		t.Fatalf("QEMU boot verification failed: %v (kernel=%q sawLogin=%v)", bootErr, bootRes.KernelBanner, bootRes.SawLoginPrompt)
	}
	t.Logf(
		"QEMU BOOT VERIFIED in %s: initrd=%s kernel=%q saw_login=%v exited_cleanly=%v markers=%v",
		bootRes.Duration.Round(time.Millisecond),
		filepath.Base(initrdPath),
		bootRes.KernelBanner,
		bootRes.SawLoginPrompt,
		bootRes.ExitedCleanly,
		bootRes.MatchedMarkers,
	)

	// Submit a repeat whole-board plan with identical inputs and verify cross-process zero-pass cache hit.
	cacheStart := time.Now()
	plan2, err := os_build.PlanWholeBuild(spec, "board-whole-cold-2-cached", h.child.Policy.ChildSpaceID, matInputs)
	if err != nil {
		t.Fatalf("PlanWholeBuild cached repeat failed: %v", err)
	}
	if _, err := h.runner.Submit(h.ctx, plan2, spec.WorkspaceRevision, spec.InputDigest(), ts); err != nil {
		t.Fatalf("Submit cached repeat failed: %v", err)
	}
	snap2, err := h.runner.Wait(h.ctx, plan2)
	if err != nil {
		t.Fatalf("Wait cached repeat failed: %v", err)
	}
	for _, stepName := range plan2.Order {
		tsSnap := snap2.Tasks[stepName]
		if tsSnap.PassCount != 0 || tsSnap.CachedFromTask == "" {
			t.Fatalf("repeat step %s did not hit cache: passes=%d cachedFrom=%q", stepName, tsSnap.PassCount, tsSnap.CachedFromTask)
		}
	}
	if snap2.Artifacts["images"].Digest != img1.Digest {
		t.Fatalf("cached repeat digest %s != cold digest %s", snap2.Artifacts["images"].Digest, img1.Digest)
	}
	t.Logf(
		"CROSS-PROCESS ZERO-PASS CACHE HIT VERIFIED in %s: solve=%s compile=%s assemble=%s images_digest=%s",
		time.Since(cacheStart).Round(time.Millisecond),
		snap2.Tasks["solve"].CachedFromTask,
		snap2.Tasks["compile"].CachedFromTask,
		snap2.Tasks["assemble"].CachedFromTask,
		snap2.Artifacts["images"].Digest[:16],
	)
}

// TestRealBoardQEMUDirectLinux directly boots already-exported Forge-built
// bzImage and rootfs.cpio.lz4 artifacts using VerifyQEMUBoot's unmodified
// boot-clean.sh profile (q35, TCG max, disposable 4 GiB snapshot virtio disk,
// virtio-rng-pci, -nic none) and verifies SkiffOS early-init, root login, and
// real userspace command execution.
func TestRealBoardQEMUDirectLinux(t *testing.T) {
	// Require explicit opt-in and resolve the exported artifact directory.
	if strings.TrimSpace(os.Getenv("SW_REAL_BOARD_QEMU_ONLY")) != "1" {
		t.Skip("opt-in direct QEMU boot verifier; set SW_REAL_BOARD_QEMU_ONLY=1")
	}
	artDir := strings.TrimSpace(os.Getenv("SW_REAL_BOARD_ART_DIR"))
	if artDir == "" {
		scratchDir := strings.TrimSpace(os.Getenv("SW_REAL_BOARD_SCRATCH"))
		if scratchDir == "" {
			t.Skip("set SW_REAL_BOARD_ART_DIR or SW_REAL_BOARD_SCRATCH")
		}
		artDir = filepath.Join(scratchDir, "artifacts", "cold")
	}
	initrdPath := filepath.Join(artDir, "rootfs.cpio.lz4")
	if info, statErr := os.Stat(initrdPath); statErr != nil || !info.Mode().IsRegular() || info.Size() == 0 {
		initrdPath = filepath.Join(artDir, "rootfs.cpio")
	}

	// Execute unmodified TCG QEMU boot and assert early-init, login, and userspace probe.
	logPath := filepath.Join(artDir, "qemu-boot-clean.log")
	bootRes, bootErr := os_build.VerifyQEMUBoot(t.Context(), &os_build.QEMUBootSpec{
		KernelPath:              filepath.Join(artDir, "bzImage"),
		InitrdPath:              initrdPath,
		MemoryMB:                3072,
		SMP:                     2,
		Timeout:                 300 * time.Second,
		ExpectedKernelSubstring: "Linux version 7.3.9",
		ExpectedUserspaceMarkers: []string{
			"Finished SkiffOS early-init.",
			"SkiffOS",
			"SPACEWAVE_BOARD_QEMU_USERSPACE_OK",
		},
		ConsoleLogPath: logPath,
	})
	if bootErr != nil {
		t.Fatalf("direct QEMU boot failed: %v (kernel=%q sawLogin=%v)", bootErr, bootRes.KernelBanner, bootRes.SawLoginPrompt)
	}
	if !bootRes.SawLoginPrompt || !bootRes.ExitedCleanly {
		t.Fatalf("direct QEMU boot incomplete: sawLogin=%v exitedCleanly=%v", bootRes.SawLoginPrompt, bootRes.ExitedCleanly)
	}
	t.Logf(
		"DIRECT QEMU BOOT VERIFIED in %s: initrd=%s kernel=%q saw_login=%v exited_cleanly=%v markers=%v log=%s",
		bootRes.Duration.Round(time.Millisecond),
		filepath.Base(initrdPath),
		bootRes.KernelBanner,
		bootRes.SawLoginPrompt,
		bootRes.ExitedCleanly,
		bootRes.MatchedMarkers,
		logPath,
	)
}

// TestRealBwrapPlanDefaultsParityLinux exercises PlanWholeBuild's unmodified
// production solve, compile, and assemble scripts inside real Linux Bubblewrap
// to prove PP1-PP4: read-only /tmp/in/dl symlink-mirror flock, >4 MiB compile
// log bounded to <=1 MiB, disk-backed /tmp/out/.work cleanup, isolated empty
// /run tmpfs, multi-layer BR2_EXTERNAL + SW_TARGET_OPT preservation, no forced
// BR2_REPRODUCIBLE=y, and linux.fragment preserving defconfig.
func TestRealBwrapPlanDefaultsParityLinux(t *testing.T) {
	// Require a verified non-root ToolRoot and real Linux Bubblewrap.
	toolRoot := requireBwrapAndToolRoot(t)
	ts := time.Unix(1700000000, 0).UTC()
	h := newBuildHarness(t, harnessOptions{
		runtime: sandbox_bwrap.NewRuntime("", nil),
		policy: &os_build.ChildSpacePolicy{
			ChildSpaceID:  "child-space-skiffos-parity",
			ParentSpaceID: skiffosTestSpaceID,
			ReadInputs: map[string]struct{}{
				"os/fixture/parity-br":  {},
				"os/fixture/parity-cfg": {},
				"os/fixture/parity-dl":  {},
			},
			WriteOutputPrefixes: []string{"forge/job/os-"},
			AllowedBackends:     map[string]struct{}{forge_sandbox.BackendBwrap: {}},
			PromoteTargets:      map[string]struct{}{"os/artifacts/parity": {}},
		},
	})

	// Construct a synthetic Buildroot Makefile fixture asserting every PP1-PP4 contract inside bwrap.
	makefile := strings.Join([]string{
		"olddefconfig:",
		"\t@test -d /run && test -z \"$$(ls -A /run)\"",
		"\t@test \"$$USER\" = \"spacewave\" && test \"$$TERM\" = \"dumb\" && test -n \"$$HOME\"",
		"\t@test \"$(BR2_EXTERNAL)\" = \"/tmp/in/cfg/ext1:/tmp/in/cfg/ext2\"",
		"\t@test \"$(BR2_TARGET_OPTIMIZATION)\" = \"-Os -pipe\"",
		"\t@test -z \"$(BR2_REPRODUCIBLE)\"",
		"\t@grep -q '^BR2_LINUX_KERNEL_USE_DEFCONFIG=y$$' \"$(O)/.config\"",
		"\t@! grep -q '^BR2_LINUX_KERNEL_USE_CUSTOM_CONFIG=y$$' \"$(O)/.config\"",
		"\t@grep -q 'BR2_LINUX_KERNEL_CONFIG_FRAGMENT_FILES=.*/tmp/work/linux\\.fragment' \"$(O)/.config\"",
		"\t@grep -q 'CONFIG_SPACEWAVE_FRAGMENT_SENTINEL=y' /tmp/work/linux.fragment",
		"\t@flock \"$(BR2_DL_DIR)/.lock\" sh -c 'test -r \"$(BR2_DL_DIR)/pkg/archive.tar.gz\"'",
		"show-info:",
		"\t@cat show-info.fixture.json",
		"all:",
		"\t@test -d /run && test -z \"$$(ls -A /run)\"",
		"\t@test \"$(O)\" = \"/tmp/out/.work/out\"",
		"\t@test \"$(BR2_EXTERNAL)\" = \"/tmp/in/cfg/ext1:/tmp/in/cfg/ext2\"",
		"\t@test \"$(BR2_TARGET_OPTIMIZATION)\" = \"-Os -pipe\"",
		"\t@test -z \"$(BR2_REPRODUCIBLE)\"",
		"\t@grep -q '^BR2_LINUX_KERNEL_USE_DEFCONFIG=y$$' \"$(O)/.config\"",
		"\t@! grep -q '^BR2_LINUX_KERNEL_USE_CUSTOM_CONFIG=y$$' \"$(O)/.config\"",
		"\t@grep -q 'BR2_LINUX_KERNEL_CONFIG_FRAGMENT_FILES=.*/tmp/work/linux\\.fragment' \"$(O)/.config\"",
		"\t@grep -q 'CONFIG_SPACEWAVE_FRAGMENT_SENTINEL=y' /tmp/work/linux.fragment",
		"\t@flock \"$(BR2_DL_DIR)/.lock\" sh -c 'test \"$$(cat \"$(BR2_DL_DIR)/pkg/archive.tar.gz\")\" = \"offline-payload\"'",
		"\t@head -c 4718592 /dev/zero | tr '\\000' 'X'",
		"\t@printf '\\nPARITY_BUILD_LOG_TAIL_SENTINEL\\n'",
		"\t@mkdir -p \"$(O)/images\"",
		"\t@printf '\\177ELF\\002\\001\\001\\000' > \"$(O)/images/kernel.elf\"",
		"\t@dd if=/dev/zero bs=1 count=128 >> \"$(O)/images/kernel.elf\" 2>/dev/null",
		"",
	}, "\n")
	brRef, err := os_build.StoreBytesMapAsUnixFS(h.ctx, h.parentTB.Engine, "os/fixture/parity-br", map[string][]byte{
		"Makefile":               []byte(makefile),
		"show-info.fixture.json": makeValidTestShowInfoJSON(),
	}, ts)
	if err != nil {
		t.Fatal(err)
	}
	// Stage nested cfg and dl trees on disk with standard 0755/0644 modes before UnixFS import.
	stageDir := t.TempDir()
	cfgStageDir := filepath.Join(stageDir, "cfg")
	dlStageDir := filepath.Join(stageDir, "dl")
	for _, rel := range []struct {
		dir  string
		path string
		body string
	}{
		{
			dir:  cfgStageDir,
			path: "buildroot.config",
			body: strings.Join([]string{
				"BR2_x86_64=y",
				"# BR2_REPRODUCIBLE is not set",
				"BR2_LINUX_KERNEL=y",
				"BR2_LINUX_KERNEL_USE_DEFCONFIG=y",
				`BR2_LINUX_KERNEL_DEFCONFIG="x86_64"`,
				"",
			}, "\n"),
		},
		{dir: cfgStageDir, path: "linux.fragment", body: "CONFIG_SPACEWAVE_FRAGMENT_SENTINEL=y\n"},
		{dir: cfgStageDir, path: "ext1/external.desc", body: "name: EXT1\n"},
		{dir: cfgStageDir, path: "ext2/external.desc", body: "name: EXT2\n"},
		{dir: dlStageDir, path: "pkg/archive.tar.gz", body: "offline-payload"},
	} {
		dst := filepath.Join(rel.dir, filepath.FromSlash(rel.path))
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dst, []byte(rel.body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	cfgRef, err := os_build.StoreDirAsUnixFS(h.ctx, h.parentTB.Engine, "os/fixture/parity-cfg", cfgStageDir, ts)
	if err != nil {
		t.Fatal(err)
	}
	dlRef, err := os_build.StoreDirAsUnixFS(h.ctx, h.parentTB.Engine, "os/fixture/parity-dl", dlStageDir, ts)
	if err != nil {
		t.Fatal(err)
	}

	// Execute unmodified PlanWholeBuild defaults (zero custom entrypoints, default resources).
	spec := &os_build.BuildSpec{
		WorkspaceKey:          "os/workspace/parity-skiffos",
		WorkspaceRevision:     1,
		Board:                 "intel/x64",
		Layers:                []string{"intel/x64", "virt/qemu"},
		Mode:                  os_build.BuildModeWhole,
		SpaceID:               skiffosTestSpaceID,
		ToolRoot:              toolRoot,
		BuildrootRevision:     "parity-br-rev",
		BuildrootConfigDigest: "sha256-parity-br",
		LinuxConfigDigest:     "sha256-parity-linux-frag",
		ContainerImageDigest:  toolRoot.Digest,
		BuildEnvDigest:        "parity-env",
		ResolverVersion:       "v1",
		Reproducible:          false,
		RequiredOutputs:       []string{"kernel.elf", "SHA256SUMS", "manifest.json"},
		RequiredImages: []os_build.ImageRequirement{
			{Path: "kernel.elf", Format: os_build.ImageFormatELF, MinBytes: 64},
		},
		Env: map[string]string{
			"BR2_EXTERNAL":  "/tmp/in/cfg/ext1:/tmp/in/cfg/ext2",
			"SW_TARGET_OPT": "-Os -pipe",
		},
		Inputs: []os_build.PinnedInput{
			{Name: "buildroot", SourceKey: "os/fixture/parity-br", RootRef: brRef, Digest: "parity-br-1"},
			{Name: "cfg", SourceKey: "os/fixture/parity-cfg", RootRef: cfgRef, Digest: "parity-cfg-1"},
			{Name: "dl", SourceKey: "os/fixture/parity-dl", RootRef: dlRef, Digest: "parity-dl-1"},
		},
	}
	matInputs, err := h.child.MaterializePinnedInputs(h.ctx, h.parentTB.WorldState, spec.Inputs, ts)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := os_build.PlanWholeBuild(spec, "bwrap-parity-1", h.child.Policy.ChildSpaceID, matInputs)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.runner.Submit(h.ctx, plan, spec.WorkspaceRevision, spec.InputDigest(), ts); err != nil {
		t.Fatal(err)
	}
	snap, err := h.runner.Wait(h.ctx, plan)
	if err != nil || snap.Phase != os_build.PhaseSucceeded || !snap.OutputsVerified {
		t.Fatalf("PP1-PP4 real bwrap parity failed: phase=%s verified=%v err=%v logTail=%q", snap.Phase, snap.OutputsVerified, err, snap.FailureLogTail)
	}

	// Verify compile build.log was bounded from >4.5 MiB down to <=1 MiB while preserving the tail.
	rawLog, err := os_build.ReadBlockOutput(h.ctx, h.child.WorldState, snap.Tasks["compile"].OutputRefs["build.log"])
	if err != nil {
		t.Fatalf("read compile build.log: %v", err)
	}
	if len(rawLog) == 0 || len(rawLog) > 1048576 {
		t.Fatalf("compile build.log size=%d, want 1..1048576", len(rawLog))
	}
	if !strings.Contains(string(rawLog), "PARITY_BUILD_LOG_TAIL_SENTINEL") {
		t.Fatalf("compile build.log missing tail sentinel after bounding")
	}

	// Verify resolved tree carries linux.fragment and preserves BR2_LINUX_KERNEL_USE_DEFCONFIG=y.
	resolvedManifest, err := os_build.InspectUnixFSTree(h.ctx, h.child.WorldState, "resolved", snap.Tasks["solve"].OutputRefs["resolved"])
	if err != nil {
		t.Fatalf("inspect resolved tree: %v", err)
	}
	if _, ok := resolvedManifest.FindEntry("linux.fragment"); !ok {
		t.Fatalf("resolved tree missing linux.fragment")
	}
	if _, ok := resolvedManifest.FindEntry("linux.config"); ok {
		t.Fatalf("resolved tree unexpectedly contains full linux.config when only linux.fragment was pinned")
	}
	t.Logf("REAL BWRAP PP1-PP4 PARITY VERIFIED: build.log=%d bytes images_digest=%s", len(rawLog), snap.Artifacts["images"].Digest[:16])
}
