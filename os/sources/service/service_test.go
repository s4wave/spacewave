package os_sources_service_test

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"debug/elf"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"io/fs"
	"strconv"
	"testing"
	"testing/fstest"
	"time"

	"github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_block "github.com/s4wave/spacewave/db/unixfs/block"
	unixfs_world "github.com/s4wave/spacewave/db/unixfs/world"
	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	forge_testbed "github.com/s4wave/spacewave/forge/testbed"
	"github.com/s4wave/spacewave/net/peer"
	os_sources "github.com/s4wave/spacewave/os/sources"
	os_sources_arch "github.com/s4wave/spacewave/os/sources/arch"
	os_sources_debian "github.com/s4wave/spacewave/os/sources/debian"
	os_sources_service "github.com/s4wave/spacewave/os/sources/service"
	os_workspace "github.com/s4wave/spacewave/os/workspace"
	s4wave_device "github.com/s4wave/spacewave/sdk/device"
)

const testFixtureSpaceID = "fixture-space-000000000000000001"

// TestOSSourcesServiceEndToEndPreviewSwitchStagePromote exercises the full
// StarPC OSSourcesService workflow over a Space mux:
// InspectWorkspaceSources -> PreviewProviderChange -> ApplyProviderSelection
// (independent Debian base_root + Arch kernel with preserved SkiffOS board) ->
// StageAndAssembleHandoff -> WatchHandoff -> InspectHandoff -> PromoteHandoff
// plus AssembleForBuildRun.
func TestOSSourcesServiceEndToEndPreviewSwitchStagePromote(t *testing.T) {
	// Boot an isolated parent Space World with os/workspace ops registered.
	ctx := t.Context()
	parentTB, err := forge_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(parentTB.Release)
	wsOps := world.NewLookupOpController("ws-ops", parentTB.EngineID, world.NewSchema(os_workspace.WorldTypes).LookupOp)
	relWS, err := parentTB.Bus.AddController(ctx, wsOps, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(relWS)

	// Seed approved bwrap Device, SkiffOS board snapshot, Debian root snapshot, and Arch kernel snapshot.
	devKey := "device/qemu-bwrap"
	seedApprovedBwrapDevice(t, ctx, parentTB.Engine, devKey, "forge/worker/qemu-bwrap", true, false)
	amd64Glibc := buildTestELF(elf.EM_X86_64, "/lib64/ld-linux-x86-64.so.2")
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	skiffPin := seedSkiffOSBoardSnapshot(t, ctx, parentTB.Engine, "os/sources/skiffos", amd64Glibc)
	keyPin := seedUnixFSTree(t, ctx, parentTB.Engine, "os/keyrings/ed25519", map[string][]byte{"ed25519.pub": pub})
	debPin := seedDebianBaseRootSnapshot(t, ctx, parentTB.Engine, "os/sources/debian", priv, amd64Glibc)
	archPin := seedArchKernelSnapshot(t, ctx, parentTB.Engine, "os/sources/arch", priv, amd64Glibc, true)

	// Save initial SkiffOS workspace with Kconfig override fragments that must survive provider switching.
	wsKey := "os/workspace/qemu-profile"
	ts := time.Unix(1_800_000_000, 0).UTC()
	initWS := &os_workspace.SkiffOSWorkspace{
		Name:             "QEMU Profile",
		Board:            "intel/x64",
		SourceMode:       os_workspace.SystemSourceMode_SYSTEM_SOURCE_MODE_SPACEWAVE_OS,
		SkiffosSourceKey: "os/sources/skiffos",
		SkiffosRevision:  skiffPin,
		DraftRevision:    1,
		Layers: []*os_workspace.SkiffOSLayer{
			{Name: "intel/x64", SourceObjectKey: "os/sources/skiffos", SourceRevision: skiffPin},
			{Name: "virt/qemu", SourceObjectKey: "os/sources/skiffos", SourceRevision: skiffPin},
		},
		OverrideFragments: []*os_workspace.WorkspaceOverrideFragment{
			{Path: "buildroot/override", Content: "BR2_PACKAGE_JQ=y\n"},
			{Path: "kernel/override", Content: "CONFIG_WIREGUARD=m\n"},
		},
	}
	if _, _, err := parentTB.WorldState.ApplyWorldOp(ctx, os_workspace.NewSaveWorkspaceOp(wsKey, 0, initWS, ts), peer.ID("writer")); err != nil {
		t.Fatalf("seed workspace: %v", err)
	}

	// Register OSSourcesService on a StarPC mux and dial it through a real StarPC client.
	prov := &fakeSubSpaceProvisioner{}
	t.Cleanup(prov.Close)
	auth := &fakeAuthorizer{peerID: peer.ID("writer")}
	svc := os_sources_service.NewService(os_sources_service.Options{
		ParentSpaceID:    testFixtureSpaceID,
		ParentEngineID:   parentTB.EngineID,
		ParentEngine:     parentTB.Engine,
		ParentWorldState: parentTB.WorldState,
		Authorizer:       auth,
		Provisioner:      prov,
		StageMode:        os_sources.StageModeFixtureOnly,
		Now:              func() time.Time { return ts },
	})
	t.Cleanup(svc.Close)
	mux := srpc.NewMux()
	if err := os_sources_service.SRPCRegisterOSSourcesService(mux, svc); err != nil {
		t.Fatal(err)
	}
	client := os_sources_service.NewSRPCOSSourcesServiceClient(srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(mux))))

	// 1. Inspect initial workspace sources: SkiffOS board adapter, source Kconfig enabled.
	insp, err := client.InspectWorkspaceSources(ctx, &os_sources_service.InspectWorkspaceSourcesRequest{WorkspaceKey: wsKey})
	if err != nil {
		t.Fatalf("InspectWorkspaceSources: %v", err)
	}
	if !insp.GetBoardPreserved() || !insp.GetShowLinuxKconfig() || insp.GetOfferSwitchToSourceKernel() {
		t.Fatalf("unexpected initial inspection: %+v", insp)
	}

	// 2. Preview switching base_root to Debian: uncarried BR2_PACKAGE_JQ warning, board preserved, zero writes.
	debSel := &os_workspace.ProviderSourceSelection{
		Provider:          os_workspace.SystemSourceProviderKind_SYSTEM_SOURCE_PROVIDER_KIND_DEBIAN,
		SnapshotInput:     &os_workspace.PinnedSpaceInput{ObjectKey: "os/sources/debian", Pin: debPin},
		KeyringInput:      &os_workspace.PinnedSpaceInput{ObjectKey: "os/keyrings/ed25519", Pin: keyPin},
		Suite:             "bookworm",
		Component:         "main",
		RequestedPackages: []string{"busybox-deb"},
	}
	prevResp, err := client.PreviewProviderChange(ctx, &os_sources_service.PreviewProviderChangeRequest{
		WorkspaceKey:              wsKey,
		ExpectedWorkspaceRevision: 1,
		Slot:                      os_sources_service.SourceSlot_SOURCE_SLOT_BASE_ROOT,
		Candidate:                 debSel,
		IncludeBaselineComparison: true,
	})
	if err != nil {
		t.Fatalf("PreviewProviderChange Debian root: %v", err)
	}
	if !prevResp.GetBoardPreserved() ||
		prevResp.GetBoardAdapterProvider() != os_workspace.SystemSourceProviderKind_SYSTEM_SOURCE_PROVIDER_KIND_SKIFFOS {
		t.Fatalf("expected board adapter preserved as SKIFFOS, got %+v", prevResp)
	}
	if len(prevResp.GetUncarriedSettings()) == 0 || prevResp.GetUncarriedSettings()[0].GetKey() != "BR2_PACKAGE_JQ" {
		t.Fatalf("expected uncarried BR2_PACKAGE_JQ warning, got %v", prevResp.GetUncarriedSettings())
	}
	if !prevResp.GetCandidatePlan().GetTrustVerified() || prevResp.GetCandidatePlan().GetReleaseAuthorized() {
		t.Fatalf("expected trust_verified=true and release_authorized=false, got %+v", prevResp.GetCandidatePlan())
	}
	if prevResp.GetComparison().SizeVT() == 0 || len(prevResp.GetComparison().GetAddedPackages()) == 0 {
		t.Fatalf("expected non-empty baseline comparison, got %+v", prevResp.GetComparison())
	}

	// 3. Apply Debian base_root, then independently apply prebuilt Arch kernel and check preserved board & drafts.
	applyRoot, err := client.ApplyProviderSelection(ctx, &os_sources_service.ApplyProviderSelectionRequest{
		WorkspaceKey:              wsKey,
		ExpectedWorkspaceRevision: 1,
		Slot:                      os_sources_service.SourceSlot_SOURCE_SLOT_BASE_ROOT,
		Selection:                 debSel,
	})
	if err != nil {
		t.Fatalf("ApplyProviderSelection Debian root: %v", err)
	}
	if applyRoot.GetWorkspaceRevision() != 2 || len(applyRoot.GetPreservedDrafts()) != 1 {
		t.Fatalf("unexpected apply root response: %+v", applyRoot)
	}
	archKernelSel := &os_workspace.ProviderSourceSelection{
		Provider:          os_workspace.SystemSourceProviderKind_SYSTEM_SOURCE_PROVIDER_KIND_ARCH,
		SnapshotInput:     &os_workspace.PinnedSpaceInput{ObjectKey: "os/sources/arch", Pin: archPin},
		KeyringInput:      &os_workspace.PinnedSpaceInput{ObjectKey: "os/keyrings/ed25519", Pin: keyPin},
		Suite:             "core",
		RequestedPackages: []string{"linux-s4fs"},
		KernelConfigMode:  os_workspace.KernelConfigMode_KERNEL_CONFIG_MODE_PREBUILT_PUBLISHED_CONFIG,
	}
	applyKern, err := client.ApplyProviderSelection(ctx, &os_sources_service.ApplyProviderSelectionRequest{
		WorkspaceKey:              wsKey,
		ExpectedWorkspaceRevision: 2,
		Slot:                      os_sources_service.SourceSlot_SOURCE_SLOT_KERNEL,
		Selection:                 archKernelSel,
	})
	if err != nil {
		t.Fatalf("ApplyProviderSelection Arch kernel: %v", err)
	}
	if applyKern.GetWorkspaceRevision() != 3 || applyKern.GetShowLinuxKconfig() || !applyKern.GetOfferSwitchToSourceKernel() {
		t.Fatalf("expected prebuilt Arch kernel to hide Kconfig and offer switch, got %+v", applyKern)
	}
	savedWS, exists, err := os_workspace.ReadWorkspace(ctx, parentTB.WorldState, wsKey)
	if err != nil || !exists {
		t.Fatalf("read back workspace: exists=%v err=%v", exists, err)
	}
	if savedWS.GetBoard() != "intel/x64" || savedWS.GetOverrideFragment("buildroot/override") != "BR2_PACKAGE_JQ=y\n" {
		t.Fatalf("board or Kconfig override fragment was not preserved: board=%q frag=%q", savedWS.GetBoard(), savedWS.GetOverrideFragment("buildroot/override"))
	}

	// 4. StageAndAssembleHandoff in disposable child Space, WatchHandoff, InspectHandoff, and PromoteHandoff.
	stageResp, err := client.StageAndAssembleHandoff(ctx, &os_sources_service.StageAndAssembleHandoffRequest{
		WorkspaceKey:              wsKey,
		ExpectedWorkspaceRevision: 3,
		DeviceKey:                 devKey,
		PromoteTargets:            []string{"os/artifacts/qemu-debian-root"},
	})
	if err != nil {
		t.Fatalf("StageAndAssembleHandoff: %v", err)
	}
	snap := stageResp.GetSnapshot()
	if snap.GetPhase() != os_sources_service.HandoffPhase_HANDOFF_PHASE_ASSEMBLED || !snap.GetVerified() || snap.GetManifestDigest() == "" {
		t.Fatalf("expected verified assembled handoff, got %+v", snap)
	}

	// Verify WatchHandoff receives terminal snapshot without polling and InspectHandoff returns file owners.
	watchStrm, err := client.WatchHandoff(ctx, &os_sources_service.WatchHandoffRequest{
		HandoffId:    snap.GetHandoffId(),
		ChildSpaceId: snap.GetChildSpaceId(),
	})
	if err != nil {
		t.Fatalf("WatchHandoff: %v", err)
	}
	watched, err := watchStrm.Recv()
	if err != nil || watched.GetManifestDigest() != snap.GetManifestDigest() {
		t.Fatalf("WatchHandoff recv: snap=%+v err=%v", watched, err)
	}
	inspHandoff, err := client.InspectHandoff(ctx, &os_sources_service.InspectHandoffRequest{
		HandoffId:         snap.GetHandoffId(),
		ChildSpaceId:      snap.GetChildSpaceId(),
		IncludeFileOwners: true,
	})
	if err != nil || len(inspHandoff.GetFileOwners()) == 0 {
		t.Fatalf("InspectHandoff: owners=%d err=%v", len(inspHandoff.GetFileOwners()), err)
	}

	// Verify unauthorized promote target fails closed, then authorized PromoteHandoff copies tree + symlink into parent Space.
	if _, err := client.PromoteHandoff(ctx, &os_sources_service.PromoteHandoffRequest{
		HandoffId: snap.GetHandoffId(),
		RoleTargets: []*os_sources_service.RolePromoteTarget{
			{Role: os_sources_service.OutputRole_OUTPUT_ROLE_BASE_ROOT, TargetObjectKey: "os/artifacts/ungranted"},
		},
	}); err == nil {
		t.Fatal("expected PromoteHandoff to reject ungranted target key")
	}
	promResp, err := client.PromoteHandoff(ctx, &os_sources_service.PromoteHandoffRequest{
		HandoffId: snap.GetHandoffId(),
		RoleTargets: []*os_sources_service.RolePromoteTarget{
			{Role: os_sources_service.OutputRole_OUTPUT_ROLE_BASE_ROOT, TargetObjectKey: "os/artifacts/qemu-debian-root"},
		},
		UpdateWorkspaceRevision: 3,
	})
	if err != nil {
		t.Fatalf("PromoteHandoff: %v", err)
	}
	if promResp.GetWorkspaceRevision() != 4 || len(promResp.GetPromotedRoles()) != 1 {
		t.Fatalf("unexpected PromoteHandoff response: %+v", promResp)
	}
	assertPromotedTreeHasFileAndSymlink(t, ctx, parentTB.WorldState, "os/artifacts/qemu-debian-root", "usr/bin/deb-tool", "bin/sh")

	// 5. Verify AssembleForBuildRun exported Go seam works directly for os/build/service callers.
	childTB, err := forge_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(childTB.Release)
	seamManifest, err := os_sources_service.AssembleForBuildRun(ctx, os_sources_service.AssembleForBuildRunRequest{
		ParentSpaceID: testFixtureSpaceID,
		ParentWS:      parentTB.WorldState,
		Workspace:     savedWS,
		ChildEngine:   childTB.Engine,
		ChildWS:       childTB.WorldState,
		Sender:        peer.ID("writer"),
		StageMode:     os_sources.StageModeFixtureOnly,
		Now:           ts,
	})
	if err != nil {
		t.Fatalf("AssembleForBuildRun: %v", err)
	}
	if seamManifest.ManifestDigest != snap.GetManifestDigest() {
		t.Fatalf("AssembleForBuildRun digest %q != RPC digest %q", seamManifest.ManifestDigest, snap.GetManifestDigest())
	}

	// 6. Restore preserved SkiffOS kernel draft verbatim and confirm Linux Kconfig returns.
	restored, err := client.ApplyProviderSelection(ctx, &os_sources_service.ApplyProviderSelectionRequest{
		WorkspaceKey:              wsKey,
		ExpectedWorkspaceRevision: 4,
		Slot:                      os_sources_service.SourceSlot_SOURCE_SLOT_KERNEL,
		Selection:                 &os_workspace.ProviderSourceSelection{Provider: os_workspace.SystemSourceProviderKind_SYSTEM_SOURCE_PROVIDER_KIND_SKIFFOS},
		RestorePreservedDraft:     true,
	})
	if err != nil {
		t.Fatalf("restore preserved SkiffOS kernel draft: %v", err)
	}
	if !restored.GetShowLinuxKconfig() || restored.GetOfferSwitchToSourceKernel() {
		t.Fatalf("expected restored SkiffOS kernel to re-enable Linux Kconfig, got %+v", restored)
	}
}

