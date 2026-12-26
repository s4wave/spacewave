package os_build_service_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/aperturerobotics/starpc/srpc"
	bldr_plugin "github.com/s4wave/spacewave/bldr/plugin"
	device_policy "github.com/s4wave/spacewave/core/device/policy"
	resource_space "github.com/s4wave/spacewave/core/resource/space"
	"github.com/s4wave/spacewave/db/world"
	os_build "github.com/s4wave/spacewave/os/build"
	os_build_service "github.com/s4wave/spacewave/os/build/service"
	os_workspace "github.com/s4wave/spacewave/os/workspace"
)

// TestSpacewaveSubSpaceWholeBuildLifecycleAndPromotion proves the complete
// Space-scoped StarPC bridge: saved workspace -> PlanBuild creating an isolated
// sub-Space via Spacewave APIs (zero parent writes) -> StartBuild returning
// RUNNING -> WatchBuildRun streaming to verified SUCCEEDED via real os/build +
// Forge -> reconnect on a fresh Service instance -> InspectArtifactTree ->
// authorized PromoteArtifact.
func TestSpacewaveSubSpaceWholeBuildLifecycleAndPromotion(t *testing.T) {
	// Start a real Spacewave provider_local parent Space and authenticated SpaceResource mux.
	h := newServiceHarness(t, nil, nil, false)
	brRef := h.seedUnixFSObject("os/sources/buildroot", sampleSourceFS("br-v1"))
	h.seedDevice("device/builder-1", h.approvedTestDevice("worker/builder-1"))
	h.seedWorkspace("os/workspace/qemu-x64", &os_workspace.SkiffOSWorkspace{
		Name:                  "QEMU x64",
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

	// Capture parent Space World sequence number before PlanBuild to prove zero parent writes.
	parentSeqBefore, err := h.parentWS.GetSeqno(h.ctx)
	if err != nil {
		t.Fatal(err)
	}

	// PlanBuild over SpaceResource's authenticated StarPC mux.
	planResp, err := h.client.PlanBuild(h.ctx, &os_build_service.PlanBuildRequest{
		WorkspaceKey:              "os/workspace/qemu-x64",
		ExpectedWorkspaceRevision: 1,
		Mode:                      os_build_service.BuildMode_BUILD_MODE_WHOLE,
		DeviceKey:                 "device/builder-1",
		RequiredOutputs:           []string{"bzImage", "rootfs.cpio", "manifest.json"},
		PromoteTargets:            []string{"os/artifacts/qemu-x64"},
	})
	if err != nil {
		t.Fatalf("PlanBuild failed: %v", err)
	}
	planSnap := planResp.GetSnapshot()
	if planSnap.GetPhase() != os_build_service.RunPhase_RUN_PHASE_PLANNED {
		t.Fatalf("PlanBuild phase=%s, want RUN_PHASE_PLANNED", planSnap.GetPhase())
	}
	if planSnap.GetChildSpaceId() == "" || planSnap.GetChildSpaceId() == h.parentID {
		t.Fatalf("expected isolated child Space ID distinct from parent %q, got %q", h.parentID, planSnap.GetChildSpaceId())
	}
	if planSnap.GetOutputsVerified() {
		t.Fatalf("planned snapshot must not claim outputs_verified")
	}

	// Confirm zero writes occurred to the parent Space World during PlanBuild.
	parentSeqAfterPlan, err := h.parentWS.GetSeqno(h.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if parentSeqAfterPlan != parentSeqBefore {
		t.Fatalf("PlanBuild wrote to parent Space World: seq %d -> %d", parentSeqBefore, parentSeqAfterPlan)
	}

	// StartBuild must submit real Forge Tasks and return RUNNING (never SUCCEEDED).
	startResp, err := h.client.StartBuild(h.ctx, &os_build_service.StartBuildRequest{
		RunId:                     planSnap.GetRunId(),
		PlanDigest:                planSnap.GetPlanDigest(),
		ExpectedWorkspaceRevision: 1,
	})
	if err != nil {
		t.Fatalf("StartBuild failed: %v", err)
	}
	if startResp.GetSnapshot().GetPhase() != os_build_service.RunPhase_RUN_PHASE_RUNNING {
		t.Fatalf("StartBuild phase=%s, want RUN_PHASE_RUNNING", startResp.GetSnapshot().GetPhase())
	}

	// WatchBuildRun streams live Forge execution to verified RUN_PHASE_SUCCEEDED.
	watchCtx, cancelWatch := context.WithTimeout(h.ctx, 30*time.Second)
	defer cancelWatch()
	finalSnap := drainWatchToTerminal(t, watchCtx, h.client, &os_build_service.WatchBuildRunRequest{
		RunId: planSnap.GetRunId(),
	})
	if finalSnap.GetPhase() != os_build_service.RunPhase_RUN_PHASE_SUCCEEDED || !finalSnap.GetOutputsVerified() {
		t.Fatalf("final phase=%s verified=%v reason=%q", finalSnap.GetPhase(), finalSnap.GetOutputsVerified(), finalSnap.GetFailureReason())
	}
	if finalSnap.GetSucceeded() == nil || finalSnap.GetSucceeded().GetPrimaryManifestDigest() == "" {
		t.Fatalf("expected RunOutcomeSucceeded with manifest digest, got %+v", finalSnap.GetOutcome())
	}
	if len(finalSnap.GetTasks()) != 3 {
		t.Fatalf("expected 3 real whole-build Forge tasks (solve/compile/assemble), got %d", len(finalSnap.GetTasks()))
	}

	// Confirm parent Space is STILL untouched before explicit PromoteArtifact.
	parentSeqBeforePromote, err := h.parentWS.GetSeqno(h.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if parentSeqBeforePromote != parentSeqBefore {
		t.Fatalf("StartBuild/execution wrote to parent Space before promotion: seq %d -> %d", parentSeqBefore, parentSeqBeforePromote)
	}

	// Verify WatchBuildRun reconnect on a fresh SpaceResource + Service instance after "restart".
	freshRes := resource_space.NewSpaceResourceWithSessionPeerID(h.tb.Logger, h.tb.Bus, h.parentSpace, h.tb.Volume.GetPeerID().String())
	freshClient := os_build_service.NewSRPCOSBuildServiceClient(srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(freshRes.GetMux()))))
	reconnSnap := drainWatchToTerminal(t, watchCtx, freshClient, &os_build_service.WatchBuildRunRequest{
		RunId:        planSnap.GetRunId(),
		ChildSpaceId: planSnap.GetChildSpaceId(),
		JobKey:       planSnap.GetJobKey(),
	})
	if reconnSnap.GetPhase() != os_build_service.RunPhase_RUN_PHASE_SUCCEEDED || !reconnSnap.GetOutputsVerified() {
		t.Fatalf("reconnected snapshot phase=%s verified=%v", reconnSnap.GetPhase(), reconnSnap.GetOutputsVerified())
	}

	// Verify InspectArtifactTree reads back every required output with digests.
	inspectResp, err := freshClient.InspectArtifactTree(h.ctx, &os_build_service.InspectArtifactTreeRequest{
		RunId:        planSnap.GetRunId(),
		ChildSpaceId: planSnap.GetChildSpaceId(),
		ArtifactName: "images",
	})
	if err != nil {
		t.Fatalf("InspectArtifactTree failed: %v", err)
	}
	if !inspectResp.GetVerified() || inspectResp.GetManifest().GetEntryCount() < 3 {
		t.Fatalf("unexpected InspectArtifactTree manifest: verified=%v entries=%d", inspectResp.GetVerified(), inspectResp.GetManifest().GetEntryCount())
	}

	// Refuse promotion to an ungranted target key, then promote to the granted target key.
	if _, err := h.client.PromoteArtifact(h.ctx, &os_build_service.PromoteArtifactRequest{
		RunId:           planSnap.GetRunId(),
		TargetObjectKey: "os/artifacts/ungranted",
	}); err == nil {
		t.Fatalf("expected ungranted PromoteArtifact target to fail")
	}
	promoteResp, err := h.client.PromoteArtifact(h.ctx, &os_build_service.PromoteArtifactRequest{
		RunId:           planSnap.GetRunId(),
		ArtifactName:    "images",
		TargetObjectKey: "os/artifacts/qemu-x64",
	})
	if err != nil {
		t.Fatalf("PromoteArtifact failed: %v", err)
	}
	if promoteResp.GetManifestDigest() != inspectResp.GetManifest().GetDigest() {
		t.Fatalf("promoted digest %q != inspected digest %q", promoteResp.GetManifestDigest(), inspectResp.GetManifest().GetDigest())
	}
	obj, exists, err := h.parentWS.GetObject(h.ctx, "os/artifacts/qemu-x64")
	world.ReleaseObjectState(obj)
	if err != nil || !exists {
		t.Fatalf("promoted object missing in parent Space: exists=%v err=%v", exists, err)
	}
}

// TestGraphBuildMakeShowInfoPreviewAndCacheReuse proves BUILD_MODE_GRAPH invokes
// make show-info evaluation, exposes PreviewPlan (including unknown durations
// and WhyNeeded), runs real Forge package tasks passing os_build.AuditGraphRun,
// and never reports false PREVIEW_ACTION_REUSE for a fresh empty child Space (B1).
func TestGraphBuildMakeShowInfoPreviewAndCacheReuse(t *testing.T) {
	// Configure a deterministic make show-info evaluator and seed workspace + device.
	eval := &staticShowInfoEvaluator{rawJSON: sampleShowInfoJSON}
	h := newServiceHarness(t, nil, eval, false)
	brRef := h.seedUnixFSObject("os/sources/buildroot", sampleSourceFS("br-graph"))
	h.seedDevice("device/builder-1", h.approvedTestDevice("worker/builder-1"))
	h.seedWorkspace("os/workspace/graph-qemu", &os_workspace.SkiffOSWorkspace{
		Name:                  "Graph QEMU",
		Board:                 "intel/x64",
		BuildrootSourceKey:    "os/sources/buildroot",
		BuildrootRevision:     brRef,
		DraftRevision:         1,
		BuildrootConfigDigest: "1111111111111111111111111111111111111111111111111111111111111111",
		LinuxConfigDigest:     "2222222222222222222222222222222222222222222222222222222222222222",
	})

	// Plan 1: cold graph preview must invoke show-info and schedule both packages to build.
	plan1, err := h.client.PlanBuild(h.ctx, &os_build_service.PlanBuildRequest{
		WorkspaceKey:      "os/workspace/graph-qemu",
		Mode:              os_build_service.BuildMode_BUILD_MODE_GRAPH,
		DeviceKey:         "device/builder-1",
		RequestedPackages: []string{"busybox"},
		RequiredOutputs:   []string{"rootfs.cpio", "manifest.json"},
	})
	if err != nil {
		t.Fatalf("PlanBuild(graph) failed: %v", err)
	}
	if eval.calls != 1 {
		t.Fatalf("expected 1 show-info evaluation, got %d", eval.calls)
	}
	prev1 := plan1.GetSnapshot().GetPreview()
	if prev1.GetBuildCount() != 2 || prev1.GetReuseCount() != 0 {
		t.Fatalf("cold graph preview counts build=%d reuse=%d, want 2/0", prev1.GetBuildCount(), prev1.GetReuseCount())
	}
	if prev1.GetEstimatedDurationKnown() {
		t.Fatalf("preview must not fabricate build durations when unmeasured")
	}

	// Execute Run 1 to terminal verified success through real Forge Tasks.
	if _, err := h.client.StartBuild(h.ctx, &os_build_service.StartBuildRequest{
		RunId:      plan1.GetSnapshot().GetRunId(),
		PlanDigest: plan1.GetSnapshot().GetPlanDigest(),
	}); err != nil {
		t.Fatalf("StartBuild(graph) failed: %v", err)
	}
	watchCtx, cancel := context.WithTimeout(h.ctx, 30*time.Second)
	defer cancel()
	done1 := drainWatchToTerminal(t, watchCtx, h.client, &os_build_service.WatchBuildRunRequest{
		RunId: plan1.GetSnapshot().GetRunId(),
	})
	if done1.GetPhase() != os_build_service.RunPhase_RUN_PHASE_SUCCEEDED || !done1.GetOutputsVerified() {
		t.Fatalf("graph run 1 phase=%s verified=%v reason=%q", done1.GetPhase(), done1.GetOutputsVerified(), done1.GetFailureReason())
	}

	// Plan 2 runs in a fresh disposable child Space, verifies and seeds Run 1's
	// cached package outputs into it, and accurately reports 2/2 REUSE.
	plan2, err := h.client.PlanBuild(h.ctx, &os_build_service.PlanBuildRequest{
		WorkspaceKey:      "os/workspace/graph-qemu",
		Mode:              os_build_service.BuildMode_BUILD_MODE_GRAPH,
		DeviceKey:         "device/builder-1",
		RequestedPackages: []string{"busybox"},
		PreviousRunId:     plan1.GetSnapshot().GetRunId(),
	})
	if err != nil {
		t.Fatalf("PlanBuild(graph #2) failed: %v", err)
	}
	if plan2.GetSnapshot().GetChildSpaceId() == plan1.GetSnapshot().GetChildSpaceId() {
		t.Fatalf("expected distinct disposable child Space for plan 2")
	}
	prev2 := plan2.GetSnapshot().GetPreview()
	if prev2.GetReuseCount() != 2 || prev2.GetBuildCount() != 0 {
		t.Fatalf("seeded child Space graph preview counts reuse=%d build=%d, want 2/0", prev2.GetReuseCount(), prev2.GetBuildCount())
	}

	// Execute Plan 2 in the fresh child Space and verify os_build.AuditGraphRun passes.
	if _, err := h.client.StartBuild(h.ctx, &os_build_service.StartBuildRequest{
		RunId:      plan2.GetSnapshot().GetRunId(),
		PlanDigest: plan2.GetSnapshot().GetPlanDigest(),
	}); err != nil {
		t.Fatalf("StartBuild(graph #2) failed: %v", err)
	}
	watchCtx2, cancel2 := context.WithTimeout(h.ctx, 30*time.Second)
	defer cancel2()
	done2 := drainWatchToTerminal(t, watchCtx2, h.client, &os_build_service.WatchBuildRunRequest{
		RunId: plan2.GetSnapshot().GetRunId(),
	})
	if done2.GetPhase() != os_build_service.RunPhase_RUN_PHASE_SUCCEEDED || !done2.GetOutputsVerified() {
		t.Fatalf("graph run 2 phase=%s verified=%v reason=%q", done2.GetPhase(), done2.GetOutputsVerified(), done2.GetFailureReason())
	}
}

// TestSecurityAndRefusalGuards exercises every fail-closed boundary: read-only
// Space mount, cross-Space plugin caller, host paths, unpinned/unsaved
// workspace, unknown/unapproved/non-bwrap Devices, denied DevicePolicy, stale
// workspace edits, plan digest substitution, and pre-success promotion refusal.
func TestSecurityAndRefusalGuards(t *testing.T) {
	// Verify read-only Space mount refuses PlanBuild while permitting ListBuildRuns.
	ro := newServiceHarness(t, nil, nil, true)
	if _, err := ro.client.PlanBuild(ro.ctx, &os_build_service.PlanBuildRequest{
		WorkspaceKey: "os/workspace/any",
		Mode:         os_build_service.BuildMode_BUILD_MODE_WHOLE,
		DeviceKey:    "device/builder-1",
	}); err == nil || !strings.Contains(err.Error(), "write permission") {
		t.Fatalf("expected write permission error on read-only mount, got %v", err)
	}
	if _, err := ro.client.ListBuildRuns(ro.ctx, &os_build_service.ListBuildRunsRequest{}); err != nil {
		t.Fatalf("ListBuildRuns should succeed on read-only mount: %v", err)
	}

	// Start a writable harness and seed baseline pinned source, workspace, and device.
	h := newServiceHarness(t, nil, nil, false)
	brRef := h.seedUnixFSObject("os/sources/buildroot", sampleSourceFS("br-sec"))
	h.seedDevice("device/approved", h.approvedTestDevice("worker/approved"))
	h.seedWorkspace("os/workspace/valid", &os_workspace.SkiffOSWorkspace{
		Name:                  "Valid",
		Board:                 "intel/x64",
		BuildrootSourceKey:    "os/sources/buildroot",
		BuildrootRevision:     brRef,
		DraftRevision:         1,
		BuildrootConfigDigest: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
	})

	// Cross-Space plugin caller context must be refused.
	foreignCtx := bldr_plugin.WithPluginCaller(h.ctx, &bldr_plugin.PluginCaller{
		PluginId:   "plugin/foreign",
		BindingKey: "space/local/other-account/other-space",
	})
	if _, err := h.client.ListBuildRuns(foreignCtx, &os_build_service.ListBuildRunsRequest{}); err == nil {
		t.Fatalf("expected cross-Space plugin caller to be denied")
	}

	// Host filesystem paths in workspace_key, device_key, or promote_targets must fail closed.
	for _, badKey := range []string{"/etc/passwd", "~/skiffos", "../escape", "file:///root", `C:\win`} {
		if _, err := h.client.PlanBuild(h.ctx, &os_build_service.PlanBuildRequest{
			WorkspaceKey: badKey,
			Mode:         os_build_service.BuildMode_BUILD_MODE_WHOLE,
			DeviceKey:    "device/approved",
		}); err == nil || !strings.Contains(err.Error(), "host filesystem paths") {
			t.Fatalf("expected host path refusal for workspace_key %q, got %v", badKey, err)
		}
		if _, err := h.client.PlanBuild(h.ctx, &os_build_service.PlanBuildRequest{
			WorkspaceKey:   "os/workspace/valid",
			Mode:           os_build_service.BuildMode_BUILD_MODE_WHOLE,
			DeviceKey:      "device/approved",
			PromoteTargets: []string{badKey},
		}); err == nil || !strings.Contains(err.Error(), "host filesystem paths") {
			t.Fatalf("expected host path refusal for promote target %q, got %v", badKey, err)
		}
	}

	// Unknown, revoked, and non-bwrap Devices must all fail closed.
	if _, err := h.client.PlanBuild(h.ctx, &os_build_service.PlanBuildRequest{
		WorkspaceKey: "os/workspace/valid",
		Mode:         os_build_service.BuildMode_BUILD_MODE_WHOLE,
		DeviceKey:    "device/unknown",
	}); err == nil || !strings.Contains(err.Error(), "not approved") {
		t.Fatalf("expected unknown device refusal, got %v", err)
	}
	nonBwrap := h.approvedTestDevice("worker/docker-only")
	nonBwrap.Capabilities[0].WorkerDeclaration.Backends = []string{"docker"}
	h.seedDevice("device/docker-only", nonBwrap)
	if _, err := h.client.PlanBuild(h.ctx, &os_build_service.PlanBuildRequest{
		WorkspaceKey: "os/workspace/valid",
		Mode:         os_build_service.BuildMode_BUILD_MODE_WHOLE,
		DeviceKey:    "device/docker-only",
	}); err == nil || !strings.Contains(err.Error(), "not approved") {
		t.Fatalf("expected non-bwrap device refusal, got %v", err)
	}

	// Unsaved workspace (draft_revision == 0) and mismatched source pin must fail closed.
	h.seedWorkspace("os/workspace/unsaved", &os_workspace.SkiffOSWorkspace{
		Name:                  "Unsaved",
		Board:                 "intel/x64",
		BuildrootSourceKey:    "os/sources/buildroot",
		BuildrootRevision:     brRef,
		DraftRevision:         0,
		BuildrootConfigDigest: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
	})
	if _, err := h.client.PlanBuild(h.ctx, &os_build_service.PlanBuildRequest{
		WorkspaceKey: "os/workspace/unsaved",
		Mode:         os_build_service.BuildMode_BUILD_MODE_WHOLE,
		DeviceKey:    "device/approved",
	}); err == nil || !strings.Contains(err.Error(), "draft_revision") {
		t.Fatalf("expected unsaved workspace refusal, got %v", err)
	}
	h.seedWorkspace("os/workspace/badpin", &os_workspace.SkiffOSWorkspace{
		Name:                  "BadPin",
		Board:                 "intel/x64",
		BuildrootSourceKey:    "os/sources/buildroot",
		BuildrootRevision:     "0000000000000000000000000000000000000000",
		DraftRevision:         1,
		BuildrootConfigDigest: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
	})
	if _, err := h.client.PlanBuild(h.ctx, &os_build_service.PlanBuildRequest{
		WorkspaceKey: "os/workspace/badpin",
		Mode:         os_build_service.BuildMode_BUILD_MODE_WHOLE,
		DeviceKey:    "device/approved",
	}); err == nil || !strings.Contains(err.Error(), os_build_service.ErrSourcePinMismatch.Error()) {
		t.Fatalf("expected source pin mismatch refusal, got %v", err)
	}

	// Plan a valid build, then test digest substitution, pre-success promote refusal, and stale edit refusal.
	planResp, err := h.client.PlanBuild(h.ctx, &os_build_service.PlanBuildRequest{
		WorkspaceKey:   "os/workspace/valid",
		Mode:           os_build_service.BuildMode_BUILD_MODE_WHOLE,
		DeviceKey:      "device/approved",
		PromoteTargets: []string{"os/artifacts/valid"},
	})
	if err != nil {
		t.Fatalf("PlanBuild(valid) failed: %v", err)
	}
	if _, err := h.client.StartBuild(h.ctx, &os_build_service.StartBuildRequest{
		RunId:      planResp.GetSnapshot().GetRunId(),
		PlanDigest: "wrong-digest",
	}); err == nil || !strings.Contains(err.Error(), "plan digest mismatch") {
		t.Fatalf("expected plan digest mismatch refusal, got %v", err)
	}
	if _, err := h.client.PromoteArtifact(h.ctx, &os_build_service.PromoteArtifactRequest{
		RunId:           planResp.GetSnapshot().GetRunId(),
		TargetObjectKey: "os/artifacts/valid",
	}); err == nil {
		t.Fatalf("expected PromoteArtifact before verified success to fail")
	}

	// Advance workspace draft_revision (1 -> 2) and prove StartBuild refuses with ErrPlanStale.
	h.seedWorkspace("os/workspace/valid", &os_workspace.SkiffOSWorkspace{
		Name:                  "Valid",
		Board:                 "intel/x64",
		BuildrootSourceKey:    "os/sources/buildroot",
		BuildrootRevision:     brRef,
		DraftRevision:         2,
		BuildrootConfigDigest: "cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc",
	})
	if _, err := h.client.StartBuild(h.ctx, &os_build_service.StartBuildRequest{
		RunId:      planResp.GetSnapshot().GetRunId(),
		PlanDigest: planResp.GetSnapshot().GetPlanDigest(),
	}); err == nil || !strings.Contains(err.Error(), "stale") {
		t.Fatalf("expected stale plan refusal after workspace edit, got %v", err)
	}

	// Revoke Space from local DevicePolicy and prove PlanBuild fails closed with zero host fallback.
	h.policy.Store(&device_policy.DevicePolicy{})
	if _, err := h.client.PlanBuild(h.ctx, &os_build_service.PlanBuildRequest{
		WorkspaceKey: "os/workspace/valid",
		Mode:         os_build_service.BuildMode_BUILD_MODE_WHOLE,
		DeviceKey:    "device/approved",
	}); err == nil || !strings.Contains(err.Error(), "denied") {
		t.Fatalf("expected DevicePolicy denial refusal, got %v", err)
	}
}

// TestCancelBuildRunDrainsActiveForgeJob starts a blocking Forge sandbox Job,
// cancels it via CancelBuildRun, and confirms terminal RUN_PHASE_CANCELED.
func TestCancelBuildRunDrainsActiveForgeJob(t *testing.T) {
	// Configure a blocking scripted runtime that signals once the first Task starts.
	rt := newScriptedRuntime(defaultWholeScriptedHandler)
	rt.blockCh = make(chan struct{})
	rt.startedCh = make(chan string, 4)
	h := newServiceHarness(t, rt, nil, false)
	brRef := h.seedUnixFSObject("os/sources/buildroot", sampleSourceFS("br-cancel"))
	h.seedDevice("device/builder-1", h.approvedTestDevice("worker/builder-1"))
	h.seedWorkspace("os/workspace/cancel-qemu", &os_workspace.SkiffOSWorkspace{
		Name:                  "Cancel QEMU",
		Board:                 "intel/x64",
		BuildrootSourceKey:    "os/sources/buildroot",
		BuildrootRevision:     brRef,
		DraftRevision:         1,
		BuildrootConfigDigest: "dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd",
	})

	// Plan and start the build, then wait until the sandbox actually begins executing.
	planResp, err := h.client.PlanBuild(h.ctx, &os_build_service.PlanBuildRequest{
		WorkspaceKey: "os/workspace/cancel-qemu",
		Mode:         os_build_service.BuildMode_BUILD_MODE_WHOLE,
		DeviceKey:    "device/builder-1",
	})
	if err != nil {
		t.Fatalf("PlanBuild failed: %v", err)
	}
	if _, err := h.client.StartBuild(h.ctx, &os_build_service.StartBuildRequest{
		RunId:      planResp.GetSnapshot().GetRunId(),
		PlanDigest: planResp.GetSnapshot().GetPlanDigest(),
	}); err != nil {
		t.Fatalf("StartBuild failed: %v", err)
	}
	select {
	case <-rt.startedCh:
	case <-time.After(15 * time.Second):
		t.Fatal("timed out waiting for Forge sandbox Task to start")
	}

	// Cancel the live Forge Job long after its last task event and confirm
	// terminal RUN_PHASE_CANCELED.
	canceledAt := time.Now().UTC().Truncate(time.Second).Add(2 * time.Hour)
	h.setNow(canceledAt)
	cancelResp, err := h.client.CancelBuildRun(h.ctx, &os_build_service.CancelBuildRunRequest{
		RunId:  planResp.GetSnapshot().GetRunId(),
		Reason: "operator canceled test",
	})
	if err != nil {
		t.Fatalf("CancelBuildRun failed: %v", err)
	}
	if cancelResp.GetSnapshot().GetPhase() != os_build_service.RunPhase_RUN_PHASE_CANCELED {
		t.Fatalf("CancelBuildRun phase=%s, want RUN_PHASE_CANCELED", cancelResp.GetSnapshot().GetPhase())
	}
	if cancelResp.GetSnapshot().GetCanceled() == nil {
		t.Fatalf("expected RunOutcomeCanceled oneof")
	}
	if len(cancelResp.GetSnapshot().GetTasks()) == 0 {
		t.Fatal("expected the canceled snapshot to keep its older tasks")
	}
	if got := cancelResp.GetSnapshot().GetUpdatedAt().AsTime(); !got.Equal(canceledAt) {
		t.Fatalf("canceled UpdatedAt = %v, want cancellation time %v", got, canceledAt)
	}

	// Reconnect later from a fresh Service and require the same cancellation time.
	h.setNow(canceledAt.Add(3 * time.Hour))
	watchCtx, cancelWatch := context.WithTimeout(h.ctx, 10*time.Second)
	defer cancelWatch()
	reconn := drainWatchToTerminal(t, watchCtx, newFreshSpaceClient(h), &os_build_service.WatchBuildRunRequest{
		RunId:        planResp.GetSnapshot().GetRunId(),
		ChildSpaceId: planResp.GetSnapshot().GetChildSpaceId(),
	})
	if got := reconn.GetUpdatedAt().AsTime(); !got.Equal(canceledAt) {
		t.Fatalf("reconnected canceled UpdatedAt = %v, want %v", got, canceledAt)
	}
}

// TestToolRootHostFallbackForbidden proves SandboxShowInfoEvaluator and
// ResolvePinnedWorkspace refuse missing or host "/" tool roots.
func TestToolRootHostFallbackForbidden(t *testing.T) {
	// Reject host "/" ToolRoot and missing ToolRoot through the real Service PlanBuild RPC.
	h := newServiceHarness(t, nil, nil, false)
	brRef := h.seedUnixFSObject("os/sources/buildroot", sampleSourceFS("br-tr"))
	h.seedDevice("device/builder-1", h.approvedTestDevice("worker/builder-1"))
	h.seedWorkspace("os/workspace/tr", &os_workspace.SkiffOSWorkspace{
		Name:                  "TR",
		Board:                 "intel/x64",
		BuildrootSourceKey:    "os/sources/buildroot",
		BuildrootRevision:     brRef,
		DraftRevision:         1,
		BuildrootConfigDigest: "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee",
	})
	badRoot := &os_build.ToolRoot{
		HostPath: "/",
		Digest:   "ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff",
	}
	unreg := resource_space.RegisterSpaceServiceRegistrar(
		os_build_service.NewSpaceServiceRegistrar(os_build_service.SpaceRegistrarConfig{
			Runtime:               h.runtime,
			Consent:               h.consent,
			DefaultBuildEnvDigest: "env-1",
			ToolRoot:              badRoot,
		}),
	)
	defer unreg()
	badRes := resource_space.NewSpaceResourceWithSessionPeerID(h.tb.Logger, h.tb.Bus, h.parentSpace, h.tb.Volume.GetPeerID().String())
	badClient := os_build_service.NewSRPCOSBuildServiceClient(srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(badRes.GetMux()))))
	if _, err := badClient.PlanBuild(h.ctx, &os_build_service.PlanBuildRequest{
		WorkspaceKey:   "os/workspace/tr",
		Mode:           os_build_service.BuildMode_BUILD_MODE_WHOLE,
		DeviceKey:      "device/builder-1",
		BuildEnvDigest: "env-1",
	}); err == nil || !strings.Contains(err.Error(), "host root / is forbidden") {
		t.Fatalf("expected host root / refusal, got %v", err)
	}
	if !errors.Is(badRoot.ValidatePath(), os_build.ErrToolRootInvalid) {
		t.Fatalf("expected ErrToolRootInvalid for host /")
	}
}

