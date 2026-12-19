package os_workspace_authoring_bridge

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aperturerobotics/starpc/srpc"
	"github.com/go-git/go-billy/v6/osfs"
	resource_space "github.com/s4wave/spacewave/core/resource/space"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_billy "github.com/s4wave/spacewave/db/unixfs/billy"
	unixfs_sync "github.com/s4wave/spacewave/db/unixfs/sync"
	unixfs_world "github.com/s4wave/spacewave/db/unixfs/world"
	"github.com/s4wave/spacewave/db/world"
	os_kconfig "github.com/s4wave/spacewave/os/kconfig"
	os_workspace "github.com/s4wave/spacewave/os/workspace"
	"github.com/s4wave/spacewave/testbed"
)

// writeDownloadsFixtureDir writes a minimal offline downloads directory with a
// single archive payload so distinct versions produce distinct UnixFS roots.
func writeDownloadsFixtureDir(t *testing.T, name, content string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write downloads fixture %s: %v", name, err)
	}
	return dir
}

// mutateUnixFSSource overwrites an existing UnixFS object's contents with dir
// and returns its new canonical root BlockRef string.
func mutateUnixFSSource(t *testing.T, tb *testbed.Testbed, objKey, dir string) string {
	t.Helper()
	// Sync dir into the existing UnixFS World object without re-initializing it.
	ctx := t.Context()
	sender := tb.Volume.GetPeerID()
	srcCursor := unixfs_billy.NewBillyFSCursor(osfs.New(dir), "")
	srcHandle, err := unixfs.NewFSHandle(srcCursor)
	if err != nil {
		srcCursor.Release()
		t.Fatalf("open mutated dir handle: %v", err)
	}
	defer srcHandle.Release()
	batchWriter := unixfs_world.NewBatchFSWriter(tb.WorldState, objKey, unixfs_world.FSType_FSType_FS_NODE, sender)
	if err := unixfs_sync.SyncToUnixfsBatch(ctx, batchWriter, srcHandle, nil); err != nil {
		t.Fatalf("sync mutated unixfs %s: %v", objKey, err)
	}

	// Read back the updated root BlockRef.
	obj, exists, err := tb.WorldState.GetObject(ctx, objKey)
	defer world.ReleaseObjectState(obj)
	if err != nil || !exists || obj == nil {
		t.Fatalf("lookup mutated unixfs %s: exists=%v err=%v", objKey, exists, err)
	}
	rootRef, _, err := obj.GetRootRef(ctx)
	if err != nil {
		t.Fatalf("get mutated root ref %s: %v", objKey, err)
	}
	return rootRef.GetRootRef().MarshalString()
}