// TestOSSourcesServiceSecurityAndFailClosedGates checks caller/writer auth,
// host path refusal, unpinned/tampered inputs, root-only board refusal,
// revoked/unapproved devices, missing toolroot in production mode, and missing s4fs.
func TestOSSourcesServiceSecurityAndFailClosedGates(t *testing.T) {
	// Set up parent Space with workspace, approved and revoked Devices, and tampered/missing-s4fs fixtures.
	ctx := t.Context()
	parentTB, err := forge_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(parentTB.Release)
	wsOps := world.NewLookupOpController("ws-ops-sec", parentTB.EngineID, world.NewSchema(os_workspace.WorldTypes).LookupOp)
	relWS, err := parentTB.Bus.AddController(ctx, wsOps, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(relWS)
	amd64Glibc := buildTestELF(elf.EM_X86_64, "/lib64/ld-linux-x86-64.so.2")
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	skiffPin := seedSkiffOSBoardSnapshot(t, ctx, parentTB.Engine, "os/sources/skiffos", amd64Glibc)
	keyPin := seedUnixFSTree(t, ctx, parentTB.Engine, "os/keyrings/ed25519", map[string][]byte{"ed25519.pub": pub})
	noS4FSPin := seedArchKernelSnapshot(t, ctx, parentTB.Engine, "os/sources/arch-nos4fs", priv, amd64Glibc, false)
	seedApprovedBwrapDevice(t, ctx, parentTB.Engine, "device/good", "forge/worker/good", true, false)
	seedApprovedBwrapDevice(t, ctx, parentTB.Engine, "device/revoked", "forge/worker/rev", true, true)
	seedApprovedBwrapDevice(t, ctx, parentTB.Engine, "device/nobwrap", "forge/worker/nob", false, false)

	// Save a baseline workspace and construct the service in production StageModeSandbox (no ToolRoot).
	wsKey := "os/workspace/sec"
	ts := time.Unix(1_800_000_000, 0).UTC()
	ws := &os_workspace.SkiffOSWorkspace{
		Name:             "Sec",
		Board:            "intel/x64",
		SourceMode:       os_workspace.SystemSourceMode_SYSTEM_SOURCE_MODE_SPACEWAVE_OS,
		SkiffosSourceKey: "os/sources/skiffos",
		SkiffosRevision:  skiffPin,
		DraftRevision:    1,
		SystemSources: &os_workspace.SystemSourcesConfig{
			BoardAdapterProvider: os_workspace.SystemSourceProviderKind_SYSTEM_SOURCE_PROVIDER_KIND_SKIFFOS,
			RequireS4Fs:          true,
			Kernel: &os_workspace.ProviderSourceSelection{
				Provider:          os_workspace.SystemSourceProviderKind_SYSTEM_SOURCE_PROVIDER_KIND_ARCH,
				SnapshotInput:     &os_workspace.PinnedSpaceInput{ObjectKey: "os/sources/arch-nos4fs", Pin: noS4FSPin},
				KeyringInput:      &os_workspace.PinnedSpaceInput{ObjectKey: "os/keyrings/ed25519", Pin: keyPin},
				Suite:             "core",
				RequestedPackages: []string{"linux-s4fs"},
			},
		},
	}
	if _, _, err := parentTB.WorldState.ApplyWorldOp(ctx, os_workspace.NewSaveWorkspaceOp(wsKey, 0, ws, ts), peer.ID("writer")); err != nil {
		t.Fatal(err)
	}
	auth := &fakeAuthorizer{peerID: peer.ID("writer")}
	prov := &fakeSubSpaceProvisioner{}
	t.Cleanup(prov.Close)
	svc := os_sources_service.NewService(os_sources_service.Options{
		ParentSpaceID:    testFixtureSpaceID,
		ParentEngineID:   parentTB.EngineID,
		ParentEngine:     parentTB.Engine,
		ParentWorldState: parentTB.WorldState,
		Authorizer:       auth,
		Provisioner:      prov,
		StageMode:        os_sources.StageModeSandbox,
		Now:              func() time.Time { return ts },
	})
	t.Cleanup(svc.Close)

	// Cross-space caller denied on read; read-only caller denied on write.
	auth.denyCaller = true
	if _, err := svc.InspectWorkspaceSources(ctx, &os_sources_service.InspectWorkspaceSourcesRequest{WorkspaceKey: wsKey}); !errors.Is(err, os_sources_service.ErrAccessDenied) {
		t.Fatalf("expected ErrAccessDenied for cross-space caller, got %v", err)
	}
	auth.denyCaller = false
	auth.denyWriter = true
	if _, err := svc.StageAndAssembleHandoff(ctx, &os_sources_service.StageAndAssembleHandoffRequest{WorkspaceKey: wsKey, DeviceKey: "device/good"}); !errors.Is(err, os_sources_service.ErrWriteDenied) {
		t.Fatalf("expected ErrWriteDenied on read-only Space, got %v", err)
	}
	auth.denyWriter = false

	// Host filesystem paths, root-only board adapter, revoked device, and non-bwrap device fail closed.
	if _, err := svc.InspectWorkspaceSources(ctx, &os_sources_service.InspectWorkspaceSourcesRequest{WorkspaceKey: "/etc/passwd"}); !errors.Is(err, os_sources_service.ErrHostPathDenied) {
		t.Fatalf("expected ErrHostPathDenied, got %v", err)
	}
	if _, err := svc.ApplyProviderSelection(ctx, &os_sources_service.ApplyProviderSelectionRequest{
		WorkspaceKey:              wsKey,
		ExpectedWorkspaceRevision: 1,
		Slot:                      os_sources_service.SourceSlot_SOURCE_SLOT_BASE_ROOT,
		BoardAdapterProvider:      os_workspace.SystemSourceProviderKind_SYSTEM_SOURCE_PROVIDER_KIND_DEBIAN,
		Selection:                 &os_workspace.ProviderSourceSelection{Provider: os_workspace.SystemSourceProviderKind_SYSTEM_SOURCE_PROVIDER_KIND_SKIFFOS},
	}); !errors.Is(err, os_workspace.ErrBoardAdapterForbidden) {
		t.Fatalf("expected ErrBoardAdapterForbidden, got %v", err)
	}
	for _, badDev := range []string{"device/revoked", "device/nobwrap", "device/missing"} {
		if _, err := svc.StageAndAssembleHandoff(ctx, &os_sources_service.StageAndAssembleHandoffRequest{
			WorkspaceKey: wsKey,
			DeviceKey:    badDev,
		}); !errors.Is(err, os_sources_service.ErrDeviceNotApproved) {
			t.Fatalf("device %q: expected ErrDeviceNotApproved, got %v", badDev, err)
		}
	}

	// Production StageModeSandbox without a ToolRoot must fail closed with ErrToolRootRequired.
	if _, err := svc.StageAndAssembleHandoff(ctx, &os_sources_service.StageAndAssembleHandoffRequest{
		WorkspaceKey: wsKey,
		DeviceKey:    "device/good",
	}); !errors.Is(err, os_sources_service.ErrToolRootRequired) {
		t.Fatalf("expected ErrToolRootRequired without ToolRoot in production mode, got %v", err)
	}

	// Missing s4fs in Arch kernel must fail closed with ErrMissingS4FS in fixture mode too.
	fixtureSvc := os_sources_service.NewService(os_sources_service.Options{
		ParentSpaceID:    testFixtureSpaceID,
		ParentEngineID:   parentTB.EngineID,
		ParentEngine:     parentTB.Engine,
		ParentWorldState: parentTB.WorldState,
		Authorizer:       auth,
		Provisioner:      prov,
		StageMode:        os_sources.StageModeFixtureOnly,
		Now:              func() time.Time { return ts },
	})
	t.Cleanup(fixtureSvc.Close)
	if _, err := fixtureSvc.StageAndAssembleHandoff(ctx, &os_sources_service.StageAndAssembleHandoffRequest{
		WorkspaceKey: wsKey,
		DeviceKey:    "device/good",
	}); !errors.Is(err, os_sources.ErrMissingS4FS) {
		t.Fatalf("expected ErrMissingS4FS when kernel lacks s4fs, got %v", err)
	}

	// Untrusted signature (wrong keyring key) must fail closed on PreviewProviderChange.
	wrongPub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	wrongKeyPin := seedUnixFSTree(t, ctx, parentTB.Engine, "os/keyrings/wrong", map[string][]byte{"ed25519.pub": wrongPub})
	if _, err := fixtureSvc.PreviewProviderChange(ctx, &os_sources_service.PreviewProviderChangeRequest{
		WorkspaceKey: wsKey,
		Slot:         os_sources_service.SourceSlot_SOURCE_SLOT_KERNEL,
		Candidate: &os_workspace.ProviderSourceSelection{
			Provider:          os_workspace.SystemSourceProviderKind_SYSTEM_SOURCE_PROVIDER_KIND_ARCH,
			SnapshotInput:     &os_workspace.PinnedSpaceInput{ObjectKey: "os/sources/arch-nos4fs", Pin: noS4FSPin},
			KeyringInput:      &os_workspace.PinnedSpaceInput{ObjectKey: "os/keyrings/wrong", Pin: wrongKeyPin},
			Suite:             "core",
			RequestedPackages: []string{"linux-s4fs"},
		},
	}); !errors.Is(err, os_sources.ErrUntrustedSignature) {
		t.Fatalf("expected ErrUntrustedSignature for wrong keyring, got %v", err)
	}
}

// seedApprovedBwrapDevice writes a test sdk/device.Device object bound to the
// default fixture writer peer ID into engine.
func seedApprovedBwrapDevice(
	t *testing.T,
	ctx context.Context,
	engine world.Engine,
	deviceKey string,
	workerKey string,
	hasBwrap bool,
	revoked bool,
) {
	t.Helper()
	seedApprovedBwrapDeviceWithPeer(t, ctx, engine, deviceKey, workerKey, peer.ID("writer").String(), hasBwrap, revoked)
}

// seedApprovedBwrapDeviceWithPeer writes a test sdk/device.Device object bound
// to peerID into engine.
func seedApprovedBwrapDeviceWithPeer(
	t *testing.T,
	ctx context.Context,
	engine world.Engine,
	deviceKey string,
	workerKey string,
	peerID string,
	hasBwrap bool,
	revoked bool,
) {
	// Construct Device capability list with optional bwrap backend and revocation.
	t.Helper()
	backends := []string{"docker"}
	if hasBwrap {
		backends = []string{forge_sandbox.BackendBwrap}
	}
	dev := &s4wave_device.Device{
		PeerId:     peerID,
		Label:      "test-qemu-bwrap",
		SetupState: s4wave_device.DeviceSetupState_DEVICE_SETUP_STATE_DEVICE_SESSION_READY,
		Capabilities: []*s4wave_device.DeviceCapability{
			{
				Id:    "forge-worker-bwrap",
				Kind:  s4wave_device.DeviceCapabilityKindForgeWorker,
				Label: "Forge Worker",
				State: s4wave_device.DeviceCapabilityState_DEVICE_CAPABILITY_STATE_AVAILABLE,
				Policy: &s4wave_device.DeviceCapabilityPolicy{
					LocalState: s4wave_device.DeviceCapabilityLocalState_DEVICE_CAPABILITY_LOCAL_STATE_ENABLED,
					GrantState: s4wave_device.DeviceCapabilityGrantState_DEVICE_CAPABILITY_GRANT_STATE_ALLOWED,
				},
				WorkerDeclaration: &s4wave_device.ForgeWorkerDeclaration{
					WorkerObjectKey: workerKey,
					Backends:        backends,
					MilliCpu:        2000,
					MemoryBytes:     2 << 30,
				},
			},
		},
	}
	if revoked {
		dev.RevokedAt = timestamppb.New(time.Unix(1_700_000_000, 0))
	}
	err := world.ExecTransaction(ctx, engine, true, func(ctx context.Context, ws world.WorldState) error {
		_, _, werr := world.AccessWorldObject(ctx, ws, deviceKey, true, func(bcs *block.Cursor) error {
			bcs.SetBlock(dev, true)
			return nil
		})
		return werr
	})
	if err != nil {
		t.Fatalf("seed device %q: %v", deviceKey, err)
	}
}

// seedUnixFSTree writes files into a Space World UnixFS tree and returns its root hex pin.
func seedUnixFSTree(
	t *testing.T,
	ctx context.Context,
	engine world.Engine,
	objKey string,
	files map[string][]byte,
) string {
	// Populate an in-memory MapFS and import it into engine as a typed UnixFS node.
	t.Helper()
	mfs := make(fstest.MapFS, len(files))
	ts := time.Unix(1_700_000_000, 0).UTC()
	for name, data := range files {
		mfs[name] = &fstest.MapFile{Data: data, Mode: 0o644, ModTime: ts}
	}
	var rootRef *block.BlockRef
	err := world.ExecTransaction(ctx, engine, true, func(ctx context.Context, ws world.WorldState) error {
		obj, ref, cerr := world.CreateWorldObject(ctx, ws, objKey, func(bcs *block.Cursor) error {
			return unixfs_block.CreateFromFS(ctx, bcs, mfs, timestamppb.New(ts))
		})
		world.ReleaseObjectState(obj)
		if cerr != nil {
			return cerr
		}
		rootRef = ref.GetRootRef().CloneVT()
		return world_types.SetObjectType(ctx, ws, objKey, unixfs_block.FSNodeTypeID)
	})
	if err != nil {
		t.Fatalf("seed unixfs %q: %v", objKey, err)
	}
	return hex.EncodeToString(rootRef.GetHash().MarshalDigest())
}

// seedSkiffOSBoardSnapshot seeds a pinned SkiffOS board snapshot with show-info and role tars.
func seedSkiffOSBoardSnapshot(
	t *testing.T,
	ctx context.Context,
	engine world.Engine,
	objKey string,
	elfBin []byte,
) string {
	t.Helper()
	showInfo := []byte(`{"busybox":{"type":"target","version":"1.38.0","licenses":"GPL-2.0","dependencies":[]}}`)
	return seedUnixFSTree(t, ctx, engine, objKey, map[string][]byte{
		"show-info.json":       showInfo,
		"defconfig":            []byte("BR2_x86_64=y\nBR2_TOOLCHAIN_USES_GLIBC=y\n"),
		"linux.config":         []byte("CONFIG_S4FS=y\nCONFIG_VIRTIO_BLK=y\nCONFIG_EXT4_FS=y\n"),
		"kernel.release":       []byte("7.3.9-skiff\n"),
		"base_root.tar":        packTestTar(t, map[string][]byte{"bin/busybox": elfBin}, nil),
		"kernel.tar":           packTestTar(t, map[string][]byte{"boot/bzImage": []byte("SKIFF-BZIMAGE")}, nil),
		"modules.tar":          packTestTar(t, map[string][]byte{"lib/modules/7.3.9-skiff/kernel/fs/s4fs.ko": []byte("s4fs")}, nil),
		"bootloader.tar":       packTestTar(t, map[string][]byte{"boot/extlinux.conf": []byte("DEFAULT sw\n")}, nil),
		"initramfs_inputs.tar": packTestTar(t, map[string][]byte{"initramfs.cpio": []byte("initrd")}, nil),
	})
}

// seedDebianBaseRootSnapshot seeds a signed Debian APT snapshot with ELF + symlink in Space World.
func seedDebianBaseRootSnapshot(
	t *testing.T,
	ctx context.Context,
	engine world.Engine,
	objKey string,
	priv ed25519.PrivateKey,
	elfBin []byte,
) string {
	// Build a valid .deb archive carrying an ELF64 executable and a relative symlink.
	t.Helper()
	deb, err := os_sources_debian.BuildDebArchive(
		"Package: busybox-deb\nVersion: 1.36.1-1\nArchitecture: amd64\nDescription: test deb\n",
		nil,
		map[string][]byte{"usr/bin/deb-tool": elfBin},
		map[string]string{"bin/sh": "../usr/bin/deb-tool"},
	)
	if err != nil {
		t.Fatal(err)
	}
	pkgs := []byte("Package: busybox-deb\nVersion: 1.36.1-1\nArchitecture: amd64\nFilename: pool/main/busybox-deb.deb\nSize: " +
		strconv.Itoa(len(deb)) + "\nSHA256: " + shaHexTest(deb) + "\nLicense: GPL-2.0\n")
	rel := []byte("Suite: bookworm\nArchitectures: amd64\nComponents: main\nSHA256:\n " +
		shaHexTest(pkgs) + " " + strconv.Itoa(len(pkgs)) + " main/binary-amd64/Packages\n")
	return seedUnixFSTree(t, ctx, engine, objKey, map[string][]byte{
		"InRelease":                  os_sources.SignEd25519Envelope(rel, priv),
		"main/binary-amd64/Packages": pkgs,
		"pool/main/busybox-deb.deb":  deb,
	})
}

// seedArchKernelSnapshot seeds a signed Arch pacman sync DB and kernel package in Space World.
func seedArchKernelSnapshot(
	t *testing.T,
	ctx context.Context,
	engine world.Engine,
	objKey string,
	priv ed25519.PrivateKey,
	elfBin []byte,
	includeS4FS bool,
) string {
	// Build an Arch kernel package optionally including s4fs support.
	t.Helper()
	cfg := "CONFIG_VIRTIO_BLK=y\nCONFIG_EXT4_FS=y\n"
	files := map[string][]byte{
		"usr/lib/modules/6.12.9-arch1-1/vmlinuz": []byte("ARCH-VMLINUZ"),
	}
	if includeS4FS {
		cfg = "CONFIG_S4FS=y\n" + cfg
		files["usr/lib/modules/6.12.9-arch1-1/kernel/fs/s4fs.ko.zst"] = []byte("s4fs")
	}
	files["boot/config-6.12.9-arch1-1"] = []byte(cfg)
	files["usr/bin/arch-helper"] = elfBin
	pkg, err := os_sources_arch.BuildPkgArchive(
		"pkgname = linux-s4fs\npkgver = 6.12.9.arch1-1\narch = x86_64\n",
		nil,
		files,
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	db, err := os_sources_arch.BuildSyncDBTar(map[string][]byte{
		"linux-s4fs-6.12.9.arch1-1/desc": []byte("%NAME%\nlinux-s4fs\n\n%VERSION%\n6.12.9.arch1-1\n\n%FILENAME%\nlinux-s4fs.pkg.tar.zst\n\n%ARCH%\nx86_64\n\n%SHA256SUM%\n" +
			shaHexTest(pkg) + "\n\n%LICENSE%\nGPL-2.0\n"),
	})
	if err != nil {
		t.Fatal(err)
	}
	return seedUnixFSTree(t, ctx, engine, objKey, map[string][]byte{
		"core.db.tar.zst":        db,
		"core.db.tar.zst.sig":    ed25519.Sign(priv, db),
		"linux-s4fs.pkg.tar.zst": pkg,
	})
}

// assertPromotedTreeHasFileAndSymlink verifies both a regular file and a symlink
// survived cross-Space UnixFS promotion into parentWS.
func assertPromotedTreeHasFileAndSymlink(
	t *testing.T,
	ctx context.Context,
	parentWS world.WorldState,
	objKey string,
	filePath string,
	symlinkPath string,
) {
	// Open the promoted parent UnixFS tree and verify regular file + symlink entries.
	t.Helper()
	h, err := unixfs_world.BuildFSFromUnixfsRef(ctx, nil, parentWS, "", &unixfs_world.UnixfsRef{ObjectKey: objKey}, false, false, time.Time{})
	if err != nil {
		t.Fatalf("open promoted tree %q: %v", objKey, err)
	}
	defer h.Release()
	fh, traversed, err := h.LookupPath(ctx, filePath)
	if err != nil || len(traversed) == 0 {
		t.Fatalf("lookup promoted file %q: traversed=%v err=%v", filePath, traversed, err)
	}
	sz, serr := fh.GetSize(ctx)
	fh.Release()
	if serr != nil || sz == 0 {
		t.Fatalf("expected non-empty promoted file %q: size=%d err=%v", filePath, sz, serr)
	}
	sh, traversed, err := h.LookupPath(ctx, symlinkPath)
	if err != nil || len(traversed) == 0 {
		t.Fatalf("lookup promoted symlink %q: traversed=%v err=%v", symlinkPath, traversed, err)
	}
	nt, err := sh.GetNodeType(ctx)
	targetParts, isAbs, rerr := sh.Readlink(ctx, "")
	sh.Release()
	if err != nil || unixfs.NodeTypeToMode(nt, 0)&fs.ModeSymlink == 0 {
		t.Fatalf("expected %q to remain a symlink after promotion, mode=%v err=%v", symlinkPath, unixfs.NodeTypeToMode(nt, 0), err)
	}
	if rerr != nil || isAbs || len(targetParts) == 0 {
		t.Fatalf("unexpected promoted symlink target for %q: parts=%v abs=%v err=%v", symlinkPath, targetParts, isAbs, rerr)
	}
}

// buildTestELF builds a minimal valid ELF64 executable with PT_INTERP.
func buildTestELF(machine elf.Machine, interp string) []byte {
	const ehdr = 64
	const phdr = 56
	ib := append([]byte(interp), 0)
	buf := make([]byte, ehdr+phdr+len(ib))
	copy(buf[0:4], []byte{0x7f, 'E', 'L', 'F'})
	buf[4], buf[5], buf[6] = byte(elf.ELFCLASS64), byte(elf.ELFDATA2LSB), byte(elf.EV_CURRENT)
	binary.LittleEndian.PutUint16(buf[16:18], uint16(elf.ET_EXEC))
	binary.LittleEndian.PutUint16(buf[18:20], uint16(machine))
	binary.LittleEndian.PutUint32(buf[20:24], uint32(elf.EV_CURRENT))
	binary.LittleEndian.PutUint64(buf[32:40], ehdr)
	binary.LittleEndian.PutUint16(buf[52:54], ehdr)
	binary.LittleEndian.PutUint16(buf[54:56], phdr)
	binary.LittleEndian.PutUint16(buf[56:58], 1)
	ph := buf[ehdr : ehdr+phdr]
	binary.LittleEndian.PutUint32(ph[0:4], uint32(elf.PT_INTERP))
	binary.LittleEndian.PutUint32(ph[4:8], uint32(elf.PF_R))
	binary.LittleEndian.PutUint64(ph[8:16], ehdr+phdr)
	binary.LittleEndian.PutUint64(ph[32:40], uint64(len(ib)))
	binary.LittleEndian.PutUint64(ph[40:48], uint64(len(ib)))
	copy(buf[ehdr+phdr:], ib)
	return buf
}

// packTestTar packs deterministic regular files and optional symlinks into a tar.
func packTestTar(t *testing.T, files map[string][]byte, symlinks map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	ts := time.Unix(1_700_000_000, 0).UTC()
	for name, data := range files {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o755, Size: int64(len(data)), ModTime: ts}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	for name, target := range symlinks {
		if err := tw.WriteHeader(&tar.Header{Name: name, Typeflag: tar.TypeSymlink, Linkname: target, Mode: 0o777, ModTime: ts}); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// shaHexTest returns the lowercase SHA-256 hex digest of b.
func shaHexTest(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}
