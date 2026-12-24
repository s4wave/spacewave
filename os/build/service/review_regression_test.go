package os_build_service_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	timestamp "github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/aperturerobotics/util/ulid"
	"github.com/go-git/go-git/v6"
	"github.com/go-git/go-git/v6/plumbing/object"
	device_policy "github.com/s4wave/spacewave/core/device/policy"
	"github.com/s4wave/spacewave/core/provider"
	resource_space "github.com/s4wave/spacewave/core/resource/space"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/core/space"
	_ "github.com/s4wave/spacewave/core/space/world/optypes/git"
	"github.com/s4wave/spacewave/db/block"
	git_block "github.com/s4wave/spacewave/db/git/block"
	git_world "github.com/s4wave/spacewave/db/git/world"
	unixfs_block "github.com/s4wave/spacewave/db/unixfs/block"
	unixfs_world "github.com/s4wave/spacewave/db/unixfs/world"
	"github.com/s4wave/spacewave/db/world"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	os_build "github.com/s4wave/spacewave/os/build"
	os_build_service "github.com/s4wave/spacewave/os/build/service"
	os_workspace "github.com/s4wave/spacewave/os/workspace"
)

// countingProvisioner wraps a SubSpaceProvisioner to record sub-Space creation
// and terminal Release invocations while preserving all stored child Space data.
type countingProvisioner struct {
	inner    os_build_service.SubSpaceProvisioner
	created  atomic.Int32
	released atomic.Int32
}

// CreateRunSpace delegates sub-Space creation and instruments its Release hook.
func (c *countingProvisioner) CreateRunSpace(
	ctx context.Context,
	req os_build_service.CreateRunSpaceRequest,
) (*os_build_service.IsolatedRunSpace, error) {
	rs, err := c.inner.CreateRunSpace(ctx, req)
	if err != nil {
		return nil, err
	}
	c.created.Add(1)
	origRelease := rs.Release
	var once sync.Once
	rs.Release = func() {
		once.Do(func() {
			if origRelease != nil {
				origRelease()
			}
			c.released.Add(1)
		})
	}
	return rs, nil
}

// OpenRunSpace delegates read-only reconnect mounting to the inner provisioner.
func (c *countingProvisioner) OpenRunSpace(
	ctx context.Context,
	childSpaceID string,
) (*os_build.ChildSpace, func(), error) {
	return c.inner.OpenRunSpace(ctx, childSpaceID)
}

// TestCrossSpaceReconnectBypassDenied verifies P0-1: a caller bound to Space A
// inside the same provider_local account cannot Watch, Inspect, Cancel, or
// Promote a build run belonging to Space B, nor target Space A itself via OpenRunSpace.
func TestCrossSpaceReconnectBypassDenied(t *testing.T) {
	// Boot Space B via the standard harness and seed an approved workspace build.
	hB := newServiceHarness(t, nil, nil, false)
	brRefB := hB.seedUnixFSObject("os/sources/buildroot", sampleSourceFS("space-b-secret-v1"))
	hB.seedDevice("device/builder-b", hB.approvedTestDevice("worker/builder-b"))
	hB.seedWorkspace("os/workspace/space-b", &os_workspace.SkiffOSWorkspace{
		Name:                  "Space B Build",
		Board:                 "intel/x64",
		BuildrootSourceKey:    "os/sources/buildroot",
		BuildrootRevision:     brRefB,
		DraftRevision:         1,
		BuildrootConfigDigest: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		LinuxConfigDigest:     "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
	})

	// Run Space B's build to verified SUCCEEDED so its disposable child Space holds outputs.
	planResp, err := hB.client.PlanBuild(hB.ctx, &os_build_service.PlanBuildRequest{
		WorkspaceKey:              "os/workspace/space-b",
		ExpectedWorkspaceRevision: 1,
		Mode:                      os_build_service.BuildMode_BUILD_MODE_WHOLE,
		DeviceKey:                 "device/builder-b",
		RequiredOutputs:           []string{"bzImage", "rootfs.cpio", "manifest.json"},
		PromoteTargets:            []string{"os/artifacts/space-b"},
	})
	if err != nil {
		t.Fatalf("Space B PlanBuild failed: %v", err)
	}
	planSnap := planResp.GetSnapshot()
	if _, err := hB.client.StartBuild(hB.ctx, &os_build_service.StartBuildRequest{
		RunId:                     planSnap.GetRunId(),
		PlanDigest:                planSnap.GetPlanDigest(),
		ExpectedWorkspaceRevision: 1,
	}); err != nil {
		t.Fatalf("Space B StartBuild failed: %v", err)
	}
	watchCtx, cancelWatch := context.WithTimeout(hB.ctx, 30*time.Second)
	defer cancelWatch()
	finalB := drainWatchToTerminal(t, watchCtx, hB.client, &os_build_service.WatchBuildRunRequest{
		RunId: planSnap.GetRunId(),
	})
	if finalB.GetPhase() != os_build_service.RunPhase_RUN_PHASE_SUCCEEDED {
		t.Fatalf("Space B build phase=%s reason=%q", finalB.GetPhase(), finalB.GetFailureReason())
	}

	// Create a second independent Space A in the SAME provider_local account.
	parentRefB, ok := space.SharedObjectRefFromEngineId(hB.spaceRes.GetWorldEngineID())
	if !ok {
		t.Fatalf("parse Space B engine id %q", hB.spaceRes.GetWorldEngineID())
	}
	accID := parentRefB.GetProviderResourceRef().GetProviderAccountId()
	provAcc, accRef, err := provider.ExAccessProviderAccount(hB.ctx, hB.tb.Bus, "local", accID, false, nil)
	if err != nil {
		t.Fatalf("access shared provider account: %v", err)
	}
	t.Cleanup(accRef.Release)
	soFeat, err := sobject.GetSharedObjectProviderAccountFeature(hB.ctx, provAcc)
	if err != nil {
		t.Fatalf("shared object feature: %v", err)
	}

	// Create and mount Space A in the same local provider account.
	spaceAID := ulid.NewULID()
	metaA, err := space.NewSharedObjectMeta("os-run-space-a")
	if err != nil {
		t.Fatalf("space A meta: %v", err)
	}
	refA, err := soFeat.CreateSharedObject(hB.ctx, spaceAID, metaA, sobject.OwnerTypeAccount, accID)
	if err != nil {
		t.Fatalf("create Space A: %v", err)
	}
	mountedA, relA, err := space.ExMountSpaceSoBody(hB.ctx, hB.tb.Bus, refA, false, nil)
	if err != nil {
		t.Fatalf("mount Space A: %v", err)
	}
	t.Cleanup(relA.Release)

	// Allow DevicePolicy to serve both Space B and Space A so only Space-ownership isolation gates access.
	hB.policy.Store(&device_policy.DevicePolicy{
		ServedSpace: []*device_policy.ServedSpace{
			{SpaceId: hB.parentID},
			{SpaceId: spaceAID},
		},
	})
	spaceResA := resource_space.NewSpaceResourceWithSessionPeerID(
		hB.tb.Logger,
		hB.tb.Bus,
		mountedA.GetSharedObjectBody(),
		hB.tb.Volume.GetPeerID().String(),
	)
	clientA := os_build_service.NewSRPCOSBuildServiceClient(srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(spaceResA.GetMux()))))

	// Attempt WatchBuildRun from Space A targeting Space B's child_space_id: must fail closed.
	wStrm, err := clientA.WatchBuildRun(hB.ctx, &os_build_service.WatchBuildRunRequest{
		RunId:        planSnap.GetRunId(),
		ChildSpaceId: planSnap.GetChildSpaceId(),
	})
	if err == nil {
		_, err = wStrm.Recv()
	}
	if err == nil || !strings.Contains(err.Error(), "access denied") {
		t.Fatalf("Space A WatchBuildRun on Space B child Space must fail with access denied, got %v", err)
	}

	// Attempt InspectArtifactTree from Space A targeting Space B's child_space_id: must fail closed.
	if _, err := clientA.InspectArtifactTree(hB.ctx, &os_build_service.InspectArtifactTreeRequest{
		RunId:        planSnap.GetRunId(),
		ChildSpaceId: planSnap.GetChildSpaceId(),
	}); err == nil || !strings.Contains(err.Error(), "access denied") {
		t.Fatalf("Space A InspectArtifactTree on Space B child Space must fail with access denied, got %v", err)
	}

	// Attempt CancelBuildRun from Space A targeting Space B's child_space_id: must fail closed.
	if _, err := clientA.CancelBuildRun(hB.ctx, &os_build_service.CancelBuildRunRequest{
		RunId:        planSnap.GetRunId(),
		ChildSpaceId: planSnap.GetChildSpaceId(),
		Reason:       "cross-space cancel attempt",
	}); err == nil || !strings.Contains(err.Error(), "access denied") {
		t.Fatalf("Space A CancelBuildRun on Space B child Space must fail with access denied, got %v", err)
	}

	// Attempt PromoteArtifact from Space A targeting Space B's child_space_id: must fail closed.
	if _, err := clientA.PromoteArtifact(hB.ctx, &os_build_service.PromoteArtifactRequest{
		RunId:           planSnap.GetRunId(),
		ChildSpaceId:    planSnap.GetChildSpaceId(),
		TargetObjectKey: "os/artifacts/space-b",
	}); err == nil || !strings.Contains(err.Error(), "access denied") {
		t.Fatalf("Space A PromoteArtifact on Space B child Space must fail with access denied, got %v", err)
	}

	// Verify OpenRunSpace refuses targeting the parent Space itself.
	provA := os_build_service.NewSpacewaveSubSpaceProvisioner(
		hB.tb.Logger,
		hB.tb.Bus,
		spaceResA.GetWorldEngineID(),
		hB.runtime,
		hB.consent,
	)
	if _, _, err := provA.OpenRunSpace(hB.ctx, spaceAID); !errors.Is(err, os_build_service.ErrAccessDenied) {
		t.Fatalf("OpenRunSpace(parentSpaceID) must return ErrAccessDenied, got %v", err)
	}
}