// TestDownloadsPinEndToEndPreserveChangeClear proves that offline downloads
// pins set through ResolveDraft are verified, persisted by SaveDraft, preserved
// across edits-only ResolveDraft and fresh Service rehydration, updated on
// change, and cleared when emptied.
func TestDownloadsPinEndToEndPreserveChangeClear(t *testing.T) {
	// Start an in-memory Space World testbed and seed SkiffOS + two downloads trees.
	ctx := t.Context()
	tb, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)
	sender := tb.Volume.GetPeerID()
	skiffPin := seedUnixFSSource(t, ctx, tb, "os/sources/skiffos-dl-e2e", writeSkiffOSFixtureTree(t, true))
	dlPin1 := seedUnixFSSource(t, ctx, tb, "os/downloads/v1", writeDownloadsFixtureDir(t, "busybox-1.tar.bz2", "archive-v1"))
	dlPin2 := seedUnixFSSource(t, ctx, tb, "os/downloads/v2", writeDownloadsFixtureDir(t, "busybox-2.tar.bz2", "archive-v2"))

	// Register the Space-scoped bridge on a writable SpaceResource over StarPC.
	stageRoot := filepath.Join(t.TempDir(), "stage")
	scratchRoot := filepath.Join(t.TempDir(), "scratch")
	unregister := resource_space.RegisterSpaceServiceRegistrar(NewSpaceServiceRegistrar(SpaceRegistrarConfig{
		StagingRoot: stageRoot,
		ScratchRoot: scratchRoot,
		Now:         func() time.Time { return time.Unix(1_800_001_000, 0).UTC() },
		EngineFactory: func(_ string) os_kconfig.Engine {
			return os_kconfig.NewQEMUAuthoringFixture()
		},
	}))
	t.Cleanup(unregister)
	body := &testSpaceBody{
		engine:   tb.Engine,
		engineID: tb.EngineID,
		bucketID: tb.EngineBucketID,
		spaceID:  fixtureSpaceID,
	}
	spaceRes := resource_space.NewSpaceResourceWithSessionPeerID(tb.Logger, tb.Bus, body, sender.String())
	t.Cleanup(spaceRes.Close)
	client := os_workspace.NewSRPCWorkspaceAuthoringServiceClient(
		srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(spaceRes.GetMux()))),
	)

	// 1. Import project, set downloads pin v1 in ResolveDraft, and save to World.
	const wsKey = "os/workspace/dl-e2e"
	impResp, err := client.ImportProject(ctx, &os_workspace.ImportProjectRequest{
		WorkspaceKey: wsKey,
		SourceRoot:   "os/sources/skiffos-dl-e2e@" + skiffPin,
		SkiffConfig:  []string{"intel/x64", "virt/qemu"},
	})
	if err != nil {
		t.Fatalf("ImportProject: %v", err)
	}
	draft1 := impResp.GetState().GetWorkspace().CloneVT()
	draft1.DownloadsSourceKey = "os/downloads/v1"
	draft1.DownloadsRevision = dlPin1
	res1, err := client.ResolveDraft(ctx, &os_workspace.ResolveDraftRequest{
		WorkspaceKey:          wsKey,
		DraftRevision:         1,
		BaseCommittedRevision: 0,
		Workspace:             draft1,
	})
	if err != nil {
		t.Fatalf("ResolveDraft(set v1): %v", err)
	}
	if !res1.GetSolveState().GetResolved().GetCanSave() {
		t.Fatalf("ResolveDraft(set v1) expected can_save=true, got %+v", res1.GetSolveState())
	}
	save1, err := client.SaveDraft(ctx, &os_workspace.SaveDraftRequest{
		WorkspaceKey:              wsKey,
		DraftRevision:             1,
		ExpectedCommittedRevision: 0,
	})
	if err != nil || !save1.GetSaved() {
		t.Fatalf("SaveDraft(v1): saved=%v err=%v", save1.GetSaved(), err)
	}
	saved1, exists, err := os_workspace.ReadWorkspace(ctx, tb.WorldState, wsKey)
	if err != nil || !exists {
		t.Fatalf("ReadWorkspace(v1): exists=%v err=%v", exists, err)
	}
	if saved1.GetDownloadsSourceKey() != "os/downloads/v1" || saved1.GetDownloadsRevision() != dlPin1 {
		t.Fatalf("saved v1 downloads = (%q, %q), want (%q, %q)", saved1.GetDownloadsSourceKey(), saved1.GetDownloadsRevision(), "os/downloads/v1", dlPin1)
	}

	// 2. Preserve downloads pin across an edits-only ResolveDraft (Workspace: nil) and SaveDraft.
	res2, err := client.ResolveDraft(ctx, &os_workspace.ResolveDraftRequest{
		WorkspaceKey:          wsKey,
		DraftRevision:         2,
		BaseCommittedRevision: 1,
		Edits: []*os_kconfig.KconfigEdit{
			{
				Domain:     os_kconfig.KconfigDomain_KCONFIG_DOMAIN_BUILDROOT,
				SymbolName: "BR2_PACKAGE_JQ",
				Value:      "y",
			},
		},
	})
	if err != nil || !res2.GetSolveState().GetResolved().GetCanSave() {
		t.Fatalf("ResolveDraft(preserve edits-only): state=%+v err=%v", res2.GetSolveState(), err)
	}
	save2, err := client.SaveDraft(ctx, &os_workspace.SaveDraftRequest{
		WorkspaceKey:              wsKey,
		DraftRevision:             2,
		ExpectedCommittedRevision: 1,
	})
	if err != nil || !save2.GetSaved() {
		t.Fatalf("SaveDraft(preserve): saved=%v err=%v", save2.GetSaved(), err)
	}
	saved2, _, err := os_workspace.ReadWorkspace(ctx, tb.WorldState, wsKey)
	if err != nil {
		t.Fatalf("ReadWorkspace(preserve): %v", err)
	}
	if saved2.GetDownloadsSourceKey() != "os/downloads/v1" || saved2.GetDownloadsRevision() != dlPin1 {
		t.Fatalf("preserved downloads = (%q, %q), want (%q, %q)", saved2.GetDownloadsSourceKey(), saved2.GetDownloadsRevision(), "os/downloads/v1", dlPin1)
	}

	// 3. Rehydrate on a fresh SpaceResource, change downloads pin to v2, and save.
	freshRes := resource_space.NewSpaceResourceWithSessionPeerID(tb.Logger, tb.Bus, body, sender.String())
	t.Cleanup(freshRes.Close)
	freshClient := os_workspace.NewSRPCWorkspaceAuthoringServiceClient(
		srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(freshRes.GetMux()))),
	)
	draft3 := saved2.CloneVT()
	draft3.DownloadsSourceKey = "os/downloads/v2"
	draft3.DownloadsRevision = dlPin2
	res3, err := freshClient.ResolveDraft(ctx, &os_workspace.ResolveDraftRequest{
		WorkspaceKey:          wsKey,
		DraftRevision:         3,
		BaseCommittedRevision: 2,
		Workspace:             draft3,
	})
	if err != nil || !res3.GetSolveState().GetResolved().GetCanSave() {
		t.Fatalf("ResolveDraft(change v2): state=%+v err=%v", res3.GetSolveState(), err)
	}
	save3, err := freshClient.SaveDraft(ctx, &os_workspace.SaveDraftRequest{
		WorkspaceKey:              wsKey,
		DraftRevision:             3,
		ExpectedCommittedRevision: 2,
	})
	if err != nil || !save3.GetSaved() {
		t.Fatalf("SaveDraft(change v2): saved=%v err=%v", save3.GetSaved(), err)
	}
	saved3, _, err := os_workspace.ReadWorkspace(ctx, tb.WorldState, wsKey)
	if err != nil {
		t.Fatalf("ReadWorkspace(v2): %v", err)
	}
	if saved3.GetDownloadsSourceKey() != "os/downloads/v2" || saved3.GetDownloadsRevision() != dlPin2 {
		t.Fatalf("changed downloads = (%q, %q), want (%q, %q)", saved3.GetDownloadsSourceKey(), saved3.GetDownloadsRevision(), "os/downloads/v2", dlPin2)
	}

	// 4. Clear downloads pin and verify SaveDraft persists empty key and revision.
	draft4 := saved3.CloneVT()
	draft4.DownloadsSourceKey = ""
	draft4.DownloadsRevision = ""
	res4, err := freshClient.ResolveDraft(ctx, &os_workspace.ResolveDraftRequest{
		WorkspaceKey:          wsKey,
		DraftRevision:         4,
		BaseCommittedRevision: 3,
		Workspace:             draft4,
	})
	if err != nil || !res4.GetSolveState().GetResolved().GetCanSave() {
		t.Fatalf("ResolveDraft(clear): state=%+v err=%v", res4.GetSolveState(), err)
	}
	save4, err := freshClient.SaveDraft(ctx, &os_workspace.SaveDraftRequest{
		WorkspaceKey:              wsKey,
		DraftRevision:             4,
		ExpectedCommittedRevision: 3,
	})
	if err != nil || !save4.GetSaved() {
		t.Fatalf("SaveDraft(clear): saved=%v err=%v", save4.GetSaved(), err)
	}
	saved4, _, err := os_workspace.ReadWorkspace(ctx, tb.WorldState, wsKey)
	if err != nil {
		t.Fatalf("ReadWorkspace(clear): %v", err)
	}
	if saved4.GetDownloadsSourceKey() != "" || saved4.GetDownloadsRevision() != "" {
		t.Fatalf("cleared downloads = (%q, %q), want empty", saved4.GetDownloadsSourceKey(), saved4.GetDownloadsRevision())
	}
}

