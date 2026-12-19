package os_workspace_authoring_bridge

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/block"
	unixfs_block "github.com/s4wave/spacewave/db/unixfs/block"
	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
	os_kconfig "github.com/s4wave/spacewave/os/kconfig"
	os_workspace "github.com/s4wave/spacewave/os/workspace"
	"github.com/s4wave/spacewave/testbed"
)

// seedHostVolumeObject initializes a live FSHostVolume World object without
// reading any host filesystem path and returns its current root BlockRef pin.
func seedHostVolumeObject(t *testing.T, ctx context.Context, tb *testbed.Testbed, objKey string) string {
	t.Helper()
	// Create an FSHostVolume World object and stamp its UnixFS host-volume type.
	if err := world.ExecTransaction(ctx, tb.Engine, true, func(txCtx context.Context, ws world.WorldState) error {
		obj, _, err := world.CreateWorldObject(txCtx, ws, objKey, func(bcs *block.Cursor) error {
			bcs.SetBlock(unixfs_block.NewFSHostVolume("fixture-host-vol-id"), true)
			return nil
		})
		world.ReleaseObjectState(obj)
		if err != nil {
			return err
		}
		return world_types.SetObjectType(txCtx, ws, objKey, unixfs_block.FSHostVolumeTypeID)
	}); err != nil {
		t.Fatalf("seed host volume %s: %v", objKey, err)
	}

	// Read back its root BlockRef so tests prove type rejection even on exact pin match.
	obj, exists, err := tb.WorldState.GetObject(ctx, objKey)
	defer world.ReleaseObjectState(obj)
	if err != nil || !exists || obj == nil {
		t.Fatalf("lookup host volume %s: exists=%v err=%v", objKey, exists, err)
	}
	rootRef, _, err := obj.GetRootRef(ctx)
	if err != nil {
		t.Fatalf("get host volume root ref %s: %v", objKey, err)
	}
	return rootRef.GetRootRef().MarshalString()
}