// TestTerminalDisposalPreservesOutputsAndIsolatesConcurrentRuns verifies P1-1:
// concurrent runs on the same shared host bus execute without WorkerFactory
// collision, terminal phases dispose child workers/mounts, and all stored child
// Space outputs remain readable and promotable after disposal.
func TestTerminalDisposalPreservesOutputsAndIsolatesConcurrentRuns(t *testing.T) {
	// Boot a real Spacewave parent Space with a counting SubSpaceProvisioner wrapper.
	h := newServiceHarness(t, nil, nil, false)
	brRef := h.seedUnixFSObject("os/sources/buildroot", sampleSourceFS("concurrent-v1"))
	h.seedDevice("device/builder-1", h.approvedTestDevice("worker/builder-1"))
	h.seedWorkspace("os/workspace/concurrent", &os_workspace.SkiffOSWorkspace{
		Name:                  "Concurrent Build",
		Board:                 "intel/x64",
		BuildrootSourceKey:    "os/sources/buildroot",
		BuildrootRevision:     brRef,
		DraftRevision:         1,
		BuildrootConfigDigest: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		LinuxConfigDigest:     "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
	})

	counter := &countingProvisioner{
		inner: os_build_service.NewSpacewaveSubSpaceProvisioner(
			h.tb.Logger,
			h.tb.Bus,
			h.spaceRes.GetWorldEngineID(),
			h.runtime,
			h.consent,
		),
	}
	unreg := resource_space.RegisterSpaceServiceRegistrar(
		os_build_service.NewSpaceServiceRegistrar(os_build_service.SpaceRegistrarConfig{
			Runtime:               h.runtime,
			Consent:               h.consent,
			DefaultBuildEnvDigest: "env-digest-test-v1",
			ToolRoot:              h.toolRoot,
			Now:                   func() time.Time { return time.Unix(1700000200, 0).UTC() },
			ProvisionerFactory: func(_ *resource_space.SpaceResource) os_build_service.SubSpaceProvisioner {
				return counter
			},
		}),
	)
	t.Cleanup(unreg)
	res := resource_space.NewSpaceResourceWithSessionPeerID(
		h.tb.Logger,
		h.tb.Bus,
		h.parentSpace,
		h.tb.Volume.GetPeerID().String(),
	)
	client := os_build_service.NewSRPCOSBuildServiceClient(srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(res.GetMux()))))

	// Plan two independent runs on the same Service sharing the host bus.
	var plans [2]*os_build_service.BuildRunSnapshot
	for i := range plans {
		resp, err := client.PlanBuild(h.ctx, &os_build_service.PlanBuildRequest{
			WorkspaceKey:              "os/workspace/concurrent",
			ExpectedWorkspaceRevision: 1,
			Mode:                      os_build_service.BuildMode_BUILD_MODE_WHOLE,
			DeviceKey:                 "device/builder-1",
			RequiredOutputs:           []string{"bzImage", "rootfs.cpio", "manifest.json"},
			PromoteTargets:            []string{"os/artifacts/run-0", "os/artifacts/run-1"},
		})
		if err != nil {
			t.Fatalf("PlanBuild[%d] failed: %v", i, err)
		}
		plans[i] = resp.GetSnapshot()
	}

	// Start and watch both runs concurrently to prove zero shared-bus WorkerFactory collision.
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for i := range plans {
		wg.Add(1)
		go func(idx int, snap *os_build_service.BuildRunSnapshot) {
			defer wg.Done()
			if _, err := client.StartBuild(h.ctx, &os_build_service.StartBuildRequest{
				RunId:                     snap.GetRunId(),
				PlanDigest:                snap.GetPlanDigest(),
				ExpectedWorkspaceRevision: 1,
			}); err != nil {
				errs <- err
				return
			}
			wCtx, cancel := context.WithTimeout(h.ctx, 30*time.Second)
			defer cancel()
			strm, err := client.WatchBuildRun(wCtx, &os_build_service.WatchBuildRunRequest{
				RunId: snap.GetRunId(),
			})
			if err != nil {
				errs <- err
				return
			}
			var last *os_build_service.BuildRunSnapshot
			for {
				s, rerr := strm.Recv()
				if rerr != nil {
					break
				}
				last = s
				if s.GetPhase() == os_build_service.RunPhase_RUN_PHASE_SUCCEEDED ||
					s.GetPhase() == os_build_service.RunPhase_RUN_PHASE_FAILED {
					break
				}
			}
			if last == nil || last.GetPhase() != os_build_service.RunPhase_RUN_PHASE_SUCCEEDED || !last.GetOutputsVerified() {
				errs <- errors.New("concurrent run did not reach verified SUCCEEDED")
			}
		}(i, plans[i])
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent run failed: %v", err)
	}

	// Also exercise terminal disposal on PLANNED -> CancelBuildRun and PLANNED -> STALE.
	cancelPlan, err := client.PlanBuild(h.ctx, &os_build_service.PlanBuildRequest{
		WorkspaceKey:              "os/workspace/concurrent",
		ExpectedWorkspaceRevision: 1,
		Mode:                      os_build_service.BuildMode_BUILD_MODE_WHOLE,
		DeviceKey:                 "device/builder-1",
	})
	if err != nil {
		t.Fatalf("PlanBuild for cancel failed: %v", err)
	}
	if _, err := client.CancelBuildRun(h.ctx, &os_build_service.CancelBuildRunRequest{
		RunId:  cancelPlan.GetSnapshot().GetRunId(),
		Reason: "dispose planned run",
	}); err != nil {
		t.Fatalf("CancelBuildRun failed: %v", err)
	}

	stalePlan, err := client.PlanBuild(h.ctx, &os_build_service.PlanBuildRequest{
		WorkspaceKey:              "os/workspace/concurrent",
		ExpectedWorkspaceRevision: 1,
		Mode:                      os_build_service.BuildMode_BUILD_MODE_WHOLE,
		DeviceKey:                 "device/builder-1",
	})
	if err != nil {
		t.Fatalf("PlanBuild for stale failed: %v", err)
	}
	h.seedWorkspace("os/workspace/concurrent", &os_workspace.SkiffOSWorkspace{
		Name:                  "Concurrent Build v2",
		Board:                 "intel/x64",
		BuildrootSourceKey:    "os/sources/buildroot",
		BuildrootRevision:     brRef,
		DraftRevision:         2,
		BuildrootConfigDigest: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		LinuxConfigDigest:     "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
	})
	if _, err := client.StartBuild(h.ctx, &os_build_service.StartBuildRequest{
		RunId:                     stalePlan.GetSnapshot().GetRunId(),
		PlanDigest:                stalePlan.GetSnapshot().GetPlanDigest(),
		ExpectedWorkspaceRevision: 1,
	}); err == nil {
		t.Fatalf("expected stale StartBuild to fail")
	}

	// Confirm every created child Space mount/worker was disposed on terminal transition.
	if gotC, gotR := counter.created.Load(), counter.released.Load(); gotC != 4 || gotR != 4 {
		t.Fatalf("expected created=4 released=4 after terminal phases, got created=%d released=%d", gotC, gotR)
	}

	// Prove ALL stored child Space outputs survive terminal worker disposal (zero data deletion).
	for i, snap := range plans {
		insp, err := client.InspectArtifactTree(h.ctx, &os_build_service.InspectArtifactTreeRequest{
			RunId:        snap.GetRunId(),
			ChildSpaceId: snap.GetChildSpaceId(),
			ArtifactName: "images",
		})
		if err != nil {
			t.Fatalf("post-disposal InspectArtifactTree[%d] failed: %v", i, err)
		}
		if !insp.GetVerified() || insp.GetManifest().GetEntryCount() < 3 {
			t.Fatalf("post-disposal InspectArtifactTree[%d] verified=%v entries=%d", i, insp.GetVerified(), insp.GetManifest().GetEntryCount())
		}
		targetKey := "os/artifacts/run-0"
		if i == 1 {
			targetKey = "os/artifacts/run-1"
		}
		prom, err := client.PromoteArtifact(h.ctx, &os_build_service.PromoteArtifactRequest{
			RunId:           snap.GetRunId(),
			ChildSpaceId:    snap.GetChildSpaceId(),
			ArtifactName:    "images",
			TargetObjectKey: targetKey,
		})
		if err != nil {
			t.Fatalf("post-disposal PromoteArtifact[%d] failed: %v", i, err)
		}
		if prom.GetManifestDigest() != insp.GetManifest().GetDigest() {
			t.Fatalf("post-disposal PromoteArtifact[%d] digest=%q != %q", i, prom.GetManifestDigest(), insp.GetManifest().GetDigest())
		}
	}
}

