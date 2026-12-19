package os_workspace_authoring_test

import (
	"os"
	"os/exec"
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
	os_kconfig_native "github.com/s4wave/spacewave/os/kconfig/native"
	os_workspace "github.com/s4wave/spacewave/os/workspace"
	os_workspace_authoring "github.com/s4wave/spacewave/os/workspace/authoring"
	"github.com/sirupsen/logrus"
)

// TestNativeAcceptance1OnSkiffOS exercises the full Acceptance 1 workflow
// natively against a real read-only SkiffOS checkout (intel/x64,virt/qemu),
// verifying real Buildroot + Linux Kconfig round-trip digest equality,
// minimal override fragments, shadowing, blocked choices, reopen regeneration,
// and zero modification to the read-only source checkout.
func TestNativeAcceptance1OnSkiffOS(t *testing.T) {
	// Skip unless explicitly pointed at a real read-only SkiffOS checkout on Linux.
	skiffDir := strings.TrimSpace(os.Getenv("SPACEWAVE_NATIVE_KCONFIG_SKIFFOS_DIR"))
	if skiffDir == "" {
		t.Skip("SPACEWAVE_NATIVE_KCONFIG_SKIFFOS_DIR is unset")
	}
	linuxSrcDir := strings.TrimSpace(os.Getenv("SPACEWAVE_NATIVE_KCONFIG_LINUX_DIR"))
	linuxTarballDir := strings.TrimSpace(os.Getenv("SPACEWAVE_NATIVE_KCONFIG_LINUX_TARBALL_DIR"))
	if linuxTarballDir == "" {
		linuxTarballDir = filepath.Join(skiffDir, "buildroot", "dl", "linux")
	}

	// Capture read-only SkiffOS git state before running any native tools.
	beforeHead := runGitReadOnly(t, skiffDir, "rev-parse", "HEAD")
	beforeSub := runGitReadOnly(t, skiffDir, "submodule", "status")
	beforeStatus := runGitReadOnly(t, skiffDir, "status", "--porcelain")

	// Start an in-memory World testbed and native AuthoringController in an isolated scratch dir.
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

	scratchRoot := os.Getenv("SPACEWAVE_NATIVE_KCONFIG_SCRATCH_DIR")
	if scratchRoot == "" {
		scratchRoot = filepath.Join(t.TempDir(), "scratch")
	}
	buildrootHostDir := strings.TrimSpace(os.Getenv("SPACEWAVE_NATIVE_KCONFIG_BUILDROOT_HOST_DIR"))
	ctrl := os_workspace_authoring.NewAuthoringController(
		le,
		os_kconfig_native.NewNativeEngine(),
		os_workspace_authoring.ControllerOptions{
			WorldState:       tb.WorldState,
			Sender:           peer.ID("thumper-a1-verifier"),
			ScratchRoot:      scratchRoot,
			LinuxSourceDir:   linuxSrcDir,
			LinuxTarballDir:  linuxTarballDir,
			BuildrootHostDir: buildrootHostDir,
			Now:              func() time.Time { return time.Unix(1_800_000_000, 0) },
		},
	)

	// Import intel/x64,virt/qemu read-only and verify exact SkiffOS enumerate_configs.sh
	// layer merge sequence matching board-88fedcca baseline.log (intel/x64 precedes
	// virt/qemu's dependency util/rootlogin).
	const wsKey = "os/workspace/thumper-intel-x64-virt-qemu"
	imp, err := ctrl.ImportProject(ctx, &os_workspace.ImportProjectRequest{
		WorkspaceKey:       wsKey,
		SourceRoot:         skiffDir,
		SkiffConfig:        []string{"intel/x64", "virt/qemu"},
		SkiffWorkspaceName: "a1-scratch",
	})
	if err != nil {
		t.Fatalf("ImportProject: %v", err)
	}
	effNames := layerNames(imp.GetState().GetLayerPlan().GetEffectiveLayers())
	wantLayers := []string{
		"configs-base/pre",
		"intel/x64",
		"util/rootlogin",
		"virt/qemu",
		"overrides",
		"configs-base/post",
	}
	if !slices.Equal(effNames, wantLayers) {
		t.Fatalf("effective layer sequence mismatch:\ngot:  %v\nwant: %v", effNames, wantLayers)
	}
	t.Logf("Imported skiffos=%s buildroot=%s layers=%v available=%d",
		imp.GetState().GetWorkspace().GetSkiffosRevision(),
		imp.GetState().GetWorkspace().GetBuildrootRevision(),
		effNames,
		len(imp.GetAvailableLayers()),
	)

	// Load native Buildroot and Linux catalogs via kconfig_inspect.c.
	brCat, err := ctrl.GetCatalog(ctx, &os_workspace.GetCatalogRequest{
		WorkspaceKey: wsKey,
		Domain:       os_kconfig.KconfigDomain_KCONFIG_DOMAIN_BUILDROOT,
	})
	if err != nil {
		t.Fatalf("GetCatalog buildroot: %v", err)
	}
	lxCat, err := ctrl.GetCatalog(ctx, &os_workspace.GetCatalogRequest{
		WorkspaceKey: wsKey,
		Domain:       os_kconfig.KconfigDomain_KCONFIG_DOMAIN_LINUX,
	})
	if err != nil {
		t.Fatalf("GetCatalog linux: %v", err)
	}
	t.Logf("Native catalogs: buildroot=%d symbols (%d menus), linux=%d symbols (%d menus)",
		len(brCat.GetCatalog().GetSymbols()),
		len(brCat.GetCatalog().GetMenus()),
		len(lxCat.GetCatalog().GetSymbols()),
		len(lxCat.GetCatalog().GetMenus()),
	)

	// Inspect true Buildroot shadowing (BR2_PACKAGE_RNG_TOOLS), Buildroot board-parity
	// options (HOST_GO, EMBIGGEN_DISK, HOST_GCC_AT_LEAST_15, BR2_LINUX_KERNEL_VERSION),
	// true Linux forced select (CONFIG_WLAN forcing CONFIG_WIRELESS=y despite virt/qemu
	// disabling it), and a real Linux blocked choice with unsatisfied prerequisites.
	var rngTools, hostGo, embiggen, gcc15, linuxVerSym *os_kconfig.SymbolEntry
	for _, sym := range brCat.GetCatalog().GetSymbols() {
		switch sym.GetName() {
		case "BR2_PACKAGE_RNG_TOOLS":
			rngTools = sym
		case "BR2_PACKAGE_HOST_GO":
			hostGo = sym
		case "BR2_PACKAGE_EMBIGGEN_DISK":
			embiggen = sym
		case "BR2_HOST_GCC_AT_LEAST_15":
			gcc15 = sym
		case "BR2_LINUX_KERNEL_VERSION":
			linuxVerSym = sym
		}
	}
	if rngTools == nil || !rngTools.GetShadowed() || rngTools.GetEffectiveValue() != "n" {
		t.Fatalf("expected BR2_PACKAGE_RNG_TOOLS shadowed to n by virt/qemu, got %v", rngTools)
	}
	if hostGo == nil || hostGo.GetEffectiveValue() != "y" {
		t.Fatalf("expected BR2_PACKAGE_HOST_GO=y, got %v", hostGo)
	}
	if embiggen == nil || embiggen.GetEffectiveValue() != "y" {
		t.Fatalf("expected BR2_PACKAGE_EMBIGGEN_DISK=y, got %v", embiggen)
	}
	if gcc15 == nil || gcc15.GetEffectiveValue() != "y" {
		t.Fatalf("expected BR2_HOST_GCC_AT_LEAST_15=y, got %v", gcc15)
	}
	wantLinuxVer := linuxVerSym.GetEffectiveValue()
	if wantLinuxVer == "" {
		t.Fatal("expected resolved BR2_LINUX_KERNEL_VERSION in Buildroot catalog")
	}
	if lxCat.GetCatalog().GetSourcePin().GetRevision() != wantLinuxVer {
		t.Fatalf("expected Linux catalog pinned to Buildroot version %q, got %q", wantLinuxVer, lxCat.GetCatalog().GetSourcePin().GetRevision())
	}
	wantLinuxSourceID := "linux-preview"
	if buildrootHostDir != "" {
		wantLinuxSourceID = "linux"
	}
	if lxCat.GetCatalog().GetSourcePin().GetSourceId() != wantLinuxSourceID {
		t.Fatalf("expected Linux catalog source_id=%q, got %q", wantLinuxSourceID, lxCat.GetCatalog().GetSourcePin().GetSourceId())
	}
	var wireless, blockedSample *os_kconfig.SymbolEntry
	for _, sym := range lxCat.GetCatalog().GetSymbols() {
		if sym.GetName() == "CONFIG_WIRELESS" {
			wireless = sym
		}
		if blockedSample == nil && sym.GetBlocked() && len(sym.GetPrerequisites()) > 0 {
			blockedSample = sym
		}
	}
	if wireless == nil || wireless.GetEffectiveValue() != "y" ||
		wireless.GetEffectiveOrigin() != os_kconfig.ValueOrigin_VALUE_ORIGIN_SELECTED ||
		!slices.Contains(wireless.GetSelectedBy(), "CONFIG_WLAN") ||
		!wireless.GetShadowed() || wireless.GetBlockingExpr() == "" {
		t.Fatalf("expected CONFIG_WIRELESS forced to y by CONFIG_WLAN select with forcing rule surfaced, got %v", wireless)
	}
	if blockedSample == nil {
		t.Fatal("expected at least one blocked symbol with prerequisites in native Linux catalog")
	}
	t.Logf("Native inspection: BR2_PACKAGE_RNG_TOOLS eff=%q shadowed=%v assignments=%d | CONFIG_WIRELESS eff=%q origin=%s selectedBy=%v expr=%q | Linux blocked sample %s expr=%q prereqs=%d",
		rngTools.GetEffectiveValue(), rngTools.GetShadowed(), len(rngTools.GetAssignments()),
		wireless.GetEffectiveValue(), wireless.GetEffectiveOrigin().String(), wireless.GetSelectedBy(), wireless.GetBlockingExpr(),
		blockedSample.GetName(), blockedSample.GetBlockingExpr(), len(blockedSample.GetPrerequisites()),
	)

	// Edit real Linux tristate (CONFIG_WIREGUARD=m) and real Buildroot option (BR2_PACKAGE_JQ=y).
	ws := imp.GetState().GetWorkspace().CloneVT()
	resResp, err := ctrl.ResolveDraft(ctx, &os_workspace.ResolveDraftRequest{
		WorkspaceKey:          wsKey,
		DraftRevision:         1,
		BaseCommittedRevision: 0,
		Workspace:             ws,
		Edits: []*os_kconfig.KconfigEdit{
			{Domain: os_kconfig.KconfigDomain_KCONFIG_DOMAIN_LINUX, SymbolName: "CONFIG_WIREGUARD", Value: "m"},
			{Domain: os_kconfig.KconfigDomain_KCONFIG_DOMAIN_BUILDROOT, SymbolName: "BR2_PACKAGE_JQ", Value: "y"},
		},
	})
	if err != nil {
		t.Fatalf("ResolveDraft native: %v", err)
	}
	resolved := resResp.GetSolveState().GetResolved()
	if resolved == nil || !resolved.GetCanSave() {
		t.Fatalf("expected native SolveResolved with CanSave=true, got %v", resResp.GetSolveState())
	}
	brRes := resolved.GetBuildroot()
	lxRes := resolved.GetLinux()
	if !brRes.GetRoundtripVerified() {
		t.Fatalf("buildroot roundtrip failed: eff=%s rt=%s", brRes.GetEffectiveConfigDigest(), brRes.GetRoundtripConfigDigest())
	}
	if !lxRes.GetRoundtripVerified() {
		t.Fatalf("linux roundtrip failed: eff=%s rt=%s", lxRes.GetEffectiveConfigDigest(), lxRes.GetRoundtripConfigDigest())
	}
	if strings.TrimSpace(lxRes.GetMinimalFragment()) != "CONFIG_WIREGUARD=m" {
		t.Fatalf("expected minimal Linux fragment 'CONFIG_WIREGUARD=m', got %q", lxRes.GetMinimalFragment())
	}
	if strings.TrimSpace(brRes.GetMinimalFragment()) != "BR2_PACKAGE_JQ=y" {
		t.Fatalf("expected minimal Buildroot fragment 'BR2_PACKAGE_JQ=y', got %q", brRes.GetMinimalFragment())
	}

	// Assert actual effective values changed from baseline and transitive Linux selects were not persisted.
	var gotJQ, gotWG *os_kconfig.SymbolEntry
	transitiveCount := 0
	for _, sym := range brRes.GetChangedSymbols() {
		if sym.GetName() == "BR2_PACKAGE_JQ" {
			gotJQ = sym
		}
	}
	for _, sym := range lxRes.GetChangedSymbols() {
		if sym.GetName() == "CONFIG_WIREGUARD" {
			gotWG = sym
		}
		if sym.GetTransitiveChange() {
			transitiveCount++
		}
	}
	if gotJQ == nil || gotJQ.GetEffectiveValue() != "y" || gotJQ.GetBaselineValue() == "y" {
		t.Fatalf("expected BR2_PACKAGE_JQ effective=y changed from baseline, got %v", gotJQ)
	}
	if gotWG == nil || gotWG.GetEffectiveValue() != "m" || gotWG.GetBaselineValue() == "m" {
		t.Fatalf("expected CONFIG_WIREGUARD effective=m changed from baseline, got %v", gotWG)
	}
	if transitiveCount == 0 {
		t.Fatal("expected CONFIG_WIREGUARD=m to trigger at least one transitive Linux Kconfig select")
	}
	t.Logf("Native Buildroot: base=%s eff=%s rt=%s minimal=%q changed=%d",
		brRes.GetBaselineConfigDigest(), brRes.GetEffectiveConfigDigest(), brRes.GetRoundtripConfigDigest(),
		strings.TrimSpace(brRes.GetMinimalFragment()), len(brRes.GetChangedSymbols()),
	)
	t.Logf("Native Linux: base=%s eff=%s rt=%s minimal=%q changed=%d transitive=%d",
		lxRes.GetBaselineConfigDigest(), lxRes.GetEffectiveConfigDigest(), lxRes.GetRoundtripConfigDigest(),
		strings.TrimSpace(lxRes.GetMinimalFragment()), len(lxRes.GetChangedSymbols()), transitiveCount,
	)

	// Save verified draft to World, reopen cleanly, and verify identical digests and effective values.
	saveResp, err := ctrl.SaveDraft(ctx, &os_workspace.SaveDraftRequest{
		WorkspaceKey:              wsKey,
		DraftRevision:             1,
		ExpectedCommittedRevision: 0,
	})
	if err != nil || !saveResp.GetSaved() {
		t.Fatalf("SaveDraft native: saved=%v err=%v", saveResp.GetSaved(), err)
	}
	if saveResp.GetState().GetWorkspace().GetLinuxRevision() != wantLinuxVer {
		t.Fatalf("expected saved workspace LinuxRevision=%q, got %q", wantLinuxVer, saveResp.GetState().GetWorkspace().GetLinuxRevision())
	}
	// Reopen from World using a second controller with a completely distinct
	// temp ScratchRoot to prove digests stay identical across distinct temp roots.
	reopenCtrl := os_workspace_authoring.NewAuthoringController(
		le,
		os_kconfig_native.NewNativeEngine(),
		os_workspace_authoring.ControllerOptions{
			WorldState:       tb.WorldState,
			Sender:           peer.ID("thumper-a1-reopen"),
			ScratchRoot:      filepath.Join(t.TempDir(), "distinct-reopen-scratch"),
			LinuxSourceDir:   linuxSrcDir,
			LinuxTarballDir:  linuxTarballDir,
			BuildrootHostDir: buildrootHostDir,
			Now:              func() time.Time { return time.Unix(1_800_000_000, 0) },
		},
	)
	reopened, err := reopenCtrl.ReopenAndVerify(ctx, wsKey, skiffDir, nil)
	if err != nil {
		t.Fatalf("ReopenAndVerify native: %v", err)
	}
	if reopened.GetBuildroot().GetEffectiveConfigDigest() != brRes.GetEffectiveConfigDigest() {
		t.Fatalf("reopened Buildroot digest mismatch: %s != %s", reopened.GetBuildroot().GetEffectiveConfigDigest(), brRes.GetEffectiveConfigDigest())
	}
	if reopened.GetLinux().GetEffectiveConfigDigest() != lxRes.GetEffectiveConfigDigest() {
		t.Fatalf("reopened Linux digest mismatch: %s != %s", reopened.GetLinux().GetEffectiveConfigDigest(), lxRes.GetEffectiveConfigDigest())
	}
	var reopenJQ, reopenWG *os_kconfig.SymbolEntry
	for _, sym := range reopened.GetBuildroot().GetChangedSymbols() {
		if sym.GetName() == "BR2_PACKAGE_JQ" {
			reopenJQ = sym
		}
	}
	for _, sym := range reopened.GetLinux().GetChangedSymbols() {
		if sym.GetName() == "CONFIG_WIREGUARD" {
			reopenWG = sym
		}
	}
	if reopenJQ == nil || reopenJQ.GetEffectiveValue() != "y" {
		t.Fatalf("expected reopened BR2_PACKAGE_JQ effective=y, got %v", reopenJQ)
	}
	if reopenWG == nil || reopenWG.GetEffectiveValue() != "m" {
		t.Fatalf("expected reopened CONFIG_WIREGUARD effective=m, got %v", reopenWG)
	}

	// Verify read-only SkiffOS checkout is completely untouched.
	afterHead := runGitReadOnly(t, skiffDir, "rev-parse", "HEAD")
	afterSub := runGitReadOnly(t, skiffDir, "submodule", "status")
	afterStatus := runGitReadOnly(t, skiffDir, "status", "--porcelain")
	if beforeHead != afterHead || beforeSub != afterSub || beforeStatus != afterStatus {
		t.Fatalf("read-only SkiffOS checkout changed! head %s->%s sub %q->%q status %q->%q",
			beforeHead, afterHead, beforeSub, afterSub, beforeStatus, afterStatus)
	}
}

// runGitReadOnly runs a read-only git inspection command in dir.
func runGitReadOnly(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, string(out))
	}
	return strings.TrimSpace(string(out))
}