// TestBridgeRejectsHostVolumeAndMalformedPinsAtSourceSolveSave verifies that
// only content-addressed UnixFS objects (FSNode/FSObject) are admitted, while
// live FSHostVolume objects and malformed pins are rejected at source import,
// ResolveDraft, and SaveDraft.
func TestBridgeRejectsHostVolumeAndMalformedPinsAtSourceSolveSave(t *testing.T) {
	// Verify isUnixFSObjectType admits content-addressed UnixFS and rejects FSHostVolume.
	if !isUnixFSObjectType(unixfs_block.FSNodeTypeID) || !isUnixFSObjectType(unixfs_block.FSObjectTypeID) {
		t.Fatal("expected content-addressed FSNode and FSObject types to be accepted")
	}
	if isUnixFSObjectType(unixfs_block.FSHostVolumeTypeID) {
		t.Fatal("expected live FSHostVolume type to be rejected")
	}

	// Boot an in-memory Space World with a valid FSNode source, valid FSNode downloads, and a live FSHostVolume.
	ctx := t.Context()
	tb, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)
	sender := tb.Volume.GetPeerID()
	skiffPin := seedUnixFSSource(t, ctx, tb, "os/sources/skiffos-imm", writeSkiffOSFixtureTree(t, true))
	dlPin := seedUnixFSSource(t, ctx, tb, "os/downloads/imm-fsnode", writeDownloadsFixtureDir(t, "busybox.tar.bz2", "imm-v1"))
	hostVolKey := "os/sources/live-host-vol"
	hostVolPin := seedHostVolumeObject(t, ctx, tb, hostVolKey)

	// Construct the Space-scoped authoring bridge service.
	svc := NewService(Options{
		Logger:      tb.Logger,
		WorldState:  tb.WorldState,
		Engine:      os_kconfig.NewQEMUAuthoringFixture(),
		Authorizer:  &staticAuthorizer{peerID: sender},
		SpaceID:     fixtureSpaceID,
		StagingRoot: filepath.Join(t.TempDir(), "stage-imm"),
		ScratchRoot: filepath.Join(t.TempDir(), "scratch-imm"),
		Now:         func() time.Time { return time.Unix(1_800_004_000, 0).UTC() },
	})

	// 1. Source boundary: ImportProject must reject live FSHostVolume and malformed pins.
	const wsKey = "os/workspace/imm-test"
	if _, err := svc.ImportProject(ctx, &os_workspace.ImportProjectRequest{
		WorkspaceKey: wsKey,
		SourceRoot:   hostVolKey + "@" + hostVolPin,
		SkiffConfig:  []string{"intel/x64", "virt/qemu"},
	}); !errors.Is(err, ErrUnsupportedSourceType) {
		t.Fatalf("ImportProject(FSHostVolume) expected ErrUnsupportedSourceType, got %v", err)
	}
	for _, badPin := range []string{"not-a-valid-ref", "has space", "bad/pin", "bad\npin"} {
		if _, err := svc.ImportProject(ctx, &os_workspace.ImportProjectRequest{
			WorkspaceKey: wsKey,
			SourceRoot:   "os/sources/skiffos-imm@" + badPin,
			SkiffConfig:  []string{"intel/x64", "virt/qemu"},
		}); !errors.Is(err, ErrSourcePinMismatch) {
			t.Fatalf("ImportProject(malformed pin %q) expected ErrSourcePinMismatch, got %v", badPin, err)
		}
	}

	// Import the valid content-addressed FSNode SkiffOS project.
	impResp, err := svc.ImportProject(ctx, &os_workspace.ImportProjectRequest{
		WorkspaceKey: wsKey,
		SourceRoot:   "os/sources/skiffos-imm@" + skiffPin,
		SkiffConfig:  []string{"intel/x64", "virt/qemu"},
	})
	if err != nil {
		t.Fatalf("ImportProject(valid FSNode): %v", err)
	}
	baseWS := impResp.GetState().GetWorkspace().CloneVT()

	// 2. Solve boundary: ResolveDraft must reject FSHostVolume and malformed downloads pins.
	hostVolDraft := baseWS.CloneVT()
	hostVolDraft.DownloadsSourceKey = hostVolKey
	hostVolDraft.DownloadsRevision = hostVolPin
	if _, err := svc.ResolveDraft(ctx, &os_workspace.ResolveDraftRequest{
		WorkspaceKey:          wsKey,
		DraftRevision:         1,
		BaseCommittedRevision: 0,
		Workspace:             hostVolDraft,
	}); !errors.Is(err, ErrSourcePinMismatch) {
		t.Fatalf("ResolveDraft(FSHostVolume downloads) expected ErrSourcePinMismatch, got %v", err)
	}
	for i, badPin := range []string{"not-a-valid-ref", "has space", "bad/pin", "bad@pin"} {
		badDraft := baseWS.CloneVT()
		badDraft.DownloadsSourceKey = "os/downloads/imm-fsnode"
		badDraft.DownloadsRevision = badPin
		if _, err := svc.ResolveDraft(ctx, &os_workspace.ResolveDraftRequest{
			WorkspaceKey:          wsKey,
			DraftRevision:         uint64(2 + i),
			BaseCommittedRevision: 0,
			Workspace:             badDraft,
		}); !errors.Is(err, ErrSourcePinMismatch) {
			t.Fatalf("ResolveDraft(malformed downloads pin %q) expected ErrSourcePinMismatch, got %v", badPin, err)
		}
	}

	// 3. Save boundary: SaveDraft must reject any cached FSHostVolume or malformed pin before commit.
	validDraft := baseWS.CloneVT()
	validDraft.DownloadsSourceKey = "os/downloads/imm-fsnode"
	validDraft.DownloadsRevision = dlPin
	if _, err := svc.ResolveDraft(ctx, &os_workspace.ResolveDraftRequest{
		WorkspaceKey:          wsKey,
		DraftRevision:         10,
		BaseCommittedRevision: 0,
		Workspace:             validDraft,
	}); err != nil {
		t.Fatalf("ResolveDraft(valid FSNode downloads): %v", err)
	}
	meta := svc.getPinnedMeta(wsKey)
	poisoned := *meta
	poisoned.DraftDownloadsKey = hostVolKey
	poisoned.DraftDownloadsRevision = hostVolPin
	svc.setPinnedMeta(wsKey, &poisoned)
	if _, err := svc.SaveDraft(ctx, &os_workspace.SaveDraftRequest{
		WorkspaceKey:              wsKey,
		DraftRevision:             10,
		ExpectedCommittedRevision: 0,
	}); !errors.Is(err, ErrSourcePinMismatch) {
		t.Fatalf("SaveDraft(FSHostVolume) expected ErrSourcePinMismatch, got %v", err)
	}
	poisonedMalformed := *meta
	poisonedMalformed.DraftDownloadsKey = "os/downloads/imm-fsnode"
	poisonedMalformed.DraftDownloadsRevision = "not-a-valid-ref"
	svc.setPinnedMeta(wsKey, &poisonedMalformed)
	if _, err := svc.SaveDraft(ctx, &os_workspace.SaveDraftRequest{
		WorkspaceKey:              wsKey,
		DraftRevision:             10,
		ExpectedCommittedRevision: 0,
	}); !errors.Is(err, ErrSourcePinMismatch) {
		t.Fatalf("SaveDraft(malformed pin) expected ErrSourcePinMismatch, got %v", err)
	}

	// Restore valid FSNode metadata and confirm SaveDraft succeeds cleanly.
	svc.setPinnedMeta(wsKey, meta)
	saveResp, err := svc.SaveDraft(ctx, &os_workspace.SaveDraftRequest{
		WorkspaceKey:              wsKey,
		DraftRevision:             10,
		ExpectedCommittedRevision: 0,
	})
	if err != nil || !saveResp.GetSaved() {
		t.Fatalf("SaveDraft(valid FSNode): saved=%v err=%v", saveResp.GetSaved(), err)
	}
}
