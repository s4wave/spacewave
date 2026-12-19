package os_build_service_test

import (
	"context"
	"debug/elf"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/aperturerobotics/starpc/srpc"
	resource_space "github.com/s4wave/spacewave/core/resource/space"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	os_build "github.com/s4wave/spacewave/os/build"
	os_build_service "github.com/s4wave/spacewave/os/build/service"
	os_sources "github.com/s4wave/spacewave/os/sources"
	os_workspace "github.com/s4wave/spacewave/os/workspace"
)

// pp8GraphShowInfoJSON is a minimal 2-package Buildroot make show-info graph
// containing a real linux kernel package alongside busybox so graph-mode tests
// exercise verified linux task pkg/linux.config outputs.
var pp8GraphShowInfoJSON = []byte(`{
  "linux": {
    "type": "target",
    "virtual": false,
    "version": "6.12.7",
    "package_dir": "linux",
    "build_dir": "build/linux-6.12.7",
    "dependencies": [],
    "downloads": [{"source": "linux-6.12.7.tar.xz", "uris": ["https://example.invalid/linux-6.12.7.tar.xz"]}]
  },
  "busybox": {
    "type": "target",
    "virtual": false,
    "version": "1.38.0",
    "package_dir": "package/busybox",
    "build_dir": "build/busybox-1.38.0",
    "dependencies": [],
    "downloads": [{"source": "busybox-1.38.0.tar.bz2", "uris": ["https://example.invalid/busybox-1.38.0.tar.bz2"]}]
  }
}`)

