package os_workspace_authoring_bridge

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/go-git/go-billy/v6/osfs"
	"github.com/go-git/go-git/v6"
	"github.com/go-git/go-git/v6/plumbing/object"
	resource_space "github.com/s4wave/spacewave/core/resource/space"
	git_block "github.com/s4wave/spacewave/db/git/block"
	git_world "github.com/s4wave/spacewave/db/git/world"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_billy "github.com/s4wave/spacewave/db/unixfs/billy"
	unixfs_sync "github.com/s4wave/spacewave/db/unixfs/sync"
	unixfs_world "github.com/s4wave/spacewave/db/unixfs/world"
	"github.com/s4wave/spacewave/db/world"
	os_kconfig "github.com/s4wave/spacewave/os/kconfig"
	os_workspace "github.com/s4wave/spacewave/os/workspace"
	"github.com/s4wave/spacewave/testbed"
)

// TestP02CrossSpaceGitCacheIsolationAndScopedRoots proves P0-2:
//  1. Default StagingRoot and ScratchRoot are isolated per Space ID (never
//     process-global shared paths when left empty in SpaceRegistrarConfig).
//  2. resolveGitRepo verifies CommitObject(normPin) inside THIS Space's Git
//     repo BEFORE reusing any cached checkout, so Space A cannot exfiltrate
//     Space B's cached commit SHA even if pointed at the same staging root.
func TestP02CrossSpaceGitCacheIsolationAndScopedRoots(t *testing.T) {
	// Spin up two isolated Space Worlds (Space A and Space B).
	ctx := t.Context()
	tbA, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tbA.Release)
	tbB, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tbB.Release)

	// Seed distinct commits into Space A and Space B Git repos.
	dirA := writeSkiffOSFixtureTree(t, false)
	if err := os.WriteFile(filepath.Join(dirA, "configs/intel/x64/metadata/description"), []byte("Space A secret\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	pinA := seedGitRepoSource(t, ctx, tbA, "os/sources/repo-a", dirA)

	dirB := writeSkiffOSFixtureTree(t, false)
	if err := os.WriteFile(filepath.Join(dirB, "configs/intel/x64/metadata/description"), []byte("Space B confidential\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	pinB := seedGitRepoSource(t, ctx, tbB, "os/sources/repo-b", dirB)
	if pinA == pinB {
		t.Fatalf("expected distinct commit SHAs for Space A and Space B, got %s", pinA)
	}

	// 1. Verify NewService isolates default staging/scratch per SpaceID when roots are empty.
	svcA := NewService(Options{
		Logger:     tbA.Logger,
		WorldState: tbA.WorldState,
		SpaceID:    "fixture-space-a",
	})
	svcB := NewService(Options{
		Logger:     tbB.Logger,
		WorldState: tbB.WorldState,
		SpaceID:    "fixture-space-b",
	})
	if svcA.resolver.stagingRoot == svcB.resolver.stagingRoot {
		t.Fatalf("Space A and Space B shared StagingRoot %q", svcA.resolver.stagingRoot)
	}
	if svcA.scratchRoot == svcB.scratchRoot {
		t.Fatalf("Space A and Space B shared ScratchRoot %q", svcA.scratchRoot)
	}
	if !strings.HasSuffix(svcA.resolver.stagingRoot, "fixture-space-a") || !strings.HasSuffix(svcB.resolver.stagingRoot, "fixture-space-b") {
		t.Fatalf("expected Space-scoped staging roots, got A=%q B=%q", svcA.resolver.stagingRoot, svcB.resolver.stagingRoot)
	}
	t.Cleanup(func() {
		_ = os.RemoveAll(svcA.resolver.stagingRoot)
		_ = os.RemoveAll(svcB.resolver.stagingRoot)
		_ = os.RemoveAll(svcA.scratchRoot)
		_ = os.RemoveAll(svcB.scratchRoot)
	})

	// 2. Defense-in-depth: even if two resolvers share one staging directory,
	//    Space A MUST NOT stage Space B's cached commit SHA when repo-a lacks pinB.
	sharedStage := filepath.Join(t.TempDir(), "shared-stage")
	resolverB := NewWorldSourceResolver(tbB.Logger, tbB.WorldState, sharedStage)
	resolvedB, err := resolverB.ResolveAndStage(ctx, SourceRef{ObjectKey: "os/sources/repo-b", Pin: pinB})
	if err != nil {
		t.Fatalf("Space B ResolveAndStage(pinB): %v", err)
	}
	if _, err := os.Stat(filepath.Join(resolvedB.StageDir, "configs/intel/x64/metadata/description")); err != nil {
		t.Fatalf("expected Space B staged file: %v", err)
	}

	resolverA := NewWorldSourceResolver(tbA.Logger, tbA.WorldState, sharedStage)
	if stolen, serr := resolverA.ResolveAndStage(ctx, SourceRef{ObjectKey: "os/sources/repo-a", Pin: pinB}); serr == nil || !strings.Contains(serr.Error(), ErrSourcePinMismatch.Error()) {
		t.Fatalf("P0-2 regression: Space A stole Space B's cached commit %s! resolved=%+v err=%v", pinB, stolen, serr)
	}

	// 3. Also prove end-to-end via NewSpaceServiceRegistrar with empty StagingRoot/ScratchRoot.
	unregister := resource_space.RegisterSpaceServiceRegistrar(NewSpaceServiceRegistrar(SpaceRegistrarConfig{
		EngineFactory: func(string) os_kconfig.Engine {
			return os_kconfig.NewQEMUAuthoringFixture()
		},
	}))
	t.Cleanup(unregister)

	bodyA := &testSpaceBody{engine: tbA.Engine, engineID: tbA.EngineID, bucketID: tbA.EngineBucketID, spaceID: "fixture-space-reg-a"}
	bodyB := &testSpaceBody{engine: tbB.Engine, engineID: tbB.EngineID, bucketID: tbB.EngineBucketID, spaceID: "fixture-space-reg-b"}
	t.Cleanup(func() {
		_ = os.RemoveAll(filepath.Join(os.TempDir(), "s4wave-os-authoring-stage", "fixture-space-reg-a"))
		_ = os.RemoveAll(filepath.Join(os.TempDir(), "s4wave-os-authoring-stage", "fixture-space-reg-b"))
		_ = os.RemoveAll(filepath.Join(os.TempDir(), "s4wave-os-authoring-scratch", "fixture-space-reg-a"))
		_ = os.RemoveAll(filepath.Join(os.TempDir(), "s4wave-os-authoring-scratch", "fixture-space-reg-b"))
	})
	clientB := os_workspace.NewSRPCWorkspaceAuthoringServiceClient(
		srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(
			resource_space.NewSpaceResourceWithSessionPeerID(tbB.Logger, tbB.Bus, bodyB, tbB.Volume.GetPeerID().String()).GetMux(),
		))),
	)
	clientA := os_workspace.NewSRPCWorkspaceAuthoringServiceClient(
		srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(
			resource_space.NewSpaceResourceWithSessionPeerID(tbA.Logger, tbA.Bus, bodyA, tbA.Volume.GetPeerID().String()).GetMux(),
		))),
	)
	if _, err := clientB.ImportProject(ctx, &os_workspace.ImportProjectRequest{
		WorkspaceKey: "os/workspace/b",
		SourceRoot:   "os/sources/repo-b@" + pinB,
		SkiffConfig:  []string{"intel/x64", "virt/qemu"},
	}); err != nil {
		t.Fatalf("Space B ImportProject: %v", err)
	}
	if _, err := clientA.ImportProject(ctx, &os_workspace.ImportProjectRequest{
		WorkspaceKey: "os/workspace/a",
		SourceRoot:   "os/sources/repo-a@" + pinB,
		SkiffConfig:  []string{"intel/x64", "virt/qemu"},
	}); err == nil || !strings.Contains(err.Error(), ErrSourcePinMismatch.Error()) {
		t.Fatalf("P0-2 regression: Space A imported Space B's commit SHA via SpaceResource, got err=%v", err)
	}
}

