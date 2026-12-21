package os_workspace_authoring_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/testbed"
	"github.com/s4wave/spacewave/db/world"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	"github.com/s4wave/spacewave/net/peer"
	os_kconfig "github.com/s4wave/spacewave/os/kconfig"
	os_workspace "github.com/s4wave/spacewave/os/workspace"
	os_workspace_authoring "github.com/s4wave/spacewave/os/workspace/authoring"
	"github.com/sirupsen/logrus"
)

// TestAuthoringAcceptance1Lifecycle exercises the complete Acceptance 1 flow:
// project import, dependency resolution, layer reorder, Linux tristate + Buildroot
// edits, shadowing and blocked choice inspection, save + reopen + clean-room
// regeneration with identical digests and untouched upstream files, conflicting
// concurrent edits, stale late response rejection, and dependency cycle refusal.
func TestAuthoringAcceptance1Lifecycle(t *testing.T) {
	// Build a read-only SkiffOS fixture checkout modeling intel/x64,virt/qemu and a cycle pair.
	ctx := t.Context()
	le := logrus.NewEntry(logrus.New())
	skiffDir := createSkiffOSFixtureTree(t)
	beforeTreeDigest := hashDirectoryTree(t, skiffDir)

	// Start an in-memory World testbed with os_workspace operations registered.
	htb, err := testbed.NewTestbed(ctx, le)
	if err != nil {
		t.Fatal(err)
	}
	defer htb.Release()
	tb, err := world_testbed.NewTestbed(htb)
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Release()
	opc := world.NewLookupOpController("os-workspace-ops", tb.EngineID, world.NewSchema(os_workspace.WorldTypes).LookupOp)
	relOps, err := tb.Bus.AddController(ctx, opc, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer relOps()

	// Construct the authoring controller over the deterministic QEMU Kconfig fixture.
	fixedTime := time.Unix(1_800_000_000, 0)
	ctrl := os_workspace_authoring.NewAuthoringController(
		le,
		os_kconfig.NewQEMUAuthoringFixture(),
		os_workspace_authoring.ControllerOptions{
			WorldState:  tb.WorldState,
			Sender:      peer.ID("authoring-writer-1"),
			ScratchRoot: filepath.Join(t.TempDir(), "scratch"),
			Now:         func() time.Time { return fixedTime },
		},
	)

	// Import intel/x64,virt/qemu and verify auto-expanded util/rootlogin dependency.
	const wsKey = "os/workspace/qemu-a1"
	imp, err := ctrl.ImportProject(ctx, &os_workspace.ImportProjectRequest{
		WorkspaceKey:       wsKey,
		SourceRoot:         skiffDir,
		SkiffConfig:        []string{"intel/x64", "virt/qemu"},
		SkiffWorkspaceName: "qemu-a1",
	})
	if err != nil {
		t.Fatalf("ImportProject: %v", err)
	}
	if !imp.GetState().GetUpstreamClean() {
		t.Fatal("expected UpstreamClean=true after import")
	}
	effNames := layerNames(imp.GetState().GetLayerPlan().GetEffectiveLayers())
	if !slices.Contains(effNames, "util/rootlogin") {
		t.Fatalf("expected util/rootlogin dependency expanded, got %v", effNames)
	}

	// Verify layer reorder preview changes effective order and plan digest.
	reordered, err := ctrl.PreviewLayers(ctx, &os_workspace.PreviewLayersRequest{
		WorkspaceKey: wsKey,
		Board:        "virt/qemu",
		Layers:       []*os_workspace.SkiffOSLayer{{Name: "virt/qemu"}, {Name: "intel/x64"}},
	})
	if err != nil {
		t.Fatalf("PreviewLayers reorder: %v", err)
	}
	if reordered.GetLayerPlan().GetPlanDigest() == imp.GetState().GetLayerPlan().GetPlanDigest() {
		t.Fatal("expected reordered layer plan digest to differ")
	}

	// Verify dependency cycle detection blocks solving with an explicit cycle path.
	cycleDraft := imp.GetState().GetWorkspace().CloneVT()
	cycleDraft.Layers = append(cycleDraft.Layers, &os_workspace.SkiffOSLayer{Name: "cycle/a"})
	cycleResp, err := ctrl.ResolveDraft(ctx, &os_workspace.ResolveDraftRequest{
		WorkspaceKey:          wsKey,
		DraftRevision:         1,
		BaseCommittedRevision: 0,
		Workspace:             cycleDraft,
	})
	if err != nil {
		t.Fatalf("ResolveDraft cycle: %v", err)
	}
	conflict := cycleResp.GetSolveState().GetConflict()
	if conflict == nil {
		t.Fatalf("expected SolveConflict for dependency cycle, got %v", cycleResp.GetSolveState())
	}
	foundCycle := false
	for _, d := range conflict.GetDiagnostics() {
		if d.GetCode() == os_kconfig.DiagnosticCode_DIAGNOSTIC_CODE_DEPENDENCY_CYCLE && len(d.GetCyclePath()) >= 3 {
			foundCycle = true
		}
	}
	if !foundCycle {
		t.Fatalf("expected DIAGNOSTIC_CODE_DEPENDENCY_CYCLE with cycle path, got %v", conflict.GetDiagnostics())
	}

	// Load catalogs once per domain and verify Buildroot shadowing (BR2_PACKAGE_RNG_TOOLS)
	// and blocked Linux choice (CONFIG_CFG80211 blocked by CONFIG_WIRELESS=n).
	brCat, err := ctrl.GetCatalog(ctx, &os_workspace.GetCatalogRequest{
		WorkspaceKey: wsKey,
		Domain:       os_kconfig.KconfigDomain_KCONFIG_DOMAIN_BUILDROOT,
	})
	if err != nil {
		t.Fatalf("GetCatalog buildroot: %v", err)
	}
	var rngTools *os_kconfig.SymbolEntry
	for _, sym := range brCat.GetCatalog().GetSymbols() {
		if sym.GetName() == "BR2_PACKAGE_RNG_TOOLS" {
			rngTools = sym
			break
		}
	}
	if rngTools == nil || !rngTools.GetShadowed() || rngTools.GetEffectiveValue() != "n" {
		t.Fatalf("expected BR2_PACKAGE_RNG_TOOLS shadowed to n by virt/qemu, got %v", rngTools)
	}
	lxCat, err := ctrl.GetCatalog(ctx, &os_workspace.GetCatalogRequest{
		WorkspaceKey: wsKey,
		Domain:       os_kconfig.KconfigDomain_KCONFIG_DOMAIN_LINUX,
	})
	if err != nil {
		t.Fatalf("GetCatalog linux: %v", err)
	}
	var cfg80211 *os_kconfig.SymbolEntry
	for _, sym := range lxCat.GetCatalog().GetSymbols() {
		if sym.GetName() == "CONFIG_CFG80211" {
			cfg80211 = sym
			break
		}
	}
	if cfg80211 == nil || !cfg80211.GetBlocked() || len(cfg80211.GetPrerequisites()) == 0 {
		t.Fatalf("expected CONFIG_CFG80211 blocked with prerequisites, got %v", cfg80211)
	}

	// Edit both a Linux tristate (CONFIG_WIREGUARD=m) and a Buildroot option (BR2_PACKAGE_JQ=y).
	cleanWS := imp.GetState().GetWorkspace().CloneVT()
	resResp, err := ctrl.ResolveDraft(ctx, &os_workspace.ResolveDraftRequest{
		WorkspaceKey:          wsKey,
		DraftRevision:         2,
		BaseCommittedRevision: 0,
		Workspace:             cleanWS,
		Edits: []*os_kconfig.KconfigEdit{
			{Domain: os_kconfig.KconfigDomain_KCONFIG_DOMAIN_LINUX, SymbolName: "CONFIG_WIREGUARD", Value: "m"},
			{Domain: os_kconfig.KconfigDomain_KCONFIG_DOMAIN_BUILDROOT, SymbolName: "BR2_PACKAGE_JQ", Value: "y"},
		},
	})
	if err != nil {
		t.Fatalf("ResolveDraft valid edits: %v", err)
	}
	resolved := resResp.GetSolveState().GetResolved()
	if resolved == nil || !resolved.GetCanSave() {
		t.Fatalf("expected SolveResolved with CanSave=true, got %v", resResp.GetSolveState())
	}
	if strings.TrimSpace(resolved.GetLinux().GetMinimalFragment()) != "CONFIG_WIREGUARD=m" {
		t.Fatalf("expected minimal Linux fragment 'CONFIG_WIREGUARD=m', got %q", resolved.GetLinux().GetMinimalFragment())
	}
	if strings.TrimSpace(resolved.GetBuildroot().GetMinimalFragment()) != "BR2_PACKAGE_JQ=y" {
		t.Fatalf("expected minimal Buildroot fragment 'BR2_PACKAGE_JQ=y', got %q", resolved.GetBuildroot().GetMinimalFragment())
	}
	if !resolved.GetLinux().GetRoundtripVerified() || !resolved.GetBuildroot().GetRoundtripVerified() {
		t.Fatal("expected both Linux and Buildroot roundtrip_verified=true")
	}

	// Save the verified draft, reopen from the World, and regenerate both configs with identical digests.
	saveResp, err := ctrl.SaveDraft(ctx, &os_workspace.SaveDraftRequest{
		WorkspaceKey:              wsKey,
		DraftRevision:             2,
		ExpectedCommittedRevision: 0,
	})
	if err != nil || !saveResp.GetSaved() {
		t.Fatalf("SaveDraft: saved=%v err=%v", saveResp.GetSaved(), err)
	}
	reopened, err := ctrl.ReopenAndVerify(ctx, wsKey, skiffDir, nil)
	if err != nil {
		t.Fatalf("ReopenAndVerify: %v", err)
	}
	if reopened.GetLinux().GetEffectiveConfigDigest() != resolved.GetLinux().GetEffectiveConfigDigest() {
		t.Fatalf("reopened Linux digest %s != saved %s", reopened.GetLinux().GetEffectiveConfigDigest(), resolved.GetLinux().GetEffectiveConfigDigest())
	}
	if reopened.GetBuildroot().GetEffectiveConfigDigest() != resolved.GetBuildroot().GetEffectiveConfigDigest() {
		t.Fatalf("reopened Buildroot digest %s != saved %s", reopened.GetBuildroot().GetEffectiveConfigDigest(), resolved.GetBuildroot().GetEffectiveConfigDigest())
	}

	// Simulate a concurrent writer advancing the World to revision 2, then verify SaveDraft surfaces ConflictEntry.
	storedV1, _, err := os_workspace.ReadWorkspace(ctx, tb.WorldState, wsKey)
	if err != nil {
		t.Fatal(err)
	}
	remoteV2 := storedV1.CloneVT()
	remoteV2.DraftRevision = 2
	remoteV2.SetOverrideFragment("kernel/override", "CONFIG_WIREGUARD=y\n")
	if _, _, err := tb.WorldState.ApplyWorldOp(ctx, os_workspace.NewSaveWorkspaceOp(wsKey, 1, remoteV2, fixedTime.Add(time.Minute)), peer.ID("remote-writer")); err != nil {
		t.Fatalf("remote concurrent save: %v", err)
	}
	localDraft := storedV1.CloneVT()
	if _, err := ctrl.ResolveDraft(ctx, &os_workspace.ResolveDraftRequest{
		WorkspaceKey:          wsKey,
		DraftRevision:         3,
		BaseCommittedRevision: 1,
		Workspace:             localDraft,
		Edits: []*os_kconfig.KconfigEdit{
			{Domain: os_kconfig.KconfigDomain_KCONFIG_DOMAIN_LINUX, SymbolName: "CONFIG_WIREGUARD", Value: "n"},
		},
	}); err != nil {
		t.Fatalf("ResolveDraft local conflict candidate: %v", err)
	}
	conflictSave, err := ctrl.SaveDraft(ctx, &os_workspace.SaveDraftRequest{
		WorkspaceKey:              wsKey,
		DraftRevision:             3,
		ExpectedCommittedRevision: 1,
	})
	if err != nil {
		t.Fatalf("SaveDraft conflict check: %v", err)
	}
	if conflictSave.GetSaved() {
		t.Fatal("expected SaveDraft to refuse conflicting concurrent edit")
	}
	saveConflict := conflictSave.GetState().GetSolveState().GetConflict()
	if saveConflict == nil || len(saveConflict.GetConflicts()) == 0 {
		t.Fatalf("expected typed ConflictEntry list on concurrent edit, got %v", conflictSave.GetState().GetSolveState())
	}
	if saveConflict.GetConflicts()[0].GetTarget() != "CONFIG_WIREGUARD" {
		t.Fatalf("expected conflict on CONFIG_WIREGUARD, got %v", saveConflict.GetConflicts()[0])
	}

	// Confirm the read-only SkiffOS fixture checkout remained byte-for-byte unchanged.
	afterTreeDigest := hashDirectoryTree(t, skiffDir)
	if beforeTreeDigest != afterTreeDigest {
		t.Fatalf("read-only SkiffOS fixture modified: before=%s after=%s", beforeTreeDigest, afterTreeDigest)
	}
}

// TestStaleSolveResponseDiscardedAndWatchStreams verifies that a slow late
// solve for an older draft revision is discarded when a newer draft revision
// supersedes it, and that WatchAuthoringState streams updates without polling.
func TestStaleSolveResponseDiscardedAndWatchStreams(t *testing.T) {
	// Wrap the fixture engine with a barrier that delays draft revision 1.
	ctx := t.Context()
	le := logrus.NewEntry(logrus.New())
	skiffDir := createSkiffOSFixtureTree(t)
	startedRev1 := make(chan struct{})
	releaseRev1 := make(chan struct{})
	engine := &gatingFixtureEngine{
		inner:       os_kconfig.NewQEMUAuthoringFixture(),
		delayRev:    1,
		startedRev1: startedRev1,
		releaseRev1: releaseRev1,
	}
	ctrl := os_workspace_authoring.NewAuthoringController(le, engine, os_workspace_authoring.ControllerOptions{})

	// Import project and start a watch stream.
	const wsKey = "os/workspace/stale-test"
	imp, err := ctrl.ImportProject(ctx, &os_workspace.ImportProjectRequest{
		WorkspaceKey: wsKey,
		SourceRoot:   skiffDir,
		SkiffConfig:  []string{"intel/x64", "virt/qemu"},
	})
	if err != nil {
		t.Fatal(err)
	}
	watchCtx, cancelWatch := context.WithCancel(ctx)
	defer cancelWatch()
	strm := &memoryAuthoringStream{ctx: watchCtx, ch: make(chan *os_workspace.WorkspaceAuthoringState, 16)}
	watchDone := make(chan error, 1)
	go func() {
		watchDone <- ctrl.WatchAuthoringState(&os_workspace.WatchAuthoringStateRequest{WorkspaceKey: wsKey}, strm)
	}()

	// Launch slow solve for revision 1, wait until it enters Evaluate, then complete revision 2 first.
	rev1Done := make(chan *os_workspace.ResolveDraftResponse, 1)
	go func() {
		resp, _ := ctrl.ResolveDraft(ctx, &os_workspace.ResolveDraftRequest{
			WorkspaceKey:  wsKey,
			DraftRevision: 1,
			Workspace:     imp.GetState().GetWorkspace().CloneVT(),
			Edits: []*os_kconfig.KconfigEdit{
				{Domain: os_kconfig.KconfigDomain_KCONFIG_DOMAIN_LINUX, SymbolName: "CONFIG_WIREGUARD", Value: "y"},
			},
		})
		rev1Done <- resp
	}()
	<-startedRev1

	rev2Resp, err := ctrl.ResolveDraft(ctx, &os_workspace.ResolveDraftRequest{
		WorkspaceKey:  wsKey,
		DraftRevision: 2,
		Workspace:     imp.GetState().GetWorkspace().CloneVT(),
		Edits: []*os_kconfig.KconfigEdit{
			{Domain: os_kconfig.KconfigDomain_KCONFIG_DOMAIN_LINUX, SymbolName: "CONFIG_WIREGUARD", Value: "m"},
		},
	})
	if err != nil {
		t.Fatalf("ResolveDraft rev 2: %v", err)
	}
	if rev2Resp.GetSolveState().GetResolved() == nil {
		t.Fatalf("expected rev 2 resolved, got %v", rev2Resp.GetSolveState())
	}

	// Unblock revision 1 and verify its late response is discarded as stale without clobbering rev 2.
	close(releaseRev1)
	rev1Resp := <-rev1Done
	if rev1Resp.GetSolveState().GetStale() == nil {
		t.Fatalf("expected late rev 1 response marked SolveStale, got %v", rev1Resp.GetSolveState())
	}

	// Verify SaveDraft still succeeds at rev 2 and watch stream received snapshots.
	saveResp, err := ctrl.SaveDraft(ctx, &os_workspace.SaveDraftRequest{
		WorkspaceKey:              wsKey,
		DraftRevision:             2,
		ExpectedCommittedRevision: 0,
	})
	if err != nil || !saveResp.GetSaved() {
		t.Fatalf("expected SaveDraft at rev 2 to succeed after discarded rev 1: saved=%v err=%v", saveResp.GetSaved(), err)
	}
	if strings.TrimSpace(saveResp.GetState().GetWorkspace().GetOverrideFragment("kernel/override")) != "CONFIG_WIREGUARD=m" {
		t.Fatalf("late rev 1 clobbered rev 2 fragment: %v", saveResp.GetState().GetWorkspace().GetOverrideFragments())
	}
	cancelWatch()
	<-watchDone
	if len(strm.ch) == 0 {
		t.Fatal("expected WatchAuthoringState to emit at least one snapshot")
	}
}

// TestOfflineEnginePreservesDraftAsStale checks that an unavailable native
// worker transitions cleanly to SolveStale while keeping the local draft intact.
func TestOfflineEnginePreservesDraftAsStale(t *testing.T) {
	// Construct a controller with nil engine simulating offline mode.
	ctx := t.Context()
	skiffDir := createSkiffOSFixtureTree(t)
	ctrl := os_workspace_authoring.NewAuthoringController(logrus.NewEntry(logrus.New()), nil, os_workspace_authoring.ControllerOptions{})
	imp, err := ctrl.ImportProject(ctx, &os_workspace.ImportProjectRequest{
		WorkspaceKey: "os/workspace/offline",
		SourceRoot:   skiffDir,
		SkiffConfig:  []string{"intel/x64", "virt/qemu"},
	})
	if err != nil {
		t.Fatal(err)
	}
	resp, err := ctrl.ResolveDraft(ctx, &os_workspace.ResolveDraftRequest{
		WorkspaceKey:  "os/workspace/offline",
		DraftRevision: 1,
		Workspace:     imp.GetState().GetWorkspace().CloneVT(),
		Edits: []*os_kconfig.KconfigEdit{
			{Domain: os_kconfig.KconfigDomain_KCONFIG_DOMAIN_LINUX, SymbolName: "CONFIG_WIREGUARD", Value: "m"},
		},
	})
	if err != nil {
		t.Fatalf("ResolveDraft offline: %v", err)
	}
	if resp.GetSolveState().GetStale() == nil {
		t.Fatalf("expected SolveStale when worker offline, got %v", resp.GetSolveState())
	}
}

// TestResolveDraftSameRevisionRaceReimportAndStaleBase verifies that:
// 1) a different payload at the same active revision cannot replace draftWorkspace,
// 2) re-importing a session invalidates any in-flight solve from the prior session,
// 3) a stale baseCommittedRevision is rejected as SolveConflict, and
// 4) errors leaving SolveRunning settle to a terminal state.
func TestResolveDraftSameRevisionRaceReimportAndStaleBase(t *testing.T) {
	// Pause solve A at draftRevision=1 inside Evaluate.
	ctx := t.Context()
	le := logrus.NewEntry(logrus.New())
	skiffDir := createSkiffOSFixtureTree(t)
	startedA := make(chan struct{})
	releaseA := make(chan struct{})
	engine := &gatingFixtureEngine{
		inner:       os_kconfig.NewQEMUAuthoringFixture(),
		delayRev:    1,
		startedRev1: startedA,
		releaseRev1: releaseA,
	}
	ctrl := os_workspace_authoring.NewAuthoringController(le, engine, os_workspace_authoring.ControllerOptions{})
	const wsKey = "os/workspace/race-test"
	imp, err := ctrl.ImportProject(ctx, &os_workspace.ImportProjectRequest{
		WorkspaceKey: wsKey,
		SourceRoot:   skiffDir,
		SkiffConfig:  []string{"intel/x64", "virt/qemu"},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Start A at draftRevision=1 with CONFIG_WIREGUARD=y, then send B at the SAME revision with =m.
	doneA := make(chan *os_workspace.ResolveDraftResponse, 1)
	go func() {
		resp, _ := ctrl.ResolveDraft(ctx, &os_workspace.ResolveDraftRequest{
			WorkspaceKey:  wsKey,
			DraftRevision: 1,
			Workspace:     imp.GetState().GetWorkspace().CloneVT(),
			Edits: []*os_kconfig.KconfigEdit{
				{Domain: os_kconfig.KconfigDomain_KCONFIG_DOMAIN_LINUX, SymbolName: "CONFIG_WIREGUARD", Value: "y"},
			},
		})
		doneA <- resp
	}()
	<-startedA

	respB, err := ctrl.ResolveDraft(ctx, &os_workspace.ResolveDraftRequest{
		WorkspaceKey:  wsKey,
		DraftRevision: 1,
		Workspace:     imp.GetState().GetWorkspace().CloneVT(),
		Edits: []*os_kconfig.KconfigEdit{
			{Domain: os_kconfig.KconfigDomain_KCONFIG_DOMAIN_LINUX, SymbolName: "CONFIG_WIREGUARD", Value: "m"},
		},
	})
	if err != nil {
		t.Fatalf("ResolveDraft B: %v", err)
	}
	if respB.GetSolveState().GetStale() == nil {
		t.Fatalf("expected same-revision different-payload B rejected as SolveStale, got %v", respB.GetSolveState())
	}

	// Unblock A and confirm A attaches to its own payload (CONFIG_WIREGUARD=y), not B's.
	close(releaseA)
	respA := <-doneA
	if respA.GetSolveState().GetResolved() == nil {
		t.Fatalf("expected A resolved, got %v", respA.GetSolveState())
	}
	if strings.TrimSpace(respA.GetSolveState().GetResolved().GetLinux().GetMinimalFragment()) != "CONFIG_WIREGUARD=y" {
		t.Fatalf("expected A minimal fragment CONFIG_WIREGUARD=y, got %q", respA.GetSolveState().GetResolved().GetLinux().GetMinimalFragment())
	}

	// Save revision 1, then confirm a request carrying stale baseCommittedRevision=0 is rejected as SolveConflict.
	saveResp, err := ctrl.SaveDraft(ctx, &os_workspace.SaveDraftRequest{
		WorkspaceKey:              wsKey,
		DraftRevision:             1,
		ExpectedCommittedRevision: 0,
	})
	if err != nil || !saveResp.GetSaved() {
		t.Fatalf("SaveDraft: saved=%v err=%v", saveResp.GetSaved(), err)
	}
	staleBaseResp, err := ctrl.ResolveDraft(ctx, &os_workspace.ResolveDraftRequest{
		WorkspaceKey:          wsKey,
		DraftRevision:         2,
		BaseCommittedRevision: 0,
		Workspace:             imp.GetState().GetWorkspace().CloneVT(),
	})
	if err != nil {
		t.Fatalf("ResolveDraft stale base: %v", err)
	}
	if staleBaseResp.GetSolveState().GetConflict() == nil {
		t.Fatalf("expected SolveConflict for stale baseCommittedRevision, got %v", staleBaseResp.GetSolveState())
	}

	// Verify re-import during an in-flight solve invalidates the old session's solve.
	startedReimp := make(chan struct{})
	releaseReimp := make(chan struct{})
	reimpCtrl := os_workspace_authoring.NewAuthoringController(le, &gatingFixtureEngine{
		inner:       os_kconfig.NewQEMUAuthoringFixture(),
		delayRev:    1,
		startedRev1: startedReimp,
		releaseRev1: releaseReimp,
	}, os_workspace_authoring.ControllerOptions{})
	imp1, err := reimpCtrl.ImportProject(ctx, &os_workspace.ImportProjectRequest{
		WorkspaceKey: wsKey,
		SourceRoot:   skiffDir,
		SkiffConfig:  []string{"intel/x64", "virt/qemu"},
	})
	if err != nil {
		t.Fatal(err)
	}
	oldSolveDone := make(chan *os_workspace.ResolveDraftResponse, 1)
	go func() {
		resp, _ := reimpCtrl.ResolveDraft(ctx, &os_workspace.ResolveDraftRequest{
			WorkspaceKey:  wsKey,
			DraftRevision: 1,
			Workspace:     imp1.GetState().GetWorkspace().CloneVT(),
			Edits: []*os_kconfig.KconfigEdit{
				{Domain: os_kconfig.KconfigDomain_KCONFIG_DOMAIN_LINUX, SymbolName: "CONFIG_WIREGUARD", Value: "m"},
			},
		})
		oldSolveDone <- resp
	}()
	<-startedReimp
	if _, err := reimpCtrl.ImportProject(ctx, &os_workspace.ImportProjectRequest{
		WorkspaceKey: wsKey,
		SourceRoot:   skiffDir,
		SkiffConfig:  []string{"intel/x64"},
	}); err != nil {
		t.Fatal(err)
	}
	close(releaseReimp)
	oldResp := <-oldSolveDone
	if oldResp.GetSolveState().GetStale() == nil {
		t.Fatalf("expected old session solve discarded as SolveStale after re-import, got %v", oldResp.GetSolveState())
	}
}

// TestSaveDraftPreservesSuccessorDraftAndIgnoresCompetitorReadback verifies that
// while SaveDraft's ApplyWorldOp is in flight, a concurrent successor draft is
// preserved intact and a subsequent competitor write is never adopted as the saved state.
func TestSaveDraftPreservesSuccessorDraftAndIgnoresCompetitorReadback(t *testing.T) {
	// Set up an in-memory World wrapped in gatingWorldState.
	ctx := t.Context()
	le := logrus.NewEntry(logrus.New())
	skiffDir := createSkiffOSFixtureTree(t)
	htb, err := testbed.NewTestbed(ctx, le)
	if err != nil {
		t.Fatal(err)
	}
	defer htb.Release()
	tb, err := world_testbed.NewTestbed(htb)
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Release()
	opc := world.NewLookupOpController("os-workspace-ops", tb.EngineID, world.NewSchema(os_workspace.WorldTypes).LookupOp)
	relOps, err := tb.Bus.AddController(ctx, opc, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer relOps()

	const wsKey = "os/workspace/save-race"
	fixedTime := time.Unix(1_800_000_000, 0)
	entered := make(chan struct{})
	release := make(chan struct{})
	gatedWS := &gatingWorldState{
		WorldState: tb.WorldState,
		entered:    entered,
		release:    release,
		afterApply: func(c context.Context) {
			// Immediately commit a competitor revision 2 right after rev 1 lands.
			comp := &os_workspace.SkiffOSWorkspace{
				Name:          "Competitor",
				Board:         "pi/4",
				DraftRevision: 2,
				Layers:        []*os_workspace.SkiffOSLayer{{Name: "pi/4"}},
			}
			_, _, _ = tb.WorldState.ApplyWorldOp(c, os_workspace.NewSaveWorkspaceOp(wsKey, 1, comp, fixedTime.Add(time.Minute)), peer.ID("competitor"))
		},
	}

	ctrl := os_workspace_authoring.NewAuthoringController(
		le,
		os_kconfig.NewQEMUAuthoringFixture(),
		os_workspace_authoring.ControllerOptions{
			WorldState: gatedWS,
			Sender:     peer.ID("primary-writer"),
			Now:        func() time.Time { return fixedTime },
		},
	)
	imp, err := ctrl.ImportProject(ctx, &os_workspace.ImportProjectRequest{
		WorkspaceKey: wsKey,
		SourceRoot:   skiffDir,
		SkiffConfig:  []string{"intel/x64", "virt/qemu"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ctrl.ResolveDraft(ctx, &os_workspace.ResolveDraftRequest{
		WorkspaceKey:  wsKey,
		DraftRevision: 1,
		Workspace:     imp.GetState().GetWorkspace().CloneVT(),
		Edits: []*os_kconfig.KconfigEdit{
			{Domain: os_kconfig.KconfigDomain_KCONFIG_DOMAIN_LINUX, SymbolName: "CONFIG_WIREGUARD", Value: "m"},
		},
	}); err != nil {
		t.Fatal(err)
	}

	// Start SaveDraft for rev 1 and wait until ApplyWorldOp pauses.
	saveDone := make(chan *os_workspace.SaveDraftResponse, 1)
	go func() {
		resp, _ := ctrl.SaveDraft(ctx, &os_workspace.SaveDraftRequest{
			WorkspaceKey:              wsKey,
			DraftRevision:             1,
			ExpectedCommittedRevision: 0,
		})
		saveDone <- resp
	}()
	<-entered

	// Issue a successor draft edit (rev 2) while SaveDraft rev 1 is still writing.
	succWS := imp.GetState().GetWorkspace().CloneVT()
	succWS.Name = "Successor Draft"
	if _, err := ctrl.ResolveDraft(ctx, &os_workspace.ResolveDraftRequest{
		WorkspaceKey:  wsKey,
		DraftRevision: 2,
		Workspace:     succWS,
		Edits: []*os_kconfig.KconfigEdit{
			{Domain: os_kconfig.KconfigDomain_KCONFIG_DOMAIN_BUILDROOT, SymbolName: "BR2_PACKAGE_JQ", Value: "y"},
		},
	}); err != nil {
		t.Fatalf("successor ResolveDraft: %v", err)
	}

	// Release ApplyWorldOp (which also triggers competitor rev 2 right after) and verify results.
	close(release)
	saveResp := <-saveDone
	if !saveResp.GetSaved() {
		t.Fatalf("expected SaveDraft rev 1 to succeed, got %v", saveResp)
	}
	if saveResp.GetState().GetWorkspace().GetName() != "Successor Draft" {
		t.Fatalf("expected successor draft preserved intact, got %q", saveResp.GetState().GetWorkspace().GetName())
	}
	if saveResp.GetState().GetCommittedRevision() != 1 {
		t.Fatalf("expected committed revision 1 (never adopting competitor rev 2), got %d", saveResp.GetState().GetCommittedRevision())
	}
}

// TestScratchIsolationUsesPrivateTempDirsAndPreservesSiblings verifies that
// GetCatalog, ResolveDraft, and ReopenAndVerify each allocate unique private
// temp directories under ScratchRoot, clean only their own subtrees, and leave
// pre-existing sibling files in ScratchRoot untouched.
func TestScratchIsolationUsesPrivateTempDirsAndPreservesSiblings(t *testing.T) {
	// Create ScratchRoot with a sentinel sibling file that must never be deleted.
	ctx := t.Context()
	le := logrus.NewEntry(logrus.New())
	skiffDir := createSkiffOSFixtureTree(t)
	scratchRoot := filepath.Join(t.TempDir(), "trusted-scratch")
	if err := os.MkdirAll(scratchRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	sentinel := filepath.Join(scratchRoot, "sibling-sentinel.txt")
	if err := os.WriteFile(sentinel, []byte("keep-me"), 0o644); err != nil {
		t.Fatal(err)
	}

	htb, err := testbed.NewTestbed(ctx, le)
	if err != nil {
		t.Fatal(err)
	}
	defer htb.Release()
	tb, err := world_testbed.NewTestbed(htb)
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Release()
	opc := world.NewLookupOpController("os-workspace-ops", tb.EngineID, world.NewSchema(os_workspace.WorldTypes).LookupOp)
	relOps, err := tb.Bus.AddController(ctx, opc, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer relOps()

	rec := &recordingEngine{inner: os_kconfig.NewQEMUAuthoringFixture()}
	ctrl := os_workspace_authoring.NewAuthoringController(le, rec, os_workspace_authoring.ControllerOptions{
		WorldState:  tb.WorldState,
		Sender:      peer.ID("isolation-writer"),
		ScratchRoot: scratchRoot,
		Now:         func() time.Time { return time.Unix(1_800_000_000, 0) },
	})

	// Run ImportProject, GetCatalog, ResolveDraft, SaveDraft, and ReopenAndVerify.
	const wsKey = "os/workspace/isolation"
	imp, err := ctrl.ImportProject(ctx, &os_workspace.ImportProjectRequest{
		WorkspaceKey: wsKey,
		SourceRoot:   skiffDir,
		SkiffConfig:  []string{"intel/x64", "virt/qemu"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ctrl.GetCatalog(ctx, &os_workspace.GetCatalogRequest{
		WorkspaceKey: wsKey,
		Domain:       os_kconfig.KconfigDomain_KCONFIG_DOMAIN_LINUX,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := ctrl.ResolveDraft(ctx, &os_workspace.ResolveDraftRequest{
		WorkspaceKey:  wsKey,
		DraftRevision: 1,
		Workspace:     imp.GetState().GetWorkspace().CloneVT(),
		Edits: []*os_kconfig.KconfigEdit{
			{Domain: os_kconfig.KconfigDomain_KCONFIG_DOMAIN_LINUX, SymbolName: "CONFIG_WIREGUARD", Value: "m"},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := ctrl.SaveDraft(ctx, &os_workspace.SaveDraftRequest{
		WorkspaceKey:              wsKey,
		DraftRevision:             1,
		ExpectedCommittedRevision: 0,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := ctrl.ReopenAndVerify(ctx, wsKey, skiffDir, nil); err != nil {
		t.Fatal(err)
	}

	// Verify unique private temp dirs were allocated, cleaned up, and sentinel survived.
	dirs := rec.Dirs()
	if len(dirs) < 5 {
		t.Fatalf("expected at least 5 engine calls, got %d", len(dirs))
	}
	unique := make(map[string]struct{}, len(dirs))
	for _, d := range dirs {
		if d == "" || d == scratchRoot {
			t.Fatalf("expected private subdirectory under %q, got %q", scratchRoot, d)
		}
		unique[d] = struct{}{}
		if _, err := os.Stat(d); !os.IsNotExist(err) {
			t.Fatalf("expected private temp dir %q to be cleaned up, stat err=%v", d, err)
		}
	}
	if len(unique) < 3 {
		t.Fatalf("expected distinct private temp dirs across Catalog/Resolve/Reopen, got %v", dirs)
	}
	gotSentinel, err := os.ReadFile(sentinel)
	if err != nil || string(gotSentinel) != "keep-me" {
		t.Fatalf("sibling sentinel damaged: data=%q err=%v", string(gotSentinel), err)
	}
}

// TestResolveDraftErrorSettlesToFailedAndSaveDraftPreservesReimport verifies
// that an engine failure settles SolveRunning into SolveFailed rather than
// leaving the session stuck running, and that SaveDraft completing after a
// concurrent ImportProject re-import leaves the new session intact.
func TestResolveDraftErrorSettlesToFailedAndSaveDraftPreservesReimport(t *testing.T) {
	// Set up an in-memory World wrapped in a gatingWorld so ImportProject can race SaveDraft.
	ctx := t.Context()
	le := logrus.NewEntry(logrus.New())
	skiffDir := createSkiffOSFixtureTree(t)

	htb, err := testbed.NewTestbed(ctx, le)
	if err != nil {
		t.Fatal(err)
	}
	defer htb.Release()
	tb, err := world_testbed.NewTestbed(htb)
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Release()
	opc := world.NewLookupOpController("os-workspace-ops", tb.EngineID, world.NewSchema(os_workspace.WorldTypes).LookupOp)
	relOps, err := tb.Bus.AddController(ctx, opc, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer relOps()

	// Verify an engine error transitions the session cleanly from SolveRunning to SolveFailed.
	const wsKey = "os/workspace/error-reimport"
	failEng := &failingEvalEngine{
		inner: os_kconfig.NewQEMUAuthoringFixture(),
		err:   os.ErrPermission,
	}
	failCtrl := os_workspace_authoring.NewAuthoringController(le, failEng, os_workspace_authoring.ControllerOptions{
		ScratchRoot: filepath.Join(t.TempDir(), "scratch-fail"),
		Now:         func() time.Time { return time.Unix(1_800_000_000, 0) },
	})
	impFail, err := failCtrl.ImportProject(ctx, &os_workspace.ImportProjectRequest{
		WorkspaceKey: wsKey,
		SourceRoot:   skiffDir,
		SkiffConfig:  []string{"intel/x64", "virt/qemu"},
	})
	if err != nil {
		t.Fatal(err)
	}
	failResp, err := failCtrl.ResolveDraft(ctx, &os_workspace.ResolveDraftRequest{
		WorkspaceKey:  wsKey,
		DraftRevision: 1,
		Workspace:     impFail.GetState().GetWorkspace().CloneVT(),
	})
	if err != nil {
		t.Fatalf("ResolveDraft error should return SolveFailed state, got err=%v", err)
	}
	if failResp.GetSolveState().GetFailed() == nil {
		t.Fatalf("expected SolveFailed terminal state, got %v", failResp.GetSolveState())
	}
	snap := readCurrentAuthoringState(t, failCtrl, wsKey)
	if snap.GetSolveState().GetFailed() == nil || snap.GetSolveState().GetRunning() != nil {
		t.Fatalf("expected session settled to SolveFailed, got %v", snap.GetSolveState())
	}

	// Gate SaveDraft's ApplyWorldOp and re-import the workspace while SaveDraft is in flight.
	entered := make(chan struct{})
	release := make(chan struct{})
	gw := &gatingWorldState{
		WorldState: tb.WorldState,
		entered:    entered,
		release:    release,
	}
	ctrl := os_workspace_authoring.NewAuthoringController(le, os_kconfig.NewQEMUAuthoringFixture(), os_workspace_authoring.ControllerOptions{
		WorldState:  gw,
		Sender:      peer.ID("reimport-writer"),
		ScratchRoot: filepath.Join(t.TempDir(), "scratch-reimport"),
		Now:         func() time.Time { return time.Unix(1_800_000_000, 0) },
	})
	imp, err := ctrl.ImportProject(ctx, &os_workspace.ImportProjectRequest{
		WorkspaceKey:       wsKey,
		SourceRoot:         skiffDir,
		SkiffConfig:        []string{"intel/x64", "virt/qemu"},
		SkiffWorkspaceName: "before-reimport",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ctrl.ResolveDraft(ctx, &os_workspace.ResolveDraftRequest{
		WorkspaceKey:  wsKey,
		DraftRevision: 1,
		Workspace:     imp.GetState().GetWorkspace().CloneVT(),
		Edits: []*os_kconfig.KconfigEdit{
			{Domain: os_kconfig.KconfigDomain_KCONFIG_DOMAIN_LINUX, SymbolName: "CONFIG_WIREGUARD", Value: "m"},
		},
	}); err != nil {
		t.Fatal(err)
	}
	saveDone := make(chan *os_workspace.SaveDraftResponse, 1)
	go func() {
		resp, _ := ctrl.SaveDraft(ctx, &os_workspace.SaveDraftRequest{
			WorkspaceKey:              wsKey,
			DraftRevision:             1,
			ExpectedCommittedRevision: 0,
		})
		saveDone <- resp
	}()
	<-entered

	// Re-import the same workspace key with a distinct workspace name while SaveDraft is blocked.
	if _, err := ctrl.ImportProject(ctx, &os_workspace.ImportProjectRequest{
		WorkspaceKey:       wsKey,
		SourceRoot:         skiffDir,
		SkiffConfig:        []string{"intel/x64"},
		SkiffWorkspaceName: "after-reimport",
	}); err != nil {
		t.Fatalf("concurrent ImportProject: %v", err)
	}
	close(release)
	saveResp := <-saveDone
	if !saveResp.GetSaved() {
		t.Fatalf("expected original SaveDraft to complete, got %v", saveResp)
	}

	// Verify the re-imported session was left completely untouched by the older SaveDraft.
	afterState := readCurrentAuthoringState(t, ctrl, wsKey)
	if afterState.GetWorkspace().GetSkiffWorkspaceName() != "after-reimport" {
		t.Fatalf("expected re-imported session preserved, got %q", afterState.GetWorkspace().GetSkiffWorkspaceName())
	}
	if afterState.GetCommittedRevision() != 0 {
		t.Fatalf("expected re-imported session committed revision 0 untouched by old SaveDraft, got %d", afterState.GetCommittedRevision())
	}
}

// readCurrentAuthoringState fetches the initial snapshot from WatchAuthoringState.
func readCurrentAuthoringState(
	t *testing.T,
	ctrl *os_workspace_authoring.AuthoringController,
	wsKey string,
) *os_workspace.WorkspaceAuthoringState {
	t.Helper()
	wctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	stream := &memoryAuthoringStream{
		ctx: wctx,
		ch:  make(chan *os_workspace.WorkspaceAuthoringState, 4),
	}
	done := make(chan error, 1)
	go func() {
		done <- ctrl.WatchAuthoringState(&os_workspace.WatchAuthoringStateRequest{WorkspaceKey: wsKey}, stream)
	}()
	snap := <-stream.ch
	cancel()
	<-done
	return snap
}

// failingEvalEngine delegates Catalog to inner and returns err from Evaluate.
type failingEvalEngine struct {
	// inner handles Catalog calls.
	inner os_kconfig.Engine
	// err is returned by Evaluate.
	err error
}

// Catalog delegates to inner.
func (e *failingEvalEngine) Catalog(ctx context.Context, req *os_kconfig.EvaluateRequest) (*os_kconfig.DomainCatalog, error) {
	return e.inner.Catalog(ctx, req)
}

// Evaluate returns the configured error.
func (e *failingEvalEngine) Evaluate(ctx context.Context, req *os_kconfig.EvaluateRequest) (*os_kconfig.DomainResolution, error) {
	return nil, e.err
}

// createSkiffOSFixtureTree creates a minimal SkiffOS checkout fixture with
// intel/x64, virt/qemu, util/rootlogin, and a cycle/a <-> cycle/b pair.
func createSkiffOSFixtureTree(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	files := map[string]string{
		"configs-base/pre/kernel/wifi":                "CONFIG_CFG80211=m\n",
		"configs-base/pre/buildroot/rng":              "BR2_PACKAGE_RNG_TOOLS=y\n",
		"configs/intel/x64/metadata/description":      "Intel x86_64 board\n",
		"configs/intel/x64/buildroot/arch":            "BR2_x86_64=y\n",
		"configs/intel/x64/kernel/base":               "CONFIG_NET=y\nCONFIG_INET=y\nCONFIG_MODULES=y\n",
		"configs/util/rootlogin/metadata/description": "Root login helper\n",
		"configs/virt/qemu/metadata/description":      "QEMU target\n",
		"configs/virt/qemu/metadata/dependencies":     "util/rootlogin\n",
		"configs/virt/qemu/buildroot/rng":             "# BR2_PACKAGE_RNG_TOOLS is not set\n",
		"configs/virt/qemu/kernel/qemu":               "# CONFIG_WIRELESS is not set\n",
		"configs/cycle/a/metadata/dependencies":       "cycle/b\n",
		"configs/cycle/b/metadata/dependencies":       "cycle/a\n",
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

// hashDirectoryTree computes a deterministic SHA-256 digest of every file path
// and content inside root to assert read-only preservation.
func hashDirectoryTree(t *testing.T, root string) string {
	t.Helper()
	h := sha256.New()
	var paths []string
	if err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			rel, rerr := filepath.Rel(root, p)
			if rerr != nil {
				return rerr
			}
			paths = append(paths, filepath.ToSlash(rel))
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	slices.Sort(paths)
	for _, rel := range paths {
		data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatal(err)
		}
		h.Write([]byte(rel))
		h.Write([]byte{0})
		h.Write(data)
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

// layerNames extracts ordered layer names from ResolvedLayer entries.
func layerNames(layers []*os_workspace.ResolvedLayer) []string {
	out := make([]string, 0, len(layers))
	for _, l := range layers {
		out = append(out, l.GetName())
	}
	return out
}

// countingCatalogEngine counts Catalog calls per domain while delegating to base.
type countingCatalogEngine struct {
	base            os_kconfig.Engine
	buildrootCatCnt int
}

// Catalog increments buildrootCatCnt for Buildroot domain requests and delegates.
func (e *countingCatalogEngine) Catalog(ctx context.Context, req *os_kconfig.EvaluateRequest) (*os_kconfig.DomainCatalog, error) {
	if req.Domain == os_kconfig.KconfigDomain_KCONFIG_DOMAIN_BUILDROOT {
		e.buildrootCatCnt++
	}
	return e.base.Catalog(ctx, req)
}

// Evaluate delegates to base.
func (e *countingCatalogEngine) Evaluate(ctx context.Context, req *os_kconfig.EvaluateRequest) (*os_kconfig.DomainResolution, error) {
	return e.base.Evaluate(ctx, req)
}

// TestResolveDraftSkipsRedundantBuildrootCatalogWhenPlanUnchanged proves that
// full Buildroot+Linux ResolveDraft never trusts a stale submitted
// LinuxRevision when the effective Buildroot digest differs from trusted
// committed data, and skips Catalog(BUILDROOT) when the effective Buildroot
// .config is present in opScratch.
func TestResolveDraftSkipsRedundantBuildrootCatalogWhenPlanUnchanged(t *testing.T) {
	// Case 1: Submitted workspace carries a stale LinuxRevision with no scratch
	// Buildroot .config and no matching committed BuildrootConfigDigest -> MUST
	// fall back to Catalog(BUILDROOT).
	ctx := t.Context()
	le := logrus.NewEntry(logrus.New())
	skiffDir := createSkiffOSFixtureTree(t)
	eng := &countingCatalogEngine{base: os_kconfig.NewQEMUAuthoringFixture()}
	ctrl := os_workspace_authoring.NewAuthoringController(le, eng, os_workspace_authoring.ControllerOptions{
		ScratchRoot: filepath.Join(t.TempDir(), "scratch-stale-rev"),
		Now:         func() time.Time { return time.Unix(1_800_000_000, 0) },
	})
	const wsKey = "os/workspace/skiff-stale-rev"
	imp, err := ctrl.ImportProject(ctx, &os_workspace.ImportProjectRequest{
		WorkspaceKey:       wsKey,
		SourceRoot:         skiffDir,
		SkiffConfig:        []string{"intel/x64"},
		SkiffWorkspaceName: "stale-rev",
	})
	if err != nil {
		t.Fatalf("ImportProject: %v", err)
	}
	ws := imp.GetState().GetWorkspace().CloneVT()
	ws.LinuxRevision = "0.0.0-stale"
	if _, err := ctrl.ResolveDraft(ctx, &os_workspace.ResolveDraftRequest{
		WorkspaceKey:  wsKey,
		DraftRevision: 1,
		Workspace:     ws,
		Edits: []*os_kconfig.KconfigEdit{
			{Domain: os_kconfig.KconfigDomain_KCONFIG_DOMAIN_BUILDROOT, SymbolName: "BR2_PACKAGE_DOCKER_ENGINE", Value: "y"},
		},
	}); err != nil {
		t.Fatalf("ResolveDraft(stale): %v", err)
	}
	if eng.buildrootCatCnt != 1 {
		t.Fatalf("expected 1 Buildroot Catalog fallback for stale LinuxRevision without digest match, got %d", eng.buildrootCatCnt)
	}

	// Case 2: When Evaluate(BUILDROOT) writes opScratch/buildroot/edited-out/.config,
	// deriveBuildrootLinuxVersion reads the authoritative kernel version directly
	// without launching a redundant Catalog(BUILDROOT), ignoring stale ws.LinuxRevision.
	var seenLinuxRev string
	scratchEng := &scratchWritingCatalogEngine{
		base:             os_kconfig.NewQEMUAuthoringFixture(),
		buildrootKernVer: "7.3.9",
		onLinuxEval: func(req *os_kconfig.EvaluateRequest) {
			seenLinuxRev = req.SourcePin.GetRevision()
		},
	}
	ctrl2 := os_workspace_authoring.NewAuthoringController(le, scratchEng, os_workspace_authoring.ControllerOptions{
		ScratchRoot: filepath.Join(t.TempDir(), "scratch-exact"),
		Now:         func() time.Time { return time.Unix(1_800_000_000, 0) },
	})
	imp2, err := ctrl2.ImportProject(ctx, &os_workspace.ImportProjectRequest{
		WorkspaceKey:       wsKey,
		SourceRoot:         skiffDir,
		SkiffConfig:        []string{"intel/x64"},
		SkiffWorkspaceName: "exact-scratch",
	})
	if err != nil {
		t.Fatalf("ImportProject(2): %v", err)
	}
	ws2 := imp2.GetState().GetWorkspace().CloneVT()
	ws2.LinuxRevision = "0.0.0-stale"
	if _, err := ctrl2.ResolveDraft(ctx, &os_workspace.ResolveDraftRequest{
		WorkspaceKey:  wsKey,
		DraftRevision: 1,
		Workspace:     ws2,
		Edits: []*os_kconfig.KconfigEdit{
			{Domain: os_kconfig.KconfigDomain_KCONFIG_DOMAIN_BUILDROOT, SymbolName: "BR2_PACKAGE_DOCKER_ENGINE", Value: "y"},
		},
	}); err != nil {
		t.Fatalf("ResolveDraft(2): %v", err)
	}
	if scratchEng.buildrootCatCnt != 0 {
		t.Fatalf("expected 0 redundant Buildroot Catalog calls when scratch .config is present, got %d", scratchEng.buildrootCatCnt)
	}
	if seenLinuxRev != "7.3.9" {
		t.Fatalf("expected authoritative LinuxRevision 7.3.9 from scratch .config (ignoring stale 0.0.0-stale), got %q", seenLinuxRev)
	}
}

// scratchWritingCatalogEngine writes opScratch/buildroot/edited-out/.config on
// Buildroot Evaluate to mirror native Buildroot evaluation in unit tests.
type scratchWritingCatalogEngine struct {
	base             os_kconfig.Engine
	buildrootKernVer string
	buildrootCatCnt  int
	onLinuxEval      func(req *os_kconfig.EvaluateRequest)
}

// Catalog counts Buildroot Catalog calls and delegates to base.
func (e *scratchWritingCatalogEngine) Catalog(ctx context.Context, req *os_kconfig.EvaluateRequest) (*os_kconfig.DomainCatalog, error) {
	if req.Domain == os_kconfig.KconfigDomain_KCONFIG_DOMAIN_BUILDROOT {
		e.buildrootCatCnt++
	}
	return e.base.Catalog(ctx, req)
}

// Evaluate writes a resolved Buildroot .config on BUILDROOT and records Linux pins on LINUX.
func (e *scratchWritingCatalogEngine) Evaluate(ctx context.Context, req *os_kconfig.EvaluateRequest) (*os_kconfig.DomainResolution, error) {
	if req.Domain == os_kconfig.KconfigDomain_KCONFIG_DOMAIN_BUILDROOT && req.ScratchDir != "" {
		outDir := filepath.Join(req.ScratchDir, "buildroot", "edited-out")
		if err := os.MkdirAll(outDir, 0o755); err != nil {
			return nil, err
		}
		cfg := "BR2_LINUX_KERNEL_VERSION=\"" + e.buildrootKernVer + "\"\n"
		if err := os.WriteFile(filepath.Join(outDir, ".config"), []byte(cfg), 0o644); err != nil {
			return nil, err
		}
	}
	if req.Domain == os_kconfig.KconfigDomain_KCONFIG_DOMAIN_LINUX && e.onLinuxEval != nil {
		e.onLinuxEval(req)
	}
	return e.base.Evaluate(ctx, req)
}