// TestPP8GraphModeSpacewaveOSBoardInspectsResolvedKernelConfigAndRoutesRoles
// proves PP8 backend behavior under integrated PP4 (linux.fragment):
//  1. requested kernel/override fragments (cfg/linux.fragment) or pre-build cfg
//     inputs are NEVER treated as proof of built kernel options;
//  2. in BUILD_MODE_GRAPH (no solve task), board inspection proves actual built
//     Linux .config from verified completed Forge task outputs (linux task's
//     pkg/linux.config) and exposes + promotes role:base_root and role:kernel
//     both live and after reconnect;
//  3. in BUILD_MODE_GRAPH, if the actual built linux.config lacks CONFIG_S4FS=y
//     even when kernel/override requested it, the run fails closed;
//  4. in BUILD_MODE_WHOLE, verified solve resolved/linux.config succeeds when
//     images lacks a config, and an actual built images/linux.config overrides
//     a stale solve resolved/linux.config so disabled drivers fail closed.
func TestPP8GraphModeSpacewaveOSBoardInspectsResolvedKernelConfigAndRoutesRoles(t *testing.T) {
	// macOS normally places test directories under /var, which the tool root guard rejects.
	if runtime.GOOS == "darwin" {
		t.Setenv("TMPDIR", "/tmp")
	}

	t.Run("requested_fragment_alone_never_satisfies_driver_checks", func(t *testing.T) {
		// Boot a graph-mode harness where tasks emit NO built linux.config, only bzImage + dummy.ko.
		rt := newScriptedRuntime(func(ctx context.Context, req *forge_sandbox.StartRequest, inMounts map[string]string, outDir string) (int, string, error) {
			if debsDir, ok := inMounts["/tmp/in/debs"]; ok {
				return stageDebianDebsInSandbox(debsDir, outDir)
			}
			return graphBoardBuiltLinuxConfigHandler("6.12.7-spacewave", "", false)(ctx, req, inMounts, outDir)
		})
		h := newServiceHarness(t, rt, nil, false)
		markHarnessToolRoot(t, h)
		client := newGuardedGraphSourcesClient(t, h, &staticShowInfoEvaluator{rawJSON: pp8GraphShowInfoJSON})

		// Seed workspace with kernel/override requesting CONFIG_S4FS=y (emitted as cfg/linux.fragment by PP4).
		brRef := h.seedUnixFSObject("os/sources/buildroot", sampleSourceFS("pp8-frag-only"))
		h.seedDevice("device/pp8-frag-builder", h.approvedTestDevice("worker/pp8-frag-builder"))
		pub, snapFS := buildTestDebianSnapshotFS(t, true)
		snapRef := h.seedUnixFSObject("os/sources/debian-snapshot", snapFS)
		keyRef := h.seedUnixFSObject("os/sources/debian-keyring", withTestMapFSDirs(fstest.MapFS{
			"debian.pub": {Data: pub, Mode: 0o644},
		}))
		ws := buildSpacewaveOSDebianWorkspace(brRef, "os/sources/debian-snapshot", snapRef, "os/sources/debian-keyring", keyRef, 1)
		ws.OverrideFragments = append(ws.OverrideFragments, &os_workspace.WorkspaceOverrideFragment{
			Path: "kernel/override",
			Content: strings.Join([]string{
				"# Linux/x86_64 6.12.7-spacewave Kernel Configuration",
				"CONFIG_S4FS=y",
				"CONFIG_VIRTIO_BLK=y",
				"CONFIG_EXT4_FS=y",
			}, "\n") + "\n",
		})
		h.seedWorkspace("os/workspace/pp8-frag-only", ws)

		// Execute in BUILD_MODE_GRAPH and assert fail-closed RUN_PHASE_FAILED (requested fragment is not proof).
		planResp, err := client.PlanBuild(h.ctx, &os_build_service.PlanBuildRequest{
			WorkspaceKey:    "os/workspace/pp8-frag-only",
			Mode:            os_build_service.BuildMode_BUILD_MODE_GRAPH,
			DeviceKey:       "device/pp8-frag-builder",
			RequiredOutputs: []string{"bzImage", "rootfs.cpio", "manifest.json"},
		})
		if err != nil {
			t.Fatalf("PlanBuild(fragment-only) failed: %v", err)
		}
		if _, err := client.StartBuild(h.ctx, &os_build_service.StartBuildRequest{
			RunId:      planResp.GetSnapshot().GetRunId(),
			PlanDigest: planResp.GetSnapshot().GetPlanDigest(),
		}); err != nil {
			t.Fatalf("StartBuild(fragment-only) failed: %v", err)
		}
		watchCtx, cancel := context.WithTimeout(h.ctx, 30*time.Second)
		defer cancel()
		done := drainWatchToTerminal(t, watchCtx, client, &os_build_service.WatchBuildRunRequest{
			RunId: planResp.GetSnapshot().GetRunId(),
		})
		if done.GetPhase() != os_build_service.RunPhase_RUN_PHASE_FAILED {
			t.Fatalf("expected requested fragment alone to fail closed, got phase=%s reason=%q", done.GetPhase(), done.GetFailureReason())
		}
		if !strings.Contains(strings.ToLower(done.GetFailureReason()), "s4fs") {
			t.Fatalf("expected failure reason mentioning s4fs, got %q", done.GetFailureReason())
		}
	})

	t.Run("graph_mode_verifies_built_linux_pkg_config_and_promotes_roles", func(t *testing.T) {
		// Boot a graph-mode harness where the linux package task emits actual built pkg/linux.config
		// and assemble emits bzImage + dummy.ko (no boot/config-* or linux.config in images/).
		var debianStageJobs atomic.Int32
		builtCfg := strings.Join([]string{
			"# Linux/x86_64 6.12.7-spacewave Kernel Configuration",
			"CONFIG_S4FS=y",
			"CONFIG_VIRTIO_BLK=y",
			"CONFIG_EXT4_FS=y",
		}, "\n") + "\n"
		rt := newScriptedRuntime(func(ctx context.Context, req *forge_sandbox.StartRequest, inMounts map[string]string, outDir string) (int, string, error) {
			if debsDir, ok := inMounts["/tmp/in/debs"]; ok {
				debianStageJobs.Add(1)
				return stageDebianDebsInSandbox(debsDir, outDir)
			}
			return graphBoardBuiltLinuxConfigHandler("6.12.7-spacewave", builtCfg, false)(ctx, req, inMounts, outDir)
		})
		h := newServiceHarness(t, rt, nil, false)
		markHarnessToolRoot(t, h)
		showInfoEval := &staticShowInfoEvaluator{rawJSON: pp8GraphShowInfoJSON}
		client := newGuardedGraphSourcesClient(t, h, showInfoEval)

		// Seed pinned Buildroot source, approved Device, and signed Debian snapshot + keyring.
		brRef := h.seedUnixFSObject("os/sources/buildroot", sampleSourceFS("pp8-graph-board"))
		h.seedDevice("device/pp8-builder", h.approvedTestDevice("worker/pp8-builder"))
		pub, snapFS := buildTestDebianSnapshotFS(t, true)
		snapRef := h.seedUnixFSObject("os/sources/debian-snapshot", snapFS)
		keyRef := h.seedUnixFSObject("os/sources/debian-keyring", withTestMapFSDirs(fstest.MapFS{
			"debian.pub": {Data: pub, Mode: 0o644},
		}))
		ws := buildSpacewaveOSDebianWorkspace(brRef, "os/sources/debian-snapshot", snapRef, "os/sources/debian-keyring", keyRef, 1)
		ws.OverrideFragments = append(ws.OverrideFragments, &os_workspace.WorkspaceOverrideFragment{
			Path:    "kernel/override",
			Content: "CONFIG_S4FS=y\nCONFIG_VIRTIO_BLK=y\nCONFIG_EXT4_FS=y\n",
		})
		h.seedWorkspace("os/workspace/pp8-graph-ok", ws)

		// Plan and execute in BUILD_MODE_GRAPH (no solve task) with explicit promote grants for images and role targets.
		planResp, err := client.PlanBuild(h.ctx, &os_build_service.PlanBuildRequest{
			WorkspaceKey:    "os/workspace/pp8-graph-ok",
			Mode:            os_build_service.BuildMode_BUILD_MODE_GRAPH,
			DeviceKey:       "device/pp8-builder",
			RequiredOutputs: []string{"bzImage", "rootfs.cpio", "manifest.json"},
			PromoteTargets: []string{
				"os/artifacts/pp8-images",
				"os/artifacts/pp8-base-root",
				"os/artifacts/pp8-kernel",
			},
		})
		if err != nil {
			t.Fatalf("PlanBuild(graph SPACEWAVE_OS) failed: %v", err)
		}
		if showInfoEval.calls == 0 {
			t.Fatal("expected graph mode PlanBuild to invoke ShowInfoEvaluator")
		}
		if _, err := client.StartBuild(h.ctx, &os_build_service.StartBuildRequest{
			RunId:      planResp.GetSnapshot().GetRunId(),
			PlanDigest: planResp.GetSnapshot().GetPlanDigest(),
		}); err != nil {
			t.Fatalf("StartBuild(graph SPACEWAVE_OS) failed: %v", err)
		}

		// Wait for terminal success and confirm graph mode had no solve task yet verified all roles.
		watchCtx, cancel := context.WithTimeout(h.ctx, 30*time.Second)
		defer cancel()
		done := drainWatchToTerminal(t, watchCtx, client, &os_build_service.WatchBuildRunRequest{
			RunId: planResp.GetSnapshot().GetRunId(),
		})
		if done.GetPhase() != os_build_service.RunPhase_RUN_PHASE_SUCCEEDED || !done.GetOutputsVerified() {
			t.Fatalf("expected graph SPACEWAVE_OS build to succeed, got phase=%s verified=%v reason=%q", done.GetPhase(), done.GetOutputsVerified(), done.GetFailureReason())
		}
		if debianStageJobs.Load() == 0 {
			t.Fatal("expected Debian provider staging job to run in graph mode")
		}
		for _, task := range done.GetTasks() {
			if task.GetName() == "solve" {
				t.Fatal("expected BUILD_MODE_GRAPH to have no solve task")
			}
		}

		// Confirm BuildRunSnapshot.Artifacts exposes both images and role:* handoff trees.
		artifactNames := make(map[string]struct{}, len(done.GetArtifacts()))
		for _, art := range done.GetArtifacts() {
			artifactNames[art.GetName()] = struct{}{}
		}
		for _, want := range []string{"images", "role:base_root", "role:kernel"} {
			if _, ok := artifactNames[want]; !ok {
				t.Fatalf("expected artifact %q in BuildRunSnapshot.Artifacts, got %v", want, artifactNames)
			}
		}

		// Inspect and promote role:base_root and role:kernel to their granted parent keys, and reject ungranted keys.
		for _, tc := range []struct {
			artifact string
			target   string
		}{
			{artifact: "role:base_root", target: "os/artifacts/pp8-base-root"},
			{artifact: "role:kernel", target: "os/artifacts/pp8-kernel"},
		} {
			insp, ierr := client.InspectArtifactTree(h.ctx, &os_build_service.InspectArtifactTreeRequest{
				RunId:        done.GetRunId(),
				ArtifactName: tc.artifact,
			})
			if ierr != nil {
				t.Fatalf("InspectArtifactTree(%s) failed: %v", tc.artifact, ierr)
			}
			if !insp.GetVerified() || insp.GetManifest().GetEntryCount() == 0 {
				t.Fatalf("expected verified non-empty manifest for %s, got verified=%v count=%d", tc.artifact, insp.GetVerified(), insp.GetManifest().GetEntryCount())
			}
			prom, perr := client.PromoteArtifact(h.ctx, &os_build_service.PromoteArtifactRequest{
				RunId:           done.GetRunId(),
				ArtifactName:    tc.artifact,
				TargetObjectKey: tc.target,
			})
			if perr != nil {
				t.Fatalf("PromoteArtifact(%s -> %s) failed: %v", tc.artifact, tc.target, perr)
			}
			if prom.GetRootRef() == "" || prom.GetManifestDigest() == "" {
				t.Fatalf("expected promoted RootRef and ManifestDigest for %s, got %+v", tc.artifact, prom)
			}
		}
		if _, err := client.PromoteArtifact(h.ctx, &os_build_service.PromoteArtifactRequest{
			RunId:           done.GetRunId(),
			ArtifactName:    "role:base_root",
			TargetObjectKey: "os/artifacts/ungranted-role",
		}); err == nil {
			t.Fatal("expected PromoteArtifact to reject ungranted parent target for role:base_root")
		}

		// Reconnect through a fresh OSBuildService instance using ChildSpaceId and verify role:base_root still inspects and promotes.
		reconnected := newGuardedGraphSourcesClient(t, h, showInfoEval)
		reInsp, err := reconnected.InspectArtifactTree(h.ctx, &os_build_service.InspectArtifactTreeRequest{
			RunId:        done.GetRunId(),
			ChildSpaceId: done.GetChildSpaceId(),
			ArtifactName: "role:base_root",
		})
		if err != nil {
			t.Fatalf("reconnected InspectArtifactTree(role:base_root) failed: %v", err)
		}
		if !reInsp.GetVerified() || reInsp.GetManifest().GetEntryCount() == 0 {
			t.Fatalf("expected verified non-empty reconnected role:base_root manifest, got verified=%v count=%d", reInsp.GetVerified(), reInsp.GetManifest().GetEntryCount())
		}
		reProm, err := reconnected.PromoteArtifact(h.ctx, &os_build_service.PromoteArtifactRequest{
			RunId:           done.GetRunId(),
			ChildSpaceId:    done.GetChildSpaceId(),
			ArtifactName:    "role:base_root",
			TargetObjectKey: "os/artifacts/pp8-base-root",
		})
		if err != nil {
			t.Fatalf("reconnected PromoteArtifact(role:base_root) failed: %v", err)
		}
		if reProm.GetRootRef() == "" {
			t.Fatal("expected non-empty RootRef from reconnected role:base_root promotion")
		}
	})

	t.Run("graph_mode_fails_closed_when_built_linux_pkg_config_lacks_s4fs", func(t *testing.T) {
		// Actual built pkg/linux.config disables CONFIG_S4FS even though workspace kernel/override requests it.
		builtMissingS4FS := strings.Join([]string{
			"# Linux/x86_64 6.12.7-spacewave Kernel Configuration",
			"# CONFIG_S4FS is not set",
			"CONFIG_VIRTIO_BLK=y",
			"CONFIG_EXT4_FS=y",
		}, "\n") + "\n"
		rt := newScriptedRuntime(func(ctx context.Context, req *forge_sandbox.StartRequest, inMounts map[string]string, outDir string) (int, string, error) {
			if debsDir, ok := inMounts["/tmp/in/debs"]; ok {
				return stageDebianDebsInSandbox(debsDir, outDir)
			}
			return graphBoardBuiltLinuxConfigHandler("6.12.7-spacewave", builtMissingS4FS, false)(ctx, req, inMounts, outDir)
		})
		h := newServiceHarness(t, rt, nil, false)
		markHarnessToolRoot(t, h)
		client := newGuardedGraphSourcesClient(t, h, &staticShowInfoEvaluator{rawJSON: pp8GraphShowInfoJSON})

		// Seed workspace requesting CONFIG_S4FS=y via kernel/override.
		brRef := h.seedUnixFSObject("os/sources/buildroot", sampleSourceFS("pp8-graph-fail"))
		h.seedDevice("device/pp8-fail-builder", h.approvedTestDevice("worker/pp8-fail-builder"))
		pub, snapFS := buildTestDebianSnapshotFS(t, true)
		snapRef := h.seedUnixFSObject("os/sources/debian-snapshot", snapFS)
		keyRef := h.seedUnixFSObject("os/sources/debian-keyring", withTestMapFSDirs(fstest.MapFS{
			"debian.pub": {Data: pub, Mode: 0o644},
		}))
		ws := buildSpacewaveOSDebianWorkspace(brRef, "os/sources/debian-snapshot", snapRef, "os/sources/debian-keyring", keyRef, 1)
		ws.OverrideFragments = append(ws.OverrideFragments, &os_workspace.WorkspaceOverrideFragment{
			Path:    "kernel/override",
			Content: "CONFIG_S4FS=y\nCONFIG_VIRTIO_BLK=y\nCONFIG_EXT4_FS=y\n",
		})
		h.seedWorkspace("os/workspace/pp8-graph-missing-s4fs", ws)

		// Execute in graph mode and assert fail-closed RUN_PHASE_FAILED mentioning s4fs.
		planResp, err := client.PlanBuild(h.ctx, &os_build_service.PlanBuildRequest{
			WorkspaceKey:    "os/workspace/pp8-graph-missing-s4fs",
			Mode:            os_build_service.BuildMode_BUILD_MODE_GRAPH,
			DeviceKey:       "device/pp8-fail-builder",
			RequiredOutputs: []string{"bzImage", "rootfs.cpio", "manifest.json"},
		})
		if err != nil {
			t.Fatalf("PlanBuild failed: %v", err)
		}
		if _, err := client.StartBuild(h.ctx, &os_build_service.StartBuildRequest{
			RunId:      planResp.GetSnapshot().GetRunId(),
			PlanDigest: planResp.GetSnapshot().GetPlanDigest(),
		}); err != nil {
			t.Fatalf("StartBuild failed: %v", err)
		}
		watchCtx, cancel := context.WithTimeout(h.ctx, 30*time.Second)
		defer cancel()
		done := drainWatchToTerminal(t, watchCtx, client, &os_build_service.WatchBuildRunRequest{
			RunId: planResp.GetSnapshot().GetRunId(),
		})
		if done.GetPhase() != os_build_service.RunPhase_RUN_PHASE_FAILED {
			t.Fatalf("expected RUN_PHASE_FAILED when built linux.config lacks CONFIG_S4FS=y, got phase=%s reason=%q", done.GetPhase(), done.GetFailureReason())
		}
		if !strings.Contains(strings.ToLower(done.GetFailureReason()), "s4fs") {
			t.Fatalf("expected failure reason mentioning s4fs, got %q", done.GetFailureReason())
		}
	})

	t.Run("whole_mode_verifies_built_linux_config_and_ignores_stale_solve_config", func(t *testing.T) {
		// Subcase A: whole mode where solve emits resolved/linux.config and images has no config file.
		rtOK := newScriptedRuntime(func(ctx context.Context, req *forge_sandbox.StartRequest, inMounts map[string]string, outDir string) (int, string, error) {
			if debsDir, ok := inMounts["/tmp/in/debs"]; ok {
				return stageDebianDebsInSandbox(debsDir, outDir)
			}
			return wholeSolveAndBuiltLinuxConfigHandler("6.12.7-spacewave", "")(ctx, req, inMounts, outDir)
		})
		hOK := newServiceHarness(t, rtOK, nil, false)
		markHarnessToolRoot(t, hOK)
		clientOK := newGuardedGraphSourcesClient(t, hOK, nil)

		brRef := hOK.seedUnixFSObject("os/sources/buildroot", sampleSourceFS("pp8-whole-resolved"))
		hOK.seedDevice("device/pp8-whole-builder", hOK.approvedTestDevice("worker/pp8-whole-builder"))
		pub, snapFS := buildTestDebianSnapshotFS(t, true)
		snapRef := hOK.seedUnixFSObject("os/sources/debian-snapshot", snapFS)
		keyRef := hOK.seedUnixFSObject("os/sources/debian-keyring", withTestMapFSDirs(fstest.MapFS{
			"debian.pub": {Data: pub, Mode: 0o644},
		}))
		ws := buildSpacewaveOSDebianWorkspace(brRef, "os/sources/debian-snapshot", snapRef, "os/sources/debian-keyring", keyRef, 1)
		hOK.seedWorkspace("os/workspace/pp8-whole-ok", ws)

		planResp, err := clientOK.PlanBuild(hOK.ctx, &os_build_service.PlanBuildRequest{
			WorkspaceKey:    "os/workspace/pp8-whole-ok",
			Mode:            os_build_service.BuildMode_BUILD_MODE_WHOLE,
			DeviceKey:       "device/pp8-whole-builder",
			RequiredOutputs: []string{"bzImage", "rootfs.cpio", "manifest.json"},
			PromoteTargets:  []string{"os/artifacts/pp8-whole-base-root"},
		})
		if err != nil {
			t.Fatalf("PlanBuild(whole SPACEWAVE_OS) failed: %v", err)
		}
		if _, err := clientOK.StartBuild(hOK.ctx, &os_build_service.StartBuildRequest{
			RunId:      planResp.GetSnapshot().GetRunId(),
			PlanDigest: planResp.GetSnapshot().GetPlanDigest(),
		}); err != nil {
			t.Fatalf("StartBuild(whole SPACEWAVE_OS) failed: %v", err)
		}
		watchCtx, cancel := context.WithTimeout(hOK.ctx, 30*time.Second)
		defer cancel()
		done := drainWatchToTerminal(t, watchCtx, clientOK, &os_build_service.WatchBuildRunRequest{
			RunId: planResp.GetSnapshot().GetRunId(),
		})
		if done.GetPhase() != os_build_service.RunPhase_RUN_PHASE_SUCCEEDED || !done.GetOutputsVerified() {
			t.Fatalf("expected whole SPACEWAVE_OS build to succeed via solve resolved/linux.config, got phase=%s verified=%v reason=%q", done.GetPhase(), done.GetOutputsVerified(), done.GetFailureReason())
		}
		if _, err := clientOK.PromoteArtifact(hOK.ctx, &os_build_service.PromoteArtifactRequest{
			RunId:           done.GetRunId(),
			ArtifactName:    "role:base_root",
			TargetObjectKey: "os/artifacts/pp8-whole-base-root",
		}); err != nil {
			t.Fatalf("whole-mode PromoteArtifact(role:base_root) failed: %v", err)
		}

		// Subcase B: built images/linux.config disables CONFIG_S4FS; stale solve resolved/linux.config must NOT backfill it.
		builtNoS4FS := strings.Join([]string{
			"# Linux/x86_64 6.12.7-spacewave Kernel Configuration",
			"# CONFIG_S4FS is not set",
			"CONFIG_VIRTIO_BLK=y",
			"CONFIG_EXT4_FS=y",
		}, "\n") + "\n"
		rtOverride := newScriptedRuntime(func(ctx context.Context, req *forge_sandbox.StartRequest, inMounts map[string]string, outDir string) (int, string, error) {
			if debsDir, ok := inMounts["/tmp/in/debs"]; ok {
				return stageDebianDebsInSandbox(debsDir, outDir)
			}
			return wholeSolveAndBuiltLinuxConfigHandler("6.12.7-spacewave", builtNoS4FS)(ctx, req, inMounts, outDir)
		})
		hOver := newServiceHarness(t, rtOverride, nil, false)
		markHarnessToolRoot(t, hOver)
		clientOver := newGuardedGraphSourcesClient(t, hOver, nil)
		brRef2 := hOver.seedUnixFSObject("os/sources/buildroot", sampleSourceFS("pp8-whole-override"))
		hOver.seedDevice("device/pp8-whole-override", hOver.approvedTestDevice("worker/pp8-whole-override"))
		pub2, snapFS2 := buildTestDebianSnapshotFS(t, true)
		snapRef2 := hOver.seedUnixFSObject("os/sources/debian-snapshot", snapFS2)
		keyRef2 := hOver.seedUnixFSObject("os/sources/debian-keyring", withTestMapFSDirs(fstest.MapFS{
			"debian.pub": {Data: pub2, Mode: 0o644},
		}))
		hOver.seedWorkspace("os/workspace/pp8-whole-override", buildSpacewaveOSDebianWorkspace(brRef2, "os/sources/debian-snapshot", snapRef2, "os/sources/debian-keyring", keyRef2, 1))

		planOver, err := clientOver.PlanBuild(hOver.ctx, &os_build_service.PlanBuildRequest{
			WorkspaceKey:    "os/workspace/pp8-whole-override",
			Mode:            os_build_service.BuildMode_BUILD_MODE_WHOLE,
			DeviceKey:       "device/pp8-whole-override",
			RequiredOutputs: []string{"bzImage", "rootfs.cpio", "manifest.json"},
		})
		if err != nil {
			t.Fatalf("PlanBuild(whole override) failed: %v", err)
		}
		if _, err := clientOver.StartBuild(hOver.ctx, &os_build_service.StartBuildRequest{
			RunId:      planOver.GetSnapshot().GetRunId(),
			PlanDigest: planOver.GetSnapshot().GetPlanDigest(),
		}); err != nil {
			t.Fatalf("StartBuild(whole override) failed: %v", err)
		}
		watchCtx2, cancel2 := context.WithTimeout(hOver.ctx, 30*time.Second)
		defer cancel2()
		doneOver := drainWatchToTerminal(t, watchCtx2, clientOver, &os_build_service.WatchBuildRunRequest{
			RunId: planOver.GetSnapshot().GetRunId(),
		})
		if doneOver.GetPhase() != os_build_service.RunPhase_RUN_PHASE_FAILED {
			t.Fatalf("expected built images/linux.config lacking s4fs to fail closed despite solve config, got phase=%s reason=%q", doneOver.GetPhase(), doneOver.GetFailureReason())
		}
		if !strings.Contains(strings.ToLower(doneOver.GetFailureReason()), "s4fs") {
			t.Fatalf("expected failure reason mentioning s4fs, got %q", doneOver.GetFailureReason())
		}
	})
}