// TestDownloadsPinRejectsDeniedMissingWrongTypeWrongRootAndTOCTOU proves that
// the authoring boundary fails closed on unauthorized callers, non-writers,
// invalid keys, missing revisions, missing World objects, non-UnixFS objects,
// wrong root refs, and TOCTOU mutation between ResolveDraft and SaveDraft.
func TestDownloadsPinRejectsDeniedMissingWrongTypeWrongRootAndTOCTOU(t *testing.T) {
	// Boot an in-memory Space World with SkiffOS UnixFS, Git Repo, and downloads UnixFS objects.
	ctx := t.Context()
	tb, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)
	sender := tb.Volume.GetPeerID()
	skiffPin := seedUnixFSSource(t, ctx, tb, "os/sources/skiffos-dl-neg", writeSkiffOSFixtureTree(t, true))
	gitPin := seedGitRepoSource(t, ctx, tb, "os/sources/skiffos-git-neg", writeSkiffOSFixtureTree(t, false))
	dlPin1 := seedUnixFSSource(t, ctx, tb, "os/downloads/neg-v1", writeDownloadsFixtureDir(t, "pkg-1.tar.gz", "neg-v1"))
	dlPinOther := seedUnixFSSource(t, ctx, tb, "os/downloads/neg-other", writeDownloadsFixtureDir(t, "pkg-2.tar.gz", "neg-other"))

	// Seed an initial valid workspace using a writable Service.
	const wsKey = "os/workspace/dl-neg"
	writerSvc := NewService(Options{
		Logger:      tb.Logger,
		WorldState:  tb.WorldState,
		Engine:      os_kconfig.NewQEMUAuthoringFixture(),
		Authorizer:  &staticAuthorizer{peerID: sender},
		SpaceID:     fixtureSpaceID,
		StagingRoot: filepath.Join(t.TempDir(), "stage-w"),
		ScratchRoot: filepath.Join(t.TempDir(), "scratch-w"),
		Now:         func() time.Time { return time.Unix(1_800_002_000, 0).UTC() },
	})
	impResp, err := writerSvc.ImportProject(ctx, &os_workspace.ImportProjectRequest{
		WorkspaceKey: wsKey,
		SourceRoot:   "os/sources/skiffos-dl-neg@" + skiffPin,
		SkiffConfig:  []string{"intel/x64", "virt/qemu"},
	})
	if err != nil {
		t.Fatalf("ImportProject: %v", err)
	}
	baseWS := impResp.GetState().GetWorkspace().CloneVT()
	if _, err := writerSvc.ResolveDraft(ctx, &os_workspace.ResolveDraftRequest{
		WorkspaceKey:          wsKey,
		DraftRevision:         1,
		BaseCommittedRevision: 0,
		Workspace:             baseWS,
	}); err != nil {
		t.Fatalf("initial ResolveDraft: %v", err)
	}
	if _, err := writerSvc.SaveDraft(ctx, &os_workspace.SaveDraftRequest{
		WorkspaceKey:              wsKey,
		DraftRevision:             1,
		ExpectedCommittedRevision: 0,
	}); err != nil {
		t.Fatalf("initial SaveDraft: %v", err)
	}

	// 1. Denied caller and read-only non-writer must be refused before mutating downloads pins.
	deniedCallerSvc := NewService(Options{
		Logger:      tb.Logger,
		WorldState:  tb.WorldState,
		Engine:      os_kconfig.NewQEMUAuthoringFixture(),
		Authorizer:  nil,
		SpaceID:     fixtureSpaceID,
		StagingRoot: filepath.Join(t.TempDir(), "stage-d"),
		ScratchRoot: filepath.Join(t.TempDir(), "scratch-d"),
	})
	validDL := baseWS.CloneVT()
	validDL.DownloadsSourceKey = "os/downloads/neg-v1"
	validDL.DownloadsRevision = dlPin1
	if _, err := deniedCallerSvc.ResolveDraft(ctx, &os_workspace.ResolveDraftRequest{
		WorkspaceKey:          wsKey,
		DraftRevision:         2,
		BaseCommittedRevision: 1,
		Workspace:             validDL,
	}); !errors.Is(err, ErrAccessDenied) {
		t.Fatalf("denied caller expected ErrAccessDenied, got %v", err)
	}
	readerSvc := NewService(Options{
		Logger:      tb.Logger,
		WorldState:  tb.WorldState,
		Engine:      os_kconfig.NewQEMUAuthoringFixture(),
		Authorizer:  &staticAuthorizer{peerID: ""},
		SpaceID:     fixtureSpaceID,
		StagingRoot: filepath.Join(t.TempDir(), "stage-r"),
		ScratchRoot: filepath.Join(t.TempDir(), "scratch-r"),
	})
	if _, err := readerSvc.ResolveDraft(ctx, &os_workspace.ResolveDraftRequest{
		WorkspaceKey:          wsKey,
		DraftRevision:         2,
		BaseCommittedRevision: 1,
		Workspace:             validDL,
	}); !errors.Is(err, ErrWriteDenied) {
		t.Fatalf("reader setting downloads pin expected ErrWriteDenied, got %v", err)
	}

	// 2. Reject invalid keys, missing pin/key, missing object, non-UnixFS object, and wrong root.
	cases := []struct {
		name    string
		key     string
		rev     string
		wantErr error
		wantSub string
	}{
		{
			name:    "host path key",
			key:     "/etc/passwd",
			rev:     dlPin1,
			wantErr: ErrHostPathDenied,
		},
		{
			name:    "key without revision",
			key:     "os/downloads/neg-v1",
			rev:     "",
			wantErr: ErrUnpinnedSource,
		},
		{
			name:    "revision without key",
			key:     "",
			rev:     dlPin1,
			wantErr: ErrUnpinnedSource,
		},
		{
			name:    "missing world object",
			key:     "os/downloads/does-not-exist",
			rev:     dlPin1,
			wantErr: ErrSourcePinMismatch,
			wantSub: "not found",
		},
		{
			name:    "non-unixfs git object",
			key:     "os/sources/skiffos-git-neg",
			rev:     gitPin,
			wantErr: ErrSourcePinMismatch,
			wantSub: "non-unixfs",
		},
		{
			name:    "wrong root ref",
			key:     "os/downloads/neg-v1",
			rev:     dlPinOther,
			wantErr: ErrSourcePinMismatch,
			wantSub: "does not match pin",
		},
	}
	for i, tc := range cases {
		candidate := baseWS.CloneVT()
		candidate.DownloadsSourceKey = tc.key
		candidate.DownloadsRevision = tc.rev
		_, rerr := writerSvc.ResolveDraft(ctx, &os_workspace.ResolveDraftRequest{
			WorkspaceKey:          wsKey,
			DraftRevision:         uint64(2 + i),
			BaseCommittedRevision: 1,
			Workspace:             candidate,
		})
		if !errors.Is(rerr, tc.wantErr) {
			t.Fatalf("%s: expected %v, got %v", tc.name, tc.wantErr, rerr)
		}
		if tc.wantSub != "" && !strings.Contains(rerr.Error(), tc.wantSub) {
			t.Fatalf("%s: expected substring %q in error %q", tc.name, tc.wantSub, rerr.Error())
		}
	}

	// 3. TOCTOU: ResolveDraft succeeds with v1, then v1's UnixFS root changes before SaveDraft.
	if _, err := writerSvc.ResolveDraft(ctx, &os_workspace.ResolveDraftRequest{
		WorkspaceKey:          wsKey,
		DraftRevision:         20,
		BaseCommittedRevision: 1,
		Workspace:             validDL,
	}); err != nil {
		t.Fatalf("ResolveDraft(valid v1 before TOCTOU): %v", err)
	}
	mutatedPin := mutateUnixFSSource(t, tb, "os/downloads/neg-v1", writeDownloadsFixtureDir(t, "pkg-1.tar.gz", "neg-v1-mutated"))
	if mutatedPin == dlPin1 {
		t.Fatal("expected mutated UnixFS downloads root to differ from original pin")
	}
	if _, err := writerSvc.SaveDraft(ctx, &os_workspace.SaveDraftRequest{
		WorkspaceKey:              wsKey,
		DraftRevision:             20,
		ExpectedCommittedRevision: 1,
	}); !errors.Is(err, ErrSourcePinMismatch) {
		t.Fatalf("SaveDraft after downloads TOCTOU mutation expected ErrSourcePinMismatch, got %v", err)
	}

	// Confirm the saved workspace in World was never polluted by any invalid pin.
	after, _, err := os_workspace.ReadWorkspace(ctx, tb.WorldState, wsKey)
	if err != nil {
		t.Fatalf("ReadWorkspace after negative tests: %v", err)
	}
	if after.GetDraftRevision() != 1 || after.GetDownloadsSourceKey() != "" || after.GetDownloadsRevision() != "" {
		t.Fatalf("invalid pins mutated saved workspace: rev=%d dl=(%q, %q)", after.GetDraftRevision(), after.GetDownloadsSourceKey(), after.GetDownloadsRevision())
	}
}

