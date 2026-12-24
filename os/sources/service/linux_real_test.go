//go:build linux

package os_sources_service_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"debug/elf"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aperturerobotics/starpc/srpc"
	device_policy "github.com/s4wave/spacewave/core/device/policy"
	unixfs_world "github.com/s4wave/spacewave/db/unixfs/world"
	"github.com/s4wave/spacewave/db/world"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	sandbox_bwrap "github.com/s4wave/spacewave/forge/sandbox/bwrap"
	forge_testbed "github.com/s4wave/spacewave/forge/testbed"
	"github.com/s4wave/spacewave/net/peer"
	os_sources "github.com/s4wave/spacewave/os/sources"
	os_sources_service "github.com/s4wave/spacewave/os/sources/service"
	"github.com/s4wave/spacewave/os/sources/sourcestest"
	os_workspace "github.com/s4wave/spacewave/os/workspace"
	"github.com/sirupsen/logrus"
)

// TestRealLinuxForgeBwrapProviderHandoff exercises the full Space-scoped
// OSSourcesService StarPC workflow through a REAL Linux Forge Cluster, Worker,
// DevicePolicyGate, TrustedToolRootGuard, and Bubblewrap sandbox
// (ISOLATION_FLOOR_PROCESS_BWRAP, NETWORK_MODE_NONE, dedicated non-root
// toolroot) staging independent Debian base_root and Arch kernel/modules
// beside a pinned SkiffOS board adapter, then promoting verified UnixFS outputs
// into the parent Space.
func TestRealLinuxForgeBwrapProviderHandoff(t *testing.T) {
	// Skip cleanly if bwrap is unavailable on this Linux host.
	if _, err := exec.LookPath("bwrap"); err != nil {
		t.Skip("bwrap binary not installed on host")
	}
	ctx := t.Context()
	spaceID := strings.TrimSpace(os.Getenv("SPACEWAVE_OS_SOURCES_SPACE_ID"))
	if spaceID == "" {
		spaceID = testFixtureSpaceID
	}

	// Build a dedicated trusted toolroot under t.TempDir() and verify guard rejects symlink to /.
	baseDir, toolRootPath := buildDisposableLinuxToolRoot(t)
	guard := os_sources.NewTrustedToolRootGuard(baseDir)
	if _, err := guard.ValidateToolRoot(toolRootPath); err != nil {
		t.Fatalf("ValidateToolRoot on dedicated toolroot: %v", err)
	}
	escapeLink := filepath.Join(baseDir, "escape-root")
	if err := os.Symlink("/", escapeLink); err != nil {
		t.Fatal(err)
	}
	if _, err := guard.ValidateToolRoot(escapeLink); !errors.Is(err, os_sources.ErrHostRootForbidden) {
		t.Fatalf("expected symlink to / rejected, got %v", err)
	}

	// Boot parent Space World and DevicePolicyGate permitting only spaceID on bwrap.
	parentTB, err := forge_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(parentTB.Release)
	wsOps := world.NewLookupOpController("ws-ops-linux", parentTB.EngineID, world.NewSchema(os_workspace.WorldTypes).LookupOp)
	relWS, err := parentTB.Bus.AddController(ctx, wsOps, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(relWS)
	policySnap := func() *device_policy.DevicePolicy {
		return &device_policy.DevicePolicy{
			ServedSpace: []*device_policy.ServedSpace{
				{SpaceId: spaceID, SessionIndex: 1},
			},
		}
	}
	consent := forge_sandbox.NewDevicePolicyGate(policySnap, []string{forge_sandbox.BackendBwrap}, true)
	runtime := sandbox_bwrap.NewRuntime("", consent)

	// Seed approved bwrap Device, pinned SkiffOS board, signed Debian base_root, and signed Arch kernel.
	devKey := "device/thumper-bwrap"
	seedApprovedBwrapDevice(t, ctx, parentTB.Engine, devKey, "forge/worker/thumper-bwrap", true, false)
	amd64Glibc := sourcestest.ELF(elf.EM_X86_64, "/lib64/ld-linux-x86-64.so.2")
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	skiffPin := seedSkiffOSBoardSnapshot(t, ctx, parentTB.Engine, "os/sources/skiffos", amd64Glibc)
	keyPin := seedUnixFSTree(t, ctx, parentTB.Engine, "os/keyrings/ed25519", map[string][]byte{"ed25519.pub": pub})
	debPin := seedDebianBaseRootSnapshot(t, ctx, parentTB.Engine, "os/sources/debian", priv, amd64Glibc)
	archPin := seedArchKernelSnapshot(t, ctx, parentTB.Engine, "os/sources/arch", priv, amd64Glibc, true)

	// Save initial SkiffOS workspace and attach a provisioner that boots StartLocalSandboxWorker in each child Space.
	wsKey := "os/workspace/thumper-qemu"
	ts := time.Unix(1_800_000_000, 0).UTC()
	initWS := &os_workspace.SkiffOSWorkspace{
		Name:             "Thumper QEMU",
		Board:            "intel/x64",
		SourceMode:       os_workspace.SystemSourceMode_SYSTEM_SOURCE_MODE_SPACEWAVE_OS,
		SkiffosSourceKey: "os/sources/skiffos",
		SkiffosRevision:  skiffPin,
		DraftRevision:    1,
		OverrideFragments: []*os_workspace.WorkspaceOverrideFragment{
			{Path: "buildroot/override", Content: "BR2_PACKAGE_JQ=y\n"},
		},
	}
	if _, _, err := parentTB.WorldState.ApplyWorldOp(ctx, os_workspace.NewSaveWorkspaceOp(wsKey, 0, initWS, ts), peer.ID("writer")); err != nil {
		t.Fatal(err)
	}
	prov := &fakeSubSpaceProvisioner{
		onCreate: func(cctx context.Context, tb *forge_testbed.Testbed, req os_sources_service.CreateSourceSpaceRequest) (string, func(), error) {
			// Pass shared parentTB.Bus so sequential handoffs prove per-handoff runBus isolation.
			return os_sources_service.StartLocalSandboxWorker(
				cctx,
				logrus.NewEntry(logrus.New()),
				parentTB.Bus,
				tb.Engine,
				tb.EngineID,
				tb.WorldState,
				req.ClusterKey,
				req.Device,
				req.Sender,
				runtime,
				consent,
			)
		},
	}

	t.Cleanup(prov.Close)

	// Register OSSourcesService in production StageModeSandbox with guarded dedicated ToolRoot.
	toolRoot := &forge_sandbox.SandboxRoot{
		Source: &forge_sandbox.SandboxRoot_Host{
			Host: &forge_sandbox.HostRoot{HostPath: toolRootPath},
		},
	}
	svc := os_sources_service.NewService(os_sources_service.Options{
		ParentSpaceID:    spaceID,
		ParentEngineID:   parentTB.EngineID,
		ParentEngine:     parentTB.Engine,
		ParentWorldState: parentTB.WorldState,
		Authorizer:       &fakeAuthorizer{peerID: peer.ID("writer")},
		Provisioner:      prov,
		Consent:          consent,
		ToolRoot:         toolRoot,
		ToolRootGuard:    guard,
		StageMode:        os_sources.StageModeSandbox,
		Now:              func() time.Time { return ts },
	})
	t.Cleanup(svc.Close)
	mux := srpc.NewMux()
	if err := os_sources_service.SRPCRegisterOSSourcesService(mux, svc); err != nil {
		t.Fatal(err)
	}
	client := os_sources_service.NewSRPCOSSourcesServiceClient(srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(mux))))

	// Preview and apply independent Debian base_root and Arch kernel selections.
	debSel := &os_workspace.ProviderSourceSelection{
		Provider:          os_workspace.SystemSourceProviderKind_SYSTEM_SOURCE_PROVIDER_KIND_DEBIAN,
		SnapshotInput:     &os_workspace.PinnedSpaceInput{ObjectKey: "os/sources/debian", Pin: debPin},
		KeyringInput:      &os_workspace.PinnedSpaceInput{ObjectKey: "os/keyrings/ed25519", Pin: keyPin},
		Suite:             "bookworm",
		Component:         "main",
		RequestedPackages: []string{"busybox-deb"},
	}
	archSel := &os_workspace.ProviderSourceSelection{
		Provider:          os_workspace.SystemSourceProviderKind_SYSTEM_SOURCE_PROVIDER_KIND_ARCH,
		SnapshotInput:     &os_workspace.PinnedSpaceInput{ObjectKey: "os/sources/arch", Pin: archPin},
		KeyringInput:      &os_workspace.PinnedSpaceInput{ObjectKey: "os/keyrings/ed25519", Pin: keyPin},
		Suite:             "core",
		RequestedPackages: []string{"linux-s4fs"},
		KernelConfigMode:  os_workspace.KernelConfigMode_KERNEL_CONFIG_MODE_PREBUILT_PUBLISHED_CONFIG,
	}
	if _, err := client.ApplyProviderSelection(ctx, &os_sources_service.ApplyProviderSelectionRequest{
		WorkspaceKey:              wsKey,
		ExpectedWorkspaceRevision: 1,
		Slot:                      os_sources_service.SourceSlot_SOURCE_SLOT_BASE_ROOT,
		Selection:                 debSel,
	}); err != nil {
		t.Fatalf("ApplyProviderSelection Debian: %v", err)
	}
	if _, err := client.ApplyProviderSelection(ctx, &os_sources_service.ApplyProviderSelectionRequest{
		WorkspaceKey:              wsKey,
		ExpectedWorkspaceRevision: 2,
		Slot:                      os_sources_service.SourceSlot_SOURCE_SLOT_KERNEL,
		Selection:                 archSel,
	}); err != nil {
		t.Fatalf("ApplyProviderSelection Arch: %v", err)
	}

	// Stage and assemble via REAL Linux Forge Bubblewrap inside the disposable child Space.
	stageResp, err := client.StageAndAssembleHandoff(ctx, &os_sources_service.StageAndAssembleHandoffRequest{
		WorkspaceKey:              wsKey,
		ExpectedWorkspaceRevision: 3,
		DeviceKey:                 devKey,
		PromoteTargets: []string{
			"os/artifacts/thumper-debian-root",
			"os/artifacts/thumper-arch-kernel",
			"os/artifacts/thumper-arch-modules",
		},
	})
	if err != nil {
		t.Fatalf("StageAndAssembleHandoff real Linux bwrap: %v", err)
	}
	snap := stageResp.GetSnapshot()
	if snap.GetPhase() != os_sources_service.HandoffPhase_HANDOFF_PHASE_ASSEMBLED || !snap.GetVerified() {
		t.Fatalf("expected verified real-bwrap handoff, got %+v", snap)
	}
	if created, released, opened, openReleased := prov.counts(); created != 1 || released != 1 || opened != 0 || openReleased != 0 {
		t.Fatalf("handoff #1 must dispose child worker immediately on ASSEMBLED: created=%d released=%d opened=%d openReleased=%d", created, released, opened, openReleased)
	}
	for _, r := range snap.GetRoles() {
		if !r.GetSandboxIsolated() || !r.GetTrustVerified() || r.GetReleaseAuthorized() {
			t.Fatalf("unexpected staged role flags: %+v", r)
		}
	}

	// Verify base_root, kernel, and modules carry distinct disjoint UnixFS root refs.
	roleRefs := make(map[os_sources_service.OutputRole]string, len(snap.GetRoles()))
	for _, r := range snap.GetRoles() {
		roleRefs[r.GetRole()] = r.GetUnixfsRootRef()
	}
	if roleRefs[os_sources_service.OutputRole_OUTPUT_ROLE_BASE_ROOT] == roleRefs[os_sources_service.OutputRole_OUTPUT_ROLE_KERNEL] ||
		roleRefs[os_sources_service.OutputRole_OUTPUT_ROLE_KERNEL] == roleRefs[os_sources_service.OutputRole_OUTPUT_ROLE_MODULES] ||
		roleRefs[os_sources_service.OutputRole_OUTPUT_ROLE_BASE_ROOT] == roleRefs[os_sources_service.OutputRole_OUTPUT_ROLE_MODULES] {
		t.Fatalf("staged roles must carry disjoint UnixFS root refs, got %+v", roleRefs)
	}

	// Promote verified Debian base_root and Arch kernel/modules into parent Space and verify disjointness.
	if _, err := client.PromoteHandoff(ctx, &os_sources_service.PromoteHandoffRequest{
		HandoffId: snap.GetHandoffId(),
		RoleTargets: []*os_sources_service.RolePromoteTarget{
			{Role: os_sources_service.OutputRole_OUTPUT_ROLE_BASE_ROOT, TargetObjectKey: "os/artifacts/thumper-debian-root"},
			{Role: os_sources_service.OutputRole_OUTPUT_ROLE_KERNEL, TargetObjectKey: "os/artifacts/thumper-arch-kernel"},
			{Role: os_sources_service.OutputRole_OUTPUT_ROLE_MODULES, TargetObjectKey: "os/artifacts/thumper-arch-modules"},
		},
		UpdateWorkspaceRevision: 3,
	}); err != nil {
		t.Fatalf("PromoteHandoff real Linux bwrap: %v", err)
	}
	if _, _, opened, openReleased := prov.counts(); opened != 1 || openReleased != 1 {
		t.Fatalf("handoff #1 PromoteHandoff must open and release one read-only mount: opened=%d openReleased=%d", opened, openReleased)
	}
	assertPromotedTreeHasFileAndSymlink(t, ctx, parentTB.WorldState, "os/artifacts/thumper-debian-root", "usr/bin/deb-tool", "bin/sh")
	assertPromotedRoleDisjointFiles(t, ctx, parentTB.WorldState, "os/artifacts/thumper-arch-kernel",
		[]string{"usr/lib/modules/6.12.9-arch1-1/vmlinuz", "boot/config-6.12.9-arch1-1"},
		[]string{"usr/lib/modules/6.12.9-arch1-1/kernel/fs/s4fs.ko.zst", "usr/bin/arch-helper", "usr/bin/deb-tool"},
	)
	assertPromotedRoleDisjointFiles(t, ctx, parentTB.WorldState, "os/artifacts/thumper-arch-modules",
		[]string{"usr/lib/modules/6.12.9-arch1-1/kernel/fs/s4fs.ko.zst"},
		[]string{"usr/lib/modules/6.12.9-arch1-1/vmlinuz", "usr/bin/arch-helper", "usr/bin/deb-tool"},
	)

	// Run a second real Linux Bubblewrap handoff on the same shared host bus to prove zero bus collision.
	stageResp2, err := client.StageAndAssembleHandoff(ctx, &os_sources_service.StageAndAssembleHandoffRequest{
		WorkspaceKey:              wsKey,
		ExpectedWorkspaceRevision: 4,
		DeviceKey:                 devKey,
		PromoteTargets:            []string{"os/artifacts/thumper-debian-root-2"},
	})
	if err != nil {
		t.Fatalf("StageAndAssembleHandoff #2 on shared host bus: %v", err)
	}
	snap2 := stageResp2.GetSnapshot()
	if snap2.GetPhase() != os_sources_service.HandoffPhase_HANDOFF_PHASE_ASSEMBLED || !snap2.GetVerified() {
		t.Fatalf("expected verified real-bwrap handoff #2, got %+v", snap2)
	}
	if created, released, _, _ := prov.counts(); created != 2 || released != 2 {
		t.Fatalf("handoff #2 must dispose child worker immediately on ASSEMBLED: created=%d released=%d", created, released)
	}
	if _, err := client.PromoteHandoff(ctx, &os_sources_service.PromoteHandoffRequest{
		HandoffId: snap2.GetHandoffId(),
		RoleTargets: []*os_sources_service.RolePromoteTarget{
			{Role: os_sources_service.OutputRole_OUTPUT_ROLE_BASE_ROOT, TargetObjectKey: "os/artifacts/thumper-debian-root-2"},
		},
	}); err != nil {
		t.Fatalf("PromoteHandoff #2 real Linux bwrap: %v", err)
	}
	if _, _, opened, openReleased := prov.counts(); opened != 2 || openReleased != 2 {
		t.Fatalf("handoff #2 PromoteHandoff must open and release one read-only mount: opened=%d openReleased=%d", opened, openReleased)
	}
	assertPromotedTreeHasFileAndSymlink(t, ctx, parentTB.WorldState, "os/artifacts/thumper-debian-root-2", "usr/bin/deb-tool", "bin/sh")

	// Verify an unauthorized Space ID is refused by DevicePolicyGate.
	deniedSvc := os_sources_service.NewService(os_sources_service.Options{
		ParentSpaceID:    "unauthorized-space-id",
		ParentEngineID:   parentTB.EngineID,
		ParentEngine:     parentTB.Engine,
		ParentWorldState: parentTB.WorldState,
		Authorizer:       &fakeAuthorizer{peerID: peer.ID("writer")},
		Provisioner:      prov,
		Consent:          consent,
		ToolRoot:         toolRoot,
		ToolRootGuard:    guard,
		StageMode:        os_sources.StageModeSandbox,
		Now:              func() time.Time { return ts },
	})
	t.Cleanup(deniedSvc.Close)
	if _, err := deniedSvc.StageAndAssembleHandoff(ctx, &os_sources_service.StageAndAssembleHandoffRequest{
		WorkspaceKey: wsKey,
		DeviceKey:    devKey,
	}); !errors.Is(err, os_sources_service.ErrAccessDenied) {
		t.Fatalf("expected ErrAccessDenied for unauthorized Space ID, got %v", err)
	}
}