// graphBoardBuiltLinuxConfigHandler executes graph package and assemble steps,
// optionally emitting actual built pkg/linux.config on the linux package step
// (and optionally copying it into images/ when emitInImages is true).
func graphBoardBuiltLinuxConfigHandler(kernelRelease, builtLinuxConfig string, emitInImages bool) scriptedHandler {
	return func(ctx context.Context, req *forge_sandbox.StartRequest, inMounts map[string]string, outDir string) (int, string, error) {
		// Delegate package and base assemble steps to defaultWholeScriptedHandler.
		code, logs, err := defaultWholeScriptedHandler(ctx, req, inMounts, outDir)
		if err != nil || code != 0 {
			return code, logs, err
		}

		// Emit actual built linux.config on the linux package task output when configured.
		if req.Spec.GetEnv()["SW_STEP"] == "package" && req.Spec.GetEnv()["SW_PKG_NAME"] == "linux" && builtLinuxConfig != "" {
			if err := os.WriteFile(filepath.Join(outDir, "pkg", "linux.config"), []byte(builtLinuxConfig), 0o644); err != nil {
				return 1, "", err
			}
		}

		// Augment assemble's /tmp/out/images with a valid bzImage, modules.order, and dummy.ko.
		imagesDir := filepath.Join(outDir, "images")
		if _, statErr := os.Stat(imagesDir); statErr != nil {
			return code, logs, nil
		}
		if err := os.WriteFile(filepath.Join(imagesDir, "bzImage"), makeValidTestBzImage([]byte("graph-bzimage")), 0o644); err != nil {
			return 1, "", err
		}
		if emitInImages && builtLinuxConfig != "" {
			if err := os.WriteFile(filepath.Join(imagesDir, "linux.config"), []byte(builtLinuxConfig), 0o644); err != nil {
				return 1, "", err
			}
		}
		modDir := filepath.Join(imagesDir, "lib", "modules", kernelRelease)
		if err := os.MkdirAll(modDir, 0o755); err != nil {
			return 1, "", err
		}
		if err := os.WriteFile(filepath.Join(modDir, "modules.order"), []byte("kernel/fs/ext4/ext4.ko\n"), 0o644); err != nil {
			return 1, "", err
		}
		koPath := filepath.Join(modDir, "kernel", "drivers", "dummy.ko")
		if err := os.MkdirAll(filepath.Dir(koPath), 0o755); err != nil {
			return 1, "", err
		}
		if err := os.WriteFile(koPath, makeTestKernelModuleELF64(elf.EM_X86_64, kernelRelease), 0o644); err != nil {
			return 1, "", err
		}
		return 0, "graph board assemble ok", nil
	}
}