// TestStartAndCancelPlannedRunRaceSerialized verifies P1-2 under -race:
// concurrent StartBuild and CancelBuildRun on a PLANNED run strictly serialize
// with zero data races and never transition a canceled run into RUNNING.
func TestStartAndCancelPlannedRunRaceSerialized(t *testing.T) {
	// Boot a real Spacewave parent Space with a scripted runtime that briefly pauses on odd runs.
	var pauseOdd atomic.Bool
	rt := newScriptedRuntime(func(
		ctx context.Context,
		req *forge_sandbox.StartRequest,
		inMounts map[string]string,
		outDir string,
	) (int, string, error) {
		if pauseOdd.Load() {
			select {
			case <-time.After(15 * time.Millisecond):
			case <-ctx.Done():
				return 137, "", ctx.Err()
			}
		}
		return defaultWholeScriptedHandler(ctx, req, inMounts, outDir)
	})
	h := newServiceHarness(t, rt, nil, false)
	brRef := h.seedUnixFSObject("os/sources/buildroot", sampleSourceFS("race-v1"))
	h.seedDevice("device/builder-1", h.approvedTestDevice("worker/builder-1"))
	h.seedWorkspace("os/workspace/race", &os_workspace.SkiffOSWorkspace{
		Name:                  "Race Build",
		Board:                 "intel/x64",
		BuildrootSourceKey:    "os/sources/buildroot",
		BuildrootRevision:     brRef,
		DraftRevision:         1,
		BuildrootConfigDigest: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		LinuxConfigDigest:     "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
	})

	// Race StartBuild vs CancelBuildRun across multiple fresh PLANNED runs.
	const iterations = 4
	for i := range iterations {
		pauseOdd.Store(i%2 == 1)
		planResp, err := h.client.PlanBuild(h.ctx, &os_build_service.PlanBuildRequest{
			WorkspaceKey:              "os/workspace/race",
			ExpectedWorkspaceRevision: 1,
			Mode:                      os_build_service.BuildMode_BUILD_MODE_WHOLE,
			DeviceKey:                 "device/builder-1",
			RequiredOutputs:           []string{"bzImage", "rootfs.cpio", "manifest.json"},
		})
		if err != nil {
			t.Fatalf("iter %d PlanBuild failed: %v", i, err)
		}
		snap := planResp.GetSnapshot()

		startGate := make(chan struct{})
		var startErr, cancelErr error
		var cancelResp *os_build_service.CancelBuildRunResponse
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-startGate
			_, startErr = h.client.StartBuild(h.ctx, &os_build_service.StartBuildRequest{
				RunId:                     snap.GetRunId(),
				PlanDigest:                snap.GetPlanDigest(),
				ExpectedWorkspaceRevision: 1,
			})
		}()
		go func() {
			defer wg.Done()
			<-startGate
			cancelResp, cancelErr = h.client.CancelBuildRun(h.ctx, &os_build_service.CancelBuildRunRequest{
				RunId:  snap.GetRunId(),
				Reason: "concurrent race cancel",
			})
		}()
		close(startGate)
		wg.Wait()

		if cancelErr != nil {
			t.Fatalf("iter %d CancelBuildRun returned unexpected error: %v", i, cancelErr)
		}
		if cancelResp.GetSnapshot().GetPhase() == os_build_service.RunPhase_RUN_PHASE_PLANNED {
			t.Fatalf("iter %d CancelBuildRun returned non-terminal PLANNED snapshot", i)
		}

		// Drain WatchBuildRun to terminal and verify strict lifecycle invariants.
		wCtx, cancelW := context.WithTimeout(h.ctx, 30*time.Second)
		finalSnap := drainWatchToTerminal(t, wCtx, h.client, &os_build_service.WatchBuildRunRequest{
			RunId: snap.GetRunId(),
		})
		cancelW()
		if startErr != nil {
			if finalSnap.GetPhase() != os_build_service.RunPhase_RUN_PHASE_CANCELED {
				t.Fatalf("iter %d StartBuild failed (%v) but final phase=%s, want CANCELED", i, startErr, finalSnap.GetPhase())
			}
		} else {
			if finalSnap.GetPhase() != os_build_service.RunPhase_RUN_PHASE_CANCELED &&
				finalSnap.GetPhase() != os_build_service.RunPhase_RUN_PHASE_SUCCEEDED {
				t.Fatalf("iter %d unexpected terminal phase=%s", i, finalSnap.GetPhase())
			}
		}
	}
}