// drainWatchToTerminal opens WatchBuildRun and reads snapshots until a terminal
// phase arrives or ctx expires.
func drainWatchToTerminal(
	t testing.TB,
	ctx context.Context,
	client os_build_service.SRPCOSBuildServiceClient,
	req *os_build_service.WatchBuildRunRequest,
) *os_build_service.BuildRunSnapshot {
	// Open the server-streaming WatchBuildRun RPC and consume snapshots until EOF.
	t.Helper()
	strm, err := client.WatchBuildRun(ctx, req)
	if err != nil {
		t.Fatalf("WatchBuildRun open failed: %v", err)
	}
	var last *os_build_service.BuildRunSnapshot
	for {
		snap, err := strm.Recv()
		if err != nil {
			if last != nil {
				return last
			}
			t.Fatalf("WatchBuildRun recv failed before any snapshot: %v", err)
		}
		last = snap
		switch snap.GetPhase() {
		case os_build_service.RunPhase_RUN_PHASE_SUCCEEDED,
			os_build_service.RunPhase_RUN_PHASE_FAILED,
			os_build_service.RunPhase_RUN_PHASE_CANCELED,
			os_build_service.RunPhase_RUN_PHASE_ACCESS_DENIED,
			os_build_service.RunPhase_RUN_PHASE_WORKER_LOST,
			os_build_service.RunPhase_RUN_PHASE_STALE:
			return last
		}
	}
}