// blockingDraftEngine delays the first Evaluate call at blockRev until release
// is closed so concurrent out-of-order ResolveDraft completions are deterministic.
type blockingDraftEngine struct {
	os_kconfig.Engine
	blockRev  uint64
	entered   chan struct{}
	release   chan struct{}
	enterOnce sync.Once
}

// Evaluate delegates to Engine, pausing once when req.DraftRevision == blockRev.
func (e *blockingDraftEngine) Evaluate(ctx context.Context, req *os_kconfig.EvaluateRequest) (*os_kconfig.DomainResolution, error) {
	if req != nil && req.DraftRevision == e.blockRev {
		e.enterOnce.Do(func() { close(e.entered) })
		select {
		case <-e.release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return e.Engine.Evaluate(ctx, req)
}

// TestDownloadsPinConcurrentDraftsAndFreshSessionReadback proves that an older
// concurrent ResolveDraft finishing after a newer draft cannot overwrite
// pinnedWorkspaceMeta or regress saved downloads pins, that edits-only
// ResolveDraft preserves all pins, and that a newly opened SpaceResource
// session reads back the committed pin via WatchAuthoringState.
func TestDownloadsPinConcurrentDraftsAndFreshSessionReadback(t *testing.T) {
	// Boot an in-memory Space World with SkiffOS and two distinct downloads UnixFS trees.
	ctx := t.Context()
	tb, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)
	sender := tb.Volume.GetPeerID()
	skiffPin := seedUnixFSSource(t, ctx, tb, "os/sources/skiffos-dl-conc", writeSkiffOSFixtureTree(t, true))
	dlPin1 := seedUnixFSSource(t, ctx, tb, "os/downloads/conc-v1", writeDownloadsFixtureDir(t, "busybox-1.tar.bz2", "conc-v1"))
	dlPin2 := seedUnixFSSource(t, ctx, tb, "os/downloads/conc-v2", writeDownloadsFixtureDir(t, "busybox-2.tar.bz2", "conc-v2"))

	// Register SpaceServiceRegistrar with a deterministic blocking engine on draftRev=2.
	blocker := &blockingDraftEngine{
		Engine:   os_kconfig.NewQEMUAuthoringFixture(),
		blockRev: 2,
		entered:  make(chan struct{}),
		release:  make(chan struct{}),
	}
	stageRoot := filepath.Join(t.TempDir(), "stage-conc")
	scratchRoot := filepath.Join(t.TempDir(), "scratch-conc")
	unregister := resource_space.RegisterSpaceServiceRegistrar(NewSpaceServiceRegistrar(SpaceRegistrarConfig{
		StagingRoot: stageRoot,
		ScratchRoot: scratchRoot,
		Now:         func() time.Time { return time.Unix(1_800_003_000, 0).UTC() },
		EngineFactory: func(_ string) os_kconfig.Engine {
			return blocker
		},
	}))
	t.Cleanup(unregister)

	// Open session 1, import, and save initial workspace with ReleaseObjectKey set.
	body := &testSpaceBody{
		engine:   tb.Engine,
		engineID: tb.EngineID,
		bucketID: tb.EngineBucketID,
		spaceID:  fixtureSpaceID,
	}
	sess1Res := resource_space.NewSpaceResourceWithSessionPeerID(tb.Logger, tb.Bus, body, sender.String())
	t.Cleanup(sess1Res.Close)
	sess1 := os_workspace.NewSRPCWorkspaceAuthoringServiceClient(
		srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(sess1Res.GetMux()))),
	)
	const wsKey = "os/workspace/dl-conc"
	impResp, err := sess1.ImportProject(ctx, &os_workspace.ImportProjectRequest{
		WorkspaceKey: wsKey,
		SourceRoot:   "os/sources/skiffos-dl-conc@" + skiffPin,
		SkiffConfig:  []string{"intel/x64", "virt/qemu"},
	})
	if err != nil {
		t.Fatalf("ImportProject: %v", err)
	}
	baseDraft := impResp.GetState().GetWorkspace().CloneVT()
	baseDraft.ReleaseObjectKey = "os/releases/conc-latest"
	if _, err := sess1.ResolveDraft(ctx, &os_workspace.ResolveDraftRequest{
		WorkspaceKey:          wsKey,
		DraftRevision:         1,
		BaseCommittedRevision: 0,
		Workspace:             baseDraft,
	}); err != nil {
		t.Fatalf("ResolveDraft(rev 1): %v", err)
	}
	if _, err := sess1.SaveDraft(ctx, &os_workspace.SaveDraftRequest{
		WorkspaceKey:              wsKey,
		DraftRevision:             1,
		ExpectedCommittedRevision: 0,
	}); err != nil {
		t.Fatalf("SaveDraft(rev 1): %v", err)
	}

	// Start draftRev=2 (v1) which blocks mid-Evaluate, then resolve draftRev=3 (v2) to completion.
	draftV1 := baseDraft.CloneVT()
	draftV1.DownloadsSourceKey = "os/downloads/conc-v1"
	draftV1.DownloadsRevision = dlPin1
	draftV2 := baseDraft.CloneVT()
	draftV2.DownloadsSourceKey = "os/downloads/conc-v2"
	draftV2.DownloadsRevision = dlPin2

	oldDone := make(chan error, 1)
	go func() {
		_, rerr := sess1.ResolveDraft(ctx, &os_workspace.ResolveDraftRequest{
			WorkspaceKey:          wsKey,
			DraftRevision:         2,
			BaseCommittedRevision: 1,
			Workspace:             draftV1,
		})
		oldDone <- rerr
	}()
	select {
	case <-blocker.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for draftRev=2 to enter Evaluate")
	}
	res3, err := sess1.ResolveDraft(ctx, &os_workspace.ResolveDraftRequest{
		WorkspaceKey:          wsKey,
		DraftRevision:         3,
		BaseCommittedRevision: 1,
		Workspace:             draftV2,
	})
	if err != nil || !res3.GetSolveState().GetResolved().GetCanSave() {
		t.Fatalf("ResolveDraft(rev 3, v2): state=%+v err=%v", res3.GetSolveState(), err)
	}
	close(blocker.release)
	if rerr := <-oldDone; rerr != nil {
		t.Fatalf("blocked ResolveDraft(rev 2) returned error: %v", rerr)
	}

	// Save draftRev=3 and verify v2 (not stale v1) and ReleaseObjectKey persisted.
	save3, err := sess1.SaveDraft(ctx, &os_workspace.SaveDraftRequest{
		WorkspaceKey:              wsKey,
		DraftRevision:             3,
		ExpectedCommittedRevision: 1,
	})
	if err != nil || !save3.GetSaved() {
		t.Fatalf("SaveDraft(rev 3, v2): saved=%v err=%v", save3.GetSaved(), err)
	}

	// Open a brand new SpaceResource session and verify WatchAuthoringState readback and edits-only preserve.
	sess2Res := resource_space.NewSpaceResourceWithSessionPeerID(tb.Logger, tb.Bus, body, sender.String())
	t.Cleanup(sess2Res.Close)
	sess2 := os_workspace.NewSRPCWorkspaceAuthoringServiceClient(
		srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(sess2Res.GetMux()))),
	)
	watchCtx, cancelWatch := context.WithTimeout(ctx, 5*time.Second)
	defer cancelWatch()
	strm, err := sess2.WatchAuthoringState(watchCtx, &os_workspace.WatchAuthoringStateRequest{
		WorkspaceKey: wsKey,
	})
	if err != nil {
		t.Fatalf("WatchAuthoringState(sess2): %v", err)
	}
	snap, err := strm.Recv()
	if err != nil {
		t.Fatalf("WatchAuthoringState Recv(sess2): %v", err)
	}
	cancelWatch()
	gotWS := snap.GetWorkspace()
	if gotWS.GetDownloadsSourceKey() != "os/downloads/conc-v2" || gotWS.GetDownloadsRevision() != dlPin2 {
		t.Fatalf("fresh session readback downloads = (%q, %q), want (os/downloads/conc-v2, %q)",
			gotWS.GetDownloadsSourceKey(), gotWS.GetDownloadsRevision(), dlPin2)
	}
	if gotWS.GetReleaseObjectKey() != "os/releases/conc-latest" {
		t.Fatalf("fresh session readback release_object_key = %q, want os/releases/conc-latest", gotWS.GetReleaseObjectKey())
	}

	// Run an edits-only ResolveDraft + SaveDraft on the fresh session and verify v2 survives.
	if _, err := sess2.ResolveDraft(ctx, &os_workspace.ResolveDraftRequest{
		WorkspaceKey:          wsKey,
		DraftRevision:         4,
		BaseCommittedRevision: 2,
		Edits: []*os_kconfig.KconfigEdit{
			{
				Domain:     os_kconfig.KconfigDomain_KCONFIG_DOMAIN_BUILDROOT,
				SymbolName: "BR2_PACKAGE_JQ",
				Value:      "y",
			},
		},
	}); err != nil {
		t.Fatalf("ResolveDraft(sess2 edits-only): %v", err)
	}
	if _, err := sess2.SaveDraft(ctx, &os_workspace.SaveDraftRequest{
		WorkspaceKey:              wsKey,
		DraftRevision:             4,
		ExpectedCommittedRevision: 2,
	}); err != nil {
		t.Fatalf("SaveDraft(sess2 edits-only): %v", err)
	}
	finalWS, _, err := os_workspace.ReadWorkspace(ctx, tb.WorldState, wsKey)
	if err != nil {
		t.Fatalf("ReadWorkspace(final): %v", err)
	}
	if finalWS.GetDownloadsSourceKey() != "os/downloads/conc-v2" || finalWS.GetDownloadsRevision() != dlPin2 {
		t.Fatalf("final persisted downloads = (%q, %q), want (os/downloads/conc-v2, %q)",
			finalWS.GetDownloadsSourceKey(), finalWS.GetDownloadsRevision(), dlPin2)
	}
	if finalWS.GetReleaseObjectKey() != "os/releases/conc-latest" {
		t.Fatalf("final persisted release_object_key = %q, want os/releases/conc-latest", finalWS.GetReleaseObjectKey())
	}
}