// TestGitWorktreeImmutableWorkdirPinAndDriftRejection verifies P1-3 and Bridge
// 502e8cfee9 alignment: GitWorktree inputs refuse mutable 40-char HEAD commit
// SHA pins, require immutable workdir UnixFS root BlockRef pins, authorize the
// backing workdir object key, and fail closed on workdir drift without HEAD changes.
func TestGitWorktreeImmutableWorkdirPinAndDriftRejection(t *testing.T) {
	// Capture the staged buildroot file observed inside the sandbox to confirm exact pin content.
	var observedMarker atomic.Value
	rt := newScriptedRuntime(func(
		ctx context.Context,
		req *forge_sandbox.StartRequest,
		inMounts map[string]string,
		outDir string,
	) (int, string, error) {
		if brDir, ok := inMounts["/tmp/in/buildroot"]; ok {
			if raw, rerr := os.ReadFile(filepath.Join(brDir, "marker.txt")); rerr == nil {
				observedMarker.Store(strings.TrimSpace(string(raw)))
			}
		}
		return defaultWholeScriptedHandler(ctx, req, inMounts, outDir)
	})
	h := newServiceHarness(t, rt, nil, false)
	h.seedDevice("device/builder-1", h.approvedTestDevice("worker/builder-1"))

	// Create a local Git repository with go-git and clone it into a Space GitWorktree.
	repoDir := t.TempDir()
	localRepo, err := git.PlainInit(repoDir, false)
	if err != nil {
		t.Fatalf("git PlainInit: %v", err)
	}
	localWT, err := localRepo.Worktree()
	if err != nil {
		t.Fatalf("git Worktree: %v", err)
	}

	// Commit an initial marker file so the Space GitWorktree has a real checked-out workdir.
	if err := os.WriteFile(filepath.Join(repoDir, "marker.txt"), []byte("workdir-v1\n"), 0o644); err != nil {
		t.Fatalf("write marker.txt: %v", err)
	}
	if _, err := localWT.Add("marker.txt"); err != nil {
		t.Fatalf("git add: %v", err)
	}
	sig := &object.Signature{Name: "Test", Email: "test@example.com", When: time.Unix(1700000000, 0).UTC()}
	headHash, err := localWT.Commit("initial buildroot commit", &git.CommitOptions{Author: sig, Committer: sig})
	if err != nil {
		t.Fatalf("git commit: %v", err)
	}

	const (
		repoKey    = "os/sources/br-git/repo"
		wtKey      = "os/sources/br-git/worktree"
		workdirKey = "os/sources/br-git/workdir"
	)
	opTs := unixfs_block.FillPlaceholderTimestamp(nil)
	if _, err := git_world.GitClone(
		h.ctx,
		h.parentWS,
		repoKey,
		h.tb.Volume.GetPeerID(),
		&git_block.CloneOpts{Url: repoDir},
		nil,
		nil,
		&git_world.GitCreateWorktreeOp{
			ObjectKey:     wtKey,
			CreateWorkdir: true,
			WorkdirRef: &unixfs_world.UnixfsRef{
				ObjectKey: workdirKey,
				FsType:    unixfs_world.FSType_FSType_FS_NODE,
			},
			CheckoutOpts: &git_block.CheckoutOpts{Force: true},
			Timestamp:    opTs,
		},
		opTs,
	); err != nil {
		t.Fatalf("GitClone with worktree failed: %v", err)
	}

	// Read the immutable workdir UnixFS root BlockRef for initial state v1.
	workdirPin1 := readObjectRootRef(t, h.ctx, h.parentWS, workdirKey)

	// 1) Pinning a GitWorktree by its mutable 40-char HEAD commit SHA MUST be rejected.
	h.seedWorkspace("os/workspace/wt-test", &os_workspace.SkiffOSWorkspace{
		Name:                  "Worktree Build",
		Board:                 "intel/x64",
		BuildrootSourceKey:    wtKey,
		BuildrootRevision:     headHash.String(),
		DraftRevision:         1,
		BuildrootConfigDigest: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		LinuxConfigDigest:     "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
	})
	if _, err := h.client.PlanBuild(h.ctx, &os_build_service.PlanBuildRequest{
		WorkspaceKey:              "os/workspace/wt-test",
		ExpectedWorkspaceRevision: 1,
		Mode:                      os_build_service.BuildMode_BUILD_MODE_WHOLE,
		DeviceKey:                 "device/builder-1",
	}); err == nil || !strings.Contains(err.Error(), "immutable workdir root ref") {
		t.Fatalf("expected mutable HEAD SHA pin on GitWorktree to fail with immutable workdir root ref error, got %v", err)
	}

	// 2) Pinning by the immutable workdir UnixFS root BlockRef MUST succeed on PlanBuild.
	h.seedWorkspace("os/workspace/wt-test", &os_workspace.SkiffOSWorkspace{
		Name:                  "Worktree Build",
		Board:                 "intel/x64",
		BuildrootSourceKey:    wtKey,
		BuildrootRevision:     workdirPin1,
		DraftRevision:         2,
		BuildrootConfigDigest: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		LinuxConfigDigest:     "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
	})
	plan1, err := h.client.PlanBuild(h.ctx, &os_build_service.PlanBuildRequest{
		WorkspaceKey:              "os/workspace/wt-test",
		ExpectedWorkspaceRevision: 2,
		Mode:                      os_build_service.BuildMode_BUILD_MODE_WHOLE,
		DeviceKey:                 "device/builder-1",
	})
	if err != nil {
		t.Fatalf("PlanBuild with immutable workdir root pin failed: %v", err)
	}

	// 3) Mutate the worktree's UnixFS workdir WITHOUT changing HEAD commit SHA (drift!).
	if err := world.ExecTransaction(h.ctx, h.parentEngine, true, func(ctx context.Context, w world.WorldState) error {
		_, _, err := world.AccessWorldObject(ctx, w, workdirKey, true, func(bcs *block.Cursor) error {
			bcs.ClearAllRefs()
			return unixfs_block.CreateFromFS(ctx, bcs, fstest.MapFS{
				"marker.txt": &fstest.MapFile{Data: []byte("workdir-v2-mutated\n"), Mode: 0o644},
			}, timestamp.New(time.Unix(1700000300, 0).UTC()))
		})
		return err
	}); err != nil {
		t.Fatalf("mutate workdir UnixFS object: %v", err)
	}
	workdirPin2 := readObjectRootRef(t, h.ctx, h.parentWS, workdirKey)
	if workdirPin2 == workdirPin1 {
		t.Fatalf("expected mutated workdir root ref to differ from v1")
	}

	// StartBuild on plan1 MUST detect workdir pin drift and fail closed (RUN_PHASE_STALE).
	if _, err := h.client.StartBuild(h.ctx, &os_build_service.StartBuildRequest{
		RunId:                     plan1.GetSnapshot().GetRunId(),
		PlanDigest:                plan1.GetSnapshot().GetPlanDigest(),
		ExpectedWorkspaceRevision: 2,
	}); err == nil || !strings.Contains(err.Error(), "stale") {
		t.Fatalf("expected StartBuild after workdir drift to fail stale, got %v", err)
	}
	wCtx1, cancelW1 := context.WithTimeout(h.ctx, 10*time.Second)
	staleSnap := drainWatchToTerminal(t, wCtx1, h.client, &os_build_service.WatchBuildRunRequest{
		RunId: plan1.GetSnapshot().GetRunId(),
	})
	cancelW1()
	if staleSnap.GetPhase() != os_build_service.RunPhase_RUN_PHASE_STALE {
		t.Fatalf("expected RUN_PHASE_STALE after workdir drift, got %s", staleSnap.GetPhase())
	}

	// Re-planning with the stale workdirPin1 MUST also fail with pin mismatch.
	if _, err := h.client.PlanBuild(h.ctx, &os_build_service.PlanBuildRequest{
		WorkspaceKey:              "os/workspace/wt-test",
		ExpectedWorkspaceRevision: 2,
		Mode:                      os_build_service.BuildMode_BUILD_MODE_WHOLE,
		DeviceKey:                 "device/builder-1",
	}); err == nil || !strings.Contains(err.Error(), os_build_service.ErrSourcePinMismatch.Error()) {
		t.Fatalf("expected PlanBuild with stale workdir pin to fail with pin mismatch, got %v", err)
	}

	// 4) Updating workspace pin to workdirPin2 MUST plan, start, authorize workdirKey, and run cleanly.
	h.seedWorkspace("os/workspace/wt-test", &os_workspace.SkiffOSWorkspace{
		Name:                  "Worktree Build v2",
		Board:                 "intel/x64",
		BuildrootSourceKey:    wtKey,
		BuildrootRevision:     workdirPin2,
		DraftRevision:         3,
		BuildrootConfigDigest: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		LinuxConfigDigest:     "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
	})
	plan2, err := h.client.PlanBuild(h.ctx, &os_build_service.PlanBuildRequest{
		WorkspaceKey:              "os/workspace/wt-test",
		ExpectedWorkspaceRevision: 3,
		Mode:                      os_build_service.BuildMode_BUILD_MODE_WHOLE,
		DeviceKey:                 "device/builder-1",
		RequiredOutputs:           []string{"bzImage", "rootfs.cpio", "manifest.json"},
	})
	if err != nil {
		t.Fatalf("PlanBuild with updated workdirPin2 failed: %v", err)
	}

	// Start and drain the refreshed worktree build to verified SUCCEEDED.
	if _, err := h.client.StartBuild(h.ctx, &os_build_service.StartBuildRequest{
		RunId:                     plan2.GetSnapshot().GetRunId(),
		PlanDigest:                plan2.GetSnapshot().GetPlanDigest(),
		ExpectedWorkspaceRevision: 3,
	}); err != nil {
		t.Fatalf("StartBuild with updated workdirPin2 failed: %v", err)
	}
	wCtx2, cancelW2 := context.WithTimeout(h.ctx, 30*time.Second)
	defer cancelW2()
	final2 := drainWatchToTerminal(t, wCtx2, h.client, &os_build_service.WatchBuildRunRequest{
		RunId: plan2.GetSnapshot().GetRunId(),
	})
	if final2.GetPhase() != os_build_service.RunPhase_RUN_PHASE_SUCCEEDED || !final2.GetOutputsVerified() {
		t.Fatalf("updated worktree build failed: phase=%s reason=%q", final2.GetPhase(), final2.GetFailureReason())
	}
	if got, _ := observedMarker.Load().(string); got != "workdir-v2-mutated" {
		t.Fatalf("expected sandbox to receive workdir-v2-mutated from pinned workdir, got %q", got)
	}
}

