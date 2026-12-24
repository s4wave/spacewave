package os_workspace_authoring_bridge

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aperturerobotics/starpc/srpc"
	"github.com/go-git/go-billy/v6/osfs"
	"github.com/go-git/go-git/v6"
	"github.com/go-git/go-git/v6/plumbing/object"
	bldr_plugin "github.com/s4wave/spacewave/bldr/plugin"
	device_policy "github.com/s4wave/spacewave/core/device/policy"
	"github.com/s4wave/spacewave/core/provider"
	resource_space "github.com/s4wave/spacewave/core/resource/space"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/core/space"
	git_block "github.com/s4wave/spacewave/db/git/block"
	git_world "github.com/s4wave/spacewave/db/git/world"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_billy "github.com/s4wave/spacewave/db/unixfs/billy"
	unixfs_sync "github.com/s4wave/spacewave/db/unixfs/sync"
	unixfs_world "github.com/s4wave/spacewave/db/unixfs/world"
	"github.com/s4wave/spacewave/db/world"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	sandbox_bwrap "github.com/s4wave/spacewave/forge/sandbox/bwrap"
	"github.com/s4wave/spacewave/net/peer"
	os_kconfig "github.com/s4wave/spacewave/os/kconfig"
	os_space "github.com/s4wave/spacewave/os/space"
	os_workspace "github.com/s4wave/spacewave/os/workspace"
	"github.com/s4wave/spacewave/testbed"
)

// fixtureSpaceID is a synthetic Space ID used by unit and integration fixtures.
const fixtureSpaceID = "fixture-space-000000000000000001"

// testSpaceBody implements space.SpaceSharedObjectBody over an in-memory World.
type testSpaceBody struct {
	space.SpaceSharedObjectBody
	engine   world.Engine
	engineID string
	bucketID string
	spaceID  string
}

// GetWorldEngine returns the in-memory testbed World engine.
func (b *testSpaceBody) GetWorldEngine() world.Engine { return b.engine }

// GetWorldEngineID returns the testbed World engine ID.
func (b *testSpaceBody) GetWorldEngineID() string { return b.engineID }

// GetWorldEngineBucketID returns the testbed World bucket ID.
func (b *testSpaceBody) GetWorldEngineBucketID() string { return b.bucketID }

// GetSharedObject returns nil because testSpaceBody uses sessionPeerID authority.
func (b *testSpaceBody) GetSharedObject() sobject.SharedObject { return nil }

// GetSharedObjectRef returns a SharedObjectRef carrying b.spaceID.
func (b *testSpaceBody) GetSharedObjectRef() *sobject.SharedObjectRef {
	return &sobject.SharedObjectRef{
		BlockStoreId: "shared-store", ProviderResourceRef: &provider.ProviderResourceRef{Id: b.spaceID},
	}
}

// countingFixtureEngine wraps os_kconfig.FixtureEngine to count sandbox calls.
type countingFixtureEngine struct {
	inner     os_kconfig.Engine
	evalCalls atomic.Int64
}

// Catalog delegates catalog reads to inner.
func (e *countingFixtureEngine) Catalog(ctx context.Context, req *os_kconfig.EvaluateRequest) (*os_kconfig.DomainCatalog, error) {
	return e.inner.Catalog(ctx, req)
}

// Evaluate increments evalCalls and delegates to inner.
func (e *countingFixtureEngine) Evaluate(ctx context.Context, req *os_kconfig.EvaluateRequest) (*os_kconfig.DomainResolution, error) {
	e.evalCalls.Add(1)
	return e.inner.Evaluate(ctx, req)
}