// wholeSolveAndBuiltLinuxConfigHandler emits resolved/linux.config (and a Buildroot
// .config that must be ignored) during solve, and optionally writes builtImagesLinuxConfig
// into images/linux.config during assemble.
func wholeSolveAndBuiltLinuxConfigHandler(kernelRelease, builtImagesLinuxConfig string) scriptedHandler {
	return func(ctx context.Context, req *forge_sandbox.StartRequest, inMounts map[string]string, outDir string) (int, string, error) {
		// Delegate base whole-mode steps, then augment solve's resolved/ and assemble's images/.
		code, logs, err := graphBoardBuiltLinuxConfigHandler(kernelRelease, builtImagesLinuxConfig, builtImagesLinuxConfig != "")(ctx, req, inMounts, outDir)
		if err != nil || code != 0 {
			return code, logs, err
		}
		if req.Spec.GetEnv()["SW_STEP"] == "solve" {
			resolvedDir := filepath.Join(outDir, "resolved")
			if err := os.WriteFile(filepath.Join(resolvedDir, ".config"), []byte("# Buildroot 2025.02 Configuration\nBR2_x86_64=y\n"), 0o644); err != nil {
				return 1, "", err
			}
			linuxCfg := strings.Join([]string{
				"# Linux/x86_64 " + kernelRelease + " Kernel Configuration",
				"CONFIG_S4FS=y",
				"CONFIG_VIRTIO_BLK=y",
				"CONFIG_EXT4_FS=y",
			}, "\n") + "\n"
			if err := os.WriteFile(filepath.Join(resolvedDir, "linux.config"), []byte(linuxCfg), 0o644); err != nil {
				return 1, "", err
			}
		}
		return 0, logs, nil
	}
}

