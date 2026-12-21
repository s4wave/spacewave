package os_build_service_test

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/s4wave/spacewave/db/world"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	os_build_service "github.com/s4wave/spacewave/os/build/service"
	os_kconfig "github.com/s4wave/spacewave/os/kconfig"
	os_workspace "github.com/s4wave/spacewave/os/workspace"
	os_workspace_authoring "github.com/s4wave/spacewave/os/workspace/authoring"
)

// capturedSolveSnapshot records the exact inputs, environment, and script
// observed inside a sandbox invocation so tests can prove preview and execution
// solve parity byte for byte.
type capturedSolveSnapshot struct {
	buildrootCfg string
	linuxFrag    string
	linuxFull    string
	hasLinuxFull bool
	br2External  string
	targetOpt    string
	toolRoot     string
	script       string
	hasExtDesc   bool
	hasMakefile  bool
	hookBindEnv  string
	hookPre      string
	hookPost     string
}

// TestAuthoringSavedWorkspaceToBuildServicePreviewAndExecution proves the real
// end-to-end authoring-to-build handoff:
//  1. AuthoringController imports a SkiffOS project, resolves Kconfig edits
//     (BR2_PACKAGE_JQ=y and CONFIG_WIREGUARD=m), and saves SkiffOSWorkspace into
//     the parent Space World via SaveWorkspaceOp (never manually written).
//  2. OSBuildService PlanBuild(BUILD_MODE_GRAPH) runs the real
//     SandboxShowInfoEvaluator (no mock show-info) and PlanBuild(BUILD_MODE_WHOLE)
//     + StartBuild executes os/build's real solve step in Forge.
//  3. Both preview (showinfo.go) and execution (os/build/plan.go) receive the
//     exact same composed /tmp/in/cfg/buildroot.config, /tmp/in/cfg/linux.config,
//     BR2_EXTERNAL external tree, ToolRoot, and Buildroot olddefconfig+show-info
//     solve invocation.
func TestAuthoringSavedWorkspaceToBuildServicePreviewAndExecution(t *testing.T) {
	// Capture the preview solve (SandboxShowInfoEvaluator) and execution solve (os/build/plan.go).
	var mu sync.Mutex
	var previewSolve, execSolve *capturedSolveSnapshot
	rt := newScriptedRuntime(func(
		ctx context.Context,
		req *forge_sandbox.StartRequest,
		inMounts map[string]string,
		outDir string,
	) (int, string, error) {
		// Record every solve invocation's cfg files, BR2_EXTERNAL, ToolRoot, and script.
		step := req.Spec.GetEnv()["SW_STEP"]
		if step == "solve" {
			brCfg, _ := os.ReadFile(filepath.Join(inMounts["/tmp/in/cfg"], "buildroot.config"))
			lxFrag, _ := os.ReadFile(filepath.Join(inMounts["/tmp/in/cfg"], "linux.fragment"))
			lxFull, lxFullErr := os.ReadFile(filepath.Join(inMounts["/tmp/in/cfg"], "linux.config"))
			br2Ext := req.Spec.GetEnv()["BR2_EXTERNAL"]
			extOK := false
			if br2Ext != "" && strings.HasPrefix(br2Ext, "/tmp/in/skiffos/") {
				rel := strings.TrimPrefix(br2Ext, "/tmp/in/skiffos/")
				_, statErr := os.Stat(filepath.Join(inMounts["/tmp/in/skiffos"], filepath.FromSlash(rel), "external.desc"))
				extOK = statErr == nil
			}
			_, mkErr := os.Stat(filepath.Join(inMounts["/tmp/in/skiffos"], "buildroot", "Makefile"))
			snap := &capturedSolveSnapshot{
				buildrootCfg: string(brCfg),
				linuxFrag:    string(lxFrag),
				linuxFull:    string(lxFull),
				hasLinuxFull: lxFullErr == nil,
				br2External:  br2Ext,
				toolRoot:     req.Spec.GetRoot().GetHost().GetHostPath(),
				script:       strings.Join(req.Spec.GetArgs(), " "),
				hasExtDesc:   extOK,
				hasMakefile:  mkErr == nil,
			}
			mu.Lock()
			if outDir == "" {
				previewSolve = snap
			} else {
				execSolve = snap
			}
			mu.Unlock()
			if outDir == "" {
				return 0, string(sampleShowInfoJSON), nil
			}
		}
		return defaultWholeScriptedHandler(ctx, req, inMounts, outDir)
	})

	// Boot a real Spacewave parent Space with nil showInfoEval so SandboxShowInfoEvaluator is used.
	h := newServiceHarness(t, rt, nil, false)
	opCtrl := world.NewLookupOpController(
		"os-workspace-ops-parent",
		h.parentSpace.GetWorldEngineID(),
		world.NewSchema(os_workspace.WorldTypes).LookupOp,
	)
	relOps, err := h.tb.Bus.AddController(h.ctx, opCtrl, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(relOps)

	// Seed a real SkiffOS project (with configs, dependencies, and buildroot_ext) in parent Space
	// and write the identical read-only checkout for AuthoringController.ImportProject.
	skiffFS := buildSkiffOSAuthoringFS()
	skiffRef := h.seedUnixFSObject("os/sources/skiffos", skiffFS)
	skiffDir := materializeMapFS(t, skiffFS)
	h.seedDevice("device/builder-1", h.approvedTestDevice("worker/builder-1"))

	// Run real AuthoringController: ImportProject -> ResolveDraft -> SaveDraft (via SaveWorkspaceOp).
	const wsKey = "os/workspace/authored-qemu"
	fixedTime := time.Unix(1_800_000_000, 0).UTC()
	ctrl := os_workspace_authoring.NewAuthoringController(
		h.tb.Logger,
		os_kconfig.NewQEMUAuthoringFixture(),
		os_workspace_authoring.ControllerOptions{
			WorldState:  h.parentWS,
			Sender:      h.tb.Volume.GetPeerID(),
			ScratchRoot: filepath.Join(t.TempDir(), "authoring-scratch"),
			Now:         func() time.Time { return fixedTime },
		},
	)
	imp, err := ctrl.ImportProject(h.ctx, &os_workspace.ImportProjectRequest{
		WorkspaceKey:       wsKey,
		SourceRoot:         skiffDir,
		SkiffConfig:        []string{"intel/x64", "virt/qemu"},
		SkiffWorkspaceName: "authored-qemu",
	})
	if err != nil {
		t.Fatalf("ImportProject: %v", err)
	}

	// Bind the verified Space World SkiffOS source pin on the draft (as os-bridge does on import).
	draft := imp.GetState().GetWorkspace().CloneVT()
	draft.SkiffosSourceKey = "os/sources/skiffos"
	draft.SkiffosRevision = skiffRef
	draft.BuildrootRevision = skiffRef
	resResp, err := ctrl.ResolveDraft(h.ctx, &os_workspace.ResolveDraftRequest{
		WorkspaceKey:          wsKey,
		DraftRevision:         1,
		BaseCommittedRevision: 0,
		Workspace:             draft,
		Edits: []*os_kconfig.KconfigEdit{
			{Domain: os_kconfig.KconfigDomain_KCONFIG_DOMAIN_BUILDROOT, SymbolName: "BR2_PACKAGE_JQ", Value: "y"},
			{Domain: os_kconfig.KconfigDomain_KCONFIG_DOMAIN_LINUX, SymbolName: "CONFIG_WIREGUARD", Value: "m"},
		},
	})
	if err != nil {
		t.Fatalf("ResolveDraft: %v", err)
	}
	if !resResp.GetSolveState().GetResolved().GetCanSave() {
		t.Fatalf("expected CanSave=true after ResolveDraft, got %v", resResp.GetSolveState())
	}
	saveResp, err := ctrl.SaveDraft(h.ctx, &os_workspace.SaveDraftRequest{
		WorkspaceKey:              wsKey,
		DraftRevision:             1,
		ExpectedCommittedRevision: 0,
	})
	if err != nil || !saveResp.GetSaved() {
		t.Fatalf("SaveDraft failed: saved=%v err=%v", saveResp.GetSaved(), err)
	}

	// Plan BUILD_MODE_GRAPH against the actual authoring-saved workspace (uses real SandboxShowInfoEvaluator).
	graphPlan, err := h.client.PlanBuild(h.ctx, &os_build_service.PlanBuildRequest{
		WorkspaceKey:              wsKey,
		ExpectedWorkspaceRevision: 1,
		Mode:                      os_build_service.BuildMode_BUILD_MODE_GRAPH,
		DeviceKey:                 "device/builder-1",
		RequestedPackages:         []string{"busybox"},
		RequiredOutputs:           []string{"rootfs.cpio", "manifest.json"},
		PromoteTargets:            []string{"os/artifacts/authored-graph"},
	})
	if err != nil {
		t.Fatalf("PlanBuild(graph) on authored workspace failed: %v", err)
	}
	if graphPlan.GetSnapshot().GetPreview().GetBuildCount() != 2 {
		t.Fatalf("expected 2 planned packages in authored graph preview, got %d", graphPlan.GetSnapshot().GetPreview().GetBuildCount())
	}

	// Execute BUILD_MODE_WHOLE against the exact same authoring-saved workspace so os/build's solve runs.
	wholePlan, err := h.client.PlanBuild(h.ctx, &os_build_service.PlanBuildRequest{
		WorkspaceKey:              wsKey,
		ExpectedWorkspaceRevision: 1,
		Mode:                      os_build_service.BuildMode_BUILD_MODE_WHOLE,
		DeviceKey:                 "device/builder-1",
		RequiredOutputs:           []string{"bzImage", "rootfs.cpio", "manifest.json"},
		PromoteTargets:            []string{"os/artifacts/authored-whole"},
	})
	if err != nil {
		t.Fatalf("PlanBuild(whole) on authored workspace failed: %v", err)
	}
	if _, err := h.client.StartBuild(h.ctx, &os_build_service.StartBuildRequest{
		RunId:                     wholePlan.GetSnapshot().GetRunId(),
		PlanDigest:                wholePlan.GetSnapshot().GetPlanDigest(),
		ExpectedWorkspaceRevision: 1,
	}); err != nil {
		t.Fatalf("StartBuild(whole) failed: %v", err)
	}
	watchCtx, cancel := context.WithTimeout(h.ctx, 30*time.Second)
	defer cancel()
	done := drainWatchToTerminal(t, watchCtx, h.client, &os_build_service.WatchBuildRunRequest{
		RunId: wholePlan.GetSnapshot().GetRunId(),
	})
	if done.GetPhase() != os_build_service.RunPhase_RUN_PHASE_SUCCEEDED || !done.GetOutputsVerified() {
		t.Fatalf("authored whole build failed: phase=%s verified=%v reason=%q", done.GetPhase(), done.GetOutputsVerified(), done.GetFailureReason())
	}

	// Verify preview (showinfo.go) and execution (os/build/plan.go) received identical inputs and solve args.
	mu.Lock()
	pv := previewSolve
	ex := execSolve
	mu.Unlock()
	if pv == nil || ex == nil {
		t.Fatalf("expected both preview (%v) and execution (%v) solve captures", pv != nil, ex != nil)
	}
	if pv.buildrootCfg != ex.buildrootCfg {
		t.Fatalf("preview buildroot.config != execution buildroot.config:\npreview:\n%s\nexec:\n%s", pv.buildrootCfg, ex.buildrootCfg)
	}
	if pv.linuxFrag != ex.linuxFrag {
		t.Fatalf("preview linux.fragment != execution linux.fragment:\npreview:\n%s\nexec:\n%s", pv.linuxFrag, ex.linuxFrag)
	}
	if pv.hasLinuxFull || ex.hasLinuxFull {
		t.Fatalf("expected SkiffOS fragment mode not to emit /tmp/in/cfg/linux.config (preview=%v exec=%v)", pv.hasLinuxFull, ex.hasLinuxFull)
	}
	if !strings.Contains(pv.buildrootCfg, "BR2_PACKAGE_JQ=y") || !strings.Contains(pv.buildrootCfg, "# BR2_PACKAGE_RNG_TOOLS is not set") || !strings.Contains(pv.buildrootCfg, `BR2_LINUX_KERNEL_CONFIG_FRAGMENT_FILES="/tmp/in/cfg/linux.fragment"`) {
		t.Fatalf("composed cfg/buildroot.config missing authoring override, shadowed layer value, or linux.fragment wiring:\n%s", pv.buildrootCfg)
	}
	if !strings.Contains(pv.linuxFrag, "CONFIG_WIREGUARD=m") || !strings.Contains(pv.linuxFrag, "# CONFIG_WIRELESS is not set") {
		t.Fatalf("composed cfg/linux.fragment missing authoring kernel override or shadowed value:\n%s", pv.linuxFrag)
	}
	if pv.br2External != "/tmp/in/skiffos/configs/virt/qemu/buildroot_ext" || ex.br2External != pv.br2External {
		t.Fatalf("BR2_EXTERNAL mismatch: preview=%q exec=%q", pv.br2External, ex.br2External)
	}
	if !pv.hasExtDesc || !ex.hasExtDesc || !pv.hasMakefile || !ex.hasMakefile {
		t.Fatalf("expected external.desc and buildroot/Makefile visible in both preview (%v/%v) and exec (%v/%v)", pv.hasExtDesc, pv.hasMakefile, ex.hasExtDesc, ex.hasMakefile)
	}
	if pv.toolRoot != h.toolRoot.HostPath || ex.toolRoot != h.toolRoot.HostPath {
		t.Fatalf("ToolRoot mismatch: preview=%q exec=%q want=%q", pv.toolRoot, ex.toolRoot, h.toolRoot.HostPath)
	}
	for _, needle := range []string{"/tmp/in/cfg/buildroot.config", "/tmp/in/cfg/linux.config", "BR2_LINUX_KERNEL_USE_CUSTOM_CONFIG=y", "olddefconfig", "show-info"} {
		if !strings.Contains(pv.script, needle) || !strings.Contains(ex.script, needle) {
			t.Fatalf("solve script missing %q (preview=%v exec=%v)", needle, strings.Contains(pv.script, needle), strings.Contains(ex.script, needle))
		}
	}
}

// TestAuthoringExtraLayerConfigRootsBuildParity proves authoring-to-build
// parity (B6) for workspaces whose layers span multiple pinned Space World
// objects:
//  1. AuthoringController imports a primary SkiffOS tree plus two extra config
//     roots (one shared by multiple layers and shadowing an in-tree layer, plus
//     a transitive extra-root dependency and a second distinct extra root).
//  2. OSBuildService PlanBuild(BUILD_MODE_GRAPH) and PlanBuild(BUILD_MODE_WHOLE)
//     + StartBuild compose the exact same Buildroot/Linux configs, SW_TARGET_OPT,
//     and ordered BR2_EXTERNAL paths across /tmp/in/skiffos and /tmp/in/layer-<i>.
//  3. Every BR2_EXTERNAL path exists with external.desc inside its mounted
//     sandbox input directory in both preview and execution.
func TestAuthoringExtraLayerConfigRootsBuildParity(t *testing.T) {
	// Capture preview (showinfo.go) and execution (os/build/plan.go) solve inputs.
	var mu sync.Mutex
	var previewSolve, execSolve *capturedSolveSnapshot
	rt := newScriptedRuntime(func(
		ctx context.Context,
		req *forge_sandbox.StartRequest,
		inMounts map[string]string,
		outDir string,
	) (int, string, error) {
		// Record solve cfg files, BR2_EXTERNAL mount checks, and SW_TARGET_OPT.
		if req.Spec.GetEnv()["SW_STEP"] == "solve" {
			brCfg, _ := os.ReadFile(filepath.Join(inMounts["/tmp/in/cfg"], "buildroot.config"))
			lxFrag, _ := os.ReadFile(filepath.Join(inMounts["/tmp/in/cfg"], "linux.fragment"))
			lxFull, lxFullErr := os.ReadFile(filepath.Join(inMounts["/tmp/in/cfg"], "linux.config"))
			br2Ext := req.Spec.GetEnv()["BR2_EXTERNAL"]
			extOK := allBR2ExternalDescsPresent(br2Ext, inMounts)
			_, mkErr := os.Stat(filepath.Join(inMounts["/tmp/in/skiffos"], "buildroot", "Makefile"))
			snap := &capturedSolveSnapshot{
				buildrootCfg: string(brCfg),
				linuxFrag:    string(lxFrag),
				linuxFull:    string(lxFull),
				hasLinuxFull: lxFullErr == nil,
				br2External:  br2Ext,
				targetOpt:    req.Spec.GetEnv()["SW_TARGET_OPT"],
				toolRoot:     req.Spec.GetRoot().GetHost().GetHostPath(),
				script:       strings.Join(req.Spec.GetArgs(), " "),
				hasExtDesc:   extOK,
				hasMakefile:  mkErr == nil,
			}
			mu.Lock()
			if outDir == "" {
				previewSolve = snap
			} else {
				execSolve = snap
			}
			mu.Unlock()
			if outDir == "" {
				return 0, string(sampleShowInfoJSON), nil
			}
		}
		return defaultWholeScriptedHandler(ctx, req, inMounts, outDir)
	})

	// Boot a real parent Space with workspace ops and an approved builder device.
	h := newServiceHarness(t, rt, nil, false)
	opCtrl := world.NewLookupOpController(
		"os-workspace-ops-parent-extra-roots",
		h.parentSpace.GetWorldEngineID(),
		world.NewSchema(os_workspace.WorldTypes).LookupOp,
	)
	relOps, err := h.tb.Bus.AddController(h.ctx, opCtrl, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(relOps)
	h.seedDevice("device/builder-1", h.approvedTestDevice("worker/builder-1"))

	// Seed primary SkiffOS and two distinct extra layer config roots in the parent World.
	skiffFS := buildSkiffOSAuthoringFS()
	addMapFSFiles(skiffFS, map[string]string{
		"configs/custom/override/metadata/description": "Primary in-tree override\n",
		"configs/custom/override/buildroot/primary":    "BR2_PACKAGE_FROM_PRIMARY=y\n",
	})
	extraAFS := buildMapFS(map[string]string{
		"custom/override/metadata/description":      "Shadowing extra override\n",
		"custom/override/buildroot/extra":           "BR2_PACKAGE_FROM_EXTRA=y\n",
		"custom/shared/metadata/description":        "Transitive extra shared layer\n",
		"custom/shared/buildroot/shared":            "BR2_PACKAGE_EXTRA_SHARED=y\n",
		"custom/shared/buildroot_ext/external.desc": "name: EXTRA_SHARED\ndesc: Shared extra ext\n",
		"custom/shared/buildroot_ext/Config.in":     "# shared ext\n",
		"custom/shared/buildroot_ext/external.mk":   "# shared ext\n",
		"custom/app/metadata/description":           "Extra app layer\n",
		"custom/app/metadata/dependencies":          "custom/shared\n",
		"custom/app/buildroot/app":                  "BR2_PACKAGE_EXTRA_APP=y\n",
		"custom/app/kernel/app":                     "CONFIG_EXTRA_APP_DRV=m\n",
		"custom/app/cflags/opt":                     "-O2 -mcpu=native\n",
		"custom/app/buildroot_ext/external.desc":    "name: EXTRA_APP\ndesc: App extra ext\n",
		"custom/app/buildroot_ext/Config.in":        "# app ext\n",
		"custom/app/buildroot_ext/external.mk":      "# app ext\n",
	})
	extraBFS := buildMapFS(map[string]string{
		"custom/net/metadata/description":        "Second extra root network layer\n",
		"custom/net/buildroot/net":               "BR2_PACKAGE_EXTRA_NET=y\n",
		"custom/net/kernel/net":                  "CONFIG_EXTRA_NET=y\n",
		"custom/net/buildroot_ext/external.desc": "name: EXTRA_NET\ndesc: Net extra ext\n",
		"custom/net/buildroot_ext/Config.in":     "# net ext\n",
		"custom/net/buildroot_ext/external.mk":   "# net ext\n",
	})
	skiffRef := h.seedUnixFSObject("os/sources/skiffos", skiffFS)
	extraARef := h.seedUnixFSObject("os/sources/extra-layers-a", extraAFS)
	extraBRef := h.seedUnixFSObject("os/sources/extra-layers-b", extraBFS)
	skiffDir := materializeMapFS(t, skiffFS)
	extraADir := materializeMapFS(t, extraAFS)
	extraBDir := materializeMapFS(t, extraBFS)

	// Import, resolve, pin multi-source layers (as os-bridge stamps), and save via AuthoringController.
	const wsKey = "os/workspace/authored-extra-roots"
	fixedTime := time.Unix(1_800_000_100, 0).UTC()
	ctrl := os_workspace_authoring.NewAuthoringController(
		h.tb.Logger,
		os_kconfig.NewQEMUAuthoringFixture(),
		os_workspace_authoring.ControllerOptions{
			WorldState:  h.parentWS,
			Sender:      h.tb.Volume.GetPeerID(),
			ScratchRoot: filepath.Join(t.TempDir(), "authoring-extra-scratch"),
			Now:         func() time.Time { return fixedTime },
		},
	)
	imp, err := ctrl.ImportProject(h.ctx, &os_workspace.ImportProjectRequest{
		WorkspaceKey:       wsKey,
		SourceRoot:         skiffDir,
		ExtraConfigRoots:   []string{extraADir, extraBDir},
		SkiffConfig:        []string{"intel/x64", "virt/qemu", "custom/override", "custom/app", "custom/net"},
		SkiffWorkspaceName: "authored-extra-roots",
	})
	if err != nil {
		t.Fatalf("ImportProject with extra roots: %v", err)
	}
	draft := imp.GetState().GetWorkspace().CloneVT()
	draft.SkiffosSourceKey = "os/sources/skiffos"
	draft.SkiffosRevision = skiffRef
	draft.BuildrootRevision = skiffRef
	for _, layer := range draft.GetLayers() {
		switch layer.GetName() {
		case "custom/override", "custom/app":
			layer.SourceObjectKey = "os/sources/extra-layers-a"
			layer.SourceRevision = extraARef
		case "custom/net":
			layer.SourceObjectKey = "os/sources/extra-layers-b"
			layer.SourceRevision = extraBRef
		default:
			layer.SourceObjectKey = "os/sources/skiffos"
			layer.SourceRevision = skiffRef
		}
	}
	resResp, err := ctrl.ResolveDraft(h.ctx, &os_workspace.ResolveDraftRequest{
		WorkspaceKey:          wsKey,
		DraftRevision:         1,
		BaseCommittedRevision: 0,
		Workspace:             draft,
		Edits: []*os_kconfig.KconfigEdit{
			{Domain: os_kconfig.KconfigDomain_KCONFIG_DOMAIN_BUILDROOT, SymbolName: "BR2_PACKAGE_JQ", Value: "y"},
			{Domain: os_kconfig.KconfigDomain_KCONFIG_DOMAIN_LINUX, SymbolName: "CONFIG_WIREGUARD", Value: "m"},
		},
	})
	if err != nil {
		t.Fatalf("ResolveDraft with extra roots: %v", err)
	}
	if !resResp.GetSolveState().GetResolved().GetCanSave() {
		t.Fatalf("expected CanSave=true after ResolveDraft, got %v", resResp.GetSolveState())
	}
	saveResp, err := ctrl.SaveDraft(h.ctx, &os_workspace.SaveDraftRequest{
		WorkspaceKey:              wsKey,
		DraftRevision:             1,
		ExpectedCommittedRevision: 0,
	})
	if err != nil || !saveResp.GetSaved() {
		t.Fatalf("SaveDraft failed: saved=%v err=%v", saveResp.GetSaved(), err)
	}

	// Plan BUILD_MODE_GRAPH (real SandboxShowInfoEvaluator) and run BUILD_MODE_WHOLE.
	graphPlan, err := h.client.PlanBuild(h.ctx, &os_build_service.PlanBuildRequest{
		WorkspaceKey:              wsKey,
		ExpectedWorkspaceRevision: 1,
		Mode:                      os_build_service.BuildMode_BUILD_MODE_GRAPH,
		DeviceKey:                 "device/builder-1",
		RequestedPackages:         []string{"busybox"},
		RequiredOutputs:           []string{"rootfs.cpio", "manifest.json"},
		PromoteTargets:            []string{"os/artifacts/extra-roots-graph"},
	})
	if err != nil {
		t.Fatalf("PlanBuild(graph) with extra roots failed: %v", err)
	}
	if graphPlan.GetSnapshot().GetPreview().GetBuildCount() != 2 {
		t.Fatalf("expected 2 planned packages in graph preview, got %d", graphPlan.GetSnapshot().GetPreview().GetBuildCount())
	}
	wholePlan, err := h.client.PlanBuild(h.ctx, &os_build_service.PlanBuildRequest{
		WorkspaceKey:              wsKey,
		ExpectedWorkspaceRevision: 1,
		Mode:                      os_build_service.BuildMode_BUILD_MODE_WHOLE,
		DeviceKey:                 "device/builder-1",
		RequiredOutputs:           []string{"bzImage", "rootfs.cpio", "manifest.json"},
		PromoteTargets:            []string{"os/artifacts/extra-roots-whole"},
	})
	if err != nil {
		t.Fatalf("PlanBuild(whole) with extra roots failed: %v", err)
	}
	if _, err := h.client.StartBuild(h.ctx, &os_build_service.StartBuildRequest{
		RunId:                     wholePlan.GetSnapshot().GetRunId(),
		PlanDigest:                wholePlan.GetSnapshot().GetPlanDigest(),
		ExpectedWorkspaceRevision: 1,
	}); err != nil {
		t.Fatalf("StartBuild(whole) failed: %v", err)
	}
	watchCtx, cancel := context.WithTimeout(h.ctx, 30*time.Second)
	defer cancel()
	done := drainWatchToTerminal(t, watchCtx, h.client, &os_build_service.WatchBuildRunRequest{
		RunId: wholePlan.GetSnapshot().GetRunId(),
	})
	if done.GetPhase() != os_build_service.RunPhase_RUN_PHASE_SUCCEEDED || !done.GetOutputsVerified() {
		t.Fatalf("whole build with extra roots failed: phase=%s verified=%v reason=%q", done.GetPhase(), done.GetOutputsVerified(), done.GetFailureReason())
	}

	// Verify preview and execution received identical composed configs, BR2_EXTERNAL mounts, and cflags.
	mu.Lock()
	pv := previewSolve
	ex := execSolve
	mu.Unlock()
	if pv == nil || ex == nil {
		t.Fatalf("expected both preview (%v) and execution (%v) solve captures", pv != nil, ex != nil)
	}
	if pv.buildrootCfg != ex.buildrootCfg {
		t.Fatalf("preview buildroot.config != execution buildroot.config:\npreview:\n%s\nexec:\n%s", pv.buildrootCfg, ex.buildrootCfg)
	}
	if pv.linuxFrag != ex.linuxFrag {
		t.Fatalf("preview linux.fragment != execution linux.fragment:\npreview:\n%s\nexec:\n%s", pv.linuxFrag, ex.linuxFrag)
	}
	if pv.hasLinuxFull || ex.hasLinuxFull {
		t.Fatalf("expected SkiffOS fragment mode not to emit /tmp/in/cfg/linux.config (preview=%v exec=%v)", pv.hasLinuxFull, ex.hasLinuxFull)
	}
	for _, needle := range []string{
		"BR2_PACKAGE_FROM_EXTRA=y",
		"BR2_PACKAGE_EXTRA_SHARED=y",
		"BR2_PACKAGE_EXTRA_APP=y",
		"BR2_PACKAGE_EXTRA_NET=y",
		"BR2_PACKAGE_JQ=y",
		`BR2_LINUX_KERNEL_CONFIG_FRAGMENT_FILES="/tmp/in/cfg/linux.fragment"`,
	} {
		if !strings.Contains(pv.buildrootCfg, needle) {
			t.Fatalf("composed buildroot.config missing %q:\n%s", needle, pv.buildrootCfg)
		}
	}
	if strings.Contains(pv.buildrootCfg, "BR2_PACKAGE_FROM_PRIMARY=y") {
		t.Fatalf("expected extra root custom/override to shadow primary configs/custom/override:\n%s", pv.buildrootCfg)
	}
	for _, needle := range []string{"CONFIG_EXTRA_APP_DRV=m", "CONFIG_EXTRA_NET=y", "CONFIG_WIREGUARD=m"} {
		if !strings.Contains(pv.linuxFrag, needle) {
			t.Fatalf("composed linux.fragment missing %q:\n%s", needle, pv.linuxFrag)
		}
	}
	wantExt := strings.Join([]string{
		"/tmp/in/skiffos/configs/virt/qemu/buildroot_ext",
		"/tmp/in/layer-2/custom/shared/buildroot_ext",
		"/tmp/in/layer-2/custom/app/buildroot_ext",
		"/tmp/in/layer-4/custom/net/buildroot_ext",
	}, ":")
	if pv.br2External != wantExt || ex.br2External != wantExt {
		t.Fatalf("BR2_EXTERNAL mismatch:\npreview=%q\nexec   =%q\nwant   =%q", pv.br2External, ex.br2External, wantExt)
	}
	if !pv.hasExtDesc || !ex.hasExtDesc {
		t.Fatalf("expected every BR2_EXTERNAL dir to contain external.desc in preview (%v) and exec (%v)", pv.hasExtDesc, ex.hasExtDesc)
	}
	if strings.TrimSpace(pv.targetOpt) != "-O2 -mcpu=native" || ex.targetOpt != pv.targetOpt {
		t.Fatalf("SW_TARGET_OPT mismatch: preview=%q exec=%q", pv.targetOpt, ex.targetOpt)
	}
}

// TestExtraLayerSourcePinEnforcement verifies that extra layer sources fail
// closed when unpinned or pinned to a mismatched digest.
func TestExtraLayerSourcePinEnforcement(t *testing.T) {
	// Boot a real parent Space with primary SkiffOS and one extra layer source.
	h := newServiceHarness(t, newScriptedRuntime(defaultWholeScriptedHandler), nil, false)
	h.seedDevice("device/builder-1", h.approvedTestDevice("worker/builder-1"))
	skiffRef := h.seedUnixFSObject("os/sources/skiffos", buildSkiffOSAuthoringFS())
	extraRef := h.seedUnixFSObject("os/sources/extra-layers", buildMapFS(map[string]string{
		"custom/extra/buildroot/extra": "BR2_PACKAGE_EXTRA=y\n",
	}))

	// Refuse an extra layer source that omits SourceRevision.
	h.seedWorkspace("os/workspace/unpinned-extra", &os_workspace.SkiffOSWorkspace{
		Name:                  "unpinned-extra",
		Board:                 "virt/qemu",
		DraftRevision:         1,
		SkiffosSourceKey:      "os/sources/skiffos",
		SkiffosRevision:       skiffRef,
		BuildrootRevision:     skiffRef,
		BuildrootConfigDigest: "1111111111111111111111111111111111111111111111111111111111111111",
		Layers: []*os_workspace.SkiffOSLayer{
			{Name: "intel/x64", SourceObjectKey: "os/sources/skiffos", SourceRevision: skiffRef},
			{Name: "custom/extra", SourceObjectKey: "os/sources/extra-layers"},
		},
	})
	if _, err := h.client.PlanBuild(h.ctx, &os_build_service.PlanBuildRequest{
		WorkspaceKey:              "os/workspace/unpinned-extra",
		ExpectedWorkspaceRevision: 1,
		Mode:                      os_build_service.BuildMode_BUILD_MODE_WHOLE,
		DeviceKey:                 "device/builder-1",
	}); err == nil || !strings.Contains(err.Error(), os_build_service.ErrUnpinnedSource.Error()) {
		t.Fatalf("expected ErrUnpinnedSource for unpinned extra layer, got %v", err)
	}

	// Refuse an extra layer source whose SourceRevision does not match the Space World pin.
	h.seedWorkspace("os/workspace/mismatched-extra", &os_workspace.SkiffOSWorkspace{
		Name:                  "mismatched-extra",
		Board:                 "virt/qemu",
		DraftRevision:         1,
		SkiffosSourceKey:      "os/sources/skiffos",
		SkiffosRevision:       skiffRef,
		BuildrootRevision:     skiffRef,
		BuildrootConfigDigest: "1111111111111111111111111111111111111111111111111111111111111111",
		Layers: []*os_workspace.SkiffOSLayer{
			{Name: "intel/x64", SourceObjectKey: "os/sources/skiffos", SourceRevision: skiffRef},
			{Name: "custom/extra", SourceObjectKey: "os/sources/extra-layers", SourceRevision: extraRef + "-tampered"},
		},
	})
	if _, err := h.client.PlanBuild(h.ctx, &os_build_service.PlanBuildRequest{
		WorkspaceKey:              "os/workspace/mismatched-extra",
		ExpectedWorkspaceRevision: 1,
		Mode:                      os_build_service.BuildMode_BUILD_MODE_WHOLE,
		DeviceKey:                 "device/builder-1",
	}); err == nil || !strings.Contains(err.Error(), os_build_service.ErrSourcePinMismatch.Error()) {
		t.Fatalf("expected ErrSourcePinMismatch for tampered extra layer pin, got %v", err)
	}
}

// TestComposeSkiffOSKernelFragmentPreservesDefconfig proves PP4:
//  1. A SkiffOS workspace with BR2_LINUX_KERNEL_USE_DEFCONFIG=y and a 1-line
//     kernel/override fragment emits /tmp/in/cfg/linux.fragment (not
//     linux.config), preserves BR2_LINUX_KERNEL_USE_DEFCONFIG=y, and appends
//     /tmp/in/cfg/linux.fragment to BR2_LINUX_KERNEL_CONFIG_FRAGMENT_FILES.
//  2. A standalone Buildroot workspace supplying a full linux.config still
//     emits /tmp/in/cfg/linux.config (and not linux.fragment).
func TestComposeSkiffOSKernelFragmentPreservesDefconfig(t *testing.T) {
	// Capture composed /tmp/in/cfg files observed by the solve sandbox.
	var mu sync.Mutex
	var captured *capturedSolveSnapshot
	rt := newScriptedRuntime(func(
		ctx context.Context,
		req *forge_sandbox.StartRequest,
		inMounts map[string]string,
		outDir string,
	) (int, string, error) {
		if req.Spec.GetEnv()["SW_STEP"] == "solve" {
			brCfg, _ := os.ReadFile(filepath.Join(inMounts["/tmp/in/cfg"], "buildroot.config"))
			lxFrag, _ := os.ReadFile(filepath.Join(inMounts["/tmp/in/cfg"], "linux.fragment"))
			lxFull, lxFullErr := os.ReadFile(filepath.Join(inMounts["/tmp/in/cfg"], "linux.config"))
			mu.Lock()
			captured = &capturedSolveSnapshot{
				buildrootCfg: string(brCfg),
				linuxFrag:    string(lxFrag),
				linuxFull:    string(lxFull),
				hasLinuxFull: lxFullErr == nil,
			}
			mu.Unlock()
			if outDir == "" {
				return 0, string(sampleShowInfoJSON), nil
			}
		}
		return defaultWholeScriptedHandler(ctx, req, inMounts, outDir)
	})

	// Seed a SkiffOS source whose defconfig already declares an existing kernel fragment list.
	h := newServiceHarness(t, rt, nil, false)
	h.seedDevice("device/builder-1", h.approvedTestDevice("worker/builder-1"))
	skiffFS := buildSkiffOSAuthoringFS()
	addMapFSFiles(skiffFS, map[string]string{
		"configs/virt/qemu/buildroot/kernel": strings.Join([]string{
			"BR2_LINUX_KERNEL=y",
			"BR2_LINUX_KERNEL_USE_DEFCONFIG=y",
			`BR2_LINUX_KERNEL_DEFCONFIG="x86_64"`,
			`BR2_LINUX_KERNEL_CONFIG_FRAGMENT_FILES="/tmp/in/skiffos/configs/virt/qemu/kernel/qemu"`,
		}, "\n") + "\n",
	})
	skiffRef := h.seedUnixFSObject("os/sources/skiffos-pp4", skiffFS)

	// Plan a SkiffOS workspace with a 1-line kernel/override fragment.
	h.seedWorkspace("os/workspace/pp4-fragment", &os_workspace.SkiffOSWorkspace{
		Name:                  "pp4-fragment",
		Board:                 "virt/qemu",
		DraftRevision:         1,
		SkiffosSourceKey:      "os/sources/skiffos-pp4",
		SkiffosRevision:       skiffRef,
		BuildrootRevision:     skiffRef,
		BuildrootConfigDigest: "1111111111111111111111111111111111111111111111111111111111111111",
		Layers: []*os_workspace.SkiffOSLayer{
			{Name: "intel/x64", SourceObjectKey: "os/sources/skiffos-pp4", SourceRevision: skiffRef},
			{Name: "virt/qemu", SourceObjectKey: "os/sources/skiffos-pp4", SourceRevision: skiffRef},
		},
		OverrideFragments: []*os_workspace.WorkspaceOverrideFragment{
			{Path: "kernel/override", Content: "CONFIG_WIREGUARD=m\n"},
		},
	})
	if _, err := h.client.PlanBuild(h.ctx, &os_build_service.PlanBuildRequest{
		WorkspaceKey:              "os/workspace/pp4-fragment",
		ExpectedWorkspaceRevision: 1,
		Mode:                      os_build_service.BuildMode_BUILD_MODE_GRAPH,
		DeviceKey:                 "device/builder-1",
		RequestedPackages:         []string{"busybox"},
	}); err != nil {
		t.Fatalf("PlanBuild(pp4-fragment): %v", err)
	}
	mu.Lock()
	fragSnap := captured
	captured = nil
	mu.Unlock()
	if fragSnap == nil {
		t.Fatal("expected solve capture for pp4-fragment")
	}
	if fragSnap.hasLinuxFull {
		t.Fatalf("expected no /tmp/in/cfg/linux.config for SkiffOS kernel fragment, got:\n%s", fragSnap.linuxFull)
	}
	if !strings.Contains(fragSnap.linuxFrag, "CONFIG_WIREGUARD=m") {
		t.Fatalf("expected /tmp/in/cfg/linux.fragment to contain CONFIG_WIREGUARD=m, got:\n%s", fragSnap.linuxFrag)
	}
	if !strings.Contains(fragSnap.buildrootCfg, "BR2_LINUX_KERNEL_USE_DEFCONFIG=y") {
		t.Fatalf("expected BR2_LINUX_KERNEL_USE_DEFCONFIG=y preserved, got:\n%s", fragSnap.buildrootCfg)
	}
	wantFragLine := `BR2_LINUX_KERNEL_CONFIG_FRAGMENT_FILES="/tmp/in/skiffos/configs/virt/qemu/kernel/qemu /tmp/in/cfg/linux.fragment"`
	if !strings.Contains(fragSnap.buildrootCfg, wantFragLine) {
		t.Fatalf("expected %s in buildroot.config, got:\n%s", wantFragLine, fragSnap.buildrootCfg)
	}
	if strings.Contains(fragSnap.buildrootCfg, "BR2_LINUX_KERNEL_CUSTOM_CONFIG_FILE") {
		t.Fatalf("unexpected BR2_LINUX_KERNEL_CUSTOM_CONFIG_FILE in SkiffOS defconfig mode:\n%s", fragSnap.buildrootCfg)
	}

	// Verify standalone Buildroot mode with explicit full linux.config emits /tmp/in/cfg/linux.config.
	brRef := h.seedUnixFSObject("os/sources/buildroot-standalone", buildMapFS(map[string]string{
		"Makefile": "all:\n\t@echo br\n",
	}))
	h.seedWorkspace("os/workspace/pp4-standalone-full", &os_workspace.SkiffOSWorkspace{
		Name:                  "pp4-standalone-full",
		Board:                 "virt/qemu",
		DraftRevision:         1,
		BuildrootSourceKey:    "os/sources/buildroot-standalone",
		BuildrootRevision:     brRef,
		BuildrootConfigDigest: "2222222222222222222222222222222222222222222222222222222222222222",
		OverrideFragments: []*os_workspace.WorkspaceOverrideFragment{
			{Path: "buildroot.config", Content: "BR2_x86_64=y\nBR2_LINUX_KERNEL=y\n"},
			{Path: "linux.config", Content: "CONFIG_64BIT=y\nCONFIG_WIREGUARD=y\n"},
		},
	})
	if _, err := h.client.PlanBuild(h.ctx, &os_build_service.PlanBuildRequest{
		WorkspaceKey:              "os/workspace/pp4-standalone-full",
		ExpectedWorkspaceRevision: 1,
		Mode:                      os_build_service.BuildMode_BUILD_MODE_GRAPH,
		DeviceKey:                 "device/builder-1",
		RequestedPackages:         []string{"busybox"},
	}); err != nil {
		t.Fatalf("PlanBuild(pp4-standalone-full): %v", err)
	}
	mu.Lock()
	fullSnap := captured
	mu.Unlock()
	if fullSnap == nil || !fullSnap.hasLinuxFull || !strings.Contains(fullSnap.linuxFull, "CONFIG_64BIT=y") {
		t.Fatalf("expected full /tmp/in/cfg/linux.config in standalone mode, got %+v", fullSnap)
	}
	if strings.TrimSpace(fullSnap.linuxFrag) != "" {
		t.Fatalf("expected no /tmp/in/cfg/linux.fragment for full standalone linux.config, got %q", fullSnap.linuxFrag)
	}
}

// TestComposeSkiffOSPathRewritesHooksAndHostPathRejection proves PP5 for
// cfg-compose.go:
//  1. Host SkiffOS paths in buildroot.config (BR2_EXTERNAL_SKIFFOS_PATH,
//     BR2_GLOBAL_PATCH_DIR, BR2_ROOTFS_OVERLAY, BR2_ROOTFS_PRE/POST_BUILD_SCRIPT,
//     BR2_CCACHE_DIR) are rewritten to /tmp/in/skiffos, /tmp/work/ccache, and
//     /tmp/in/cfg/skiffos-hooks, and discovered layer root_overlay and
//     buildroot_patches dirs are merged without duplicates.
//  2. workspaces/.config_skiffos/{bind_env.sh,pre_build.sh,post_build.sh} are
//     rewritten and staged under /tmp/in/cfg/skiffos-hooks/ with tput stripped
//     and bind_env.sh sourcing redirected.
//  3. Any surviving host path in buildroot.config or hook scripts fails closed.
func TestComposeSkiffOSPathRewritesHooksAndHostPathRejection(t *testing.T) {
	// Capture buildroot.config and staged skiffos-hooks inside the solve sandbox.
	var mu sync.Mutex
	var captured *capturedSolveSnapshot
	rt := newScriptedRuntime(func(
		ctx context.Context,
		req *forge_sandbox.StartRequest,
		inMounts map[string]string,
		outDir string,
	) (int, string, error) {
		if req.Spec.GetEnv()["SW_STEP"] == "solve" {
			cfgDir := inMounts["/tmp/in/cfg"]
			brCfg, _ := os.ReadFile(filepath.Join(cfgDir, "buildroot.config"))
			bindEnv, _ := os.ReadFile(filepath.Join(cfgDir, "skiffos-hooks", "bind_env.sh"))
			preSh, _ := os.ReadFile(filepath.Join(cfgDir, "skiffos-hooks", "pre_build.sh"))
			postSh, _ := os.ReadFile(filepath.Join(cfgDir, "skiffos-hooks", "post_build.sh"))
			mu.Lock()
			captured = &capturedSolveSnapshot{
				buildrootCfg: string(brCfg),
				hookBindEnv:  string(bindEnv),
				hookPre:      string(preSh),
				hookPost:     string(postSh),
			}
			mu.Unlock()
			if outDir == "" {
				return 0, string(sampleShowInfoJSON), nil
			}
		}
		return defaultWholeScriptedHandler(ctx, req, inMounts, outDir)
	})

	// Seed a SkiffOS source containing host paths, layer overlay/patches, and .config_skiffos hooks.
	h := newServiceHarness(t, rt, nil, false)
	h.seedDevice("device/builder-1", h.approvedTestDevice("worker/builder-1"))
	skiffFS := buildSkiffOSAuthoringFS()
	addMapFSFiles(skiffFS, map[string]string{
		"configs/intel/x64/root_overlay/etc/skiff-marker":     "ok\n",
		"configs/virt/qemu/buildroot_patches/0001-noop.patch": "# patch\n",
		"configs/virt/qemu/buildroot/hostpaths": strings.Join([]string{
			`BR2_EXTERNAL_SKIFFOS_PATH="/home/core/skiffos/configs-base/pre/buildroot_ext"`,
			`BR2_GLOBAL_PATCH_DIR="/home/core/skiffos/configs-base/pre/buildroot_patches"`,
			`BR2_ROOTFS_OVERLAY="/home/core/skiffos/configs/intel/x64/root_overlay"`,
			`BR2_ROOTFS_PRE_BUILD_SCRIPT="/home/core/skiffos/workspaces/.config_skiffos/pre_build.sh"`,
			`BR2_ROOTFS_POST_BUILD_SCRIPT="/home/core/skiffos/workspaces/.config_skiffos/post_build.sh"`,
			`BR2_CCACHE_DIR="/home/core/.buildroot-ccache"`,
		}, "\n") + "\n",
		"workspaces/.config_skiffos/bind_env.sh": strings.Join([]string{
			`export SKIFF_DIR="/home/core/skiffos"`,
			`export SKIFF_BUILDROOT_DIR="/home/core/skiffos/workspaces/default"`,
			`export SKIFF_WORKSPACE_DIR="/home/core/skiffos/workspaces/default"`,
		}, "\n") + "\n",
		"workspaces/.config_skiffos/pre_build.sh": strings.Join([]string{
			"#!/bin/sh",
			". /home/core/skiffos/workspaces/.config_skiffos/bind_env.sh",
			"cd /home/core/skiffos/workspaces/default",
			`echo "$(tput smso)pre$(tput sgr0)"`,
		}, "\n") + "\n",
		"workspaces/.config_skiffos/post_build.sh": strings.Join([]string{
			"#!/bin/sh",
			". /home/core/skiffos/workspaces/.config_skiffos/bind_env.sh",
			"cd /home/core/skiffos/workspaces/default",
			`echo "post from /home/core/skiffos/configs/virt/qemu"`,
		}, "\n") + "\n",
	})
	skiffRef := h.seedUnixFSObject("os/sources/skiffos-pp5", skiffFS)

	// Plan the workspace and verify all host paths and hooks are rewritten cleanly.
	h.seedWorkspace("os/workspace/pp5-rewrites", &os_workspace.SkiffOSWorkspace{
		Name:                  "pp5-rewrites",
		Board:                 "virt/qemu",
		DraftRevision:         1,
		SkiffosSourceKey:      "os/sources/skiffos-pp5",
		SkiffosRevision:       skiffRef,
		BuildrootRevision:     skiffRef,
		BuildrootConfigDigest: "3333333333333333333333333333333333333333333333333333333333333333",
		Layers: []*os_workspace.SkiffOSLayer{
			{Name: "intel/x64", SourceObjectKey: "os/sources/skiffos-pp5", SourceRevision: skiffRef},
			{Name: "virt/qemu", SourceObjectKey: "os/sources/skiffos-pp5", SourceRevision: skiffRef},
		},
	})
	if _, err := h.client.PlanBuild(h.ctx, &os_build_service.PlanBuildRequest{
		WorkspaceKey:              "os/workspace/pp5-rewrites",
		ExpectedWorkspaceRevision: 1,
		Mode:                      os_build_service.BuildMode_BUILD_MODE_GRAPH,
		DeviceKey:                 "device/builder-1",
		RequestedPackages:         []string{"busybox"},
	}); err != nil {
		t.Fatalf("PlanBuild(pp5-rewrites): %v", err)
	}
	mu.Lock()
	snap := captured
	mu.Unlock()
	if snap == nil {
		t.Fatal("expected solve capture for pp5-rewrites")
	}
	for _, want := range []string{
		`BR2_EXTERNAL_SKIFFOS_PATH="/tmp/in/skiffos/configs-base/pre/buildroot_ext"`,
		`BR2_GLOBAL_PATCH_DIR="/tmp/in/skiffos/configs-base/pre/buildroot_patches /tmp/in/skiffos/configs/virt/qemu/buildroot_patches"`,
		`BR2_ROOTFS_OVERLAY="/tmp/in/skiffos/configs/intel/x64/root_overlay"`,
		`BR2_ROOTFS_PRE_BUILD_SCRIPT="/tmp/in/cfg/skiffos-hooks/pre_build.sh"`,
		`BR2_ROOTFS_POST_BUILD_SCRIPT="/tmp/in/cfg/skiffos-hooks/post_build.sh"`,
		`BR2_CCACHE_DIR="/tmp/work/ccache"`,
	} {
		if !strings.Contains(snap.buildrootCfg, want) {
			t.Fatalf("rewritten buildroot.config missing %s:\n%s", want, snap.buildrootCfg)
		}
	}
	if strings.Contains(snap.buildrootCfg, "/home/") {
		t.Fatalf("rewritten buildroot.config still contains /home/:\n%s", snap.buildrootCfg)
	}
	if !strings.Contains(snap.hookBindEnv, `export SKIFF_DIR="/tmp/in/skiffos"`) || !strings.Contains(snap.hookBindEnv, `export SKIFF_BUILDROOT_DIR="${BASE_DIR:-/tmp/work/out}"`) {
		t.Fatalf("unexpected rewritten bind_env.sh:\n%s", snap.hookBindEnv)
	}
	if !strings.Contains(snap.hookPre, ". /tmp/in/cfg/skiffos-hooks/bind_env.sh") || !strings.Contains(snap.hookPre, `cd "${BASE_DIR:-/tmp/work/out}"`) || strings.Contains(snap.hookPre, "tput") {
		t.Fatalf("unexpected rewritten pre_build.sh:\n%s", snap.hookPre)
	}
	if !strings.Contains(snap.hookPost, "/tmp/in/skiffos/configs/virt/qemu") || strings.Contains(snap.hookPost, "/home/") {
		t.Fatalf("unexpected rewritten post_build.sh:\n%s", snap.hookPost)
	}

	// Verify surviving unrewritable host paths in buildroot.config fail closed.
	h.seedWorkspace("os/workspace/pp5-host-leak", &os_workspace.SkiffOSWorkspace{
		Name:                  "pp5-host-leak",
		Board:                 "virt/qemu",
		DraftRevision:         1,
		SkiffosSourceKey:      "os/sources/skiffos-pp5",
		SkiffosRevision:       skiffRef,
		BuildrootRevision:     skiffRef,
		BuildrootConfigDigest: "4444444444444444444444444444444444444444444444444444444444444444",
		Layers: []*os_workspace.SkiffOSLayer{
			{Name: "intel/x64", SourceObjectKey: "os/sources/skiffos-pp5", SourceRevision: skiffRef},
			{Name: "virt/qemu", SourceObjectKey: "os/sources/skiffos-pp5", SourceRevision: skiffRef},
		},
		OverrideFragments: []*os_workspace.WorkspaceOverrideFragment{
			{Path: "buildroot/override", Content: `BR2_ROOTFS_OVERLAY="/srv/host/secret-overlay"` + "\n"},
		},
	})
	if _, err := h.client.PlanBuild(h.ctx, &os_build_service.PlanBuildRequest{
		WorkspaceKey:              "os/workspace/pp5-host-leak",
		ExpectedWorkspaceRevision: 1,
		Mode:                      os_build_service.BuildMode_BUILD_MODE_WHOLE,
		DeviceKey:                 "device/builder-1",
	}); err == nil || !strings.Contains(err.Error(), "contains host path") {
		t.Fatalf("expected fail-closed host path error for /srv/host/secret-overlay, got %v", err)
	}
}

// allBR2ExternalDescsPresent verifies every colon-separated /tmp/in/<name>/...
// path in br2Ext maps to an existing external.desc inside inMounts.
func allBR2ExternalDescsPresent(br2Ext string, inMounts map[string]string) bool {
	// Require a non-empty BR2_EXTERNAL list and verify every entry resolves to external.desc.
	if strings.TrimSpace(br2Ext) == "" {
		return false
	}
	for entry := range strings.SplitSeq(br2Ext, ":") {
		matched := false
		for mountTarget, hostDir := range inMounts {
			prefix := mountTarget + "/"
			if !strings.HasPrefix(entry, prefix) {
				continue
			}
			rel := strings.TrimPrefix(entry, prefix)
			if _, err := os.Stat(filepath.Join(hostDir, filepath.FromSlash(rel), "external.desc")); err == nil {
				matched = true
				break
			}
		}
		if !matched {
			return false
		}
	}
	return true
}

// buildMapFS constructs a fstest.MapFS with explicit parent directory entries
// from a flat map of slash-separated relative file paths.
func buildMapFS(files map[string]string) fstest.MapFS {
	mfs := make(fstest.MapFS, len(files)*3)
	addMapFSFiles(mfs, files)
	return mfs
}

// addMapFSFiles merges slash-separated files and their parent directories into mfs.
func addMapFSFiles(mfs fstest.MapFS, files map[string]string) {
	// Populate missing parent directories and write each file entry.
	for rel, content := range files {
		parts := strings.Split(rel, "/")
		for i := 1; i < len(parts); i++ {
			dir := strings.Join(parts[:i], "/")
			if _, ok := mfs[dir]; !ok {
				mfs[dir] = &fstest.MapFile{Mode: fs.ModeDir | 0o755}
			}
		}
		mfs[rel] = &fstest.MapFile{Data: []byte(content), Mode: 0o644}
	}
}

// buildSkiffOSAuthoringFS constructs a realistic read-only SkiffOS project tree
// with configs-base, intel/x64, virt/qemu (including buildroot_ext and dependency
// on util/rootlogin), and buildroot/Makefile.
func buildSkiffOSAuthoringFS() fstest.MapFS {
	return buildMapFS(map[string]string{
		"buildroot/Makefile":                            "all:\n\t@echo br\n",
		"configs-base/pre/buildroot/base":               "BR2_x86_64=y\nBR2_PACKAGE_BUSYBOX=y\nBR2_PACKAGE_RNG_TOOLS=y\n",
		"configs-base/pre/kernel/wifi":                  "CONFIG_NET=y\nCONFIG_WIRELESS=y\n",
		"configs-base/post/buildroot/post":              "BR2_REPRODUCIBLE=y\n",
		"configs/intel/x64/buildroot/arch":              "BR2_TARGET_GENERIC_HOSTNAME=\"skiff-x64\"\n",
		"configs/util/rootlogin/buildroot/root":         "BR2_TARGET_GENERIC_ROOT_PASSWD=\"\"\n",
		"configs/virt/qemu/metadata/dependencies":       "util/rootlogin\n",
		"configs/virt/qemu/buildroot/rng":               "# BR2_PACKAGE_RNG_TOOLS is not set\n",
		"configs/virt/qemu/kernel/qemu":                 "# CONFIG_WIRELESS is not set\n",
		"configs/virt/qemu/buildroot_ext/external.desc": "name: SKIFF_QEMU\ndesc: SkiffOS QEMU external\n",
		"configs/virt/qemu/buildroot_ext/Config.in":     "# external kconfig\n",
		"configs/virt/qemu/buildroot_ext/external.mk":   "# external mk\n",
	})
}

// materializeMapFS writes mfs into a temporary directory for AuthoringController.
func materializeMapFS(t *testing.T, mfs fstest.MapFS) string {
	// Export all regular files in mfs into a fresh test temp directory.
	t.Helper()
	root := t.TempDir()
	for rel, f := range mfs {
		if f.Mode&fs.ModeDir != 0 {
			continue
		}
		full := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, f.Data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}