// TestSourcePinHardeningPackageTreesDuplicatesAndEnvDigest verifies P1-4:
// package_trees require explicit @<pin> and UnixFS object types, duplicate
// source keys must agree on their pin, and caller build_env_digest cannot
// conflict with the server-owned build environment digest.
func TestSourcePinHardeningPackageTreesDuplicatesAndEnvDigest(t *testing.T) {
	// Seed a valid buildroot tree, a UnixFS package tree, and a non-UnixFS Device object.
	h := newServiceHarness(t, nil, nil, false)
	brRef := h.seedUnixFSObject("os/sources/buildroot", sampleSourceFS("hardening-br"))
	pkgRef := h.seedUnixFSObject("os/sources/pkg-a", fstest.MapFS{
		"Config.in": &fstest.MapFile{Data: []byte("config BR2_PACKAGE_A\n"), Mode: 0o644},
	})
	h.seedDevice("device/builder-1", h.approvedTestDevice("worker/builder-1"))
	deviceRef := readObjectRootRef(t, h.ctx, h.parentWS, "device/builder-1")

	// 1) Unpinned package_trees entry (missing @<pin>) must fail with unpinned source error.
	h.seedWorkspace("os/workspace/p14-unpinned-pkg", &os_workspace.SkiffOSWorkspace{
		Name:                  "Unpinned Pkg",
		Board:                 "intel/x64",
		BuildrootSourceKey:    "os/sources/buildroot",
		BuildrootRevision:     brRef,
		PackageTrees:          []string{"os/sources/pkg-a"},
		DraftRevision:         1,
		BuildrootConfigDigest: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		LinuxConfigDigest:     "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
	})
	if _, err := h.client.PlanBuild(h.ctx, &os_build_service.PlanBuildRequest{
		WorkspaceKey:              "os/workspace/p14-unpinned-pkg",
		ExpectedWorkspaceRevision: 1,
		Mode:                      os_build_service.BuildMode_BUILD_MODE_WHOLE,
		DeviceKey:                 "device/builder-1",
	}); err == nil || !strings.Contains(err.Error(), os_build_service.ErrUnpinnedSource.Error()) {
		t.Fatalf("expected unpinned package_trees to fail closed, got %v", err)
	}

	// 2) Non-UnixFS World object in package_trees must fail with non-unixfs pin mismatch.
	h.seedWorkspace("os/workspace/p14-non-unixfs", &os_workspace.SkiffOSWorkspace{
		Name:                  "Non UnixFS Pkg",
		Board:                 "intel/x64",
		BuildrootSourceKey:    "os/sources/buildroot",
		BuildrootRevision:     brRef,
		PackageTrees:          []string{"device/builder-1@" + deviceRef},
		DraftRevision:         1,
		BuildrootConfigDigest: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		LinuxConfigDigest:     "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
	})
	if _, err := h.client.PlanBuild(h.ctx, &os_build_service.PlanBuildRequest{
		WorkspaceKey:              "os/workspace/p14-non-unixfs",
		ExpectedWorkspaceRevision: 1,
		Mode:                      os_build_service.BuildMode_BUILD_MODE_WHOLE,
		DeviceKey:                 "device/builder-1",
	}); err == nil || !strings.Contains(err.Error(), "non-unixfs") {
		t.Fatalf("expected non-unixfs package_trees object to fail closed, got %v", err)
	}

	// 3a) Duplicate source key where second reference omits pin must fail closed (P1-4 seenKeys bypass).
	h.seedWorkspace("os/workspace/p14-dup-empty", &os_workspace.SkiffOSWorkspace{
		Name:                  "Duplicate Empty Pin",
		Board:                 "intel/x64",
		SkiffosSourceKey:      "os/sources/buildroot",
		SkiffosRevision:       brRef,
		BuildrootSourceKey:    "os/sources/buildroot",
		BuildrootRevision:     "",
		DraftRevision:         1,
		BuildrootConfigDigest: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		LinuxConfigDigest:     "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
	})
	if _, err := h.client.PlanBuild(h.ctx, &os_build_service.PlanBuildRequest{
		WorkspaceKey:              "os/workspace/p14-dup-empty",
		ExpectedWorkspaceRevision: 1,
		Mode:                      os_build_service.BuildMode_BUILD_MODE_WHOLE,
		DeviceKey:                 "device/builder-1",
	}); err == nil || !strings.Contains(err.Error(), os_build_service.ErrUnpinnedSource.Error()) {
		t.Fatalf("expected duplicate source key with empty pin to fail unpinned, got %v", err)
	}

	// 3b) Duplicate source key with conflicting pin must fail with source pin mismatch.
	h.seedWorkspace("os/workspace/p14-dup-primary", &os_workspace.SkiffOSWorkspace{
		Name:                  "Duplicate Primary Conflict",
		Board:                 "intel/x64",
		SkiffosSourceKey:      "os/sources/buildroot",
		SkiffosRevision:       brRef,
		BuildrootSourceKey:    "os/sources/buildroot",
		BuildrootRevision:     pkgRef,
		DraftRevision:         1,
		BuildrootConfigDigest: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		LinuxConfigDigest:     "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
	})
	if _, err := h.client.PlanBuild(h.ctx, &os_build_service.PlanBuildRequest{
		WorkspaceKey:              "os/workspace/p14-dup-primary",
		ExpectedWorkspaceRevision: 1,
		Mode:                      os_build_service.BuildMode_BUILD_MODE_WHOLE,
		DeviceKey:                 "device/builder-1",
	}); err == nil || !strings.Contains(err.Error(), os_build_service.ErrSourcePinMismatch.Error()) {
		t.Fatalf("expected conflicting duplicate primary source pin to fail closed, got %v", err)
	}

	// 3b) Duplicate source key across primary source and package_trees with mismatched pin must fail closed.
	h.seedWorkspace("os/workspace/p14-dup-conflict", &os_workspace.SkiffOSWorkspace{
		Name:                  "Duplicate Pin Conflict",
		Board:                 "intel/x64",
		BuildrootSourceKey:    "os/sources/buildroot",
		BuildrootRevision:     brRef,
		PackageTrees:          []string{"os/sources/buildroot@" + pkgRef},
		DraftRevision:         1,
		BuildrootConfigDigest: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		LinuxConfigDigest:     "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
	})
	if _, err := h.client.PlanBuild(h.ctx, &os_build_service.PlanBuildRequest{
		WorkspaceKey:              "os/workspace/p14-dup-conflict",
		ExpectedWorkspaceRevision: 1,
		Mode:                      os_build_service.BuildMode_BUILD_MODE_WHOLE,
		DeviceKey:                 "device/builder-1",
	}); err == nil || !strings.Contains(err.Error(), os_build_service.ErrSourcePinMismatch.Error()) {
		t.Fatalf("expected conflicting duplicate package_tree pin to fail closed, got %v", err)
	}

	// 4) Caller-supplied build_env_digest conflicting with server-owned DefaultBuildEnvDigest must fail closed.
	h.seedWorkspace("os/workspace/p14-valid", &os_workspace.SkiffOSWorkspace{
		Name:                  "Valid Pinned Pkg",
		Board:                 "intel/x64",
		BuildrootSourceKey:    "os/sources/buildroot",
		BuildrootRevision:     brRef,
		PackageTrees:          []string{"os/sources/pkg-a@" + pkgRef},
		DraftRevision:         1,
		BuildrootConfigDigest: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		LinuxConfigDigest:     "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
	})
	if _, err := h.client.PlanBuild(h.ctx, &os_build_service.PlanBuildRequest{
		WorkspaceKey:              "os/workspace/p14-valid",
		ExpectedWorkspaceRevision: 1,
		Mode:                      os_build_service.BuildMode_BUILD_MODE_WHOLE,
		DeviceKey:                 "device/builder-1",
		BuildEnvDigest:            "forged-caller-env-digest",
	}); err == nil || !strings.Contains(err.Error(), "build_env_digest") {
		t.Fatalf("expected conflicting caller build_env_digest to fail closed, got %v", err)
	}

	// 5) Valid pinned package_trees with server-owned build_env_digest succeeds.
	okPlan, err := h.client.PlanBuild(h.ctx, &os_build_service.PlanBuildRequest{
		WorkspaceKey:              "os/workspace/p14-valid",
		ExpectedWorkspaceRevision: 1,
		Mode:                      os_build_service.BuildMode_BUILD_MODE_WHOLE,
		DeviceKey:                 "device/builder-1",
	})
	if err != nil {
		t.Fatalf("expected valid pinned package_trees PlanBuild to succeed, got %v", err)
	}
	if okPlan.GetSnapshot().GetPhase() != os_build_service.RunPhase_RUN_PHASE_PLANNED {
		t.Fatalf("phase=%s, want RUN_PHASE_PLANNED", okPlan.GetSnapshot().GetPhase())
	}
}