// markHarnessToolRoot writes the trusted toolroot marker and recomputes h.toolRoot.Digest.
func markHarnessToolRoot(t *testing.T, h *serviceHarness) {
	t.Helper()
	if err := os_sources.WriteToolRootMarker(h.toolRoot.HostPath); err != nil {
		t.Fatalf("WriteToolRootMarker: %v", err)
	}
	markedDigest, err := os_build.ComputeToolRootDigest(h.toolRoot.HostPath)
	if err != nil {
		t.Fatalf("ComputeToolRootDigest: %v", err)
	}
	h.toolRoot.Digest = markedDigest
}

// newGuardedGraphSourcesClient registers an OSBuildService on h's parent Space
// with both an explicit TrustedToolRootGuard and a graph ShowInfoEvaluator.
func newGuardedGraphSourcesClient(
	t *testing.T,
	h *serviceHarness,
	eval os_build_service.ShowInfoEvaluator,
) os_build_service.SRPCOSBuildServiceClient {
	// Wire SpaceRegistrarConfig with SourcesToolRootGuard and ShowInfoEvaluatorFactory.
	t.Helper()
	guard := os_sources.NewTrustedToolRootGuard(filepath.Dir(h.toolRoot.HostPath))
	unreg := resource_space.RegisterSpaceServiceRegistrar(
		os_build_service.NewSpaceServiceRegistrar(os_build_service.SpaceRegistrarConfig{
			Runtime:               h.runtime,
			Consent:               h.consent,
			DefaultBuildEnvDigest: "env-digest-test-v1",
			ToolRoot:              h.toolRoot,
			SourcesToolRootGuard:  guard,
			ShowInfoEvaluatorFactory: func(_ *resource_space.SpaceResource) os_build_service.ShowInfoEvaluator {
				return eval
			},
			Now: func() time.Time { return time.Unix(1700000100, 0).UTC() },
		}),
	)
	t.Cleanup(unreg)
	res := resource_space.NewSpaceResourceWithSessionPeerID(
		h.tb.Logger,
		h.tb.Bus,
		h.parentSpace,
		h.tb.Volume.GetPeerID().String(),
	)
	return os_build_service.NewSRPCOSBuildServiceClient(srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(res.GetMux()))))
}

