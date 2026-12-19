package os_workspace_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/testbed"
	"github.com/s4wave/spacewave/db/world"
	world_opcheck "github.com/s4wave/spacewave/db/world/opcheck"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	world_types "github.com/s4wave/spacewave/db/world/types"
	"github.com/s4wave/spacewave/net/peer"
	os_kconfig "github.com/s4wave/spacewave/os/kconfig"
	os_workspace "github.com/s4wave/spacewave/os/workspace"
	"github.com/sirupsen/logrus"
)

// TestSaveWorkspaceOpConformance checks apply, rehearse, and replay determinism
// for creating and updating an os/workspace object.
func TestSaveWorkspaceOpConformance(t *testing.T) {
	// Prepare base and updated workspace snapshots for opcheck cases.
	ts := time.Unix(1_800_000_000, 0)
	sender := peer.ID("os-workspace-test-sender")
	lookup := world.NewSchema(os_workspace.WorldTypes).LookupOp
	wsV1 := &os_workspace.SkiffOSWorkspace{
		Name:               "QEMU Authoring",
		Board:              "intel/x64",
		DraftRevision:      1,
		SkiffWorkspaceName: "qemu-authoring",
		SkiffosRevision:    "88fedcca73774216f34d75bb2b67a535f769c384",
		BuildrootRevision:  "d5e940f5f5dbe297d623ea54544ea8956068ea11",
		LinuxRevision:      "7.3.6",
		Layers:             []*os_workspace.SkiffOSLayer{{Name: "intel/x64"}, {Name: "virt/qemu"}},
		OverrideFragments: []*os_workspace.WorkspaceOverrideFragment{
			{Path: "kernel/override", Content: "CONFIG_WIREGUARD=m\n"},
		},
		BuildrootConfigDigest: "br-digest-v1",
		LinuxConfigDigest:     "linux-digest-v1",
	}
	wsV2 := wsV1.CloneVT()
	wsV2.DraftRevision = 2
	wsV2.SetOverrideFragment("buildroot/override", "BR2_PACKAGE_JQ=y\n")

	// Verify create, update, and stale-revision refusal through world_opcheck.
	seedV1 := func(ctx context.Context, ws world.WorldState) error {
		_, _, err := ws.ApplyWorldOp(ctx, os_workspace.NewSaveWorkspaceOp("os/workspace/qemu", 0, wsV1, ts), sender)
		return err
	}
	cases := map[string]world_opcheck.Case{
		"create": {
			Op: os_workspace.NewSaveWorkspaceOp("os/workspace/qemu", 0, wsV1, ts),
		},
		"update": {
			Setup: seedV1,
			Op:    os_workspace.NewSaveWorkspaceOp("os/workspace/qemu", 1, wsV2, ts.Add(time.Second)),
		},
		"conflict": {
			Setup: seedV1,
			Op:    os_workspace.NewSaveWorkspaceOp("os/workspace/qemu", 0, wsV1, ts.Add(time.Second)),
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			tc.Sender, tc.LookupOp = sender, lookup
			world_opcheck.Check(t, tc)
		})
	}
}

// TestSaveWorkspaceOpConflictAndReopen verifies that SaveWorkspaceOp persists
// override fragments and digests across reopen and rejects concurrent edits
// with ErrRevisionConflict.
func TestSaveWorkspaceOpConflictAndReopen(t *testing.T) {
	// Start an in-memory World testbed with os_workspace operations registered.
	ctx := t.Context()
	le := logrus.NewEntry(logrus.New())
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

	// Commit revision 1 and verify reopen returns identical fragments and digest.
	ts := time.Unix(1_800_000_000, 0)
	sender := peer.ID("writer-a")
	wsV1 := &os_workspace.SkiffOSWorkspace{
		Name:          "QEMU",
		Board:         "intel/x64",
		DraftRevision: 1,
		Layers:        []*os_workspace.SkiffOSLayer{{Name: "intel/x64"}, {Name: "virt/qemu"}},
		OverrideFragments: []*os_workspace.WorkspaceOverrideFragment{
			{Path: "kernel/override", Content: "CONFIG_WIREGUARD=m\n"},
		},
		BuildrootConfigDigest: "aaa",
		LinuxConfigDigest:     "bbb",
	}
	if _, _, err := tb.WorldState.ApplyWorldOp(ctx, os_workspace.NewSaveWorkspaceOp("os/workspace/qemu", 0, wsV1, ts), sender); err != nil {
		t.Fatalf("save rev 1: %v", err)
	}
	got, exists, err := os_workspace.ReadWorkspace(ctx, tb.WorldState, "os/workspace/qemu")
	if err != nil || !exists {
		t.Fatalf("read rev 1: exists=%v err=%v", exists, err)
	}
	if got.GetDraftRevision() != 1 || got.GetBaseRevisionDigest() == "" {
		t.Fatalf("unexpected rev 1 metadata: rev=%d digest=%q", got.GetDraftRevision(), got.GetBaseRevisionDigest())
	}
	if got.GetOverrideFragment("kernel/override") != "CONFIG_WIREGUARD=m\n" {
		t.Fatalf("unexpected kernel fragment: %q", got.GetOverrideFragment("kernel/override"))
	}

	// Commit revision 2 from writer A, then verify writer B at stale revision 1 fails with ErrRevisionConflict.
	wsV2 := got.CloneVT()
	wsV2.DraftRevision = 2
	wsV2.SetOverrideFragment("buildroot/override", "BR2_PACKAGE_JQ=y\n")
	if _, _, err := tb.WorldState.ApplyWorldOp(ctx, os_workspace.NewSaveWorkspaceOp("os/workspace/qemu", 1, wsV2, ts.Add(time.Second)), sender); err != nil {
		t.Fatalf("save rev 2: %v", err)
	}
	wsStale := got.CloneVT()
	wsStale.DraftRevision = 2
	wsStale.SetOverrideFragment("buildroot/override", "# BR2_PACKAGE_JQ is not set\n")
	_, _, err = tb.WorldState.ApplyWorldOp(ctx, os_workspace.NewSaveWorkspaceOp("os/workspace/qemu", 1, wsStale, ts.Add(2*time.Second)), peer.ID("writer-b"))
	if !errors.Is(err, os_workspace.ErrRevisionConflict) {
		t.Fatalf("expected ErrRevisionConflict, got %v", err)
	}
}