// TestPostRestartReconnectWatchInspectCancelAndPromote verifies P1-7:
// after closing the Service and creating a brand-new Service instance with empty
// in-memory state, WatchBuildRun, InspectArtifactTree, PromoteArtifact (with
// persisted PromoteTargets enforcement), and CancelBuildRun (both pre-start
// PLANNED and active RUNNING Forge Jobs) all succeed cleanly via child_space_id.
func TestPostRestartReconnectWatchInspectCancelAndPromote(t *testing.T) {
	// Helper that constructs a fresh SpaceResource + Service simulating a daemon restart.
	newFreshClient := func(h *serviceHarness) os_build_service.SRPCOSBuildServiceClient {
		freshRes := resource_space.NewSpaceResourceWithSessionPeerID(
			h.tb.Logger,
			h.tb.Bus,
			h.parentSpace,
			h.tb.Volume.GetPeerID().String(),
		)
		return os_build_service.NewSRPCOSBuildServiceClient(srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(freshRes.GetMux()))))
	}

	t.Run("succeeded_watch_inspect_and_promote_after_restart", func(t *testing.T) {
		// Run a build to verified SUCCEEDED on instance 1.
		h := newServiceHarness(t, nil, nil, false)
		brRef := h.seedUnixFSObject("os/sources/buildroot", sampleSourceFS("restart-ok-v1"))
		h.seedDevice("device/builder-1", h.approvedTestDevice("worker/builder-1"))
		h.seedWorkspace("os/workspace/restart-ok", &os_workspace.SkiffOSWorkspace{
			Name:                  "Restart OK",
			Board:                 "intel/x64",
			BuildrootSourceKey:    "os/sources/buildroot",
			BuildrootRevision:     brRef,
			DraftRevision:         1,
			BuildrootConfigDigest: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
			LinuxConfigDigest:     "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
		})
		planResp, err := h.client.PlanBuild(h.ctx, &os_build_service.PlanBuildRequest{
			WorkspaceKey:              "os/workspace/restart-ok",
			ExpectedWorkspaceRevision: 1,
			Mode:                      os_build_service.BuildMode_BUILD_MODE_WHOLE,
			DeviceKey:                 "device/builder-1",
			RequiredOutputs:           []string{"bzImage", "rootfs.cpio", "manifest.json"},
			PromoteTargets:            []string{"os/artifacts/restarted-ok"},
		})
		if err != nil {
			t.Fatalf("PlanBuild: %v", err)
		}

		// Start and wait for verified SUCCEEDED before simulating daemon restart.
		snap := planResp.GetSnapshot()
		if _, err := h.client.StartBuild(h.ctx, &os_build_service.StartBuildRequest{
			RunId:                     snap.GetRunId(),
			PlanDigest:                snap.GetPlanDigest(),
			ExpectedWorkspaceRevision: 1,
		}); err != nil {
			t.Fatalf("StartBuild: %v", err)
		}
		wCtx, cancelW := context.WithTimeout(h.ctx, 30*time.Second)
		finalSnap := drainWatchToTerminal(t, wCtx, h.client, &os_build_service.WatchBuildRunRequest{
			RunId: snap.GetRunId(),
		})
		cancelW()
		if finalSnap.GetPhase() != os_build_service.RunPhase_RUN_PHASE_SUCCEEDED || !finalSnap.GetOutputsVerified() {
			t.Fatalf("phase=%s verified=%v", finalSnap.GetPhase(), finalSnap.GetOutputsVerified())
		}

		// Construct a brand-new Service instance with empty in-memory s.runs (simulated restart).
		restarted := newFreshClient(h)
		rCtx, cancelR := context.WithTimeout(h.ctx, 15*time.Second)
		defer cancelR()
		reconnected := drainWatchToTerminal(t, rCtx, restarted, &os_build_service.WatchBuildRunRequest{
			RunId:        snap.GetRunId(),
			ChildSpaceId: snap.GetChildSpaceId(),
		})
		if reconnected.GetPhase() != os_build_service.RunPhase_RUN_PHASE_SUCCEEDED || !reconnected.GetOutputsVerified() {
			t.Fatalf("post-restart WatchBuildRun phase=%s verified=%v", reconnected.GetPhase(), reconnected.GetOutputsVerified())
		}
		insp, err := restarted.InspectArtifactTree(h.ctx, &os_build_service.InspectArtifactTreeRequest{
			RunId:        snap.GetRunId(),
			ChildSpaceId: snap.GetChildSpaceId(),
			ArtifactName: "images",
		})
		if err != nil || !insp.GetVerified() || insp.GetManifest().GetEntryCount() < 3 {
			t.Fatalf("post-restart InspectArtifactTree failed: err=%v verified=%v entries=%d", err, insp.GetVerified(), insp.GetManifest().GetEntryCount())
		}

		// Post-restart PromoteArtifact MUST refuse unauthorized targets outside BuildRunRecord.PromoteTargets.
		if _, err := restarted.PromoteArtifact(h.ctx, &os_build_service.PromoteArtifactRequest{
			RunId:           snap.GetRunId(),
			ChildSpaceId:    snap.GetChildSpaceId(),
			ArtifactName:    "images",
			TargetObjectKey: "os/artifacts/unauthorized-target",
		}); err == nil {
			t.Fatalf("post-restart PromoteArtifact must reject target outside persisted PromoteTargets")
		}

		// Post-restart PromoteArtifact MUST succeed for the persisted approved target.
		prom, err := restarted.PromoteArtifact(h.ctx, &os_build_service.PromoteArtifactRequest{
			RunId:           snap.GetRunId(),
			ChildSpaceId:    snap.GetChildSpaceId(),
			ArtifactName:    "images",
			TargetObjectKey: "os/artifacts/restarted-ok",
		})
		if err != nil {
			t.Fatalf("post-restart PromoteArtifact failed: %v", err)
		}
		if prom.GetManifestDigest() != insp.GetManifest().GetDigest() {
			t.Fatalf("post-restart PromoteArtifact digest=%q != %q", prom.GetManifestDigest(), insp.GetManifest().GetDigest())
		}
	})

	t.Run("cancel_planned_and_running_after_restart", func(t *testing.T) {
		// Create a blocking runtime so the started Forge Job remains RUNNING across Service restart.
		blockCh := make(chan struct{})
		startedCh := make(chan string, 4)
		rt := newScriptedRuntime(defaultWholeScriptedHandler)
		rt.blockCh = blockCh
		rt.startedCh = startedCh
		t.Cleanup(func() { close(blockCh) })

		h := newServiceHarness(t, rt, nil, false)
		brRef := h.seedUnixFSObject("os/sources/buildroot", sampleSourceFS("restart-cancel-v1"))
		h.seedDevice("device/builder-1", h.approvedTestDevice("worker/builder-1"))
		h.seedWorkspace("os/workspace/restart-cancel", &os_workspace.SkiffOSWorkspace{
			Name:                  "Restart Cancel",
			Board:                 "intel/x64",
			BuildrootSourceKey:    "os/sources/buildroot",
			BuildrootRevision:     brRef,
			DraftRevision:         1,
			BuildrootConfigDigest: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
			LinuxConfigDigest:     "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
		})

		// Plan run 1 (stays PLANNED) and run 2 (starts and stays RUNNING).
		plannedResp, err := h.client.PlanBuild(h.ctx, &os_build_service.PlanBuildRequest{
			WorkspaceKey:              "os/workspace/restart-cancel",
			ExpectedWorkspaceRevision: 1,
			Mode:                      os_build_service.BuildMode_BUILD_MODE_WHOLE,
			DeviceKey:                 "device/builder-1",
		})
		if err != nil {
			t.Fatalf("PlanBuild(planned): %v", err)
		}
		runningResp, err := h.client.PlanBuild(h.ctx, &os_build_service.PlanBuildRequest{
			WorkspaceKey:              "os/workspace/restart-cancel",
			ExpectedWorkspaceRevision: 1,
			Mode:                      os_build_service.BuildMode_BUILD_MODE_WHOLE,
			DeviceKey:                 "device/builder-1",
		})
		if err != nil {
			t.Fatalf("PlanBuild(running): %v", err)
		}
		if _, err := h.client.StartBuild(h.ctx, &os_build_service.StartBuildRequest{
			RunId:                     runningResp.GetSnapshot().GetRunId(),
			PlanDigest:                runningResp.GetSnapshot().GetPlanDigest(),
			ExpectedWorkspaceRevision: 1,
		}); err != nil {
			t.Fatalf("StartBuild(running): %v", err)
		}
		select {
		case <-startedCh:
		case <-time.After(15 * time.Second):
			t.Fatalf("timed out waiting for running task to start")
		}

		// Reconnect from a brand-new Service instance and cancel both runs via child_space_id.
		restarted := newFreshClient(h)
		cPlanned, err := restarted.CancelBuildRun(h.ctx, &os_build_service.CancelBuildRunRequest{
			RunId:        plannedResp.GetSnapshot().GetRunId(),
			ChildSpaceId: plannedResp.GetSnapshot().GetChildSpaceId(),
			Reason:       "cancel planned post-restart",
		})
		if err != nil {
			t.Fatalf("post-restart CancelBuildRun(planned) failed: %v", err)
		}
		if cPlanned.GetSnapshot().GetPhase() != os_build_service.RunPhase_RUN_PHASE_CANCELED {
			t.Fatalf("post-restart CancelBuildRun(planned) phase=%s, want CANCELED", cPlanned.GetSnapshot().GetPhase())
		}
		wCtxP, cancelWP := context.WithTimeout(h.ctx, 10*time.Second)
		watchedP := drainWatchToTerminal(t, wCtxP, restarted, &os_build_service.WatchBuildRunRequest{
			RunId:        plannedResp.GetSnapshot().GetRunId(),
			ChildSpaceId: plannedResp.GetSnapshot().GetChildSpaceId(),
		})
		cancelWP()
		if watchedP.GetPhase() != os_build_service.RunPhase_RUN_PHASE_CANCELED {
			t.Fatalf("post-restart WatchBuildRun(planned canceled) phase=%s, want CANCELED", watchedP.GetPhase())
		}

		cRunning, err := restarted.CancelBuildRun(h.ctx, &os_build_service.CancelBuildRunRequest{
			RunId:        runningResp.GetSnapshot().GetRunId(),
			ChildSpaceId: runningResp.GetSnapshot().GetChildSpaceId(),
			Reason:       "cancel running post-restart",
		})
		if err != nil {
			t.Fatalf("post-restart CancelBuildRun(running) failed: %v", err)
		}
		if cRunning.GetSnapshot().GetPhase() != os_build_service.RunPhase_RUN_PHASE_CANCELED {
			t.Fatalf("post-restart CancelBuildRun(running) phase=%s, want CANCELED", cRunning.GetSnapshot().GetPhase())
		}
	})
}

