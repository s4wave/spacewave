package os_build_service_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/block"
	unixfs_world "github.com/s4wave/spacewave/db/unixfs/world"
	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
	os_build "github.com/s4wave/spacewave/os/build"
	os_build_service "github.com/s4wave/spacewave/os/build/service"
	os_workspace "github.com/s4wave/spacewave/os/workspace"
)

// TestD4BuildRunRecordAndPromotedArtifactWorldTypesLiveAndReconnect verifies
// end-to-end D4 compliance live and across a full Service restart/reconnect:
//  1. PlanBuild persists os/build/run/<run_id> with BuildRunRecordTypeID inside
//     the disposable child Space, supporting typed lookup, type listing, and
//     typed Block unmarshal both live and after reconnect.
//  2. PromoteArtifact writes the promoted parent Space UnixFS tree and its
//     unixfs_world.FSNodeTypeID atomically (object rev 1 on create, rev 2 and
//     seqno +1 on overwrite, zero untyped intermediate state), both live and
//     after a post-restart reconnect.
//  3. Promoted parent Space objects reopen cleanly via unixfs_world.LookupFsType
//     and os_build.InspectUnixFSTree and are accepted by downstream workspaces
//     pinning them as PackageTrees (verifyPackageTreeObject).
func TestD4BuildRunRecordAndPromotedArtifactWorldTypesLiveAndReconnect(t *testing.T) {
	// Seed parent Space with pinned Buildroot source, approved Device, and saved Workspace.
	eval := &staticShowInfoEvaluator{rawJSON: sampleShowInfoJSON}
	h := newServiceHarness(t, nil, eval, false)
	brRef := h.seedUnixFSObject("os/sources/buildroot", sampleSourceFS("d4-br"))
	h.seedDevice("device/d4-builder", h.approvedTestDevice("worker/d4-builder"))
	h.seedWorkspace("os/workspace/d4-main", &os_workspace.SkiffOSWorkspace{
		Name:               "D4 Main",
		Board:              "intel/x64",
		BuildrootSourceKey: "os/sources/buildroot",
		BuildrootRevision:  brRef,
		OverrideFragments: []*os_workspace.WorkspaceOverrideFragment{
			{Path: "buildroot/override", Content: "BR2_x86_64=y\nBR2_PACKAGE_BUSYBOX=y\n"},
		},
		DraftRevision:         1,
		BuildrootConfigDigest: "1111111111111111111111111111111111111111111111111111111111111111",
	})

	// Plan and run a whole build granting two parent promotion targets (live + reconnect).
	liveTarget := "os/releases/d4-live-images"
	reconnTarget := "os/releases/d4-reconn-images"
	planResp, err := h.client.PlanBuild(h.ctx, &os_build_service.PlanBuildRequest{
		WorkspaceKey:   "os/workspace/d4-main",
		Mode:           os_build_service.BuildMode_BUILD_MODE_WHOLE,
		DeviceKey:      "device/d4-builder",
		PromoteTargets: []string{liveTarget, reconnTarget},
	})
	if err != nil {
		t.Fatalf("PlanBuild: %v", err)
	}
	planSnap := planResp.GetSnapshot()
	runID := planSnap.GetRunId()
	childSpaceID := planSnap.GetChildSpaceId()
	runKey := "os/build/run/" + runID

	// Verify child Space BuildRunRecord carries BuildRunRecordTypeID, rev >= 1,
	// appears in IterateObjectsWithType, and unmarshals cleanly.
	assertTypedBuildRunRecord := func(stage string) {
		t.Helper()
		prov := os_build_service.NewSpacewaveSubSpaceProvisioner(
			h.tb.Logger,
			h.tb.Bus,
			h.spaceRes.GetWorldEngineID(),
			h.runtime,
			h.consent,
		)
		child, release, oerr := prov.OpenRunSpace(h.ctx, childSpaceID)
		if oerr != nil {
			t.Fatalf("%s: OpenRunSpace: %v", stage, oerr)
		}
		defer release()
		gotType, terr := world_types.GetObjectType(h.ctx, child.WorldState, runKey)
		if terr != nil || gotType != os_build_service.BuildRunRecordTypeID {
			t.Fatalf("%s: GetObjectType(%s) = %q, err=%v; want %q", stage, runKey, gotType, terr, os_build_service.BuildRunRecordTypeID)
		}
		if cerr := world_types.CheckObjectType(h.ctx, child.WorldState, runKey, os_build_service.BuildRunRecordTypeID); cerr != nil {
			t.Fatalf("%s: CheckObjectType(%s): %v", stage, runKey, cerr)
		}
		_, runRev, rerr := world.LookupRootRef(h.ctx, child.Engine, runKey)
		if rerr != nil || runRev < 1 {
			t.Fatalf("%s: LookupRootRef(%s) rev=%d err=%v; want >= 1", stage, runKey, runRev, rerr)
		}
		var typedKeys []string
		if lerr := world_types.IterateObjectsWithType(h.ctx, child.WorldState, os_build_service.BuildRunRecordTypeID, func(k string) (bool, error) {
			typedKeys = append(typedKeys, k)
			return true, nil
		}); lerr != nil {
			t.Fatalf("%s: IterateObjectsWithType: %v", stage, lerr)
		}
		if !slices.Contains(typedKeys, runKey) {
			t.Fatalf("%s: IterateObjectsWithType(%s) = %v, missing %s", stage, os_build_service.BuildRunRecordTypeID, typedKeys, runKey)
		}

		// Re-open the typed World object and unmarshal BuildRunRecord cleanly.
		obj, exists, gerr := child.WorldState.GetObject(h.ctx, runKey)
		defer world.ReleaseObjectState(obj)
		if gerr != nil || !exists || obj == nil {
			t.Fatalf("%s: GetObject(%s) exists=%v err=%v", stage, runKey, exists, gerr)
		}
		var decoded *os_build_service.BuildRunRecord
		if _, _, aerr := world.AccessObjectState(h.ctx, obj, false, func(bcs *block.Cursor) error {
			var uerr error
			decoded, uerr = block.UnmarshalBlock[os_build_service.BuildRunRecord](h.ctx, bcs)
			return uerr
		}); aerr != nil {
			t.Fatalf("%s: typed unmarshal BuildRunRecord: %v", stage, aerr)
		}
		if decoded.GetRunId() != runID || decoded.GetPlanDigest() != planSnap.GetPlanDigest() {
			t.Fatalf("%s: reopened BuildRunRecord mismatch: run=%q plan=%q", stage, decoded.GetRunId(), decoded.GetPlanDigest())
		}
	}
	assertTypedBuildRunRecord("live-after-plan")

	// Start and complete the build.
	if _, err := h.client.StartBuild(h.ctx, &os_build_service.StartBuildRequest{
		RunId:      runID,
		PlanDigest: planSnap.GetPlanDigest(),
	}); err != nil {
		t.Fatalf("StartBuild: %v", err)
	}
	wCtx, cancelW := context.WithTimeout(h.ctx, 30*time.Second)
	doneLive := drainWatchToTerminal(t, wCtx, h.client, &os_build_service.WatchBuildRunRequest{
		RunId:        runID,
		ChildSpaceId: childSpaceID,
	})
	cancelW()
	if doneLive.GetPhase() != os_build_service.RunPhase_RUN_PHASE_SUCCEEDED || !doneLive.GetOutputsVerified() {
		t.Fatalf("live build phase=%s verified=%v reason=%q", doneLive.GetPhase(), doneLive.GetOutputsVerified(), doneLive.GetFailureReason())
	}

	// Helper verifying atomic transactional promotion (object rev +1, immediate typed
	// visibility to WaitSeqno watchers), FSNodeTypeID, UnixFS typed reopen, and
	// downstream workspace PackageTrees acceptance (verifyPackageTreeObject).
	assertPromotedParentTypedAndReopenable := func(
		stage string,
		client os_build_service.SRPCOSBuildServiceClient,
		targetKey string,
		wantRev uint64,
		expectSingleSeqno bool,
		downstreamWSKey string,
	) {
		t.Helper()
		seqBefore, serr := h.parentWS.GetSeqno(h.ctx)
		if serr != nil {
			t.Fatalf("%s: parent GetSeqno(before): %v", stage, serr)
		}
		watchTypeCh := make(chan string, 1)
		watchErrCh := make(chan error, 1)
		go func() {
			if _, werr := h.parentWS.WaitSeqno(h.ctx, seqBefore+1); werr != nil {
				watchErrCh <- werr
				return
			}
			got, gerr := world_types.GetObjectType(h.ctx, h.parentWS, targetKey)
			if gerr != nil {
				watchErrCh <- gerr
				return
			}
			watchTypeCh <- got
		}()

		promResp, perr := client.PromoteArtifact(h.ctx, &os_build_service.PromoteArtifactRequest{
			RunId:           runID,
			ChildSpaceId:    childSpaceID,
			TargetObjectKey: targetKey,
		})
		if perr != nil {
			t.Fatalf("%s: PromoteArtifact(%s): %v", stage, targetKey, perr)
		}
		select {
		case werr := <-watchErrCh:
			t.Fatalf("%s: parent WaitSeqno watcher error: %v", stage, werr)
		case watchedType := <-watchTypeCh:
			if watchedType != unixfs_world.FSNodeTypeID {
				t.Fatalf("%s: parent watcher observed intermediate type %q on first wakeup, want %q", stage, watchedType, unixfs_world.FSNodeTypeID)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("%s: timed out waiting for parent WaitSeqno watcher", stage)
		}
		if expectSingleSeqno {
			seqAfter, serr := h.parentWS.GetSeqno(h.ctx)
			if serr != nil {
				t.Fatalf("%s: parent GetSeqno(after): %v", stage, serr)
			}
			if seqAfter != seqBefore+1 {
				t.Fatalf("%s: overwrite PromoteArtifact(%s) advanced parent seqno from %d to %d, want +1", stage, targetKey, seqBefore, seqAfter)
			}
		}
		_, gotRev, revErr := world.LookupRootRef(h.ctx, h.parentEngine, targetKey)
		if revErr != nil || gotRev != wantRev {
			t.Fatalf("%s: parent LookupRootRef(%s) rev = %d, err=%v; want %d", stage, targetKey, gotRev, revErr, wantRev)
		}

		// Verify parent World TypeID, LookupFsType, and typed UnixFS inspection.
		gotType, terr := world_types.GetObjectType(h.ctx, h.parentWS, targetKey)
		if terr != nil || gotType != unixfs_world.FSNodeTypeID {
			t.Fatalf("%s: parent GetObjectType(%s) = %q, err=%v; want %q", stage, targetKey, gotType, terr, unixfs_world.FSNodeTypeID)
		}
		if cerr := world_types.CheckObjectType(h.ctx, h.parentWS, targetKey, unixfs_world.FSNodeTypeID); cerr != nil {
			t.Fatalf("%s: parent CheckObjectType(%s): %v", stage, targetKey, cerr)
		}
		fsType, isSet, lerr := unixfs_world.LookupFsType(h.ctx, h.parentWS, targetKey)
		if lerr != nil || !isSet || fsType != unixfs_world.FSType_FSType_FS_NODE {
			t.Fatalf("%s: LookupFsType(%s) = (%v, %v, %v), want (FS_NODE, true, nil)", stage, targetKey, fsType, isSet, lerr)
		}
		rootRef, rerr := block.UnmarshalBlockRefB58(promResp.GetRootRef())
		if rerr != nil {
			t.Fatalf("%s: UnmarshalBlockRefB58(%q): %v", stage, promResp.GetRootRef(), rerr)
		}
		treeManifest, ierr := os_build.InspectUnixFSTree(h.ctx, h.parentWS, targetKey, rootRef)
		if ierr != nil || treeManifest.Digest != promResp.GetManifestDigest() || treeManifest.EntryCount == 0 {
			t.Fatalf("%s: InspectUnixFSTree(%s) = %+v, err=%v; want digest %q", stage, targetKey, treeManifest, ierr, promResp.GetManifestDigest())
		}

		// Verify a downstream workspace pinning targetKey@RootRef as a PackageTree is accepted.
		h.seedWorkspace(downstreamWSKey, &os_workspace.SkiffOSWorkspace{
			Name:                  "Downstream " + stage,
			Board:                 "intel/x64",
			BuildrootSourceKey:    "os/sources/buildroot",
			BuildrootRevision:     brRef,
			PackageTrees:          []string{targetKey + "@" + promResp.GetRootRef()},
			DraftRevision:         1,
			BuildrootConfigDigest: "2222222222222222222222222222222222222222222222222222222222222222",
		})
		if _, derr := client.PlanBuild(h.ctx, &os_build_service.PlanBuildRequest{
			WorkspaceKey: downstreamWSKey,
			Mode:         os_build_service.BuildMode_BUILD_MODE_WHOLE,
			DeviceKey:    "device/d4-builder",
		}); derr != nil {
			t.Fatalf("%s: downstream PlanBuild pinning promoted %s failed: %v", stage, targetKey, derr)
		}
	}

	// Live promotion onto fresh target (rev 1), followed by idempotent re-promotion
	// (same RootRef + matching FSNodeTypeID keeps rev=1 and seqno unchanged).
	assertPromotedParentTypedAndReopenable("live-promote", h.client, liveTarget, 1, false, "os/workspace/d4-downstream-live")
	seqBeforeIdem, err := h.parentWS.GetSeqno(h.ctx)
	if err != nil {
		t.Fatalf("parent GetSeqno(before idempotent re-promote): %v", err)
	}
	if _, err := h.client.PromoteArtifact(h.ctx, &os_build_service.PromoteArtifactRequest{
		RunId:           runID,
		ChildSpaceId:    childSpaceID,
		TargetObjectKey: liveTarget,
	}); err != nil {
		t.Fatalf("idempotent re-promote(%s): %v", liveTarget, err)
	}
	seqAfterIdem, err := h.parentWS.GetSeqno(h.ctx)
	if err != nil {
		t.Fatalf("parent GetSeqno(after idempotent re-promote): %v", err)
	}
	if seqAfterIdem != seqBeforeIdem {
		t.Fatalf("idempotent re-promote changed parent seqno from %d to %d", seqBeforeIdem, seqAfterIdem)
	}
	if _, revIdem, err := world.LookupRootRef(h.ctx, h.parentEngine, liveTarget); err != nil || revIdem != 1 {
		t.Fatalf("idempotent re-promote rev = %d, err=%v; want 1", revIdem, err)
	}

	// Pre-seed reconnTarget as an untyped placeholder object (rev 1) to verify
	// post-restart PromoteArtifact atomically replaces both content (rev 1 -> 2)
	// and missing TypeID -> FSNodeTypeID in a single visible transaction.
	if err := world.ExecTransaction(h.ctx, h.parentEngine, true, func(txCtx context.Context, txWS world.WorldState) error {
		obj, _, cerr := world.CreateWorldObject(txCtx, txWS, reconnTarget, func(_ *block.Cursor) error {
			return nil
		})
		world.ReleaseObjectState(obj)
		return cerr
	}); err != nil {
		t.Fatalf("seed untyped placeholder %s: %v", reconnTarget, err)
	}

	// Mount a fresh Service (simulating daemon restart), verify typed reconnect watch,
	// typed child BuildRunRecord reopen, and post-restart PromoteArtifact (rev 2) + downstream pin.
	freshClient := newFreshSpaceClient(h)
	rCtx, cancelR := context.WithTimeout(h.ctx, 10*time.Second)
	reconn := drainWatchToTerminal(t, rCtx, freshClient, &os_build_service.WatchBuildRunRequest{
		RunId:        runID,
		ChildSpaceId: childSpaceID,
	})
	cancelR()
	if reconn.GetPhase() != os_build_service.RunPhase_RUN_PHASE_SUCCEEDED || !reconn.GetOutputsVerified() {
		t.Fatalf("reconnected WatchBuildRun phase=%s verified=%v reason=%q", reconn.GetPhase(), reconn.GetOutputsVerified(), reconn.GetFailureReason())
	}
	assertTypedBuildRunRecord("post-restart-reconnect")
	assertPromotedParentTypedAndReopenable("post-restart-promote", freshClient, reconnTarget, 2, false, "os/workspace/d4-downstream-reconn")
}
