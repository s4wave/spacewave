package os_workspace_authoring_bridge

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	timestamppb "github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/go-git/go-billy/v6/osfs"
	"github.com/go-git/go-git/v6"
	"github.com/go-git/go-git/v6/plumbing/object"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/bucket"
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

// toctouMutatingWorldState wraps a WorldState and mutates targetKey immediately
// after the first GetObject call for targetKey returns, simulating a concurrent
// World write between pin verification and UnixFS checkout.
type toctouMutatingWorldState struct {
	world.WorldState
	targetKey string
	onFirst   func(ctx context.Context)
	fired     atomic.Bool
}

// GetObject delegates to the embedded WorldState and wraps targetKey's
// ObjectState so onFirst fires immediately after GetRootRef returns the
// original root ref (the exact TOCTOU window between pin check and checkout).
func (w *toctouMutatingWorldState) GetObject(ctx context.Context, key string) (world.ObjectState, bool, error) {
	// Return the underlying object state wrapped with the post-GetRootRef hook.
	obj, exists, err := w.WorldState.GetObject(ctx, key)
	if err != nil || !exists || obj == nil || key != w.targetKey {
		return obj, exists, err
	}
	return &toctouMutatingObjectState{
		ObjectState:  obj,
		onGetRootRef: w.onFirst,
		fired:        &w.fired,
	}, true, nil
}

// toctouMutatingObjectState wraps a world.ObjectState to trigger a concurrent
// World mutation right after GetRootRef returns the verified root ref.
type toctouMutatingObjectState struct {
	world.ObjectState
	onGetRootRef func(ctx context.Context)
	fired        *atomic.Bool
}

// GetRootRef returns the verified root ref and then triggers the concurrent
// World mutation once before checkout begins.
func (o *toctouMutatingObjectState) GetRootRef(ctx context.Context) (*bucket.ObjectRef, uint64, error) {
	// Read the original root ref first, then fire the mid-resolve mutation.
	ref, rev, err := o.ObjectState.GetRootRef(ctx)
	if err == nil && o.fired.CompareAndSwap(false, true) && o.onGetRootRef != nil {
		o.onGetRootRef(ctx)
	}
	return ref, rev, err
}

// syncDirToUnixFS overwrites objKey in tb.WorldState with the contents of dir.
func syncDirToUnixFS(ctx context.Context, tb *testbed.Testbed, objKey, dir string) error {
	// Sync dir into objKey through a batch writer so the object's root advances.
	srcCursor := unixfs_billy.NewBillyFSCursor(osfs.New(dir), "")
	srcHandle, err := unixfs.NewFSHandle(srcCursor)
	if err != nil {
		srcCursor.Release()
		return err
	}
	defer srcHandle.Release()
	batchWriter := unixfs_world.NewBatchFSWriter(tb.WorldState, objKey, unixfs_world.FSType_FSType_FS_NODE, tb.Volume.GetPeerID())
	return unixfs_sync.SyncToUnixfsBatch(ctx, batchWriter, srcHandle, nil)
}

