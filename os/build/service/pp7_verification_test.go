package os_build_service_test

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	os_build_service "github.com/s4wave/spacewave/os/build/service"
	os_workspace "github.com/s4wave/spacewave/os/workspace"
)

// TestPP7DefaultGraphModeRejectsStubOrCorruptImagesLiveAndReconnect proves
// that BUILD_MODE_GRAPH with empty RequiredOutputs enforces board-aware
// primary image requirements and non-stub byte floors both live and across a
// full Service restart/reconnect (never reporting false RUN_PHASE_SUCCEEDED).
func TestPP7DefaultGraphModeRejectsStubOrCorruptImagesLiveAndReconnect(t *testing.T) {
	// Exercise stub bzImage, 6-byte "070701" stub rootfs.cpio, and omitted bzImage.
	cases := []struct {
		name              string
		writeAssemble     func(outDir string) error
		wantReasonContain string
	}{
		{
			name: "stub_bzImage_rejected_live_and_reconnect",
			writeAssemble: func(outDir string) error {
				if err := os.WriteFile(filepath.Join(outDir, "images", "bzImage"), []byte("stub\x00\x00"), 0o644); err != nil {
					return err
				}
				return os.WriteFile(filepath.Join(outDir, "images", "rootfs.cpio"), makeValidTestRootfsCpio("PP7-VALID-ROOTFS"), 0o644)
			},
			wantReasonContain: "bzImage",
		},
		{
			name: "stub_6byte_rootfs_cpio_rejected_live_and_reconnect",
			writeAssemble: func(outDir string) error {
				if err := os.WriteFile(filepath.Join(outDir, "images", "bzImage"), makeValidTestBzImage([]byte("PP7-VALID-KERNEL")), 0o644); err != nil {
					return err
				}
				// 6-byte magic-only stub that previously passed MinBytes: 6.
				return os.WriteFile(filepath.Join(outDir, "images", "rootfs.cpio"), []byte("070701"), 0o644)
			},
			wantReasonContain: "rootfs.cpio",
		},
		{
			name: "missing_bzImage_in_graph_mode_rejected",
			writeAssemble: func(outDir string) error {
				return os.WriteFile(filepath.Join(outDir, "images", "rootfs.cpio"), makeValidTestRootfsCpio("PP7-ONLY-ROOTFS"), 0o644)
			},
			wantReasonContain: "bzImage",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Assemble a custom scripted handler injecting tc's stub/missing graph output.
			handler := func(
				ctx context.Context,
				req *forge_sandbox.StartRequest,
				inMounts map[string]string,
				outDir string,
			) (int, string, error) {
				if req.Spec.GetEnv()["SW_STEP"] != "assemble" {
					return defaultWholeScriptedHandler(ctx, req, inMounts, outDir)
				}
				if err := os.MkdirAll(filepath.Join(outDir, "images"), 0o755); err != nil {
					return 1, "", err
				}
				if err := tc.writeAssemble(outDir); err != nil {
					return 1, "", err
				}
				manifest := []byte(`{"board":"intel/x64"}`)
				_ = os.WriteFile(filepath.Join(outDir, "images", "manifest.json"), manifest, 0o644)
				_ = os.WriteFile(filepath.Join(outDir, "manifest.json"), manifest, 0o644)
				return 0, "assemble ok", nil
			}
			eval := &staticShowInfoEvaluator{rawJSON: sampleShowInfoJSON}
			h := newServiceHarness(t, newScriptedRuntime(handler), eval, false)
			brRef := h.seedUnixFSObject("os/sources/buildroot", sampleSourceFS("pp7-"+tc.name))
			h.seedDevice("device/pp7-builder", h.approvedTestDevice("worker/pp7-builder"))
			h.seedWorkspace("os/workspace/pp7-x86", &os_workspace.SkiffOSWorkspace{
				Name:               "PP7 x86 Graph",
				Board:              "intel/x64",
				BuildrootSourceKey: "os/sources/buildroot",
				BuildrootRevision:  brRef,
				OverrideFragments: []*os_workspace.WorkspaceOverrideFragment{
					{Path: "buildroot/override", Content: "BR2_x86_64=y\nBR2_PACKAGE_BUSYBOX=y\n"},
				},
				DraftRevision:         1,
				BuildrootConfigDigest: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
			})

			// Plan BUILD_MODE_GRAPH with EMPTY RequiredOutputs (matching React/TUI default).
			planResp, err := h.client.PlanBuild(h.ctx, &os_build_service.PlanBuildRequest{
				WorkspaceKey:   "os/workspace/pp7-x86",
				Mode:           os_build_service.BuildMode_BUILD_MODE_GRAPH,
				DeviceKey:      "device/pp7-builder",
				PromoteTargets: []string{"os/releases/pp7-blocked"},
			})
			if err != nil {
				t.Fatalf("PlanBuild(graph, empty RequiredOutputs) failed: %v", err)
			}
			planSnap := planResp.GetSnapshot()
			wantReq := []string{"bzImage", "rootfs.cpio"}
			if !slices.Equal(planSnap.GetRequiredOutputs(), wantReq) {
				t.Fatalf("default graph required_outputs = %v, want %v", planSnap.GetRequiredOutputs(), wantReq)
			}

			// Start and watch live: MUST reach RUN_PHASE_FAILED with OutputsVerified=false.
			if _, err := h.client.StartBuild(h.ctx, &os_build_service.StartBuildRequest{
				RunId:      planSnap.GetRunId(),
				PlanDigest: planSnap.GetPlanDigest(),
			}); err != nil {
				t.Fatalf("StartBuild failed: %v", err)
			}
			wCtx, cancelW := context.WithTimeout(h.ctx, 30*time.Second)
			liveTerm := drainWatchToTerminal(t, wCtx, h.client, &os_build_service.WatchBuildRunRequest{
				RunId:        planSnap.GetRunId(),
				ChildSpaceId: planSnap.GetChildSpaceId(),
			})
			cancelW()
			if liveTerm.GetPhase() != os_build_service.RunPhase_RUN_PHASE_FAILED {
				t.Fatalf("live graph build phase = %s, want RUN_PHASE_FAILED (reason=%q)", liveTerm.GetPhase(), liveTerm.GetFailureReason())
			}
			if liveTerm.GetOutputsVerified() {
				t.Fatalf("live graph build reported OutputsVerified=true for invalid image")
			}
			if !strings.Contains(liveTerm.GetFailureReason(), tc.wantReasonContain) {
				t.Fatalf("live FailureReason = %q, want mention of %q", liveTerm.GetFailureReason(), tc.wantReasonContain)
			}

			// Verify persisted BuildRunRecord stored RequiredImages with non-stub floors,
			// and clear Failed so reconnect MUST rely on InspectRun + RequiredImages.
			var persistedImgCount int
			mutateChildRunRecord(t, h, planSnap.GetChildSpaceId(), planSnap.GetRunId(), func(rec *os_build_service.BuildRunRecord) {
				persistedImgCount = len(rec.GetRequiredImages())
				rec.Failed = false
				rec.FailureReason = ""
			})
			if persistedImgCount != 2 {
				t.Fatalf("persisted RequiredImages count = %d, want 2", persistedImgCount)
			}

			// Mount a fresh Service (simulating daemon restart) and prove reconnect
			// WatchBuildRun, InspectArtifactTree, and PromoteArtifact all fail closed.
			freshClient := newFreshSpaceClient(h)
			rCtx, cancelR := context.WithTimeout(h.ctx, 10*time.Second)
			reconnTerm := drainWatchToTerminal(t, rCtx, freshClient, &os_build_service.WatchBuildRunRequest{
				RunId:        planSnap.GetRunId(),
				ChildSpaceId: planSnap.GetChildSpaceId(),
			})
			cancelR()
			if reconnTerm.GetPhase() != os_build_service.RunPhase_RUN_PHASE_FAILED {
				t.Fatalf("reconnected graph build phase = %s, want RUN_PHASE_FAILED (reason=%q)", reconnTerm.GetPhase(), reconnTerm.GetFailureReason())
			}
			if reconnTerm.GetOutputsVerified() {
				t.Fatalf("reconnected graph build reported OutputsVerified=true for invalid image")
			}
			if !strings.Contains(reconnTerm.GetFailureReason(), tc.wantReasonContain) {
				t.Fatalf("reconnected FailureReason = %q, want mention of %q", reconnTerm.GetFailureReason(), tc.wantReasonContain)
			}

			inspectResp, err := freshClient.InspectArtifactTree(h.ctx, &os_build_service.InspectArtifactTreeRequest{
				RunId:        planSnap.GetRunId(),
				ChildSpaceId: planSnap.GetChildSpaceId(),
			})
			if err != nil {
				t.Fatalf("reconnected InspectArtifactTree returned unexpected error: %v", err)
			}
			if inspectResp.GetVerified() {
				t.Fatalf("reconnected InspectArtifactTree reported Verified=true for invalid image")
			}
			if _, err := freshClient.PromoteArtifact(h.ctx, &os_build_service.PromoteArtifactRequest{
				RunId:           planSnap.GetRunId(),
				ChildSpaceId:    planSnap.GetChildSpaceId(),
				TargetObjectKey: "os/releases/pp7-blocked",
			}); err == nil {
				t.Fatalf("reconnected PromoteArtifact succeeded for invalid image; want refusal")
			}
		})
	}
}