// readObjectRootRef reads the canonical marshaled root BlockRef string for an
// object key in ws.
func readObjectRootRef(t *testing.T, ctx context.Context, ws world.WorldState, key string) string {
	t.Helper()
	obj, exists, err := ws.GetObject(ctx, key)
	defer world.ReleaseObjectState(obj)
	if err != nil || !exists || obj == nil {
		t.Fatalf("GetObject(%q): exists=%v err=%v", key, exists, err)
	}
	rootRef, _, err := obj.GetRootRef(ctx)
	if err != nil {
		t.Fatalf("GetRootRef(%q): %v", key, err)
	}
	return rootRef.GetRootRef().MarshalString()
}

// TestB5SpaceResourceCloseReleasesUnstartedPlanBuildWorker proves B5: when a
// SpaceResource mounts OSBuildService via NewSpaceServiceRegistrar and a caller
// invokes PlanBuild without calling StartBuild or CancelBuildRun, releasing the
// SpaceResource via Close invokes OSBuildService.Close and tears down the live
// disposable child Space and its worker.
func TestB5SpaceResourceCloseReleasesUnstartedPlanBuildWorker(t *testing.T) {
	// Seed a pinned workspace and approved Device on the parent Space.
	h := newServiceHarness(t, nil, nil, false)
	brRef := h.seedUnixFSObject("os/sources/buildroot-b5", sampleSourceFS("b5-teardown-v1"))
	h.seedDevice("device/builder-b5", h.approvedTestDevice("worker/builder-b5"))
	h.seedWorkspace("os/workspace/b5", &os_workspace.SkiffOSWorkspace{
		Name:                  "B5 Teardown",
		Board:                 "intel/x64",
		BuildrootSourceKey:    "os/sources/buildroot-b5",
		BuildrootRevision:     brRef,
		DraftRevision:         1,
		BuildrootConfigDigest: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		LinuxConfigDigest:     "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
	})

	// Register OSBuildService via NewSpaceServiceRegistrar with a counting provisioner.
	counter := &countingProvisioner{
		inner: os_build_service.NewSpacewaveSubSpaceProvisioner(
			h.tb.Logger,
			h.tb.Bus,
			h.spaceRes.GetWorldEngineID(),
			h.runtime,
			h.consent,
		),
	}
	unreg := resource_space.RegisterSpaceServiceRegistrar(
		os_build_service.NewSpaceServiceRegistrar(os_build_service.SpaceRegistrarConfig{
			Runtime:               h.runtime,
			Consent:               h.consent,
			DefaultBuildEnvDigest: "env-digest-test-v1",
			ToolRoot:              h.toolRoot,
			Now:                   func() time.Time { return time.Unix(1700000300, 0).UTC() },
			ProvisionerFactory: func(_ *resource_space.SpaceResource) os_build_service.SubSpaceProvisioner {
				return counter
			},
		}),
	)
	t.Cleanup(unreg)
	res := resource_space.NewSpaceResourceWithSessionPeerID(
		h.tb.Logger,
		h.tb.Bus,
		h.parentSpace,
		h.tb.Volume.GetPeerID().String(),
	)
	t.Cleanup(res.Close)
	client := os_build_service.NewSRPCOSBuildServiceClient(srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(res.GetMux()))))

	// Call PlanBuild without StartBuild or CancelBuildRun so a child worker stays live.
	if _, err := client.PlanBuild(h.ctx, &os_build_service.PlanBuildRequest{
		WorkspaceKey:              "os/workspace/b5",
		ExpectedWorkspaceRevision: 1,
		Mode:                      os_build_service.BuildMode_BUILD_MODE_WHOLE,
		DeviceKey:                 "device/builder-b5",
		RequiredOutputs:           []string{"bzImage", "rootfs.cpio", "manifest.json"},
		PromoteTargets:            []string{"os/artifacts/b5"},
	}); err != nil {
		t.Fatalf("PlanBuild failed: %v", err)
	}
	if created, released := counter.created.Load(), counter.released.Load(); created != 1 || released != 0 {
		t.Fatalf("before SpaceResource.Close: created=%d released=%d, want 1 and 0", created, released)
	}

	// Closing the SpaceResource must invoke OSBuildService.Close and release the child Space.
	res.Close()
	res.Close()
	if released := counter.released.Load(); released != 1 {
		t.Fatalf("after SpaceResource.Close: released=%d, want 1", released)
	}
}
