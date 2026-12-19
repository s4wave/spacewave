package os_workspace_test

import (
	"errors"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/testbed"
	"github.com/s4wave/spacewave/db/world"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	"github.com/s4wave/spacewave/net/peer"
	os_workspace "github.com/s4wave/spacewave/os/workspace"
	"github.com/sirupsen/logrus"
)

// TestSystemSourcesValidationEnforcesBoardAndPins verifies that SPACEWAVE_OS
// workspaces allow independent base_root and kernel providers while rejecting
// root-only board adapter claims, host filesystem paths, and unpinned inputs.
func TestSystemSourcesValidationEnforcesBoardAndPins(t *testing.T) {
	// Construct a valid SPACEWAVE_OS workspace with SkiffOS board, Debian root, and Arch kernel.
	ws := &os_workspace.SkiffOSWorkspace{
		Name:       "QEMU Debian Root",
		Board:      "intel/x64",
		SourceMode: os_workspace.SystemSourceMode_SYSTEM_SOURCE_MODE_SPACEWAVE_OS,
		Layers: []*os_workspace.SkiffOSLayer{
			{Name: "intel/x64", SourceObjectKey: "os/skiffos", SourceRevision: "88fedcca73774216f34d75bb2b67a535f769c384"},
			{Name: "virt/qemu", SourceObjectKey: "os/skiffos", SourceRevision: "88fedcca73774216f34d75bb2b67a535f769c384"},
		},
		SystemSources: &os_workspace.SystemSourcesConfig{
			BoardAdapterProvider: os_workspace.SystemSourceProviderKind_SYSTEM_SOURCE_PROVIDER_KIND_SKIFFOS,
			TargetArch:           "amd64",
			TargetAbi:            "glibc",
			BootProtocol:         "bios_bzimage",
			RequireS4Fs:          true,
			RequiredDrivers:      []string{"virtio_blk", "ext4"},
			BaseRoot: &os_workspace.ProviderSourceSelection{
				Provider: os_workspace.SystemSourceProviderKind_SYSTEM_SOURCE_PROVIDER_KIND_DEBIAN,
				SnapshotInput: &os_workspace.PinnedSpaceInput{
					ObjectKey: "os/sources/debian/bookworm",
					Pin:       "0123456789abcdef0123456789abcdef01234567",
				},
				KeyringInput: &os_workspace.PinnedSpaceInput{
					ObjectKey: "os/keyrings/debian",
					Pin:       "abcdef0123456789abcdef0123456789abcdef01",
				},
				Suite:             "bookworm",
				Component:         "main",
				RequestedPackages: []string{"busybox-static"},
			},
			Kernel: &os_workspace.ProviderSourceSelection{
				Provider: os_workspace.SystemSourceProviderKind_SYSTEM_SOURCE_PROVIDER_KIND_ARCH,
				SnapshotInput: &os_workspace.PinnedSpaceInput{
					ObjectKey: "os/sources/arch/core",
					Pin:       "1111111111111111111111111111111111111111",
				},
				KeyringInput: &os_workspace.PinnedSpaceInput{
					ObjectKey: "os/keyrings/arch",
					Pin:       "2222222222222222222222222222222222222222",
				},
				Suite:             "core",
				RequestedPackages: []string{"linux"},
				KernelConfigMode:  os_workspace.KernelConfigMode_KERNEL_CONFIG_MODE_PREBUILT_PUBLISHED_CONFIG,
			},
		},
	}
	if err := ws.Validate(); err != nil {
		t.Fatalf("expected valid SPACEWAVE_OS workspace, got %v", err)
	}
	if ws.EffectiveBoardAdapterProvider() != os_workspace.SystemSourceProviderKind_SYSTEM_SOURCE_PROVIDER_KIND_SKIFFOS {
		t.Fatalf("unexpected board adapter: %v", ws.EffectiveBoardAdapterProvider())
	}
	if ws.EffectiveBaseRootProvider() != os_workspace.SystemSourceProviderKind_SYSTEM_SOURCE_PROVIDER_KIND_DEBIAN {
		t.Fatalf("unexpected base_root provider: %v", ws.EffectiveBaseRootProvider())
	}
	if ws.EffectiveKernelProvider() != os_workspace.SystemSourceProviderKind_SYSTEM_SOURCE_PROVIDER_KIND_ARCH {
		t.Fatalf("unexpected kernel provider: %v", ws.EffectiveKernelProvider())
	}

	// Refuse every root-only distribution attempting to own the board adapter.
	for _, rootOnly := range []os_workspace.SystemSourceProviderKind{
		os_workspace.SystemSourceProviderKind_SYSTEM_SOURCE_PROVIDER_KIND_DEBIAN,
		os_workspace.SystemSourceProviderKind_SYSTEM_SOURCE_PROVIDER_KIND_GENTOO,
		os_workspace.SystemSourceProviderKind_SYSTEM_SOURCE_PROVIDER_KIND_ARCH,
	} {
		bad := ws.CloneVT()
		bad.SystemSources.BoardAdapterProvider = rootOnly
		if err := bad.Validate(); !errors.Is(err, os_workspace.ErrBoardAdapterForbidden) {
			t.Fatalf("board adapter %s: expected ErrBoardAdapterForbidden, got %v", rootOnly, err)
		}
	}

	// Refuse host filesystem paths and unpinned inputs on provider sources.
	for _, badKey := range []string{"/etc/apt", "~/skiffos", "./local", "../escape", "file:///tmp/repo", `C:\repo`, "os/a/../b"} {
		bad := ws.CloneVT()
		bad.SystemSources.BaseRoot.SnapshotInput.ObjectKey = badKey
		if err := bad.Validate(); !errors.Is(err, os_workspace.ErrHostPathDenied) {
			t.Fatalf("host path %q: expected ErrHostPathDenied, got %v", badKey, err)
		}
	}
	unpinned := ws.CloneVT()
	unpinned.SystemSources.BaseRoot.SnapshotInput.Pin = ""
	if err := unpinned.Validate(); !errors.Is(err, os_workspace.ErrUnpinnedSource) {
		t.Fatalf("expected ErrUnpinnedSource for empty pin, got %v", err)
	}
}