// TestResolveUnixFSTOCTOUPinnedRootImmutable proves that a concurrent World
// mutation between UnixFS pin verification and checkout cannot stage unverified
// content under the verified pin marker (F2).
func TestResolveUnixFSTOCTOUPinnedRootImmutable(t *testing.T) {
	// Seed a pinned UnixFS source tree with known good content.
	ctx := t.Context()
	tb, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)
	const objKey = "os/sources/skiffos-toctou-unixfs"
	goodDir := writeSkiffOSFixtureTree(t, false)
	if err := os.WriteFile(filepath.Join(goodDir, "configs/intel/x64/metadata/description"), []byte("VERIFIED-GOOD\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	goodPin := seedUnixFSSource(t, ctx, tb, objKey, goodDir)

	// Prepare a poisoned replacement tree that will overwrite objKey mid-resolve.
	evilDir := writeSkiffOSFixtureTree(t, false)
	if err := os.WriteFile(filepath.Join(evilDir, "configs/intel/x64/metadata/description"), []byte("POISONED-EVIL\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var mutateErr error
	wrappedWS := &toctouMutatingWorldState{
		WorldState: tb.WorldState,
		targetKey:  objKey,
		onFirst: func(mctx context.Context) {
			mutateErr = syncDirToUnixFS(mctx, tb, objKey, evilDir)
		},
	}

	// Stage through the TOCTOU-wrapped World and verify only the pinned root landed.
	resolver := NewWorldSourceResolver(tb.Logger, wrappedWS, t.TempDir())
	resolved, err := resolver.ResolveAndStage(ctx, SourceRef{ObjectKey: objKey, Pin: goodPin})
	if err != nil {
		t.Fatalf("ResolveAndStage failed: %v", err)
	}
	if mutateErr != nil {
		t.Fatalf("concurrent TOCTOU mutation failed: %v", mutateErr)
	}
	if !wrappedWS.fired.Load() {
		t.Fatal("expected TOCTOU mutation hook to fire during ResolveAndStage")
	}
	got, err := os.ReadFile(filepath.Join(resolved.StageDir, "configs/intel/x64/metadata/description"))
	if err != nil {
		t.Fatalf("read staged description: %v", err)
	}
	if strings.TrimSpace(string(got)) != "VERIFIED-GOOD" {
		t.Fatalf("staged content = %q, want VERIFIED-GOOD (TOCTOU leaked mutated tree)", string(got))
	}
}

// TestResolveGitWorktreeTOCTOUPinnedRootImmutable proves that mutating a Git
// Worktree's workdir UnixFS object between pin verification and checkout still
// stages strictly the verified immutable workdir root ref (F2).
func TestResolveGitWorktreeTOCTOUPinnedRootImmutable(t *testing.T) {
	// Seed a Git Repo and create a Space Git Worktree with a checked-out workdir.
	ctx := t.Context()
	tb, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)
	sender := tb.Volume.GetPeerID()
	dirV1 := writeSkiffOSFixtureTree(t, false)
	if err := os.WriteFile(filepath.Join(dirV1, "configs/intel/x64/metadata/description"), []byte("WORKTREE-VERIFIED\n"), 0o644); err != nil {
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
	if _, err := wt.Commit("seed worktree", &git.CommitOptions{
		Author: &object.Signature{
			Name:  "Test",
			Email: "test@example.com",
			When:  time.Date(2026, 12, 19, 15, 0, 0, 0, time.UTC),
		},
	}); err != nil {
		t.Fatal(err)
	}
	const wtKey = "os/sources/wt-toctou"
	const workdirKey = "os/sources/wt-toctou-workdir"
	opTs := timestamppb.New(time.Date(2026, 12, 19, 15, 0, 0, 0, time.UTC))
	if _, err := git_world.GitClone(
		ctx,
		tb.WorldState,
		"os/sources/wt-toctou-repo",
		sender,
		&git_block.CloneOpts{Url: dirV1},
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
		t.Fatalf("GitClone with worktree: %v", err)
	}

	// Capture the verified workdir root ref pin before triggering a mid-resolve overwrite.
	wdObj, exists, err := tb.WorldState.GetObject(ctx, workdirKey)
	defer world.ReleaseObjectState(wdObj)
	if err != nil || !exists || wdObj == nil {
		t.Fatalf("lookup workdir object: exists=%v err=%v", exists, err)
	}
	wdRootRef, _, err := wdObj.GetRootRef(ctx)
	if err != nil {
		t.Fatal(err)
	}
	goodPin := wdRootRef.GetRootRef().MarshalString()
	evilDir := writeSkiffOSFixtureTree(t, false)
	if err := os.WriteFile(filepath.Join(evilDir, "configs/intel/x64/metadata/description"), []byte("WORKTREE-POISONED\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var mutateErr error
	wrappedWS := &toctouMutatingWorldState{
		WorldState: tb.WorldState,
		targetKey:  workdirKey,
		onFirst: func(mctx context.Context) {
			mutateErr = syncDirToUnixFS(mctx, tb, workdirKey, evilDir)
		},
	}

	// Stage the worktree and verify the staged file matches the pinned immutable root.
	resolver := NewWorldSourceResolver(tb.Logger, wrappedWS, t.TempDir())
	resolved, err := resolver.ResolveAndStage(ctx, SourceRef{ObjectKey: wtKey, Pin: goodPin})
	if err != nil {
		t.Fatalf("ResolveAndStage worktree failed: %v", err)
	}
	if mutateErr != nil {
		t.Fatalf("concurrent workdir TOCTOU mutation failed: %v", mutateErr)
	}
	if !wrappedWS.fired.Load() {
		t.Fatal("expected TOCTOU mutation hook to fire on workdir object")
	}
	got, err := os.ReadFile(filepath.Join(resolved.StageDir, "configs/intel/x64/metadata/description"))
	if err != nil {
		t.Fatalf("read staged worktree description: %v", err)
	}
	if strings.TrimSpace(string(got)) != "WORKTREE-VERIFIED" {
		t.Fatalf("staged worktree content = %q, want WORKTREE-VERIFIED", string(got))
	}
}

// TestServiceSaveDraftAndEnsureHydratedNoRace exercises concurrent SaveDraft
// updates and ensureHydrated reads on the same workspace key under -race (F3).
func TestServiceSaveDraftAndEnsureHydratedNoRace(t *testing.T) {
	// Set up a Space-scoped bridge service with a pinned UnixFS source.
	ctx := t.Context()
	tb, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)
	const srcKey = "os/sources/skiffos-race"
	const wsKey = "os/workspaces/race-ws"
	pin := seedUnixFSSource(t, ctx, tb, srcKey, writeSkiffOSFixtureTree(t, false))
	svc := NewService(Options{
		Logger:      tb.Logger,
		SpaceID:     "space-race-test",
		WorldState:  tb.WorldState,
		Authorizer:  &staticAuthorizer{peerID: tb.Volume.GetPeerID()},
		Engine:      &countingFixtureEngine{inner: os_kconfig.NewQEMUAuthoringFixture()},
		StagingRoot: t.TempDir(),
		ScratchRoot: t.TempDir(),
	})

	// Import the workspace once so s.pinned[wsKey] is populated.
	impResp, err := svc.ImportProject(ctx, &os_workspace.ImportProjectRequest{
		WorkspaceKey: wsKey,
		SourceRoot:   srcKey + "@" + pin,
		SkiffConfig:  []string{"intel/x64"},
	})
	if err != nil {
		t.Fatalf("ImportProject: %v", err)
	}
	draftWS := impResp.GetState().GetWorkspace().CloneVT()

	// Run concurrent ResolveDraft+SaveDraft writers alongside ensureHydrated readers.
	stopCh := make(chan struct{})
	var wg sync.WaitGroup
	errCh := make(chan error, 8)
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stopCh:
					return
				default:
					if _, _, rerr := svc.ensureHydrated(ctx, wsKey); rerr != nil {
						errCh <- rerr
						return
					}
				}
			}
		}()
	}
	var baseRev uint64
	for i := range 6 {
		draftRev := uint64(i + 2)
		resResp, rerr := svc.ResolveDraft(ctx, &os_workspace.ResolveDraftRequest{
			WorkspaceKey:          wsKey,
			DraftRevision:         draftRev,
			BaseCommittedRevision: baseRev,
			Workspace:             draftWS.CloneVT(),
			Edits: []*os_kconfig.KconfigEdit{
				{
					Domain:     os_kconfig.KconfigDomain_KCONFIG_DOMAIN_BUILDROOT,
					SymbolName: "BR2_PACKAGE_JQ",
					Value:      "y",
				},
			},
		})
		if rerr != nil {
			close(stopCh)
			wg.Wait()
			t.Fatalf("ResolveDraft iter %d: %v", i, rerr)
		}
		if resResp.GetSolveState().GetResolved() == nil {
			close(stopCh)
			wg.Wait()
			t.Fatalf("ResolveDraft iter %d did not resolve", i)
		}
		saveResp, serr := svc.SaveDraft(ctx, &os_workspace.SaveDraftRequest{
			WorkspaceKey:              wsKey,
			DraftRevision:             draftRev,
			ExpectedCommittedRevision: baseRev,
		})
		if serr != nil || !saveResp.GetSaved() {
			close(stopCh)
			wg.Wait()
			t.Fatalf("SaveDraft iter %d: saved=%v err=%v", i, saveResp.GetSaved(), serr)
		}
		baseRev = saveResp.GetState().GetCommittedRevision()
		draftWS = saveResp.GetState().GetWorkspace().CloneVT()
	}
	close(stopCh)
	wg.Wait()
	close(errCh)
	for rerr := range errCh {
		t.Fatalf("concurrent ensureHydrated failed: %v", rerr)
	}
}