// TestPP8ReconnectRoleMetadataAndPromoteTargets verifies that:
//  1. BuildRunSnapshot.promote_targets exposes granted copy targets on live
//     and reconnected snapshots while server-side PromoteArtifact still enforces
//     persisted BuildRunRecord.promote_targets fail-closed;
//  2. persisted handoff role outputs carry authoritative per-role UnixFS
//     entry_count, total_bytes, and digest matching live snapshots and
//     InspectArtifactTree (never 0 files / 0 B or a shared handoff digest);
//  3. legacy records lacking per-role digest/count/size still derive real
//     values from actual UnixFS verification on reconnect;
//  4. tampered/mismatched persisted per-role metadata fails closed on reconnect.
func TestPP8ReconnectRoleMetadataAndPromoteTargets(t *testing.T) {
	// macOS normally places test directories under /var, which the tool root guard rejects.
	if runtime.GOOS == "darwin" {
		t.Setenv("TMPDIR", "/tmp")
	}

	// Boot a real SPACEWAVE_OS harness in graph mode with built linux pkg/linux.config.
	builtCfg := strings.Join([]string{
		"# Linux/x86_64 6.12.7-spacewave Kernel Configuration",
		"CONFIG_S4FS=y",
		"CONFIG_VIRTIO_BLK=y",
		"CONFIG_EXT4_FS=y",
	}, "\n") + "\n"
	rt := newScriptedRuntime(func(ctx context.Context, req *forge_sandbox.StartRequest, inMounts map[string]string, outDir string) (int, string, error) {
		if debsDir, ok := inMounts["/tmp/in/debs"]; ok {
			return stageDebianDebsInSandbox(debsDir, outDir)
		}
		return graphBoardBuiltLinuxConfigHandler("6.12.7-spacewave", builtCfg, false)(ctx, req, inMounts, outDir)
	})
	h := newServiceHarness(t, rt, nil, false)
	markHarnessToolRoot(t, h)
	eval := &staticShowInfoEvaluator{rawJSON: pp8GraphShowInfoJSON}
	client := newGuardedGraphSourcesClient(t, h, eval)

	// Seed pinned sources and workspace, then plan with explicit sorted promote_targets.
	brRef := h.seedUnixFSObject("os/sources/buildroot", sampleSourceFS("pp8-reconnect-board"))
	h.seedDevice("device/pp8-reconn-builder", h.approvedTestDevice("worker/pp8-reconn-builder"))
	pub, snapFS := buildTestDebianSnapshotFS(t, true)
	snapRef := h.seedUnixFSObject("os/sources/debian-snapshot", snapFS)
	keyRef := h.seedUnixFSObject("os/sources/debian-keyring", withTestMapFSDirs(fstest.MapFS{
		"debian.pub": {Data: pub, Mode: 0o644},
	}))
	ws := buildSpacewaveOSDebianWorkspace(brRef, "os/sources/debian-snapshot", snapRef, "os/sources/debian-keyring", keyRef, 1)
	h.seedWorkspace("os/workspace/pp8-reconnect", ws)

	wantPromoteTargets := []string{
		"os/artifacts/pp8-reconn-base-root",
		"os/artifacts/pp8-reconn-images",
		"os/artifacts/pp8-reconn-kernel",
	}
	planResp, err := client.PlanBuild(h.ctx, &os_build_service.PlanBuildRequest{
		WorkspaceKey:    "os/workspace/pp8-reconnect",
		Mode:            os_build_service.BuildMode_BUILD_MODE_GRAPH,
		DeviceKey:       "device/pp8-reconn-builder",
		RequiredOutputs: []string{"bzImage", "rootfs.cpio", "manifest.json"},
		PromoteTargets: []string{
			"os/artifacts/pp8-reconn-kernel",
			"os/artifacts/pp8-reconn-images",
			"os/artifacts/pp8-reconn-base-root",
		},
	})
	if err != nil {
		t.Fatalf("PlanBuild failed: %v", err)
	}
	if !slices.Equal(planResp.GetSnapshot().GetPromoteTargets(), wantPromoteTargets) {
		t.Fatalf("PlanBuild snapshot promote_targets=%v, want %v", planResp.GetSnapshot().GetPromoteTargets(), wantPromoteTargets)
	}

	// Execute to terminal SUCCEEDED and record authoritative live per-role summaries.
	if _, err := client.StartBuild(h.ctx, &os_build_service.StartBuildRequest{
		RunId:      planResp.GetSnapshot().GetRunId(),
		PlanDigest: planResp.GetSnapshot().GetPlanDigest(),
	}); err != nil {
		t.Fatalf("StartBuild failed: %v", err)
	}
	wCtx, cancelW := context.WithTimeout(h.ctx, 30*time.Second)
	liveDone := drainWatchToTerminal(t, wCtx, client, &os_build_service.WatchBuildRunRequest{
		RunId: planResp.GetSnapshot().GetRunId(),
	})
	cancelW()
	if liveDone.GetPhase() != os_build_service.RunPhase_RUN_PHASE_SUCCEEDED || !liveDone.GetOutputsVerified() {
		t.Fatalf("expected live SUCCEEDED, got phase=%s verified=%v reason=%q", liveDone.GetPhase(), liveDone.GetOutputsVerified(), liveDone.GetFailureReason())
	}
	if !slices.Equal(liveDone.GetPromoteTargets(), wantPromoteTargets) {
		t.Fatalf("live terminal snapshot promote_targets=%v, want %v", liveDone.GetPromoteTargets(), wantPromoteTargets)
	}

	// Verify live role:* artifacts have non-zero counts/bytes, distinct digests, and match InspectArtifactTree.
	liveRoles := make(map[string]*os_build_service.ArtifactTreeManifest)
	for _, art := range liveDone.GetArtifacts() {
		if !strings.HasPrefix(art.GetName(), "role:") {
			continue
		}
		if art.GetEntryCount() == 0 || art.GetTotalBytes() == 0 || art.GetDigest() == "" {
			t.Fatalf("live role %q missing UnixFS summary: entries=%d bytes=%d digest=%q", art.GetName(), art.GetEntryCount(), art.GetTotalBytes(), art.GetDigest())
		}
		insp, ierr := client.InspectArtifactTree(h.ctx, &os_build_service.InspectArtifactTreeRequest{
			RunId:        liveDone.GetRunId(),
			ArtifactName: art.GetName(),
		})
		if ierr != nil {
			t.Fatalf("InspectArtifactTree(%s) failed: %v", art.GetName(), ierr)
		}
		m := insp.GetManifest()
		if m.GetEntryCount() != art.GetEntryCount() || m.GetTotalBytes() != art.GetTotalBytes() || m.GetDigest() != art.GetDigest() {
			t.Fatalf("live snapshot vs InspectArtifactTree mismatch for %s: snap=(%d,%d,%s) insp=(%d,%d,%s)",
				art.GetName(), art.GetEntryCount(), art.GetTotalBytes(), art.GetDigest(),
				m.GetEntryCount(), m.GetTotalBytes(), m.GetDigest())
		}
		liveRoles[art.GetName()] = art
	}
	if liveRoles["role:base_root"] == nil || liveRoles["role:kernel"] == nil {
		t.Fatalf("expected role:base_root and role:kernel in live artifacts, got %v", liveRoles)
	}
	if liveRoles["role:base_root"].GetDigest() == liveRoles["role:kernel"].GetDigest() {
		t.Fatalf("expected distinct per-role digests for role:base_root and role:kernel, both got %q", liveRoles["role:base_root"].GetDigest())
	}

	// 1. Reconnect via a fresh OSBuildService and verify exact per-role metadata and promote_targets parity.
	restarted := newGuardedGraphSourcesClient(t, h, eval)
	rCtx, cancelR := context.WithTimeout(h.ctx, 15*time.Second)
	reconn := drainWatchToTerminal(t, rCtx, restarted, &os_build_service.WatchBuildRunRequest{
		RunId:        liveDone.GetRunId(),
		ChildSpaceId: liveDone.GetChildSpaceId(),
	})
	cancelR()
	if reconn.GetPhase() != os_build_service.RunPhase_RUN_PHASE_SUCCEEDED || !reconn.GetOutputsVerified() {
		t.Fatalf("expected reconnected SUCCEEDED, got phase=%s verified=%v reason=%q", reconn.GetPhase(), reconn.GetOutputsVerified(), reconn.GetFailureReason())
	}
	if !slices.Equal(reconn.GetPromoteTargets(), wantPromoteTargets) {
		t.Fatalf("reconnected snapshot promote_targets=%v, want %v", reconn.GetPromoteTargets(), wantPromoteTargets)
	}
	assertReconnectedRoleParity(t, liveRoles, reconn.GetArtifacts())

	// Confirm server-side PromoteArtifact guard still refuses ungranted targets on reconnect.
	if _, err := restarted.PromoteArtifact(h.ctx, &os_build_service.PromoteArtifactRequest{
		RunId:           liveDone.GetRunId(),
		ChildSpaceId:    liveDone.GetChildSpaceId(),
		ArtifactName:    "role:base_root",
		TargetObjectKey: "os/artifacts/pp8-reconn-ungranted",
	}); err == nil {
		t.Fatal("expected reconnected PromoteArtifact to reject ungranted target")
	}

	// 2. Simulate a legacy BuildRunRecord without persisted per-role digest/count/size; actual UnixFS verification must still restore exact values.
	mutateChildRunRecord(t, h, liveDone.GetChildSpaceId(), liveDone.GetRunId(), func(rec *os_build_service.BuildRunRecord) {
		for _, out := range rec.HandoffOutputs {
			out.EntryCount = 0
			out.TotalBytes = 0
			out.Digest = ""
		}
	})
	restartedLegacy := newGuardedGraphSourcesClient(t, h, eval)
	lCtx, cancelL := context.WithTimeout(h.ctx, 15*time.Second)
	legacyReconn := drainWatchToTerminal(t, lCtx, restartedLegacy, &os_build_service.WatchBuildRunRequest{
		RunId:        liveDone.GetRunId(),
		ChildSpaceId: liveDone.GetChildSpaceId(),
	})
	cancelL()
	assertReconnectedRoleParity(t, liveRoles, legacyReconn.GetArtifacts())

	// 3. Tamper with persisted per-role digest; reconnect WatchBuildRun, InspectArtifactTree, and PromoteArtifact must fail closed.
	mutateChildRunRecord(t, h, liveDone.GetChildSpaceId(), liveDone.GetRunId(), func(rec *os_build_service.BuildRunRecord) {
		if len(rec.HandoffOutputs) > 0 {
			rec.HandoffOutputs[0].Digest = strings.Repeat("0", 64)
		}
	})
	restartedTampered := newGuardedGraphSourcesClient(t, h, eval)
	if _, err := restartedTampered.InspectArtifactTree(h.ctx, &os_build_service.InspectArtifactTreeRequest{
		RunId:        liveDone.GetRunId(),
		ChildSpaceId: liveDone.GetChildSpaceId(),
		ArtifactName: "role:base_root",
	}); err == nil {
		t.Fatal("expected tampered persisted role digest to fail closed on InspectArtifactTree")
	}
	if _, err := restartedTampered.PromoteArtifact(h.ctx, &os_build_service.PromoteArtifactRequest{
		RunId:           liveDone.GetRunId(),
		ChildSpaceId:    liveDone.GetChildSpaceId(),
		ArtifactName:    "role:base_root",
		TargetObjectKey: "os/artifacts/pp8-reconn-base-root",
	}); err == nil {
		t.Fatal("expected tampered persisted role digest to fail closed on PromoteArtifact")
	}
	tCtx, cancelT := context.WithTimeout(h.ctx, 10*time.Second)
	defer cancelT()
	strm, err := restartedTampered.WatchBuildRun(tCtx, &os_build_service.WatchBuildRunRequest{
		RunId:        liveDone.GetRunId(),
		ChildSpaceId: liveDone.GetChildSpaceId(),
	})
	if err == nil {
		if _, recvErr := strm.Recv(); recvErr == nil {
			t.Fatal("expected tampered persisted role digest to fail closed on WatchBuildRun")
		}
	}
}

// assertReconnectedRoleParity checks that every live role:* artifact appears on
// got with identical EntryCount, TotalBytes, and Digest.
func assertReconnectedRoleParity(
	t *testing.T,
	want map[string]*os_build_service.ArtifactTreeManifest,
	got []*os_build_service.ArtifactTreeManifest,
) {
	// Index reconnected artifacts by name and compare every expected role:* entry.
	t.Helper()
	byName := make(map[string]*os_build_service.ArtifactTreeManifest, len(got))
	for _, art := range got {
		byName[art.GetName()] = art
	}
	for name, w := range want {
		g := byName[name]
		if g == nil {
			t.Fatalf("reconnected snapshot missing role artifact %q", name)
		}
		if g.GetEntryCount() != w.GetEntryCount() || g.GetTotalBytes() != w.GetTotalBytes() || g.GetDigest() != w.GetDigest() {
			t.Fatalf("reconnected role %q mismatch: got=(entries=%d,bytes=%d,digest=%s) want=(entries=%d,bytes=%d,digest=%s)",
				name, g.GetEntryCount(), g.GetTotalBytes(), g.GetDigest(),
				w.GetEntryCount(), w.GetTotalBytes(), w.GetDigest())
		}
	}
}