// TestSystemSourcesDigestDraftsConflictsAndSaveOp verifies deterministic
// CanonicalDigest, preserved draft round-trips, conflict detection, and
// SaveWorkspaceOp persistence.
func TestSystemSourcesDigestDraftsConflictsAndSaveOp(t *testing.T) {
	// Verify UpsertPreservedDraft maintains deterministic order and CanonicalDigest stability.
	base := &os_workspace.SkiffOSWorkspace{
		Name:          "QEMU Sources",
		Board:         "intel/x64",
		DraftRevision: 1,
		SourceMode:    os_workspace.SystemSourceMode_SYSTEM_SOURCE_MODE_SPACEWAVE_OS,
		SystemSources: &os_workspace.SystemSourcesConfig{
			BoardAdapterProvider: os_workspace.SystemSourceProviderKind_SYSTEM_SOURCE_PROVIDER_KIND_SKIFFOS,
			TargetArch:           "amd64",
			TargetAbi:            "glibc",
			BootProtocol:         "bios_bzimage",
			RequireS4Fs:          true,
		},
	}
	debSel := &os_workspace.ProviderSourceSelection{
		Provider: os_workspace.SystemSourceProviderKind_SYSTEM_SOURCE_PROVIDER_KIND_DEBIAN,
		SnapshotInput: &os_workspace.PinnedSpaceInput{
			ObjectKey: "os/sources/debian",
			Pin:       "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		},
		KeyringInput: &os_workspace.PinnedSpaceInput{
			ObjectKey: "os/keyrings/debian",
			Pin:       "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
		},
		RequestedPackages: []string{"busybox-static"},
	}
	archSel := &os_workspace.ProviderSourceSelection{
		Provider: os_workspace.SystemSourceProviderKind_SYSTEM_SOURCE_PROVIDER_KIND_ARCH,
		SnapshotInput: &os_workspace.PinnedSpaceInput{
			ObjectKey: "os/sources/arch",
			Pin:       "cccccccccccccccccccccccccccccccccccccccc",
		},
		KeyringInput: &os_workspace.PinnedSpaceInput{
			ObjectKey: "os/keyrings/arch",
			Pin:       "dddddddddddddddddddddddddddddddddddddddd",
		},
		RequestedPackages: []string{"busybox"},
	}
	base.SystemSources.UpsertPreservedDraft(os_workspace.SourceSlotBaseRootName, archSel, 100)
	base.SystemSources.UpsertPreservedDraft(os_workspace.SourceSlotBaseRootName, debSel, 101)
	if len(base.SystemSources.GetPreservedDrafts()) != 2 {
		t.Fatalf("expected 2 preserved drafts, got %d", len(base.SystemSources.GetPreservedDrafts()))
	}
	if _, ok := base.SystemSources.FindPreservedDraft(os_workspace.SourceSlotBaseRootName, os_workspace.SystemSourceProviderKind_SYSTEM_SOURCE_PROVIDER_KIND_DEBIAN); !ok {
		t.Fatal("expected Debian preserved draft to be found")
	}

	// Verify DetectConflicts catches independent base_root divergence.
	local := base.CloneVT()
	local.SystemSources.BaseRoot = debSel.CloneVT()
	remote := base.CloneVT()
	remote.SystemSources.BaseRoot = archSel.CloneVT()
	conflicts := os_workspace.DetectConflicts(base, local, remote)
	if len(conflicts) != 1 || conflicts[0].GetTarget() != "base_root_provider" {
		t.Fatalf("expected base_root_provider conflict, got %v", conflicts)
	}

	// Persist and reopen via SaveWorkspaceOp inside an in-memory World testbed.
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

	ts := time.Unix(1_800_000_000, 0)
	if _, _, err := tb.WorldState.ApplyWorldOp(ctx, os_workspace.NewSaveWorkspaceOp("os/workspace/qemu-sources", 0, local, ts), peer.ID("writer")); err != nil {
		t.Fatalf("save SPACEWAVE_OS workspace: %v", err)
	}
	reopened, exists, err := os_workspace.ReadWorkspace(ctx, tb.WorldState, "os/workspace/qemu-sources")
	if err != nil || !exists {
		t.Fatalf("reopen workspace: exists=%v err=%v", exists, err)
	}
	if reopened.EffectiveBaseRootProvider() != os_workspace.SystemSourceProviderKind_SYSTEM_SOURCE_PROVIDER_KIND_DEBIAN {
		t.Fatalf("reopened base_root provider mismatch: %v", reopened.EffectiveBaseRootProvider())
	}
	if reopened.GetBaseRevisionDigest() != local.CanonicalDigest() {
		t.Fatalf("canonical digest mismatch across reopen: got %q want %q", reopened.GetBaseRevisionDigest(), local.CanonicalDigest())
	}

	// F11: expected_sha256 must enforce 64 lowercase hex characters (reject uppercase A-F).
	upperInput := &os_workspace.PinnedSpaceInput{
		ObjectKey:      "sources/debian/snapshot",
		Pin:            "pin-1",
		ExpectedSha256: "ABCDEF0123456789abcdef0123456789abcdef0123456789abcdef0123456789",
	}
	if err := upperInput.Validate(true); !errors.Is(err, os_workspace.ErrInvalidObjectKey) {
		t.Fatalf("uppercase expected_sha256: got %v, want ErrInvalidObjectKey", err)
	}
	lowerInput := upperInput.CloneVT()
	lowerInput.ExpectedSha256 = "abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789"
	if err := lowerInput.Validate(true); err != nil {
		t.Fatalf("lowercase expected_sha256 rejected: %v", err)
	}
}