// TestValidateNoEscapingSymlinksChainedEscape proves that chained relative
// symlinks escaping root, dangling chained escapes, and symlink loops are all
// rejected while valid intra-root chained symlinks succeed (F4).
func TestValidateNoEscapingSymlinksChainedEscape(t *testing.T) {
	// Reject chained relative escape (a/up -> .., a/b/escape -> ../up/..).
	t.Run("chained relative escape", func(t *testing.T) {
		root := t.TempDir()
		if err := os.MkdirAll(filepath.Join(root, "a", "b"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("..", filepath.Join(root, "a", "up")); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("../up/..", filepath.Join(root, "a", "b", "escape")); err != nil {
			t.Fatal(err)
		}
		if err := validateNoEscapingSymlinks(root); !errors.Is(err, ErrSymlinkEscape) {
			t.Fatalf("expected ErrSymlinkEscape for chained escape, got %v", err)
		}
	})

	// Reject dangling chained escape (a/b/dangling -> ../up/../etc/nonexistent).
	t.Run("dangling chained escape", func(t *testing.T) {
		root := t.TempDir()
		if err := os.MkdirAll(filepath.Join(root, "a", "b"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("..", filepath.Join(root, "a", "up")); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("../up/../etc/nonexistent", filepath.Join(root, "a", "b", "dangling")); err != nil {
			t.Fatal(err)
		}
		if err := validateNoEscapingSymlinks(root); !errors.Is(err, ErrSymlinkEscape) {
			t.Fatalf("expected ErrSymlinkEscape for dangling chained escape, got %v", err)
		}
	})

	// Reject symlink loops exceeding the hop bound.
	t.Run("symlink loop", func(t *testing.T) {
		root := t.TempDir()
		if err := os.Symlink("b", filepath.Join(root, "a")); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("a", filepath.Join(root, "b")); err != nil {
			t.Fatal(err)
		}
		if err := validateNoEscapingSymlinks(root); !errors.Is(err, ErrSymlinkEscape) {
			t.Fatalf("expected ErrSymlinkEscape for symlink loop, got %v", err)
		}
	})

	// Accept valid chained intra-root relative symlinks.
	t.Run("valid chained intra-root", func(t *testing.T) {
		root := t.TempDir()
		if err := os.MkdirAll(filepath.Join(root, "lib"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "real.txt"), []byte("ok\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("bar", filepath.Join(root, "lib", "foo")); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("../real.txt", filepath.Join(root, "lib", "bar")); err != nil {
			t.Fatal(err)
		}
		if err := validateNoEscapingSymlinks(root); err != nil {
			t.Fatalf("expected valid intra-root chain to pass, got %v", err)
		}
	})
}

// TestResolveDraftRejectsForgedBuildrootAndLayerPins proves that ResolveDraft
// refuses unverified BuildrootSourceKey, BuildrootRevision, and layer source
// fields and stamps verified session metadata onto forwarded drafts (F5).
func TestResolveDraftRejectsForgedBuildrootAndLayerPins(t *testing.T) {
	// Seed primary SkiffOS and extra layer UnixFS sources and import a workspace.
	ctx := t.Context()
	tb, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)
	const srcKey = "os/sources/skiffos-f5"
	const extraKey = "os/sources/extra-f5"
	const wsKey = "os/workspaces/f5-ws"
	primaryPin := seedUnixFSSource(t, ctx, tb, srcKey, writeSkiffOSFixtureTree(t, false))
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
	extraPin := seedUnixFSSource(t, ctx, tb, extraKey, extraDir)

	svc := NewService(Options{
		Logger:      tb.Logger,
		SpaceID:     "space-f5-test",
		WorldState:  tb.WorldState,
		Authorizer:  &staticAuthorizer{peerID: tb.Volume.GetPeerID()},
		Engine:      &countingFixtureEngine{inner: os_kconfig.NewQEMUAuthoringFixture()},
		StagingRoot: t.TempDir(),
		ScratchRoot: t.TempDir(),
	})
	impResp, err := svc.ImportProject(ctx, &os_workspace.ImportProjectRequest{
		WorkspaceKey:     wsKey,
		SourceRoot:       srcKey + "@" + primaryPin,
		ExtraConfigRoots: []string{extraKey + "@" + extraPin},
		SkiffConfig:      []string{"intel/x64", "custom/extra"},
	})
	if err != nil {
		t.Fatalf("ImportProject: %v", err)
	}
	baseWS := impResp.GetState().GetWorkspace()

	// Reject forged BuildrootSourceKey, BuildrootRevision, and layer source refs.
	cases := []struct {
		name   string
		mutate func(ws *os_workspace.SkiffOSWorkspace)
	}{
		{
			name: "forged buildroot_source_key",
			mutate: func(ws *os_workspace.SkiffOSWorkspace) {
				ws.BuildrootSourceKey = "os/sources/evil-buildroot"
			},
		},
		{
			name: "forged buildroot_revision",
			mutate: func(ws *os_workspace.SkiffOSWorkspace) {
				ws.BuildrootRevision = "deadbeefdeadbeefdeadbeefdeadbeefdeadbeef"
			},
		},
		{
			name: "forged primary layer source_object_key",
			mutate: func(ws *os_workspace.SkiffOSWorkspace) {
				ws.Layers[0].SourceObjectKey = "os/sources/evil-layer"
			},
		},
		{
			name: "forged primary layer source_revision",
			mutate: func(ws *os_workspace.SkiffOSWorkspace) {
				ws.Layers[0].SourceRevision = "bad-pin"
			},
		},
		{
			name: "forged extra layer source_object_key",
			mutate: func(ws *os_workspace.SkiffOSWorkspace) {
				ws.Layers[1].SourceObjectKey = srcKey
			},
		},
		{
			name: "forged extra layer source_revision",
			mutate: func(ws *os_workspace.SkiffOSWorkspace) {
				ws.Layers[1].SourceRevision = primaryPin
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			forged := baseWS.CloneVT()
			tc.mutate(forged)
			_, rerr := svc.ResolveDraft(ctx, &os_workspace.ResolveDraftRequest{
				WorkspaceKey:          wsKey,
				BaseCommittedRevision: 0,
				Workspace:             forged,
			})
			if !errors.Is(rerr, ErrSourcePinMismatch) {
				t.Fatalf("%s: expected ErrSourcePinMismatch, got %v", tc.name, rerr)
			}
		})
	}

	// Confirm omitting layer source fields succeeds and stamps verified metadata.
	stripped := baseWS.CloneVT()
	stripped.BuildrootSourceKey = ""
	stripped.BuildrootRevision = ""
	for _, l := range stripped.Layers {
		l.SourceObjectKey = ""
		l.SourceRevision = ""
	}
	resResp, err := svc.ResolveDraft(ctx, &os_workspace.ResolveDraftRequest{
		WorkspaceKey:          wsKey,
		DraftRevision:         2,
		BaseCommittedRevision: 0,
		Workspace:             stripped,
	})
	if err != nil {
		t.Fatalf("ResolveDraft with stripped source fields failed: %v", err)
	}
	effLayers := resResp.GetSolveState().GetResolved().GetLayerPlan().GetEffectiveLayers()
	if len(effLayers) == 0 {
		t.Fatal("expected resolved effective layers")
	}
	for _, eff := range effLayers {
		if eff.GetName() == "custom/extra" {
			if eff.GetSourceObjectKey() != extraKey || eff.GetSourceRevision() != extraPin {
				t.Fatalf("extra layer source = (%q, %q), want (%q, %q)", eff.GetSourceObjectKey(), eff.GetSourceRevision(), extraKey, extraPin)
			}
			continue
		}
		if eff.GetSourceObjectKey() != srcKey || eff.GetSourceRevision() != primaryPin {
			t.Fatalf("primary layer %q source = (%q, %q), want (%q, %q)", eff.GetName(), eff.GetSourceObjectKey(), eff.GetSourceRevision(), srcKey, primaryPin)
		}
	}
}