// buildDisposableLinuxToolRoot copies minimal staging binaries and their ldd
// shared libraries into a dedicated toolroot under t.TempDir() with the
// .spacewave-toolroot marker so Bubblewrap never mounts host "/".
func buildDisposableLinuxToolRoot(t *testing.T) (string, string) {
	// Create base directory, toolroot skeleton, and copy minimal staging tools.
	t.Helper()
	baseDir := t.TempDir()
	root := filepath.Join(baseDir, "toolroot")
	for _, d := range []string{"bin", "usr/bin", "lib", "lib64", "tmp", "dev", "proc"} {
		if err := os.MkdirAll(filepath.Join(root, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	bins := []string{"sh", "tar", "ar", "mkdir", "cp", "cat", "printf", "find", "head", "gzip", "zstd", "dpkg-deb"}
	copied := make(map[string]struct{})
	for _, b := range bins {
		p, err := exec.LookPath(b)
		if err != nil {
			continue
		}
		copyBinWithDeps(t, root, p, copied)
		if b == "sh" && p != "/bin/sh" {
			copyToolFile(t, root, p, "bin/sh", copied)
		}
	}
	if err := os_sources.WriteToolRootMarker(root); err != nil {
		t.Fatal(err)
	}
	return baseDir, root
}

// copyBinWithDeps copies binPath and every ldd-resolved shared library into root.
func copyBinWithDeps(t *testing.T, root, binPath string, copied map[string]struct{}) {
	// Copy logical and canonical paths of binPath.
	t.Helper()
	realPath, err := filepath.EvalSymlinks(binPath)
	if err != nil {
		realPath = binPath
	}
	copyToolFile(t, root, realPath, strings.TrimPrefix(binPath, "/"), copied)
	if realPath != binPath {
		copyToolFile(t, root, realPath, strings.TrimPrefix(realPath, "/"), copied)
	}

	// Parse ldd output and copy every shared object dependency into root.
	out, err := exec.Command("ldd", realPath).CombinedOutput()
	if err != nil {
		return
	}
	for line := range strings.Lines(string(out)) {
		for field := range strings.FieldsSeq(line) {
			if !strings.HasPrefix(field, "/") {
				continue
			}
			clean := filepath.Clean(field)
			if _, statErr := os.Stat(clean); statErr != nil {
				continue
			}
			realLib, eErr := filepath.EvalSymlinks(clean)
			if eErr != nil {
				realLib = clean
			}
			copyToolFile(t, root, realLib, strings.TrimPrefix(clean, "/"), copied)
			if realLib != clean {
				copyToolFile(t, root, realLib, strings.TrimPrefix(realLib, "/"), copied)
			}
		}
	}
}

// copyToolFile copies srcPath to root/relDst preserving mode once per relDst.
func copyToolFile(t *testing.T, root, srcPath, relDst string, copied map[string]struct{}) {
	// Skip already-copied paths and copy bytes preserving executable bits.
	t.Helper()
	if _, seen := copied[relDst]; seen {
		return
	}
	copied[relDst] = struct{}{}
	dstPath := filepath.Join(root, relDst)
	if err := os.MkdirAll(filepath.Dir(dstPath), 0o755); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(srcPath)
	if err != nil {
		t.Fatal(err)
	}
	in, err := os.Open(srcPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = in.Close() }()
	out, err := os.OpenFile(dstPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, info.Mode().Perm())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		t.Fatal(err)
	}
	if err := out.Close(); err != nil {
		t.Fatal(err)
	}
}

// assertPromotedRoleDisjointFiles verifies a promoted parent Space UnixFS tree
// contains every expected file for its role and none from other roles.
func assertPromotedRoleDisjointFiles(
	t *testing.T,
	ctx context.Context,
	ws world.WorldState,
	objKey string,
	wantPresent []string,
	wantAbsent []string,
) {
	// Open the promoted UnixFS tree in parent World and verify present/absent files.
	t.Helper()
	h, err := unixfs_world.BuildFSFromUnixfsRef(ctx, nil, ws, "", &unixfs_world.UnixfsRef{ObjectKey: objKey}, false, false, time.Time{})
	if err != nil {
		t.Fatalf("open promoted tree %q: %v", objKey, err)
	}
	defer h.Release()
	for _, rel := range wantPresent {
		fh, traversed, lerr := h.LookupPath(ctx, rel)
		if lerr != nil || len(traversed) == 0 || fh == nil {
			t.Fatalf("promoted %q missing %q: traversed=%v err=%v", objKey, rel, traversed, lerr)
		}
		fh.Release()
	}
	for _, rel := range wantAbsent {
		fh, traversed, lerr := h.LookupPath(ctx, rel)
		if lerr == nil && len(traversed) > 0 && fh != nil {
			fh.Release()
			t.Fatalf("promoted %q unexpectedly contains cross-role file %q", objKey, rel)
		}
		if fh != nil {
			fh.Release()
		}
	}
}