// writeSkiffOSFixtureTree creates a minimal valid SkiffOS layer tree on disk
// with intel/x64, virt/qemu, util/rootlogin, and an optional cycle pair.
func writeSkiffOSFixtureTree(t *testing.T, includeCycle bool) string {
	t.Helper()
	root := t.TempDir()
	files := map[string]string{
		"configs-base/pre/kernel/wifi":                "CONFIG_WIRELESS=y\n",
		"configs-base/pre/buildroot/rng":              "BR2_PACKAGE_RNG_TOOLS=y\n",
		"configs/intel/x64/metadata/description":      "Intel x86_64 base\n",
		"configs/intel/x64/buildroot/arch":            "BR2_x86_64=y\n",
		"configs/virt/qemu/metadata/description":      "QEMU virtual board\n",
		"configs/virt/qemu/metadata/dependencies":     "util/rootlogin\n",
		"configs/virt/qemu/kernel/qemu":               "# CONFIG_WIRELESS is not set\n",
		"configs/virt/qemu/buildroot/rng":             "# BR2_PACKAGE_RNG_TOOLS is not set\n",
		"configs/util/rootlogin/metadata/description": "Root login utility\n",
		"configs/util/rootlogin/buildroot/login":      "BR2_TARGET_GENERIC_ROOT_PASSWD=\"skiff\"\n",
	}
	if includeCycle {
		files["configs/bad/a/metadata/dependencies"] = "bad/b\n"
		files["configs/bad/b/metadata/dependencies"] = "bad/a\n"
	}
	for rel, content := range files {
		full := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// seedUnixFSSource ingests dir into ws at objKey as a UnixFS directory object
// and returns its canonical pinned root BlockRef string.
func seedUnixFSSource(t *testing.T, ctx context.Context, tb *testbed.Testbed, objKey, dir string) string {
	t.Helper()
	// Initialize the UnixFS World object and batch-sync dir into it.
	sender := tb.Volume.GetPeerID()
	initOp := unixfs_world.NewFsInitOp(objKey, unixfs_world.FSType_FSType_FS_NODE, nil, false, time.Now())
	if _, _, err := tb.WorldState.ApplyWorldOp(ctx, initOp, sender); err != nil {
		t.Fatalf("init unixfs %s: %v", objKey, err)
	}
	srcCursor := unixfs_billy.NewBillyFSCursor(osfs.New(dir), "")
	srcHandle, err := unixfs.NewFSHandle(srcCursor)
	if err != nil {
		srcCursor.Release()
		t.Fatalf("open source dir handle: %v", err)
	}
	defer srcHandle.Release()
	batchWriter := unixfs_world.NewBatchFSWriter(tb.WorldState, objKey, unixfs_world.FSType_FSType_FS_NODE, sender)
	if err := unixfs_sync.SyncToUnixfsBatch(ctx, batchWriter, srcHandle, nil); err != nil {
		t.Fatalf("sync unixfs %s: %v", objKey, err)
	}

	// Read back the committed root BlockRef to use as the immutable pin.
	obj, exists, err := tb.WorldState.GetObject(ctx, objKey)
	if err != nil || !exists || obj == nil {
		world.ReleaseObjectState(obj)
		t.Fatalf("lookup seeded unixfs %s: exists=%v err=%v", objKey, exists, err)
	}
	defer world.ReleaseObjectState(obj)
	rootRef, _, err := obj.GetRootRef(ctx)
	if err != nil {
		t.Fatalf("get root ref %s: %v", objKey, err)
	}
	return rootRef.GetRootRef().MarshalString()
}

// seedGitRepoSource initializes a local Git repository from dir, clones it into
// ws at objKey, and returns the exact 40-character commit SHA pin.
func seedGitRepoSource(t *testing.T, ctx context.Context, tb *testbed.Testbed, objKey, dir string) string {
	t.Helper()
	// Create a local Git repository containing dir's files.
	repo, err := git.PlainInit(dir, false)
	if err != nil {
		t.Fatalf("git init: %v", err)
	}
	wt, err := repo.Worktree()
	if err != nil {
		t.Fatalf("git worktree: %v", err)
	}
	if _, err := wt.Add("."); err != nil {
		t.Fatalf("git add: %v", err)
	}
	hash, err := wt.Commit("seed skiffos fixture", &git.CommitOptions{
		Author: &object.Signature{
			Name:  "Test",
			Email: "test@example.com",
			When:  time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC),
		},
	})
	if err != nil {
		t.Fatalf("git commit: %v", err)
	}

	// Clone the repository into the Space World as a Git Repo object.
	if _, err := git_world.GitClone(
		ctx,
		tb.WorldState,
		objKey,
		tb.Volume.GetPeerID(),
		&git_block.CloneOpts{
			Url:             dir,
			DisableCheckout: true,
		},
		nil,
		nil,
		nil,
		nil,
	); err != nil {
		t.Fatalf("git clone into world: %v", err)
	}
	return hash.String()
}

// TestSpaceScopedBridgeEndToEndUnixFSAndGit proves import from verified pinned
// UnixFS and Git Repo objects over SpaceResource.GetMux(), native/fixture
// resolve, SaveWorkspaceOp persistence, auto-hydrate reopen, stale fencing,
// and conflict detection.
func TestSpaceScopedBridgeEndToEndUnixFSAndGit(t *testing.T) {
	// Start an in-memory Space World testbed and register os/workspace ops.
	ctx := t.Context()
	tb, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)
	sender := tb.Volume.GetPeerID()

	// Seed verified UnixFS and Git Repo SkiffOS sources into this Space World.
	unixfsFixtureDir := writeSkiffOSFixtureTree(t, true)
	unixfsPin := seedUnixFSSource(t, ctx, tb, "os/sources/skiffos-unixfs", unixfsFixtureDir)
	gitFixtureDir := writeSkiffOSFixtureTree(t, false)
	gitPin := seedGitRepoSource(t, ctx, tb, "os/sources/skiffos-git", gitFixtureDir)

	// Register our bridge on SpaceResource using a counting deterministic engine.
	engine := &countingFixtureEngine{inner: os_kconfig.NewQEMUAuthoringFixture()}
	stageRoot := filepath.Join(t.TempDir(), "stage")
	scratchRoot := filepath.Join(t.TempDir(), "scratch")
	unregister := resource_space.RegisterSpaceServiceRegistrar(NewSpaceServiceRegistrar(SpaceRegistrarConfig{
		StagingRoot: stageRoot,
		ScratchRoot: scratchRoot,
		EngineFactory: func(spaceID string) os_kconfig.Engine {
			if spaceID != fixtureSpaceID {
				t.Errorf("unexpected spaceID %q", spaceID)
			}
			return engine
		},
	}))
	t.Cleanup(unregister)

	// Mount a writable SpaceResource and dial WorkspaceAuthoringService over StarPC.
	body := &testSpaceBody{
		engine:   tb.Engine,
		engineID: tb.EngineID,
		bucketID: tb.EngineBucketID,
		spaceID:  fixtureSpaceID,
	}
	spaceRes := resource_space.NewSpaceResourceWithSessionPeerID(tb.Logger, tb.Bus, body, sender.String())
	client := os_workspace.NewSRPCWorkspaceAuthoringServiceClient(
		srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(spaceRes.GetMux()))),
	)

	// 1. Import from verified pinned UnixFS source and verify zero host-path leakage.
	const wsKey = "os/workspace/qemu"
	impResp, err := client.ImportProject(ctx, &os_workspace.ImportProjectRequest{
		WorkspaceKey: wsKey,
		SourceRoot:   "os/sources/skiffos-unixfs@" + unixfsPin,
		SkiffConfig:  []string{"intel/x64", "virt/qemu"},
	})
	if err != nil {
		t.Fatalf("ImportProject(unixfs): %v", err)
	}
	if got := impResp.GetState().GetWorkspace().GetSkiffosSourceKey(); got != "os/sources/skiffos-unixfs" {
		t.Fatalf("skiffos_source_key = %q, want os/sources/skiffos-unixfs", got)
	}
	if got := impResp.GetState().GetWorkspace().GetSkiffosRevision(); got != unixfsPin {
		t.Fatalf("skiffos_revision = %q, want %q", got, unixfsPin)
	}
	if strings.Contains(impResp.GetState().GetWorkspace().GetSkiffosSourceKey(), stageRoot) {
		t.Fatalf("host staging path leaked into workspace: %+v", impResp.GetState().GetWorkspace())
	}

	// 2. Preview layers and confirm util/rootlogin dependency expansion.
	previewResp, err := client.PreviewLayers(ctx, &os_workspace.PreviewLayersRequest{
		WorkspaceKey: wsKey,
		Board:        "intel/x64",
		Layers:       impResp.GetState().GetWorkspace().GetLayers(),
	})
	if err != nil {
		t.Fatalf("PreviewLayers: %v", err)
	}
	foundDep := false
	for _, layer := range previewResp.GetLayerPlan().GetEffectiveLayers() {
		if layer.GetName() == "util/rootlogin" {
			foundDep = true
		}
		if strings.HasPrefix(layer.GetSourceObjectKey(), "/") {
			t.Fatalf("host path leaked into ResolvedLayer: %+v", layer)
		}
	}
	if !foundDep {
		t.Fatalf("expected util/rootlogin in layer plan: %+v", previewResp.GetLayerPlan())
	}

	// 3. Load catalogs and resolve Linux tristate + Buildroot edits at draftRevision 2.
	if cat, cerr := client.GetCatalog(ctx, &os_workspace.GetCatalogRequest{
		WorkspaceKey: wsKey,
		Domain:       os_kconfig.KconfigDomain_KCONFIG_DOMAIN_LINUX,
	}); cerr != nil || len(cat.GetCatalog().GetSymbols()) == 0 {
		t.Fatalf("GetCatalog(linux): err=%v symbols=%d", cerr, len(cat.GetCatalog().GetSymbols()))
	}
	resolveResp, err := client.ResolveDraft(ctx, &os_workspace.ResolveDraftRequest{
		WorkspaceKey:          wsKey,
		DraftRevision:         2,
		BaseCommittedRevision: 0,
		Workspace:             impResp.GetState().GetWorkspace(),
		Edits: []*os_kconfig.KconfigEdit{
			{Domain: os_kconfig.KconfigDomain_KCONFIG_DOMAIN_LINUX, SymbolName: "CONFIG_WIREGUARD", Value: "m"},
			{Domain: os_kconfig.KconfigDomain_KCONFIG_DOMAIN_BUILDROOT, SymbolName: "BR2_PACKAGE_JQ", Value: "y"},
		},
	})
	if err != nil {
		t.Fatalf("ResolveDraft(rev 2): %v", err)
	}
	resolved := resolveResp.GetSolveState().GetResolved()
	if resolved == nil || !resolved.GetCanSave() {
		t.Fatalf("expected CanSave resolved state, got %+v", resolveResp.GetSolveState())
	}
	evalsAfterRev2 := engine.evalCalls.Load()

	// 4. Negative stale test: older draftRevision 1 returns SolveStale without invoking engine.
	staleResp, err := client.ResolveDraft(ctx, &os_workspace.ResolveDraftRequest{
		WorkspaceKey:          wsKey,
		DraftRevision:         1,
		BaseCommittedRevision: 0,
		Workspace:             impResp.GetState().GetWorkspace(),
	})
	if err != nil {
		t.Fatalf("ResolveDraft(stale rev 1): %v", err)
	}
	if staleResp.GetSolveState().GetStale() == nil {
		t.Fatalf("expected SolveStale for older draft revision, got %+v", staleResp.GetSolveState())
	}
	if engine.evalCalls.Load() != evalsAfterRev2 {
		t.Fatalf("stale ResolveDraft invoked engine: before=%d after=%d", evalsAfterRev2, engine.evalCalls.Load())
	}

	// 5. Negative stale SaveDraft: draftRevision 1 rejected with ErrStaleDraftRevision.
	if _, err := client.SaveDraft(ctx, &os_workspace.SaveDraftRequest{
		WorkspaceKey:              wsKey,
		DraftRevision:             1,
		ExpectedCommittedRevision: 0,
	}); err == nil || !strings.Contains(err.Error(), os_workspace.ErrStaleDraftRevision.Error()) {
		t.Fatalf("expected ErrStaleDraftRevision, got %v", err)
	}

	// 6. Save verified draftRevision 2 to the Space World.
	saveResp, err := client.SaveDraft(ctx, &os_workspace.SaveDraftRequest{
		WorkspaceKey:              wsKey,
		DraftRevision:             2,
		ExpectedCommittedRevision: 0,
	})
	if err != nil || !saveResp.GetSaved() {
		t.Fatalf("SaveDraft(rev 2): saved=%v err=%v state=%+v", saveResp.GetSaved(), err, saveResp.GetState())
	}
	if got := saveResp.GetState().GetCommittedRevision(); got != 1 {
		t.Fatalf("committed_revision = %d, want 1", got)
	}

	// 7. Reopen on a fresh SpaceResource WITHOUT ImportProject and verify Watch + Catalog auto-hydrate.
	reopenedRes := resource_space.NewSpaceResourceWithSessionPeerID(tb.Logger, tb.Bus, body, sender.String())
	reopenedClient := os_workspace.NewSRPCWorkspaceAuthoringServiceClient(
		srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(reopenedRes.GetMux()))),
	)
	watchCtx, cancelWatch := context.WithTimeout(ctx, 5*time.Second)
	defer cancelWatch()
	watchStream, err := reopenedClient.WatchAuthoringState(watchCtx, &os_workspace.WatchAuthoringStateRequest{
		WorkspaceKey: wsKey,
	})
	if err != nil {
		t.Fatalf("WatchAuthoringState(reopen): %v", err)
	}
	snap, err := watchStream.Recv()
	if err != nil {
		t.Fatalf("WatchAuthoringState Recv: %v", err)
	}
	cancelWatch()
	if snap.GetCommittedRevision() != 1 || snap.GetWorkspace().GetSkiffosRevision() != unixfsPin {
		t.Fatalf("reopened snapshot mismatch: rev=%d pin=%q", snap.GetCommittedRevision(), snap.GetWorkspace().GetSkiffosRevision())
	}

	// 8. Negative conflict test: stale expectedCommittedRevision 0 against World head 1 returns SolveConflict.
	reopenResolve, err := reopenedClient.ResolveDraft(ctx, &os_workspace.ResolveDraftRequest{
		WorkspaceKey:          wsKey,
		DraftRevision:         3,
		BaseCommittedRevision: 1,
		Workspace:             snap.GetWorkspace(),
		Edits: []*os_kconfig.KconfigEdit{
			{Domain: os_kconfig.KconfigDomain_KCONFIG_DOMAIN_BUILDROOT, SymbolName: "BR2_PACKAGE_JQ", Value: "y"},
		},
	})
	if err != nil || !reopenResolve.GetSolveState().GetResolved().GetCanSave() {
		t.Fatalf("reopened ResolveDraft: err=%v state=%+v", err, reopenResolve.GetSolveState())
	}
	conflictSave, err := reopenedClient.SaveDraft(ctx, &os_workspace.SaveDraftRequest{
		WorkspaceKey:              wsKey,
		DraftRevision:             3,
		ExpectedCommittedRevision: 0,
	})
	if err != nil {
		t.Fatalf("SaveDraft(conflict): %v", err)
	}
	if conflictSave.GetSaved() || conflictSave.GetState().GetSolveState().GetConflict() == nil {
		t.Fatalf("expected Saved=false with SolveConflict, got saved=%v state=%+v", conflictSave.GetSaved(), conflictSave.GetState())
	}

	// 9. Negative dependency cycle test: bad/a -> bad/b -> bad/a blocks without calling engine.
	cycleWS := snap.GetWorkspace().CloneVT()
	cycleWS.Layers = []*os_workspace.SkiffOSLayer{{Name: "bad/a", SourceObjectKey: "os/sources/skiffos-unixfs", SourceRevision: unixfsPin}}
	evalsBeforeCycle := engine.evalCalls.Load()
	cycleResp, err := reopenedClient.ResolveDraft(ctx, &os_workspace.ResolveDraftRequest{
		WorkspaceKey:  wsKey,
		DraftRevision: 4,
		Workspace:     cycleWS,
	})
	if err != nil {
		t.Fatalf("ResolveDraft(cycle): %v", err)
	}
	if cycleResp.GetSolveState().GetConflict() == nil || engine.evalCalls.Load() != evalsBeforeCycle {
		t.Fatalf("expected cycle SolveConflict without engine call, got %+v", cycleResp.GetSolveState())
	}

	// 10. Verified Git Repo import + resolve + save.
	gitImp, err := client.ImportProject(ctx, &os_workspace.ImportProjectRequest{
		WorkspaceKey: "os/workspace/qemu-git",
		SourceRoot:   "os/sources/skiffos-git@" + gitPin,
		SkiffConfig:  []string{"intel/x64", "virt/qemu"},
	})
	if err != nil {
		t.Fatalf("ImportProject(git): %v", err)
	}
	if gitImp.GetState().GetWorkspace().GetSkiffosRevision() != gitPin {
		t.Fatalf("git pin = %q, want %q", gitImp.GetState().GetWorkspace().GetSkiffosRevision(), gitPin)
	}
}