// TestDetectConflictsReportsFieldAndKconfigConflicts checks three-way conflict
// detection across workspace fields and Kconfig override fragments.
func TestDetectConflictsReportsFieldAndKconfigConflicts(t *testing.T) {
	// Construct diverged local and remote workspaces from a shared base revision.
	base := &os_workspace.SkiffOSWorkspace{
		Name:   "QEMU",
		Board:  "intel/x64",
		Layers: []*os_workspace.SkiffOSLayer{{Name: "intel/x64"}, {Name: "virt/qemu"}},
		OverrideFragments: []*os_workspace.WorkspaceOverrideFragment{
			{Path: "buildroot/override", Content: "BR2_PACKAGE_JQ=n\n"},
			{Path: "kernel/override", Content: "CONFIG_WIREGUARD=n\n"},
		},
	}
	local := base.CloneVT()
	local.Board = "pi/4"
	local.SetOverrideFragment("kernel/override", "CONFIG_WIREGUARD=m\n")
	local.SetOverrideFragment("buildroot/override", "BR2_PACKAGE_JQ=y\n")

	remote := base.CloneVT()
	remote.Board = "intel/desktop"
	remote.SetOverrideFragment("kernel/override", "CONFIG_WIREGUARD=y\n")
	remote.SetOverrideFragment("buildroot/override", "BR2_PACKAGE_JQ=y\n")

	// Verify conflicting board and CONFIG_WIREGUARD are flagged while agreeing BR2_PACKAGE_JQ is clean.
	conflicts := os_workspace.DetectConflicts(base, local, remote)
	if len(conflicts) != 2 {
		t.Fatalf("expected 2 conflicts, got %d: %v", len(conflicts), conflicts)
	}
	if conflicts[0].GetKind() != os_workspace.ConflictKind_CONFLICT_KIND_WORKSPACE_FIELD || conflicts[0].GetTarget() != "board" {
		t.Fatalf("expected first conflict on board, got %v", conflicts[0])
	}
	if conflicts[1].GetKind() != os_workspace.ConflictKind_CONFLICT_KIND_KCONFIG_SYMBOL ||
		conflicts[1].GetDomain() != os_kconfig.KconfigDomain_KCONFIG_DOMAIN_LINUX ||
		conflicts[1].GetTarget() != "CONFIG_WIREGUARD" {
		t.Fatalf("expected second conflict on CONFIG_WIREGUARD, got %v", conflicts[1])
	}
}

// TestSaveWorkspaceOpRejectsWrongObjectTypeAndMalformedKey verifies that
// SaveWorkspaceOp refuses to overwrite a World object of another type and
// rejects malformed object keys.
func TestSaveWorkspaceOpRejectsWrongObjectTypeAndMalformedKey(t *testing.T) {
	// Reject malformed keys containing traversal segments or leading slashes.
	ts := time.Unix(1_800_000_000, 0)
	ws := &os_workspace.SkiffOSWorkspace{Name: "Bad", Board: "intel/x64", DraftRevision: 1}
	for _, badKey := range []string{"", "/os/workspace/a", "os/../escape", "os/workspace/a/", "os/workspace/a\x00"} {
		if err := os_workspace.NewSaveWorkspaceOp(badKey, 0, ws, ts).Validate(); err == nil {
			t.Fatalf("expected Validate to reject malformed key %q", badKey)
		}
	}

	// Start a World testbed and seed an existing object typed as os/release.
	ctx := t.Context()
	le := logrus.NewEntry(logrus.New())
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

	// Create an existing os/release object at the target key.
	const targetKey = "os/release/prod"
	objState, _, err := world.CreateWorldObject(ctx, tb.WorldState, targetKey, func(bcs *block.Cursor) error {
		return nil
	})
	world.ReleaseObjectState(objState)
	if err != nil {
		t.Fatalf("seed non-workspace object: %v", err)
	}

	// An existing untyped object belongs to an unknown writer. Preserve it.
	_, _, err = tb.WorldState.ApplyWorldOp(ctx, os_workspace.NewSaveWorkspaceOp(targetKey, 0, ws, ts), peer.ID("writer"))
	if !errors.Is(err, os_workspace.ErrWrongObjectType) {
		t.Fatalf("expected refusal for an untyped object, got %v", err)
	}

	// Attach a different type and repeat the attempted save.
	if err := world_types.SetObjectType(ctx, tb.WorldState, targetKey, "os/release"); err != nil {
		t.Fatalf("set os/release type: %v", err)
	}

	// Verify SaveWorkspaceOp refuses to overwrite the os/release object.
	_, _, err = tb.WorldState.ApplyWorldOp(ctx, os_workspace.NewSaveWorkspaceOp(targetKey, 0, ws, ts), peer.ID("writer"))
	if !errors.Is(err, os_workspace.ErrWrongObjectType) {
		t.Fatalf("expected ErrWrongObjectType, got %v", err)
	}
}