// TestP13GitWorktreeRequiresImmutableWorkdirPinAndDetectsDrift proves P1-3:
// mutable GitWorktree objects refuse HEAD commit-SHA pins, require their
// immutable workdir UnixFS root BlockRef, and detect workdir edits immediately
// without serving stale cached files.
func TestP13GitWorktreeRequiresImmutableWorkdirPinAndDetectsDrift(t *testing.T) {
	// Seed a Space Git Repo and check it out into a Space Git Worktree.
	ctx := t.Context()
	tb, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)
	sender := tb.Volume.GetPeerID()

	dirV1 := writeSkiffOSFixtureTree(t, false)
	if err := os.WriteFile(filepath.Join(dirV1, "configs/intel/x64/metadata/description"), []byte("worktree-v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	repo, err := git.PlainInit(dirV1, false)
	if err != nil {
		t.Fatal(err)
	}
	wt, err := repo.Worktree()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := wt.Add("."); err != nil {
		t.Fatal(err)
	}
	commitHash, err := wt.Commit("seed worktree v1", &git.CommitOptions{
		Author: &object.Signature{
			Name:  "Test",
			Email: "test@example.com",
			When:  time.Date(2026, 12, 19, 15, 0, 0, 0, time.UTC),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	headSHA := commitHash.String()
	const wtKey = "os/sources/wt-mutable"
	opTs := timestamppb.New(time.Date(2026, 12, 19, 15, 0, 0, 0, time.UTC))
	if _, err := git_world.GitClone(
		ctx,
		tb.WorldState,
		"os/sources/wt-repo",
		sender,
		&git_block.CloneOpts{Url: dirV1},
		nil,
		nil,
		&git_world.GitCreateWorktreeOp{
			ObjectKey:     wtKey,
			CreateWorkdir: true,
			WorkdirRef: &unixfs_world.UnixfsRef{
				ObjectKey: "os/sources/wt-mutable-workdir",
				FsType:    unixfs_world.FSType_FSType_FS_NODE,
			},
			CheckoutOpts: &git_block.CheckoutOpts{Force: true},
			Timestamp:    opTs,
		},
		opTs,
	); err != nil {
		t.Fatalf("GitClone with GitCreateWorktreeOp: %v", err)
	}

	readWorkdirRootPin := func() (string, string) {
		workdirRef, err := git_world.WorktreeLookupWorkdirRef(ctx, tb.WorldState, wtKey)
		if err != nil || workdirRef == nil {
			t.Fatalf("WorktreeLookupWorkdirRef: ref=%v err=%v", workdirRef, err)
		}
		obj, exists, err := tb.WorldState.GetObject(ctx, workdirRef.GetObjectKey())
		defer world.ReleaseObjectState(obj)
		if err != nil || !exists || obj == nil {
			t.Fatalf("lookup workdir object: exists=%v err=%v", exists, err)
		}
		rootRef, _, err := obj.GetRootRef(ctx)
		if err != nil {
			t.Fatalf("read workdir rootRef: %v", err)
		}
		return workdirRef.GetObjectKey(), rootRef.GetRootRef().MarshalString()
	}
	workdirKey, rootPin1 := readWorkdirRootPin()

	resolver := NewWorldSourceResolver(tb.Logger, tb.WorldState, filepath.Join(t.TempDir(), "stage"))

	// 1. Mutable GitWorktree MUST reject its HEAD commit SHA as a pin.
	if _, err := resolver.ResolveAndStage(ctx, SourceRef{ObjectKey: wtKey, Pin: headSHA}); err == nil || !strings.Contains(err.Error(), ErrSourcePinMismatch.Error()) {
		t.Fatalf("P1-3 regression: GitWorktree accepted mutable HEAD SHA %s, got err=%v", headSHA, err)
	}

	// 2. Pinning by immutable workdir root BlockRef succeeds and stages v1 content.
	staged1, err := resolver.ResolveAndStage(ctx, SourceRef{ObjectKey: wtKey, Pin: rootPin1})
	if err != nil {
		t.Fatalf("ResolveAndStage(rootPin1): %v", err)
	}
	raw1, err := os.ReadFile(filepath.Join(staged1.StageDir, "configs/intel/x64/metadata/description"))
	if err != nil || strings.TrimSpace(string(raw1)) != "worktree-v1" {
		t.Fatalf("expected worktree-v1 content, got %q err=%v", string(raw1), err)
	}

	// 3. Edit a file in the mutable workdir without changing HEAD; rootRef advances to rootPin2.
	dirV2 := writeSkiffOSFixtureTree(t, false)
	if err := os.WriteFile(filepath.Join(dirV2, "configs/intel/x64/metadata/description"), []byte("worktree-v2-dirty\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	srcCursor := unixfs_billy.NewBillyFSCursor(osfs.New(dirV2), "")
	srcHandle, err := unixfs.NewFSHandle(srcCursor)
	if err != nil {
		srcCursor.Release()
		t.Fatal(err)
	}
	defer srcHandle.Release()
	batchWriter := unixfs_world.NewBatchFSWriter(tb.WorldState, workdirKey, unixfs_world.FSType_FSType_FS_NODE, sender)
	if err := unixfs_sync.SyncToUnixfsBatch(ctx, batchWriter, srcHandle, nil); err != nil {
		t.Fatalf("mutate worktree workdir: %v", err)
	}
	_, rootPin2 := readWorkdirRootPin()
	if rootPin2 == rootPin1 {
		t.Fatal("expected workdir mutation to advance workdir root pin")
	}

	// 4. Old pin rootPin1 and unchanged HEAD SHA are both rejected; rootPin2 stages fresh v2 content.
	if _, err := resolver.ResolveAndStage(ctx, SourceRef{ObjectKey: wtKey, Pin: rootPin1}); err == nil || !strings.Contains(err.Error(), ErrSourcePinMismatch.Error()) {
		t.Fatalf("expected stale workdir pin %s rejected after edit, got %v", rootPin1, err)
	}
	if _, err := resolver.ResolveAndStage(ctx, SourceRef{ObjectKey: wtKey, Pin: headSHA}); err == nil || !strings.Contains(err.Error(), ErrSourcePinMismatch.Error()) {
		t.Fatalf("expected HEAD SHA rejected after workdir edit, got %v", err)
	}
	staged2, err := resolver.ResolveAndStage(ctx, SourceRef{ObjectKey: wtKey, Pin: rootPin2})
	if err != nil {
		t.Fatalf("ResolveAndStage(rootPin2): %v", err)
	}
	raw2, err := os.ReadFile(filepath.Join(staged2.StageDir, "configs/intel/x64/metadata/description"))
	if err != nil || strings.TrimSpace(string(raw2)) != "worktree-v2-dirty" {
		t.Fatalf("expected fresh worktree-v2-dirty content, got %q err=%v", string(raw2), err)
	}
}

// TestP15EnsureHydratedPreservesExtraConfigRootsAndDetectsRemotePinChange proves P1-5:
//  1. Reopening a saved workspace hydrates extra layer config roots (not nil).
//  2. When a remote peer commits a new source pin to the Space World, a session
//     with a cached pinnedWorkspaceMeta re-hydrates to the new pin instead of
//     serving stale cached sources.
//  3. A local unsaved Change Source (ImportProject) is NOT clobbered back to
//     the old saved pin before saving.
func TestP15EnsureHydratedPreservesExtraConfigRootsAndDetectsRemotePinChange(t *testing.T) {
	// Seed primary sources (v1 and v2) plus an extra config root supplying custom/extra.
	ctx := t.Context()
	tb, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)
	sender := tb.Volume.GetPeerID()

	primaryV1Dir := writeSkiffOSFixtureTree(t, false)
	if err := os.WriteFile(filepath.Join(primaryV1Dir, "configs/intel/x64/metadata/description"), []byte("Primary v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	pinV1 := seedUnixFSSource(t, ctx, tb, "os/sources/skiffos-v1", primaryV1Dir)

	primaryV2Dir := writeSkiffOSFixtureTree(t, false)
	if err := os.WriteFile(filepath.Join(primaryV2Dir, "configs/intel/x64/metadata/description"), []byte("Primary v2 updated\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	pinV2 := seedUnixFSSource(t, ctx, tb, "os/sources/skiffos-v2", primaryV2Dir)

	extraDir := t.TempDir()
	for rel, body := range map[string]string{
		"custom/extra/metadata/description": "Custom extra config layer\n",
		"custom/extra/buildroot/extra":      "BR2_PACKAGE_JQ=y\n",
	} {
		full := filepath.Join(extraDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	extraPin := seedUnixFSSource(t, ctx, tb, "os/sources/extra-layers", extraDir)

	// Register bridge on SpaceResource.
	stageRoot := filepath.Join(t.TempDir(), "stage")
	scratchRoot := filepath.Join(t.TempDir(), "scratch")
	unregister := resource_space.RegisterSpaceServiceRegistrar(NewSpaceServiceRegistrar(SpaceRegistrarConfig{
		StagingRoot: stageRoot,
		ScratchRoot: scratchRoot,
		EngineFactory: func(string) os_kconfig.Engine {
			return os_kconfig.NewQEMUAuthoringFixture()
		},
	}))
	t.Cleanup(unregister)

	body := &testSpaceBody{engine: tb.Engine, engineID: tb.EngineID, bucketID: tb.EngineBucketID, spaceID: fixtureSpaceID}
	dial := func() os_workspace.SRPCWorkspaceAuthoringServiceClient {
		res := resource_space.NewSpaceResourceWithSessionPeerID(tb.Logger, tb.Bus, body, sender.String())
		return os_workspace.NewSRPCWorkspaceAuthoringServiceClient(
			srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(res.GetMux()))),
		)
	}

	// 1. Import primary v1 + extra config root, resolve, and save rev 1.
	const wsKey = "os/workspace/p15-extras"
	client1 := dial()
	imp, err := client1.ImportProject(ctx, &os_workspace.ImportProjectRequest{
		WorkspaceKey:     wsKey,
		SourceRoot:       "os/sources/skiffos-v1@" + pinV1,
		ExtraConfigRoots: []string{"os/sources/extra-layers@" + extraPin},
		SkiffConfig:      []string{"intel/x64", "virt/qemu", "custom/extra"},
	})
	if err != nil {
		t.Fatalf("ImportProject with extra root: %v", err)
	}
	if _, err := client1.ResolveDraft(ctx, &os_workspace.ResolveDraftRequest{
		WorkspaceKey:          wsKey,
		DraftRevision:         1,
		BaseCommittedRevision: 0,
		Workspace:             imp.GetState().GetWorkspace(),
	}); err != nil {
		t.Fatalf("ResolveDraft rev 1: %v", err)
	}
	save1, err := client1.SaveDraft(ctx, &os_workspace.SaveDraftRequest{
		WorkspaceKey:              wsKey,
		DraftRevision:             1,
		ExpectedCommittedRevision: 0,
	})
	if err != nil || !save1.GetSaved() {
		t.Fatalf("SaveDraft rev 1: saved=%v err=%v", save1.GetSaved(), err)
	}

	// Verify saved workspace persisted the extra layer's real World key and pin.
	savedWS, exists, err := os_workspace.ReadWorkspace(ctx, tb.WorldState, wsKey)
	if err != nil || !exists {
		t.Fatalf("ReadWorkspace: exists=%v err=%v", exists, err)
	}
	foundExtraPin := false
	for _, layer := range savedWS.GetLayers() {
		if layer.GetName() == "custom/extra" && layer.GetSourceObjectKey() == "os/sources/extra-layers" && layer.GetSourceRevision() == extraPin {
			foundExtraPin = true
		}
	}
	if !foundExtraPin {
		t.Fatalf("expected saved layer custom/extra to preserve extra-layers pin, got layers=%+v", savedWS.GetLayers())
	}

	// 2. Reopen on a fresh SpaceResource: ensureHydrated MUST restore extraRefs!
	client2 := dial()
	prevReopen, err := client2.PreviewLayers(ctx, &os_workspace.PreviewLayersRequest{
		WorkspaceKey: wsKey,
		Board:        "intel/x64",
		Layers:       savedWS.GetLayers(),
	})
	if err != nil || prevReopen.GetLayerPlan().GetBlocked() {
		t.Fatalf("P1-5 regression: reopened PreviewLayers failed to hydrate extra config root: err=%v plan=%+v", err, prevReopen.GetLayerPlan())
	}
	sawExtra := false
	for _, eff := range prevReopen.GetLayerPlan().GetEffectiveLayers() {
		if eff.GetName() == "custom/extra" && eff.GetSourceObjectKey() == "os/sources/extra-layers" {
			sawExtra = true
		}
	}
	if !sawExtra {
		t.Fatalf("expected hydrated PreviewLayers to include custom/extra from os/sources/extra-layers, got %+v", prevReopen.GetLayerPlan().GetEffectiveLayers())
	}

	// 3. Peer B commits rev 2 switching saved workspace to skiffos-v2@pinV2.
	remoteWS := savedWS.CloneVT()
	remoteWS.SkiffosSourceKey = "os/sources/skiffos-v2"
	remoteWS.SkiffosRevision = pinV2
	remoteWS.DraftRevision = 2
	for _, l := range remoteWS.GetLayers() {
		if l.GetSourceObjectKey() == "os/sources/skiffos-v1" {
			l.SourceObjectKey = "os/sources/skiffos-v2"
			l.SourceRevision = pinV2
		}
	}
	remoteWS.BaseRevisionDigest = remoteWS.CanonicalDigest()
	if _, _, err := tb.WorldState.ApplyWorldOp(ctx, os_workspace.NewSaveWorkspaceOp(wsKey, 1, remoteWS, time.Now()), sender); err != nil {
		t.Fatalf("remote peer SaveWorkspaceOp rev 2: %v", err)
	}

	// Cached client2 MUST re-hydrate to skiffos-v2@pinV2 on next call (NOT stale v1)!
	prevAfterRemote, err := client2.PreviewLayers(ctx, &os_workspace.PreviewLayersRequest{
		WorkspaceKey: wsKey,
		Board:        "intel/x64",
		Layers:       remoteWS.GetLayers(),
	})
	if err != nil {
		t.Fatalf("PreviewLayers after remote pin change: %v", err)
	}
	sawV2Desc := false
	for _, eff := range prevAfterRemote.GetLayerPlan().GetEffectiveLayers() {
		if eff.GetName() == "intel/x64" && strings.Contains(eff.GetDescription(), "Primary v2 updated") && eff.GetSourceObjectKey() == "os/sources/skiffos-v2" {
			sawV2Desc = true
		}
	}
	if !sawV2Desc {
		t.Fatalf("P1-5 regression: cached session served stale v1 source instead of re-hydrating v2: %+v", prevAfterRemote.GetLayerPlan().GetEffectiveLayers())
	}

	// 4. Local unsaved Change Source back to v1 on client2 stays v1 before saving.
	if _, err := client2.ImportProject(ctx, &os_workspace.ImportProjectRequest{
		WorkspaceKey:     wsKey,
		SourceRoot:       "os/sources/skiffos-v1@" + pinV1,
		ExtraConfigRoots: []string{"os/sources/extra-layers@" + extraPin},
		SkiffConfig:      []string{"intel/x64", "virt/qemu", "custom/extra"},
	}); err != nil {
		t.Fatalf("local Change Source ImportProject: %v", err)
	}
	prevLocalChange, err := client2.PreviewLayers(ctx, &os_workspace.PreviewLayersRequest{
		WorkspaceKey: wsKey,
		Board:        "intel/x64",
		Layers: []*os_workspace.SkiffOSLayer{
			{Name: "intel/x64"},
			{Name: "virt/qemu"},
			{Name: "custom/extra"},
		},
	})
	if err != nil {
		t.Fatalf("PreviewLayers after local Change Source: %v", err)
	}
	sawLocalV1 := false
	for _, eff := range prevLocalChange.GetLayerPlan().GetEffectiveLayers() {
		if eff.GetName() == "intel/x64" && strings.Contains(eff.GetDescription(), "Primary v1") && eff.GetSourceObjectKey() == "os/sources/skiffos-v1" {
			sawLocalV1 = true
		}
	}
	if !sawLocalV1 {
		t.Fatalf("expected local unsaved Change Source to stay on v1, got %+v", prevLocalChange.GetLayerPlan().GetEffectiveLayers())
	}
}

// TestP03BridgeStaleSaveWithBumpedExpectedRevisionRejected proves P0-3 over the
// real SpaceResource.GetMux() StarPC bridge: when Peer B advances the Space
// World to revision 2 while User A holds a draft resolved against base 1,
// submitting SaveDraft(expectedCommittedRevision=2) fails closed with a
// SolveConflict and leaves Peer B's revision 2 untouched.
func TestP03BridgeStaleSaveWithBumpedExpectedRevisionRejected(t *testing.T) {
	// Start Space World, seed pinned source, and register the real bridge.
	ctx := t.Context()
	tb, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)
	sender := tb.Volume.GetPeerID()
	pin := seedUnixFSSource(t, ctx, tb, "os/sources/skiffos-p03", writeSkiffOSFixtureTree(t, false))

	unregister := resource_space.RegisterSpaceServiceRegistrar(NewSpaceServiceRegistrar(SpaceRegistrarConfig{
		StagingRoot: filepath.Join(t.TempDir(), "stage"),
		ScratchRoot: filepath.Join(t.TempDir(), "scratch"),
		EngineFactory: func(string) os_kconfig.Engine {
			return os_kconfig.NewQEMUAuthoringFixture()
		},
	}))
	t.Cleanup(unregister)

	body := &testSpaceBody{engine: tb.Engine, engineID: tb.EngineID, bucketID: tb.EngineBucketID, spaceID: fixtureSpaceID}
	spaceRes := resource_space.NewSpaceResourceWithSessionPeerID(tb.Logger, tb.Bus, body, sender.String())
	client := os_workspace.NewSRPCWorkspaceAuthoringServiceClient(
		srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(spaceRes.GetMux()))),
	)

	// 1. User A imports, resolves rev 1 (base 0), and saves rev 1.
	const wsKey = "os/workspace/p03-bridge"
	imp, err := client.ImportProject(ctx, &os_workspace.ImportProjectRequest{
		WorkspaceKey: wsKey,
		SourceRoot:   "os/sources/skiffos-p03@" + pin,
		SkiffConfig:  []string{"intel/x64", "virt/qemu"},
	})
	if err != nil {
		t.Fatalf("ImportProject: %v", err)
	}
	if _, err := client.ResolveDraft(ctx, &os_workspace.ResolveDraftRequest{
		WorkspaceKey:          wsKey,
		DraftRevision:         1,
		BaseCommittedRevision: 0,
		Workspace:             imp.GetState().GetWorkspace(),
	}); err != nil {
		t.Fatalf("ResolveDraft rev 1: %v", err)
	}
	save1, err := client.SaveDraft(ctx, &os_workspace.SaveDraftRequest{
		WorkspaceKey:              wsKey,
		DraftRevision:             1,
		ExpectedCommittedRevision: 0,
	})
	if err != nil || !save1.GetSaved() {
		t.Fatalf("SaveDraft rev 1: saved=%v err=%v", save1.GetSaved(), err)
	}

	// 2. User A resolves rev 2 against base 1.
	draftA := save1.GetState().GetWorkspace().CloneVT()
	draftA.Name = "user-a-rev-1-based"
	if _, err := client.ResolveDraft(ctx, &os_workspace.ResolveDraftRequest{
		WorkspaceKey:          wsKey,
		DraftRevision:         2,
		BaseCommittedRevision: 1,
		Workspace:             draftA,
		Edits: []*os_kconfig.KconfigEdit{
			{Domain: os_kconfig.KconfigDomain_KCONFIG_DOMAIN_BUILDROOT, SymbolName: "BR2_PACKAGE_JQ", Value: "y"},
		},
	}); err != nil {
		t.Fatalf("ResolveDraft rev 2: %v", err)
	}

	// 3. Peer B commits rev 2 to Space World.
	peerB := save1.GetState().GetWorkspace().CloneVT()
	peerB.Name = "peer-b-rev-2"
	peerB.DraftRevision = 2
	peerB.BaseRevisionDigest = peerB.CanonicalDigest()
	if _, _, err := tb.WorldState.ApplyWorldOp(ctx, os_workspace.NewSaveWorkspaceOp(wsKey, 1, peerB, time.Now()), sender); err != nil {
		t.Fatalf("Peer B commit rev 2: %v", err)
	}

	// 4. Stale client sends SaveDraft(draftRevision=2, expectedCommittedRevision=2) over bridge.
	staleResp, err := client.SaveDraft(ctx, &os_workspace.SaveDraftRequest{
		WorkspaceKey:              wsKey,
		DraftRevision:             2,
		ExpectedCommittedRevision: 2,
	})
	if err != nil {
		t.Fatalf("SaveDraft P0-3 conflict unexpected error: %v", err)
	}
	if staleResp.GetSaved() {
		t.Fatal("P0-3 bridge regression: stale base-1 draft overwrote Peer B rev 2")
	}
	if staleResp.GetState().GetSolveState().GetConflict().GetExpectedBaseRevision() != 1 ||
		staleResp.GetState().GetSolveState().GetConflict().GetActualHeadRevision() != 2 {
		t.Fatalf("expected SolveConflict(base=1, head=2), got %+v", staleResp.GetState().GetSolveState())
	}
	headWS, exists, err := os_workspace.ReadWorkspace(ctx, tb.WorldState, wsKey)
	if err != nil || !exists || headWS.GetDraftRevision() != 2 || headWS.GetName() != "peer-b-rev-2" {
		t.Fatalf("Peer B rev 2 was overwritten: exists=%v rev=%d name=%q err=%v", exists, headWS.GetDraftRevision(), headWS.GetName(), err)
	}
}

// TestD3ExternalRevisionRefreshDoesNotLockSaves proves D3:
//  1. When ApplyProviderSelection or a concurrent peer commits rev 2 with
//     unchanged source pins, bridge.ensureHydrated syncs AuthoringController's
//     committed head monotonically so stale base-1 resolves are fenced with
//     SolveConflict(expected=1, actual=2) while base-2 resolves succeed and
//     SaveDraft commits rev 3 preserving rev 2's system_sources.
//  2. When an unsaved local draft is already open when rev 4 lands externally,
//     SyncCommittedWorkspace preserves draft safety so stale SaveDraft attempts
//     stay fenced, and a "Keep mine" ResolveDraft(base=4) + SaveDraft commits
//     rev 5 preserving rev 4's system_sources.
func TestD3ExternalRevisionRefreshDoesNotLockSaves(t *testing.T) {
	// Seed a primary SkiffOS source and mount the authoring bridge on SpaceResource.
	ctx := t.Context()
	tb, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)
	sender := tb.Volume.GetPeerID()

	skiffDir := writeSkiffOSFixtureTree(t, false)
	pin := seedUnixFSSource(t, ctx, tb, "os/sources/skiffos", skiffDir)
	unregister := resource_space.RegisterSpaceServiceRegistrar(NewSpaceServiceRegistrar(SpaceRegistrarConfig{
		StagingRoot: filepath.Join(t.TempDir(), "stage"),
		ScratchRoot: filepath.Join(t.TempDir(), "scratch"),
		EngineFactory: func(string) os_kconfig.Engine {
			return os_kconfig.NewQEMUAuthoringFixture()
		},
	}))
	t.Cleanup(unregister)

	body := &testSpaceBody{engine: tb.Engine, engineID: tb.EngineID, bucketID: tb.EngineBucketID, spaceID: fixtureSpaceID}
	res := resource_space.NewSpaceResourceWithSessionPeerID(tb.Logger, tb.Bus, body, sender.String())
	client := os_workspace.NewSRPCWorkspaceAuthoringServiceClient(
		srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(res.GetMux()))),
	)

	// 1. Import, resolve, and save workspace at rev 1.
	const wsKey = "os/workspace/d3-provider-refresh"
	imp, err := client.ImportProject(ctx, &os_workspace.ImportProjectRequest{
		WorkspaceKey: wsKey,
		SourceRoot:   "os/sources/skiffos@" + pin,
		SkiffConfig:  []string{"intel/x64", "virt/qemu"},
	})
	if err != nil {
		t.Fatalf("ImportProject: %v", err)
	}
	if _, err := client.ResolveDraft(ctx, &os_workspace.ResolveDraftRequest{
		WorkspaceKey:          wsKey,
		DraftRevision:         1,
		BaseCommittedRevision: 0,
		Workspace:             imp.GetState().GetWorkspace(),
	}); err != nil {
		t.Fatalf("ResolveDraft rev 1: %v", err)
	}
	save1, err := client.SaveDraft(ctx, &os_workspace.SaveDraftRequest{
		WorkspaceKey:              wsKey,
		DraftRevision:             1,
		ExpectedCommittedRevision: 0,
	})
	if err != nil || !save1.GetSaved() {
		t.Fatalf("SaveDraft rev 1: saved=%v err=%v", save1.GetSaved(), err)
	}

	// 2. Commit rev 2 directly via SaveWorkspaceOp (simulating ApplyProviderSelection with unchanged source pins).
	rev2 := save1.GetState().GetWorkspace().CloneVT()
	rev2.SourceMode = os_workspace.SystemSourceMode_SYSTEM_SOURCE_MODE_SPACEWAVE_OS
	rev2.SystemSources = &os_workspace.SystemSourcesConfig{
		TargetArch:   "amd64",
		TargetAbi:    "glibc",
		BootProtocol: "efi",
		RequireS4Fs:  true,
	}
	rev2.DraftRevision = 2
	rev2.BaseRevisionDigest = rev2.CanonicalDigest()
	if _, _, err := tb.WorldState.ApplyWorldOp(ctx, os_workspace.NewSaveWorkspaceOp(wsKey, 1, rev2, time.Now()), sender); err != nil {
		t.Fatalf("ApplyWorldOp rev 2: %v", err)
	}

	// 3. Stale client targeting baseCommittedRevision=1 is fenced with SolveConflict(expected=1, actual=2).
	staleRes, err := client.ResolveDraft(ctx, &os_workspace.ResolveDraftRequest{
		WorkspaceKey:          wsKey,
		DraftRevision:         2,
		BaseCommittedRevision: 1,
		Edits: []*os_kconfig.KconfigEdit{
			{Domain: os_kconfig.KconfigDomain_KCONFIG_DOMAIN_BUILDROOT, SymbolName: "BR2_PACKAGE_JQ", Value: "y"},
		},
	})
	if err != nil {
		t.Fatalf("stale ResolveDraft unexpected error: %v", err)
	}
	staleConflict := staleRes.GetSolveState().GetConflict()
	if staleConflict == nil || staleConflict.GetExpectedBaseRevision() != 1 || staleConflict.GetActualHeadRevision() != 2 {
		t.Fatalf("expected SolveConflict(base=1, head=2) for stale resolve, got %+v", staleRes.GetSolveState())
	}

	// 4. Fresh ResolveDraft(baseCommittedRevision=2) with edits only succeeds and SaveDraft commits rev 3 preserving system_sources.
	freshRes, err := client.ResolveDraft(ctx, &os_workspace.ResolveDraftRequest{
		WorkspaceKey:          wsKey,
		DraftRevision:         2,
		BaseCommittedRevision: 2,
		Edits: []*os_kconfig.KconfigEdit{
			{Domain: os_kconfig.KconfigDomain_KCONFIG_DOMAIN_BUILDROOT, SymbolName: "BR2_PACKAGE_JQ", Value: "y"},
		},
	})
	if err != nil {
		t.Fatalf("ResolveDraft rev 2: %v", err)
	}
	if freshRes.GetSolveState().GetResolved() == nil || !freshRes.GetSolveState().GetResolved().GetCanSave() {
		t.Fatalf("expected SolveResolved(CanSave=true) after external rev 2, got %+v", freshRes.GetSolveState())
	}
	save3, err := client.SaveDraft(ctx, &os_workspace.SaveDraftRequest{
		WorkspaceKey:              wsKey,
		DraftRevision:             2,
		ExpectedCommittedRevision: 2,
	})
	if err != nil || !save3.GetSaved() {
		t.Fatalf("SaveDraft rev 3: saved=%v err=%v state=%+v", save3.GetSaved(), err, save3.GetState())
	}
	head3, exists, err := os_workspace.ReadWorkspace(ctx, tb.WorldState, wsKey)
	if err != nil || !exists || head3.GetDraftRevision() != 3 {
		t.Fatalf("expected saved rev 3, got exists=%v rev=%d err=%v", exists, head3.GetDraftRevision(), err)
	}
	if head3.GetSourceMode() != os_workspace.SystemSourceMode_SYSTEM_SOURCE_MODE_SPACEWAVE_OS ||
		head3.GetSystemSources().GetBootProtocol() != "efi" ||
		!head3.GetSystemSources().GetRequireS4Fs() {
		t.Fatalf("rev 3 dropped rev 2 system_sources: mode=%v sources=%+v", head3.GetSourceMode(), head3.GetSystemSources())
	}
	if !strings.Contains(head3.GetOverrideFragment("buildroot/override"), "BR2_PACKAGE_JQ=y") {
		t.Fatalf("rev 3 missing BR2_PACKAGE_JQ=y override: %q", head3.GetOverrideFragment("buildroot/override"))
	}

	// 5. Open an unsaved local draft at base=3, then commit rev 4 externally; verify draft safety and Keep-mine recovery.
	draft4Res, err := client.ResolveDraft(ctx, &os_workspace.ResolveDraftRequest{
		WorkspaceKey:          wsKey,
		DraftRevision:         4,
		BaseCommittedRevision: 3,
		Workspace:             head3.CloneVT(),
		Edits: []*os_kconfig.KconfigEdit{
			{Domain: os_kconfig.KconfigDomain_KCONFIG_DOMAIN_LINUX, SymbolName: "CONFIG_WIREGUARD", Value: "m"},
		},
	})
	if err != nil || draft4Res.GetSolveState().GetResolved() == nil {
		t.Fatalf("ResolveDraft draft 4 at base 3 failed: err=%v state=%+v", err, draft4Res.GetSolveState())
	}
	rev4 := head3.CloneVT()
	rev4.SystemSources = &os_workspace.SystemSourcesConfig{
		TargetArch:   "amd64",
		TargetAbi:    "musl",
		BootProtocol: "bios_bzimage",
		RequireS4Fs:  true,
	}
	rev4.DraftRevision = 4
	rev4.BaseRevisionDigest = rev4.CanonicalDigest()
	if _, _, err := tb.WorldState.ApplyWorldOp(ctx, os_workspace.NewSaveWorkspaceOp(wsKey, 3, rev4, time.Now()), sender); err != nil {
		t.Fatalf("ApplyWorldOp rev 4: %v", err)
	}

	// Trigger ensureHydrated while the unsaved draft is open; stale saves must still fail closed.
	if _, err := client.PreviewLayers(ctx, &os_workspace.PreviewLayersRequest{
		WorkspaceKey: wsKey,
		Board:        rev4.GetBoard(),
		Layers:       rev4.GetLayers(),
	}); err != nil {
		t.Fatalf("PreviewLayers during unsaved draft: %v", err)
	}
	staleSave3, err := client.SaveDraft(ctx, &os_workspace.SaveDraftRequest{
		WorkspaceKey:              wsKey,
		DraftRevision:             4,
		ExpectedCommittedRevision: 3,
	})
	if err != nil || staleSave3.GetSaved() {
		t.Fatalf("expected stale SaveDraft(base=3) to fail closed, saved=%v err=%v", staleSave3.GetSaved(), err)
	}
	if staleSave3.GetState().GetSolveState().GetConflict().GetExpectedBaseRevision() != 3 ||
		staleSave3.GetState().GetSolveState().GetConflict().GetActualHeadRevision() != 4 {
		t.Fatalf("expected SolveConflict(base=3, head=4), got %+v", staleSave3.GetState().GetSolveState())
	}
	staleSave4, err := client.SaveDraft(ctx, &os_workspace.SaveDraftRequest{
		WorkspaceKey:              wsKey,
		DraftRevision:             4,
		ExpectedCommittedRevision: 4,
	})
	if err == nil && staleSave4.GetSaved() {
		t.Fatalf("expected un-rebased SaveDraft(expected=4) to fail closed, got saved=true")
	}

	// Recover via Keep-mine ResolveDraft(base=4, draft=5) and commit rev 5 preserving rev 4's system_sources.
	keepMineRes, err := client.ResolveDraft(ctx, &os_workspace.ResolveDraftRequest{
		WorkspaceKey:          wsKey,
		DraftRevision:         5,
		BaseCommittedRevision: 4,
		Workspace:             rev4.CloneVT(),
		Edits: []*os_kconfig.KconfigEdit{
			{Domain: os_kconfig.KconfigDomain_KCONFIG_DOMAIN_LINUX, SymbolName: "CONFIG_WIREGUARD", Value: "m"},
		},
	})
	if err != nil || keepMineRes.GetSolveState().GetResolved() == nil || !keepMineRes.GetSolveState().GetResolved().GetCanSave() {
		t.Fatalf("Keep-mine ResolveDraft(base=4) failed: err=%v state=%+v", err, keepMineRes.GetSolveState())
	}
	save5, err := client.SaveDraft(ctx, &os_workspace.SaveDraftRequest{
		WorkspaceKey:              wsKey,
		DraftRevision:             5,
		ExpectedCommittedRevision: 4,
	})
	if err != nil || !save5.GetSaved() {
		t.Fatalf("SaveDraft rev 5: saved=%v err=%v state=%+v", save5.GetSaved(), err, save5.GetState())
	}
	head5, exists, err := os_workspace.ReadWorkspace(ctx, tb.WorldState, wsKey)
	if err != nil || !exists || head5.GetDraftRevision() != 5 {
		t.Fatalf("expected saved rev 5, got exists=%v rev=%d err=%v", exists, head5.GetDraftRevision(), err)
	}
	if head5.GetSystemSources().GetBootProtocol() != "bios_bzimage" || head5.GetSystemSources().GetTargetAbi() != "musl" {
		t.Fatalf("rev 5 dropped rev 4 system_sources: %+v", head5.GetSystemSources())
	}
	if !strings.Contains(head5.GetOverrideFragment("kernel/override"), "CONFIG_WIREGUARD=m") {
		t.Fatalf("rev 5 missing CONFIG_WIREGUARD=m override: %q", head5.GetOverrideFragment("kernel/override"))
	}
}