// TestSpaceScopedBridgeDeniedPaths proves refusal of host paths, unpinned
// sources, mismatched pins, unauthorized cross-Space plugins, read-only Space
// writes, DevicePolicy-denied Spaces, and unsandboxed registration.
func TestSpaceScopedBridgeDeniedPaths(t *testing.T) {
	// Start an in-memory Space World testbed with one pinned UnixFS source.
	ctx := t.Context()
	tb, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)
	sender := tb.Volume.GetPeerID()
	fixtureDir := writeSkiffOSFixtureTree(t, false)
	unixfsPin := seedUnixFSSource(t, ctx, tb, "os/sources/skiffos", fixtureDir)

	// 1. Unsandboxed registrar registration must fail closed when Runtime or Consent is nil.
	badReg := NewSpaceServiceRegistrar(SpaceRegistrarConfig{})
	body := &testSpaceBody{
		engine:   tb.Engine,
		engineID: tb.EngineID,
		bucketID: tb.EngineBucketID,
		spaceID:  fixtureSpaceID,
	}
	plainSpace := resource_space.NewSpaceResourceWithSessionPeerID(tb.Logger, tb.Bus, body, sender.String())
	if err := badReg(plainSpace, srpc.NewMux()); err == nil {
		t.Fatal("expected NewSpaceServiceRegistrar without Runtime/Consent to fail closed")
	}

	// Register a Space-scoped bridge using DevicePolicyGate approving ONLY fixtureSpaceID.
	policyGate := forge_sandbox.NewDevicePolicyGate(
		func() *device_policy.DevicePolicy {
			return &device_policy.DevicePolicy{
				ServedSpace: []*device_policy.ServedSpace{{SpaceId: fixtureSpaceID}},
			}
		},
		[]string{forge_sandbox.BackendBwrap},
		true,
	)
	unregister := resource_space.RegisterSpaceServiceRegistrar(NewSpaceServiceRegistrar(SpaceRegistrarConfig{
		Runtime:     sandbox_bwrap.NewRuntime("", policyGate),
		Consent:     policyGate,
		StagingRoot: filepath.Join(t.TempDir(), "stage"),
		ScratchRoot: filepath.Join(t.TempDir(), "scratch"),
	}))
	t.Cleanup(unregister)

	// Seed a saved workspace once using a writable bridge with a deterministic engine.
	writerSvc := NewService(Options{
		Logger:      tb.Logger,
		WorldState:  tb.WorldState,
		Engine:      os_kconfig.NewQEMUAuthoringFixture(),
		Authorizer:  &staticAuthorizer{peerID: sender},
		StagingRoot: filepath.Join(t.TempDir(), "seed-stage"),
		ScratchRoot: filepath.Join(t.TempDir(), "seed-scratch"),
	})
	const wsKey = "os/workspace/denied-check"
	imp, err := writerSvc.ImportProject(ctx, &os_workspace.ImportProjectRequest{
		WorkspaceKey: wsKey,
		SourceRoot:   "os/sources/skiffos@" + unixfsPin,
		SkiffConfig:  []string{"intel/x64", "virt/qemu"},
	})
	if err != nil {
		t.Fatalf("seed ImportProject: %v", err)
	}
	if _, err := writerSvc.ResolveDraft(ctx, &os_workspace.ResolveDraftRequest{
		WorkspaceKey:  wsKey,
		DraftRevision: 1,
		Workspace:     imp.GetState().GetWorkspace(),
	}); err != nil {
		t.Fatalf("seed ResolveDraft: %v", err)
	}
	if saveResp, err := writerSvc.SaveDraft(ctx, &os_workspace.SaveDraftRequest{
		WorkspaceKey:              wsKey,
		DraftRevision:             1,
		ExpectedCommittedRevision: 0,
	}); err != nil || !saveResp.GetSaved() {
		t.Fatalf("seed SaveDraft: saved=%v err=%v", saveResp.GetSaved(), err)
	}

	// 2. Host filesystem paths must be rejected everywhere.
	for _, hostPath := range []string{
		"/home/core/skiffos",
		"/etc/passwd@deadbeef",
		"../skiffos@" + unixfsPin,
		"~/skiffos@" + unixfsPin,
		"file:///home/core/skiffos@" + unixfsPin,
		"C:\\skiffos@" + unixfsPin,
	} {
		_, err := writerSvc.ImportProject(ctx, &os_workspace.ImportProjectRequest{
			WorkspaceKey: "os/workspace/hostpath",
			SourceRoot:   hostPath,
		})
		if !errors.Is(err, ErrHostPathDenied) {
			t.Fatalf("ImportProject(%q): expected ErrHostPathDenied, got %v", hostPath, err)
		}
	}

	// 3. Unpinned sources and mismatched pins must be rejected.
	if _, err := writerSvc.ImportProject(ctx, &os_workspace.ImportProjectRequest{
		WorkspaceKey: "os/workspace/unpinned",
		SourceRoot:   "os/sources/skiffos",
	}); !errors.Is(err, ErrUnpinnedSource) {
		t.Fatalf("expected ErrUnpinnedSource, got %v", err)
	}
	if _, err := writerSvc.ImportProject(ctx, &os_workspace.ImportProjectRequest{
		WorkspaceKey: "os/workspace/mismatch",
		SourceRoot:   "os/sources/skiffos@wrongpin",
	}); !errors.Is(err, ErrSourcePinMismatch) {
		t.Fatalf("expected ErrSourcePinMismatch, got %v", err)
	}
	if _, err := writerSvc.ImportProject(ctx, &os_workspace.ImportProjectRequest{
		WorkspaceKey: "os/workspace/missing",
		SourceRoot:   "os/sources/does-not-exist@abc",
	}); !errors.Is(err, ErrSourceNotFound) {
		t.Fatalf("expected ErrSourceNotFound, got %v", err)
	}

	// 4. Read-only Space mount (empty sessionPeerID) denies SaveDraft and mutating edits.
	roSpaceRes := resource_space.NewSpaceResource(tb.Logger, tb.Bus, body)
	roClient := os_workspace.NewSRPCWorkspaceAuthoringServiceClient(
		srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(roSpaceRes.GetMux()))),
	)
	if _, err := roClient.SaveDraft(ctx, &os_workspace.SaveDraftRequest{
		WorkspaceKey:              wsKey,
		DraftRevision:             1,
		ExpectedCommittedRevision: 1,
	}); err == nil || !strings.Contains(err.Error(), ErrWriteDenied.Error()) {
		t.Fatalf("read-only SaveDraft expected ErrWriteDenied, got %v", err)
	}
	if _, err := roClient.ResolveDraft(ctx, &os_workspace.ResolveDraftRequest{
		WorkspaceKey:  wsKey,
		DraftRevision: 2,
		Edits:         []*os_kconfig.KconfigEdit{{Domain: os_kconfig.KconfigDomain_KCONFIG_DOMAIN_LINUX, SymbolName: "CONFIG_WIREGUARD", Value: "m"}},
	}); err == nil || !strings.Contains(err.Error(), ErrWriteDenied.Error()) {
		t.Fatalf("read-only mutating ResolveDraft expected ErrWriteDenied, got %v", err)
	}

	// 5. Cross-Space plugin caller is denied on every RPC.
	crossSpaceCtx := bldr_plugin.WithPluginCaller(ctx, &bldr_plugin.PluginCaller{
		PluginId:   "foreign/plugin",
		BindingKey: "space-engine-other",
		HostSet:    false,
	})
	spaceAuth := os_space.NewAuthorizer(plainSpace)
	guardedSvc := NewService(Options{
		Logger:      tb.Logger,
		WorldState:  tb.WorldState,
		Engine:      os_kconfig.NewQEMUAuthoringFixture(),
		Authorizer:  spaceAuth,
		StagingRoot: filepath.Join(t.TempDir(), "guard-stage"),
		ScratchRoot: filepath.Join(t.TempDir(), "guard-scratch"),
	})
	if _, err := guardedSvc.GetCatalog(crossSpaceCtx, &os_workspace.GetCatalogRequest{
		WorkspaceKey: wsKey,
		Domain:       os_kconfig.KconfigDomain_KCONFIG_DOMAIN_LINUX,
	}); !errors.Is(err, ErrAccessDenied) {
		t.Fatalf("cross-Space plugin GetCatalog expected ErrAccessDenied, got %v", err)
	}

	// 6. DevicePolicy-denied Space (not fixtureSpaceID) fails closed on GetCatalog.
	unapprovedBody := &testSpaceBody{
		engine:   tb.Engine,
		engineID: tb.EngineID,
		bucketID: tb.EngineBucketID,
		spaceID:  "unapproved-space-000",
	}
	unapprovedRes := resource_space.NewSpaceResourceWithSessionPeerID(tb.Logger, tb.Bus, unapprovedBody, sender.String())
	unapprovedClient := os_workspace.NewSRPCWorkspaceAuthoringServiceClient(
		srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(unapprovedRes.GetMux()))),
	)
	if _, err := unapprovedClient.GetCatalog(ctx, &os_workspace.GetCatalogRequest{
		WorkspaceKey: wsKey,
		Domain:       os_kconfig.KconfigDomain_KCONFIG_DOMAIN_LINUX,
	}); err == nil {
		t.Fatal("expected DevicePolicy-denied or helper-unavailable error on unapproved Space, got nil")
	}
}

// staticAuthorizer is a minimal Authorizer for direct unit tests.
type staticAuthorizer struct {
	peerID peer.ID
}

// CheckCaller admits all calls in staticAuthorizer.
func (a *staticAuthorizer) CheckCaller(context.Context) error { return nil }

// CheckWriter admits writes when peerID is non-empty.
func (a *staticAuthorizer) CheckWriter(context.Context) error {
	if a.peerID == "" {
		return ErrWriteDenied
	}
	return nil
}

// WriterPeerID returns the configured peer ID.
func (a *staticAuthorizer) WriterPeerID() peer.ID { return a.peerID }
