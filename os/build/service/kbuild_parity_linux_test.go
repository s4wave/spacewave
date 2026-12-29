//go:build linux

package os_build_service

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/world"
	forge_lib_sandbox "github.com/s4wave/spacewave/forge/lib/sandbox"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	sandbox_bwrap "github.com/s4wave/spacewave/forge/sandbox/bwrap"
	forge_testbed "github.com/s4wave/spacewave/forge/testbed"
	worker_controller "github.com/s4wave/spacewave/forge/worker/controller"
	forge_world "github.com/s4wave/spacewave/forge/world"
	os_build "github.com/s4wave/spacewave/os/build"
	os_build_showinfo "github.com/s4wave/spacewave/os/build/showinfo"
	os_sources "github.com/s4wave/spacewave/os/sources"
	os_space "github.com/s4wave/spacewave/os/space"
	os_space_subspace "github.com/s4wave/spacewave/os/space/subspace"
)

// TestRealBwrapShowInfoAndBoardInspectKbuildContractLinux verifies D5 and D6 in
// os/build/service inside real Linux Bubblewrap: defaultShowInfoScript passes
// BR2_TARGET_OPTIMIZATION from SW_TARGET_OPT, and inspectBoardOutputTree
// extracts KernelRelease and CONFIG_S4FS from real unmodified
// nativePackageBuildScript (SW_PKG_NAME=linux) and nativeWholeCompileScript
// outputs without falling back to /tmp/in/cfg/*.
func TestRealBwrapShowInfoAndBoardInspectKbuildContractLinux(t *testing.T) {
	// Require Linux Bubblewrap and a verified non-root ToolRoot.
	if _, err := exec.LookPath("bwrap"); err != nil {
		t.Skip("requires Linux bwrap binary")
	}
	toolRootDir := strings.TrimSpace(os.Getenv("SW_OS_BUILD_TOOLROOT"))
	if toolRootDir == "" {
		t.Skip("set SW_OS_BUILD_TOOLROOT to a non-root isolated Linux tool root directory")
	}
	toolDigest, err := os_build.ComputeToolRootDigest(toolRootDir)
	if err != nil {
		t.Fatalf("ComputeToolRootDigest(%q): %v", toolRootDir, err)
	}
	toolRoot := &os_build.ToolRoot{HostPath: filepath.Clean(toolRootDir), Digest: toolDigest}

	// Boot in-memory parent and Forge child World testbeds with real Bubblewrap.
	ctx := t.Context()
	ts := time.Unix(1700000000, 0).UTC()
	parentTB, err := forge_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(parentTB.Release)
	childTB, err := forge_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(childTB.Release)
	opc := world.NewLookupOpController(
		"forge-ops-svc-kbuild",
		childTB.EngineID,
		world.NewSchema(forge_world.Types).LookupOp,
	)
	relOp, err := childTB.Bus.AddController(ctx, opc, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(relOp)
	sender := childTB.Volume.GetPeerID()
	clusterKey := "forge/cluster/svc-kbuild"
	workerKey := "worker/svc-kbuild-1"
	workerPeer, peerRel, err := os_space_subspace.SeedChildClusterAndWorker(ctx, childTB.Logger, childTB.Bus, childTB.WorldState, clusterKey, workerKey, "os-build", sender)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(peerRel)
	rt := sandbox_bwrap.NewRuntime("", nil)
	reg, err := forge_sandbox.NewRegistry(ctx, rt)
	if err != nil {
		t.Fatal(err)
	}
	dev := &os_space.ApprovedDevice{
		DeviceKey:   "device/svc-kbuild",
		WorkerKey:   workerKey,
		MilliCPU:    4000,
		MemoryBytes: 8 << 30,
	}
	workerAdm, stopRenew, err := os_space_subspace.StartChildWorkerAdmission(ctx, childTB.Logger, os_space_subspace.WorkerConfig{
		Role:               "os-build",
		ChildEngine:        childTB.Engine,
		ChildEngineID:      childTB.EngineID,
		Device:             dev,
		DefaultMilliCPU:    defaultWorkerMilliCPU,
		DefaultMemoryBytes: defaultWorkerMemoryBytes,
	}, workerPeer.GetPeerID(), reg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		stopRenew()
		stopCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_ = workerAdm.Close(stopCtx)
	})
	childTB.StaticResolver.AddFactory(forge_lib_sandbox.NewWorkerFactory(childTB.Bus, workerAdm.SandboxAdmission(), reg, nil))
	workerCfg := worker_controller.NewConfig(childTB.EngineID, workerKey, workerPeer.GetPeerID(), true)
	_, workerRef, err := worker_controller.StartControllerWithConfig(ctx, childTB.Bus, workerCfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(workerRef.Release)

	// Construct the ChildSpace boundary and build Runner.
	policy := &os_build.ChildSpacePolicy{
		ChildSpaceID:  "child-space-svc-kbuild",
		ParentSpaceID: "01ma72avpxsrv258dne8q9nbqb",
		ReadInputs: map[string]struct{}{
			"os/fixture/svc-kbuild-br":  {},
			"os/fixture/svc-kbuild-cfg": {},
		},
		WriteOutputPrefixes: []string{"forge/job/os-"},
		AllowedBackends:     map[string]struct{}{forge_sandbox.BackendBwrap: {}},
		PromoteTargets:      map[string]struct{}{"os/artifacts/svc-kbuild": {}},
	}
	child, err := os_build.NewChildSpace(policy, childTB.Engine, childTB.WorldState, sender)
	if err != nil {
		t.Fatal(err)
	}
	runner, err := os_build.NewRunner(childTB.Logger, child, clusterKey, nil, nil)
	if err != nil {
		t.Fatal(err)
	}

	// Stage a small stub Buildroot Makefile that enforces SW_TARGET_OPT and emits Kbuild outputs.
	makefile := strings.Join([]string{
		"olddefconfig:",
		"\t@test \"$(BR2_TARGET_OPTIMIZATION)\" = \"-O2 -pipe\"",
		"show-info:",
		"\t@test \"$(BR2_TARGET_OPTIMIZATION)\" = \"-O2 -pipe\"",
		"\t@printf '{\"linux\":{\"type\":\"target\",\"version\":\"6.12.1\",\"package_dir\":\"linux\",\"build_dir\":\"build/linux-6.12.1\",\"licenses\":\"GPL-2.0\",\"virtual\":false,\"dependencies\":[],\"install_images\":true}}\\n'",
		"all:",
		"\t@test \"$(O)\" = \"/tmp/out/.work/out\"",
		"\t@test \"$(BR2_TARGET_OPTIMIZATION)\" = \"-O2 -pipe\"",
		"\t@mkdir -p \"$(O)/build/linux-6.12.1/include/config\" \"$(O)/images\"",
		"\t@printf '# Linux/x86_64 6.12.1-spacewave Kernel Configuration\\nCONFIG_S4FS=y\\nCONFIG_WIREGUARD=m\\n' > \"$(O)/build/linux-6.12.1/.config\"",
		"\t@printf '6.12.1-spacewave\\n' > \"$(O)/build/linux-6.12.1/include/config/kernel.release\"",
		"\t@dd if=/dev/zero bs=1 count=510 of=\"$(O)/images/bzImage\" 2>/dev/null && printf '\\125\\252\\000\\000HdrS\\000\\000' >> \"$(O)/images/bzImage\"",
		"linux:",
		"\t@test \"$(O)\" = \"/tmp/out/.work/out\"",
		"\t@test \"$(BR2_TARGET_OPTIMIZATION)\" = \"-O2 -pipe\"",
		"\t@mkdir -p \"$(O)/build/linux-6.12.1/include/config\" \"$(O)/images\"",
		"\t@printf '# Linux/x86_64 6.12.1-spacewave Kernel Configuration\\nCONFIG_S4FS=y\\nCONFIG_WIREGUARD=m\\n' > \"$(O)/build/linux-6.12.1/.config\"",
		"\t@printf '6.12.1-spacewave\\n' > \"$(O)/build/linux-6.12.1/include/config/kernel.release\"",
		"\t@dd if=/dev/zero bs=1 count=510 of=\"$(O)/images/bzImage\" 2>/dev/null && printf '\\125\\252\\000\\000HdrS\\000\\000' >> \"$(O)/images/bzImage\"",
		"\t@touch \"$(O)/build/linux-6.12.1/.stamp_installed\"",
		"",
	}, "\n")
	brRef, err := os_build.StoreBytesMapAsUnixFS(ctx, parentTB.Engine, "os/fixture/svc-kbuild-br", map[string][]byte{
		"Makefile": []byte(makefile),
	}, ts)
	if err != nil {
		t.Fatal(err)
	}
	cfgRef, err := os_build.StoreBytesMapAsUnixFS(ctx, parentTB.Engine, "os/fixture/svc-kbuild-cfg", map[string][]byte{
		"buildroot.config": []byte("BR2_x86_64=y\nBR2_LINUX_KERNEL=y\nBR2_LINUX_KERNEL_USE_DEFCONFIG=y\n"),
		"linux.fragment":   []byte("CONFIG_FRAGMENT_ONLY=y\n"),
	}, ts)
	if err != nil {
		t.Fatal(err)
	}
	spec := &os_build.BuildSpec{
		WorkspaceKey:          "os/workspace/svc-kbuild",
		WorkspaceRevision:     1,
		Board:                 "intel/x64",
		Layers:                []string{"intel/x64"},
		Mode:                  os_build.BuildModeGraph,
		SpaceID:               "01ma72avpxsrv258dne8q9nbqb",
		ToolRoot:              toolRoot,
		BuildrootRevision:     "br-svc-kbuild",
		BuildrootConfigDigest: "cfg-svc-kbuild",
		LinuxConfigDigest:     "frag-svc-kbuild",
		ContainerImageDigest:  toolRoot.Digest,
		BuildEnvDigest:        "env-svc-kbuild",
		ResolverVersion:       "v1",
		RequiredOutputs:       []string{"bzImage", "linux.config", "kernel.release", "SHA256SUMS", "manifest.json"},
		RequiredImages: []os_build.ImageRequirement{
			{Path: "bzImage", Format: os_build.ImageFormatLinuxBzImage, MinBytes: 518},
		},
		Env: map[string]string{
			"SW_TARGET_OPT": "-O2 -pipe",
		},
		Inputs: []os_build.PinnedInput{
			{Name: "buildroot", SourceKey: "os/fixture/svc-kbuild-br", RootRef: brRef, Digest: "br-1"},
			{Name: "cfg", SourceKey: "os/fixture/svc-kbuild-cfg", RootRef: cfgRef, Digest: "cfg-1"},
		},
	}
	matInputs, err := child.MaterializePinnedInputs(ctx, parentTB.WorldState, spec.Inputs, ts)
	if err != nil {
		t.Fatal(err)
	}

	// Verify defaultShowInfoScript propagates SW_TARGET_OPT inside real Bubblewrap.
	eval := NewSandboxShowInfoEvaluator(rt, nil, nil)
	siRes, err := eval.EvaluateShowInfoResult(ctx, ShowInfoRequest{
		RunID:              "svc-kbuild-si",
		ParentSpaceID:      spec.SpaceID,
		Spec:               spec,
		ChildWS:            childTB.WorldState,
		MaterializedInputs: matInputs,
	})
	if err != nil {
		t.Fatalf("EvaluateShowInfoResult failed: %v", err)
	}
	graph, err := os_build_showinfo.ParseShowInfo(siRes.RawJSON, &os_build_showinfo.BuildPins{
		GlobalConfigDigest:   spec.CombinedConfigDigest(),
		BuildrootRevision:    spec.BuildrootRevision,
		ContainerImageDigest: toolRoot.Digest,
		BuildEnvDigest:       spec.BuildEnvDigest,
		ResolverVersion:      spec.ResolverVersion,
	})
	if err != nil {
		t.Fatalf("Parse show-info output: %v", err)
	}

	// Execute unmodified graph mode and inspect the resulting images tree with inspectBoardOutputTree.
	graphPlan, err := os_build.PlanGraphBuild(spec, "svc-kbuild-graph", child.Policy.ChildSpaceID, matInputs, graph, nil, nil, os_build.GraphPlanOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := runner.Submit(ctx, graphPlan, spec.WorkspaceRevision, spec.InputDigest(), ts); err != nil {
		t.Fatal(err)
	}
	graphSnap, err := runner.Wait(ctx, graphPlan)
	if err != nil || graphSnap.Phase != os_build.PhaseSucceeded || !graphSnap.OutputsVerified {
		t.Fatalf("graph run failed: phase=%s verified=%v err=%v log=%q", graphSnap.Phase, graphSnap.OutputsVerified, err, graphSnap.FailureLogTail)
	}
	graphInsp, err := inspectBoardOutputTree(ctx, childTB.WorldState, graphPlan, graphSnap, os_sources.ProviderSkiffOS, "images", graphSnap.Tasks["assemble"].OutputRefs["images"])
	if err != nil {
		t.Fatalf("inspectBoardOutputTree(graph): %v", err)
	}
	if !graphInsp.HasKernelConfig || graphInsp.KernelRelease != "6.12.1-spacewave" || graphInsp.KernelConfig["CONFIG_S4FS"] != "y" || graphInsp.KernelConfig["CONFIG_FRAGMENT_ONLY"] != "" {
		t.Fatalf("unexpected graph board inspection: hasCfg=%v rel=%q cfg=%v", graphInsp.HasKernelConfig, graphInsp.KernelRelease, graphInsp.KernelConfig)
	}

	// Execute unmodified whole mode and inspect the resulting images tree with inspectBoardOutputTree.
	wholeSpec := *spec
	wholeSpec.Mode = os_build.BuildModeWhole
	wholePlan, err := os_build.PlanWholeBuild(&wholeSpec, "svc-kbuild-whole", child.Policy.ChildSpaceID, matInputs)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := runner.Submit(ctx, wholePlan, wholeSpec.WorkspaceRevision, wholeSpec.InputDigest(), ts); err != nil {
		t.Fatal(err)
	}
	wholeSnap, err := runner.Wait(ctx, wholePlan)
	if err != nil || wholeSnap.Phase != os_build.PhaseSucceeded || !wholeSnap.OutputsVerified {
		t.Fatalf("whole run failed: phase=%s verified=%v err=%v log=%q", wholeSnap.Phase, wholeSnap.OutputsVerified, err, wholeSnap.FailureLogTail)
	}
	wholeInsp, err := inspectBoardOutputTree(ctx, childTB.WorldState, wholePlan, wholeSnap, os_sources.ProviderSkiffOS, "images", wholeSnap.Tasks["assemble"].OutputRefs["images"])
	if err != nil {
		t.Fatalf("inspectBoardOutputTree(whole): %v", err)
	}
	if !wholeInsp.HasKernelConfig || wholeInsp.KernelRelease != "6.12.1-spacewave" || wholeInsp.KernelConfig["CONFIG_S4FS"] != "y" || wholeInsp.KernelConfig["CONFIG_FRAGMENT_ONLY"] != "" {
		t.Fatalf("unexpected whole board inspection: hasCfg=%v rel=%q cfg=%v", wholeInsp.HasKernelConfig, wholeInsp.KernelRelease, wholeInsp.KernelConfig)
	}

	// Verify Tier 3 graph pkg-linux fallback works directly when images omits linux.config.
	tier3Insp := &inspectedBoardTree{
		DetectedBootProtocols: make(map[os_sources.BootProtocol]struct{}),
		KernelConfig:          make(map[string]string),
		DetectedDrivers:       make(map[string]struct{}),
		DetectedFirmware:      make(map[string]struct{}),
	}
	if err := inspectBoardResolvedConfigs(ctx, childTB.WorldState, graphPlan, graphSnap, tier3Insp); err != nil {
		t.Fatalf("inspectBoardResolvedConfigs(tier3): %v", err)
	}
	if !tier3Insp.HasKernelConfig || tier3Insp.KernelConfig["CONFIG_S4FS"] != "y" || tier3Insp.KernelRelease != "6.12.1-spacewave" {
		t.Fatalf("unexpected tier3 pkg-linux inspection: hasCfg=%v rel=%q cfg=%v", tier3Insp.HasKernelConfig, tier3Insp.KernelRelease, tier3Insp.KernelConfig)
	}
}