// TestPP7BoardAwareNonX86DefaultsAndReconnectShowInfoPersistence verifies:
//  1. Non-x86 boards (ARM64 pi/4) derive board-aware default RequiredOutputs
//     (["Image", "rootfs.cpio"]) instead of hardcoding x86 bzImage, succeeding
//     with real ARM64 Image bytes and failing closed on stub Image both live
//     and on reconnect.
//  2. Whole builds persist RequireShowInfo and ShowInfoPins in BuildRunRecord,
//     and post-restart reconnect enforces ValidateRealShowInfo against solve's
//     show-info.json without false RUN_PHASE_SUCCEEDED.
func TestPP7BoardAwareNonX86DefaultsAndReconnectShowInfoPersistence(t *testing.T) {
	t.Run("arm64_pi4_graph_build_uses_Image_and_rejects_stub_live_and_reconnect", func(t *testing.T) {
		// Toggle whether assemble emits a real >=1024-byte ARM64 Image or a tiny stub.
		emitStubImage := false
		handler := func(
			ctx context.Context,
			req *forge_sandbox.StartRequest,
			inMounts map[string]string,
			outDir string,
		) (int, string, error) {
			if req.Spec.GetEnv()["SW_STEP"] != "assemble" {
				return defaultWholeScriptedHandler(ctx, req, inMounts, outDir)
			}
			if err := os.MkdirAll(filepath.Join(outDir, "images"), 0o755); err != nil {
				return 1, "", err
			}
			var img []byte
			if emitStubImage {
				img = []byte("TINY-ARM64-STUB")
			} else {
				// Valid ARM64 Linux Image header magic ("ARMd" at offset 56), >= 1024 bytes, no x86 HdrS.
				img = make([]byte, 2048)
				copy(img[56:60], []byte("ARMd"))
			}
			if err := os.WriteFile(filepath.Join(outDir, "images", "Image"), img, 0o644); err != nil {
				return 1, "", err
			}
			if err := os.WriteFile(filepath.Join(outDir, "images", "rootfs.cpio"), makeValidTestRootfsCpio("ARM64-PI4-ROOTFS"), 0o644); err != nil {
				return 1, "", err
			}
			manifest := []byte(`{"board":"pi/4"}`)
			_ = os.WriteFile(filepath.Join(outDir, "images", "manifest.json"), manifest, 0o644)
			_ = os.WriteFile(filepath.Join(outDir, "manifest.json"), manifest, 0o644)
			return 0, "arm64 assemble ok", nil
		}
		eval := &staticShowInfoEvaluator{rawJSON: sampleShowInfoJSON}
		h := newServiceHarness(t, newScriptedRuntime(handler), eval, false)
		brRef := h.seedUnixFSObject("os/sources/buildroot", sampleSourceFS("pp7-arm64"))
		h.seedDevice("device/pp7-arm64", h.approvedTestDevice("worker/pp7-arm64"))
		h.seedWorkspace("os/workspace/pp7-pi4", &os_workspace.SkiffOSWorkspace{
			Name:               "PP7 Pi4 ARM64",
			Board:              "pi/4",
			BuildrootSourceKey: "os/sources/buildroot",
			BuildrootRevision:  brRef,
			OverrideFragments: []*os_workspace.WorkspaceOverrideFragment{
				{Path: "buildroot/override", Content: "BR2_aarch64=y\nBR2_PACKAGE_BUSYBOX=y\n"},
			},
			DraftRevision:         1,
			BuildrootConfigDigest: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
		})

		// First run: valid ARM64 Image passes live and on fresh-Service reconnect without x86 bzImage.
		planGood, err := h.client.PlanBuild(h.ctx, &os_build_service.PlanBuildRequest{
			WorkspaceKey: "os/workspace/pp7-pi4",
			Mode:         os_build_service.BuildMode_BUILD_MODE_GRAPH,
			DeviceKey:    "device/pp7-arm64",
		})
		if err != nil {
			t.Fatalf("PlanBuild(pi/4) failed: %v", err)
		}
		if got := planGood.GetSnapshot().GetRequiredOutputs(); !slices.Equal(got, []string{"Image", "rootfs.cpio"}) {
			t.Fatalf("pi/4 required_outputs = %v, want [Image rootfs.cpio]", got)
		}
		if _, err := h.client.StartBuild(h.ctx, &os_build_service.StartBuildRequest{
			RunId:      planGood.GetSnapshot().GetRunId(),
			PlanDigest: planGood.GetSnapshot().GetPlanDigest(),
		}); err != nil {
			t.Fatalf("StartBuild(pi/4 valid) failed: %v", err)
		}
		wCtx1, cancel1 := context.WithTimeout(h.ctx, 30*time.Second)
		goodLive := drainWatchToTerminal(t, wCtx1, h.client, &os_build_service.WatchBuildRunRequest{
			RunId:        planGood.GetSnapshot().GetRunId(),
			ChildSpaceId: planGood.GetSnapshot().GetChildSpaceId(),
		})
		cancel1()
		if goodLive.GetPhase() != os_build_service.RunPhase_RUN_PHASE_SUCCEEDED || !goodLive.GetOutputsVerified() {
			t.Fatalf("pi/4 valid live phase = %s verified=%v reason=%q", goodLive.GetPhase(), goodLive.GetOutputsVerified(), goodLive.GetFailureReason())
		}
		freshClient := newFreshSpaceClient(h)
		rCtx1, cancelR1 := context.WithTimeout(h.ctx, 10*time.Second)
		goodReconn := drainWatchToTerminal(t, rCtx1, freshClient, &os_build_service.WatchBuildRunRequest{
			RunId:        planGood.GetSnapshot().GetRunId(),
			ChildSpaceId: planGood.GetSnapshot().GetChildSpaceId(),
		})
		cancelR1()
		if goodReconn.GetPhase() != os_build_service.RunPhase_RUN_PHASE_SUCCEEDED || !goodReconn.GetOutputsVerified() {
			t.Fatalf("pi/4 valid reconnect phase = %s verified=%v reason=%q", goodReconn.GetPhase(), goodReconn.GetOutputsVerified(), goodReconn.GetFailureReason())
		}

		// Second run: stub ARM64 Image (<1024 bytes) fails closed both live and on reconnect.
		emitStubImage = true
		planBad, err := h.client.PlanBuild(h.ctx, &os_build_service.PlanBuildRequest{
			WorkspaceKey: "os/workspace/pp7-pi4",
			Mode:         os_build_service.BuildMode_BUILD_MODE_GRAPH,
			DeviceKey:    "device/pp7-arm64",
		})
		if err != nil {
			t.Fatalf("PlanBuild(pi/4 stub) failed: %v", err)
		}
		if _, err := h.client.StartBuild(h.ctx, &os_build_service.StartBuildRequest{
			RunId:      planBad.GetSnapshot().GetRunId(),
			PlanDigest: planBad.GetSnapshot().GetPlanDigest(),
		}); err != nil {
			t.Fatalf("StartBuild(pi/4 stub) failed: %v", err)
		}
		wCtx2, cancel2 := context.WithTimeout(h.ctx, 30*time.Second)
		badLive := drainWatchToTerminal(t, wCtx2, h.client, &os_build_service.WatchBuildRunRequest{
			RunId:        planBad.GetSnapshot().GetRunId(),
			ChildSpaceId: planBad.GetSnapshot().GetChildSpaceId(),
		})
		cancel2()
		if badLive.GetPhase() != os_build_service.RunPhase_RUN_PHASE_FAILED || badLive.GetOutputsVerified() {
			t.Fatalf("pi/4 stub live phase = %s verified=%v, want RUN_PHASE_FAILED", badLive.GetPhase(), badLive.GetOutputsVerified())
		}
		mutateChildRunRecord(t, h, planBad.GetSnapshot().GetChildSpaceId(), planBad.GetSnapshot().GetRunId(), func(rec *os_build_service.BuildRunRecord) {
			rec.Failed = false
			rec.FailureReason = ""
		})
		rCtx2, cancelR2 := context.WithTimeout(h.ctx, 10*time.Second)
		badReconn := drainWatchToTerminal(t, rCtx2, freshClient, &os_build_service.WatchBuildRunRequest{
			RunId:        planBad.GetSnapshot().GetRunId(),
			ChildSpaceId: planBad.GetSnapshot().GetChildSpaceId(),
		})
		cancelR2()
		if badReconn.GetPhase() != os_build_service.RunPhase_RUN_PHASE_FAILED || badReconn.GetOutputsVerified() {
			t.Fatalf("pi/4 stub reconnect phase = %s verified=%v, want RUN_PHASE_FAILED", badReconn.GetPhase(), badReconn.GetOutputsVerified())
		}
	})

	t.Run("reconnect_enforces_persisted_RequireShowInfo_and_ShowInfoPins", func(t *testing.T) {
		// End-to-end whole build where solve writes an invalid empty show-info.json ("{}")
		// while compile/assemble emit valid bzImage and rootfs.cpio. Both live and
		// fresh-Service reconnect MUST reject the run as RUN_PHASE_FAILED.
		badShowInfoHandler := func(
			ctx context.Context,
			req *forge_sandbox.StartRequest,
			inMounts map[string]string,
			outDir string,
		) (int, string, error) {
			if req.Spec.GetEnv()["SW_STEP"] != "solve" {
				return defaultWholeScriptedHandler(ctx, req, inMounts, outDir)
			}
			if err := os.MkdirAll(filepath.Join(outDir, "resolved"), 0o755); err != nil {
				return 1, "", err
			}
			if err := os.WriteFile(filepath.Join(outDir, "resolved", "buildroot.config"), []byte("BR2_x86_64=y\n"), 0o644); err != nil {
				return 1, "", err
			}
			// Invalid empty package graph JSON rejected by os_build.ValidateRealShowInfo.
			if err := os.WriteFile(filepath.Join(outDir, "show-info.json"), []byte("{}\n"), 0o644); err != nil {
				return 1, "", err
			}
			return 0, "solve ok", nil
		}
		h := newServiceHarness(t, newScriptedRuntime(badShowInfoHandler), nil, false)
		brRef := h.seedUnixFSObject("os/sources/buildroot", sampleSourceFS("pp7-bad-showinfo"))
		h.seedDevice("device/pp7-whole", h.approvedTestDevice("worker/pp7-whole"))
		h.seedWorkspace("os/workspace/pp7-whole", &os_workspace.SkiffOSWorkspace{
			Name:               "PP7 Whole Bad ShowInfo",
			Board:              "intel/x64",
			BuildrootSourceKey: "os/sources/buildroot",
			BuildrootRevision:  brRef,
			OverrideFragments: []*os_workspace.WorkspaceOverrideFragment{
				{Path: "buildroot/override", Content: "BR2_x86_64=y\nBR2_PACKAGE_BUSYBOX=y\n"},
			},
			DraftRevision:         1,
			BuildrootConfigDigest: "cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc",
		})
		planResp, err := h.client.PlanBuild(h.ctx, &os_build_service.PlanBuildRequest{
			WorkspaceKey:   "os/workspace/pp7-whole",
			Mode:           os_build_service.BuildMode_BUILD_MODE_WHOLE,
			DeviceKey:      "device/pp7-whole",
			PromoteTargets: []string{"os/releases/pp7-bad-showinfo"},
		})
		if err != nil {
			t.Fatalf("PlanBuild(whole) failed: %v", err)
		}
		planSnap := planResp.GetSnapshot()
		if _, err := h.client.StartBuild(h.ctx, &os_build_service.StartBuildRequest{
			RunId:      planSnap.GetRunId(),
			PlanDigest: planSnap.GetPlanDigest(),
		}); err != nil {
			t.Fatalf("StartBuild(whole) failed: %v", err)
		}
		wCtx, cancelW := context.WithTimeout(h.ctx, 30*time.Second)
		liveTerm := drainWatchToTerminal(t, wCtx, h.client, &os_build_service.WatchBuildRunRequest{
			RunId:        planSnap.GetRunId(),
			ChildSpaceId: planSnap.GetChildSpaceId(),
		})
		cancelW()
		if liveTerm.GetPhase() != os_build_service.RunPhase_RUN_PHASE_FAILED || liveTerm.GetOutputsVerified() {
			t.Fatalf("whole build with bad show-info.json live phase = %s verified=%v, want RUN_PHASE_FAILED", liveTerm.GetPhase(), liveTerm.GetOutputsVerified())
		}

		// Verify BuildRunRecord persisted RequireShowInfo + ShowInfoPins and Failed is false,
		// so fresh-Service reconnect MUST rely on InspectRun + ValidateRealShowInfo to fail closed.
		var requireShowInfo, hasPins, persistedFailed bool
		mutateChildRunRecord(t, h, planSnap.GetChildSpaceId(), planSnap.GetRunId(), func(rec *os_build_service.BuildRunRecord) {
			requireShowInfo = rec.GetRequireShowInfo()
			hasPins = rec.GetShowInfoPins().SizeVT() != 0
			persistedFailed = rec.GetFailed()
		})
		if !requireShowInfo || !hasPins {
			t.Fatalf("persisted BuildRunRecord missing RequireShowInfo (%v) or ShowInfoPins (%v)", requireShowInfo, hasPins)
		}
		if persistedFailed {
			t.Fatalf("expected persisted.Failed=false for pure InspectRun show-info failure")
		}

		// Reconnect via a fresh Service instance: WatchBuildRun, InspectArtifactTree,
		// and PromoteArtifact must all fail closed.
		freshClient := newFreshSpaceClient(h)
		rCtx, cancelR := context.WithTimeout(h.ctx, 10*time.Second)
		reconnTerm := drainWatchToTerminal(t, rCtx, freshClient, &os_build_service.WatchBuildRunRequest{
			RunId:        planSnap.GetRunId(),
			ChildSpaceId: planSnap.GetChildSpaceId(),
		})
		cancelR()
		if reconnTerm.GetPhase() != os_build_service.RunPhase_RUN_PHASE_FAILED || reconnTerm.GetOutputsVerified() {
			t.Fatalf("reconnected whole build with bad show-info.json phase = %s verified=%v, want RUN_PHASE_FAILED", reconnTerm.GetPhase(), reconnTerm.GetOutputsVerified())
		}
		inspectResp, err := freshClient.InspectArtifactTree(h.ctx, &os_build_service.InspectArtifactTreeRequest{
			RunId:        planSnap.GetRunId(),
			ChildSpaceId: planSnap.GetChildSpaceId(),
		})
		if err != nil {
			t.Fatalf("reconnected InspectArtifactTree returned unexpected error: %v", err)
		}
		if inspectResp.GetVerified() {
			t.Fatalf("reconnected InspectArtifactTree reported Verified=true despite invalid show-info.json")
		}
		if _, err := freshClient.PromoteArtifact(h.ctx, &os_build_service.PromoteArtifactRequest{
			RunId:           planSnap.GetRunId(),
			ChildSpaceId:    planSnap.GetChildSpaceId(),
			TargetObjectKey: "os/releases/pp7-bad-showinfo",
		}); err == nil {
			t.Fatalf("reconnected PromoteArtifact succeeded despite invalid show-info.json; want refusal")
		}
	})
}
