package os_workspace_authoring_test

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	os_kconfig "github.com/s4wave/spacewave/os/kconfig"
	os_workspace "github.com/s4wave/spacewave/os/workspace"
	os_workspace_authoring "github.com/s4wave/spacewave/os/workspace/authoring"
	"github.com/s4wave/spacewave/testbed"
)

// TestSaveDraftRejectsBumpedExpectedRevisionAgainstSubmittedBase proves P0-3
// backend enforcement: when User A resolves a draft against base revision 1
// and User B commits revision 2 to the World, a stale client submitting
// expectedCommittedRevision=2 cannot overwrite User B's revision 2, and
// SaveWorkspaceOp atomically compares against the resolved draft's submitted base.
func TestSaveDraftRejectsBumpedExpectedRevisionAgainstSubmittedBase(t *testing.T) {
	// Set up an in-memory World and a minimal SkiffOS fixture tree.
	ctx := t.Context()
	tb, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)

	srcDir := t.TempDir()
	for rel, body := range map[string]string{
		"configs-base/pre/kernel/wifi":                "CONFIG_WIRELESS=y\n",
		"configs-base/pre/buildroot/rng":              "BR2_PACKAGE_RNG_TOOLS=y\n",
		"configs/intel/x64/metadata/description":      "Intel x86_64 base\n",
		"configs/intel/x64/buildroot/arch":            "BR2_x86_64=y\n",
		"configs/virt/qemu/metadata/description":      "QEMU virtual board\n",
		"configs/virt/qemu/metadata/dependencies":     "util/rootlogin\n",
		"configs/util/rootlogin/metadata/description": "Root login\n",
	} {
		full := filepath.Join(srcDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	now := func() time.Time { return time.Date(2026, 12, 19, 15, 0, 0, 0, time.UTC) }
	ctrl := os_workspace_authoring.NewAuthoringController(tb.Logger, os_kconfig.NewQEMUAuthoringFixture(), os_workspace_authoring.ControllerOptions{
		WorldState: tb.WorldState,
		Sender:     tb.Volume.GetPeerID(),
		Now:        now,
	})

	// 1. User A imports, resolves rev 1 (base 0), and saves committed revision 1.
	const wsKey = "os/workspace/p03-base-fence"
	imp, err := ctrl.ImportProject(ctx, &os_workspace.ImportProjectRequest{
		WorkspaceKey: wsKey,
		SourceRoot:   srcDir,
		SkiffConfig:  []string{"intel/x64", "virt/qemu"},
	})
	if err != nil {
		t.Fatalf("ImportProject: %v", err)
	}
	if _, err := ctrl.ResolveDraft(ctx, &os_workspace.ResolveDraftRequest{
		WorkspaceKey:          wsKey,
		DraftRevision:         1,
		BaseCommittedRevision: 0,
		Workspace:             imp.GetState().GetWorkspace(),
		Edits: []*os_kconfig.KconfigEdit{
			{Domain: os_kconfig.KconfigDomain_KCONFIG_DOMAIN_BUILDROOT, SymbolName: "BR2_PACKAGE_JQ", Value: "y"},
		},
	}); err != nil {
		t.Fatalf("ResolveDraft rev 1: %v", err)
	}
	save1, err := ctrl.SaveDraft(ctx, &os_workspace.SaveDraftRequest{
		WorkspaceKey:              wsKey,
		DraftRevision:             1,
		ExpectedCommittedRevision: 0,
	})
	if err != nil || !save1.GetSaved() || save1.GetState().GetCommittedRevision() != 1 {
		t.Fatalf("SaveDraft rev 1 failed: saved=%v rev=%d err=%v", save1.GetSaved(), save1.GetState().GetCommittedRevision(), err)
	}

	// 2. User A edits and resolves draft rev 2 based on committed revision 1.
	draft2 := save1.GetState().GetWorkspace().CloneVT()
	draft2.Name = "user-a-stale-edit"
	res2, err := ctrl.ResolveDraft(ctx, &os_workspace.ResolveDraftRequest{
		WorkspaceKey:          wsKey,
		DraftRevision:         2,
		BaseCommittedRevision: 1,
		Workspace:             draft2,
		Edits: []*os_kconfig.KconfigEdit{
			{Domain: os_kconfig.KconfigDomain_KCONFIG_DOMAIN_LINUX, SymbolName: "CONFIG_WIREGUARD", Value: "m"},
		},
	})
	if err != nil || res2.GetSolveState().GetResolved() == nil || !res2.GetSolveState().GetResolved().GetCanSave() {
		t.Fatalf("ResolveDraft rev 2 failed: err=%v state=%+v", err, res2.GetSolveState())
	}

	// 3. Before User A saves, User B commits revision 2 directly to the Space World.
	userB := save1.GetState().GetWorkspace().CloneVT()
	userB.Name = "user-b-committed-rev-2"
	userB.DraftRevision = 2
	userB.BaseRevisionDigest = userB.CanonicalDigest()
	opB := os_workspace.NewSaveWorkspaceOp(wsKey, 1, userB, now())
	if _, _, err := tb.WorldState.ApplyWorldOp(ctx, opB, tb.Volume.GetPeerID()); err != nil {
		t.Fatalf("User B SaveWorkspaceOp rev 2: %v", err)
	}

	// 4. Buggy/stale client submits SaveDraft with ExpectedCommittedRevision=2
	//    (bumped to observed head) for a draft solved against base 1. Must be refused!
	staleSave, err := ctrl.SaveDraft(ctx, &os_workspace.SaveDraftRequest{
		WorkspaceKey:              wsKey,
		DraftRevision:             2,
		ExpectedCommittedRevision: 2,
	})
	if err != nil {
		t.Fatalf("SaveDraft P0-3 conflict returned unexpected error: %v", err)
	}
	if staleSave.GetSaved() {
		t.Fatal("P0-3 regression: SaveDraft allowed stale base-1 draft to overwrite User B rev 2")
	}
	conflict := staleSave.GetState().GetSolveState().GetConflict()
	if conflict == nil || conflict.GetExpectedBaseRevision() != 1 || conflict.GetActualHeadRevision() != 2 {
		t.Fatalf("expected SolveConflict(base=1, head=2), got %+v", staleSave.GetState().GetSolveState())
	}

	// 5. Verify World head still holds User B's revision 2 untouched.
	headWS, exists, err := os_workspace.ReadWorkspace(ctx, tb.WorldState, wsKey)
	if err != nil || !exists || headWS.GetDraftRevision() != 2 || headWS.GetName() != "user-b-committed-rev-2" {
		t.Fatalf("User B committed revision 2 was clobbered: exists=%v rev=%d name=%q err=%v", exists, headWS.GetDraftRevision(), headWS.GetName(), err)
	}
}

// TestSaveDraftAtomicCompareAgainstSubmittedBaseOnRace proves that when a
// concurrent writer commits between ReadWorkspace and ApplyWorldOp,
// SaveWorkspaceOp atomically compares against the resolved draft's submitted
// base revision and refuses the stale write.
func TestSaveDraftAtomicCompareAgainstSubmittedBaseOnRace(t *testing.T) {
	// Wrap WorldState with gatingWorld to inject a concurrent write mid-SaveDraft.
	ctx := t.Context()
	tb, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)

	srcDir := t.TempDir()
	for rel, body := range map[string]string{
		"configs/intel/x64/metadata/description": "Intel x86_64\n",
		"configs/virt/qemu/metadata/description": "QEMU\n",
	} {
		full := filepath.Join(srcDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	gw := &gatingWorldState{
		WorldState: tb.WorldState,
		entered:    make(chan struct{}),
		release:    make(chan struct{}),
	}
	now := func() time.Time { return time.Date(2026, 12, 19, 15, 5, 0, 0, time.UTC) }
	ctrl := os_workspace_authoring.NewAuthoringController(tb.Logger, os_kconfig.NewQEMUAuthoringFixture(), os_workspace_authoring.ControllerOptions{
		WorldState: gw,
		Sender:     tb.Volume.GetPeerID(),
		Now:        now,
	})

	const wsKey = "os/workspace/p03-atomic-race"
	imp, err := ctrl.ImportProject(ctx, &os_workspace.ImportProjectRequest{
		WorkspaceKey: wsKey,
		SourceRoot:   srcDir,
		SkiffConfig:  []string{"intel/x64", "virt/qemu"},
	})
	if err != nil {
		t.Fatalf("ImportProject: %v", err)
	}
	draft1 := imp.GetState().GetWorkspace().CloneVT()
	draft1.Name = "user-a-raced"
	if _, err := ctrl.ResolveDraft(ctx, &os_workspace.ResolveDraftRequest{
		WorkspaceKey:          wsKey,
		DraftRevision:         1,
		BaseCommittedRevision: 0,
		Workspace:             draft1,
		Edits: []*os_kconfig.KconfigEdit{
			{Domain: os_kconfig.KconfigDomain_KCONFIG_DOMAIN_BUILDROOT, SymbolName: "BR2_PACKAGE_JQ", Value: "y"},
		},
	}); err != nil {
		t.Fatalf("ResolveDraft: %v", err)
	}

	// Gate SaveDraft's ApplyWorldOp, commit competitor rev 1 directly, then release SaveDraft.
	doneCh := make(chan *os_workspace.SaveDraftResponse, 1)
	errCh := make(chan error, 1)
	go func() {
		resp, serr := ctrl.SaveDraft(ctx, &os_workspace.SaveDraftRequest{
			WorkspaceKey:              wsKey,
			DraftRevision:             1,
			ExpectedCommittedRevision: 0,
		})
		doneCh <- resp
		errCh <- serr
	}()
	<-gw.entered

	competitor := imp.GetState().GetWorkspace().CloneVT()
	competitor.Name = "competitor-rev-1"
	competitor.DraftRevision = 1
	competitor.BaseRevisionDigest = competitor.CanonicalDigest()
	if _, _, err := tb.WorldState.ApplyWorldOp(ctx, os_workspace.NewSaveWorkspaceOp(wsKey, 0, competitor, now()), tb.Volume.GetPeerID()); err != nil {
		t.Fatalf("competitor SaveWorkspaceOp: %v", err)
	}
	close(gw.release)

	saveResp := <-doneCh
	saveErr := <-errCh
	if saveErr != nil {
		t.Fatalf("raced SaveDraft unexpected error: %v", saveErr)
	}
	if saveResp.GetSaved() {
		t.Fatal("expected SaveWorkspaceOp atomic compare to reject raced save against base 0")
	}
	if saveResp.GetState().GetSolveState().GetConflict().GetExpectedBaseRevision() != 0 ||
		saveResp.GetState().GetSolveState().GetConflict().GetActualHeadRevision() != 1 {
		t.Fatalf("expected SolveConflict(base=0, head=1), got %+v", saveResp.GetState().GetSolveState())
	}
	headWS, exists, err := os_workspace.ReadWorkspace(ctx, tb.WorldState, wsKey)
	if err != nil || !exists || headWS.GetName() != "competitor-rev-1" {
		t.Fatalf("expected competitor rev 1 preserved, got exists=%v name=%q err=%v", exists, headWS.GetName(), err)
	}
}
