package os_build_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/s4wave/spacewave/db/block"
	forge_lib_sandbox "github.com/s4wave/spacewave/forge/lib/sandbox"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	forge_target "github.com/s4wave/spacewave/forge/target"
	os_build "github.com/s4wave/spacewave/os/build"
	os_build_showinfo "github.com/s4wave/spacewave/os/build/showinfo"
)

// decodeSandboxTargetConfig unmarshals the forge/lib/sandbox Config from a Target.
func decodeSandboxTargetConfig(t *testing.T, target *forge_target.Target) *forge_lib_sandbox.Config {
	t.Helper()
	raw := target.GetExec().GetController().GetConfig()
	if len(raw) == 0 {
		t.Fatal("target missing sandbox exec controller config")
	}
	cfg := &forge_lib_sandbox.Config{}
	if err := cfg.UnmarshalJSON(raw); err != nil {
		t.Fatalf("unmarshal sandbox config: %v", err)
	}
	return cfg
}

// dummyPinnedRef returns a non-empty deterministic BlockRef for unit plan tests.
func dummyPinnedRef(t *testing.T, label string) *block.BlockRef {
	t.Helper()
	ref, err := block.BuildBlockRef([]byte(label), nil)
	if err != nil {
		t.Fatalf("build block ref %q: %v", label, err)
	}
	return ref
}

// TestPlanWholeBuildProductionDefaultsPP1ToPP4 verifies that PlanWholeBuild's
// default solve, compile, and assemble targets satisfy PP1-PP4: /run tmpfs
// isolation, >512 MiB resources, deterministic env, writable symlink-mirrored
// /tmp/in/dl, disk-backed /tmp/out/.work cleanup, 1 MiB log bounds, multi-layer
// BR2_EXTERNAL + SW_TARGET_OPT, no forced BR2_REPRODUCIBLE=y, and distinct
// linux.fragment vs linux.config handling.
func TestPlanWholeBuildProductionDefaultsPP1ToPP4(t *testing.T) {
	// Plan a default whole-image build with zero custom entrypoints or resource overrides.
	tr := makeTestToolRoot(t)
	cfgRef := dummyPinnedRef(t, "cfg")
	dlRef := dummyPinnedRef(t, "dl")
	spec := &os_build.BuildSpec{
		WorkspaceKey:          "os/workspace/skiffos-parity",
		WorkspaceRevision:     1,
		Board:                 "intel/x64",
		Layers:                []string{"intel/x64", "util/rootlogin", "virt/qemu"},
		Mode:                  os_build.BuildModeWhole,
		SpaceID:               "01ma72avpxsrv258dne8q9nbqb",
		ToolRoot:              tr,
		BuildrootRevision:     "d5e940f5",
		BuildrootConfigDigest: "sha256-cfg",
		ContainerImageDigest:  tr.Digest,
		BuildEnvDigest:        "env-v1",
		ResolverVersion:       "v1",
		Reproducible:          false,
		RequiredOutputs:       []string{"bzImage", "manifest.json"},
		RequiredImages: []os_build.ImageRequirement{
			{Path: "bzImage", Format: os_build.ImageFormatLinuxBzImage, MinBytes: 1 << 20},
		},
		Inputs: []os_build.PinnedInput{
			{Name: "cfg", SourceKey: "os/skiffos/cfg", RootRef: cfgRef, Digest: "d-cfg"},
			{Name: "dl", SourceKey: "os/skiffos/dl", RootRef: dlRef, Digest: "d-dl"},
		},
	}
	plan, err := os_build.PlanWholeBuild(spec, "parity-unit-1", "child-skiffos", map[string]*block.BlockRef{
		"cfg": cfgRef,
		"dl":  dlRef,
	})
	if err != nil {
		t.Fatalf("PlanWholeBuild failed: %v", err)
	}

	// Verify every step's SandboxSpec has empty /run + /tmp tmpfs, default env, and >512 MiB resources.
	for _, stepName := range []string{"solve", "compile", "assemble"} {
		cfg := decodeSandboxTargetConfig(t, plan.Targets[stepName])
		sb := cfg.GetSpec()
		if sb.GetNetworkMode() != forge_sandbox.NetworkMode_NETWORK_MODE_NONE {
			t.Fatalf("%s network mode=%v, want NONE", stepName, sb.GetNetworkMode())
		}
		if sb.GetMilliCpu() != 4000 {
			t.Fatalf("%s MilliCpu=%d, want 4000", stepName, sb.GetMilliCpu())
		}
		if sb.GetMemoryBytes() != 4<<30 {
			t.Fatalf("%s MemoryBytes=%d, want 4 GiB", stepName, sb.GetMemoryBytes())
		}
		hasTmp, hasRun := false, false
		for _, m := range sb.GetMounts() {
			if m.GetKind() == forge_sandbox.MountKind_MOUNT_KIND_TMPFS && m.GetTarget() == "/tmp" {
				hasTmp = true
			}
			if m.GetKind() == forge_sandbox.MountKind_MOUNT_KIND_TMPFS && m.GetTarget() == "/run" {
				hasRun = true
			}
		}
		if !hasTmp || !hasRun {
			t.Fatalf("%s missing required tmpfs mounts: hasTmp=%v hasRun=%v", stepName, hasTmp, hasRun)
		}
		env := sb.GetEnv()
		for k, want := range map[string]string{
			"HOME":           "/tmp/work/home",
			"USER":           "spacewave",
			"TERM":           "dumb",
			"BR2_CCACHE_DIR": "/tmp/work/ccache",
		} {
			if env[k] != want {
				t.Fatalf("%s env[%s]=%q, want %q", stepName, k, env[k], want)
			}
		}
	}

	// Verify solve and compile default scripts honor PP1-PP4 without forcing BR2_REPRODUCIBLE=y.
	solveScript := strings.Join(decodeSandboxTargetConfig(t, plan.Targets["solve"]).GetSpec().GetArgs(), " ")
	compileScript := strings.Join(decodeSandboxTargetConfig(t, plan.Targets["compile"]).GetSpec().GetArgs(), " ")
	assembleScript := strings.Join(decodeSandboxTargetConfig(t, plan.Targets["assemble"]).GetSpec().GetArgs(), " ")

	for name, script := range map[string]string{"solve": solveScript, "compile": compileScript} {
		if strings.Contains(script, "BR2_REPRODUCIBLE=y") {
			t.Fatalf("%s script must not force BR2_REPRODUCIBLE=y on make", name)
		}
		for _, needle := range []string{
			"cp -as /tmp/in/dl/.",
			"tail -c 1048576",
			"SW_BR2_EXTERNAL",
			"BR2_EXTERNAL=",
			"SW_TARGET_OPT",
			"BR2_TARGET_OPTIMIZATION=",
			"/tmp/in/cfg/linux.config",
			"/tmp/in/cfg/linux.fragment",
			"BR2_LINUX_KERNEL_CONFIG_FRAGMENT_FILES",
		} {
			if !strings.Contains(script, needle) {
				t.Fatalf("%s default script missing %q", name, needle)
			}
		}
	}
	if !strings.Contains(compileScript, `WORK_ROOT="/tmp/out/.work"`) || !strings.Contains(compileScript, `rm -rf "$WORK_ROOT"`) {
		t.Fatal("compile script must use disk-backed /tmp/out/.work cleaned on EXIT")
	}
	if !strings.Contains(assembleScript, "tail -c 1048576") {
		t.Fatal("assemble script must bound assemble.log to 1 MiB")
	}
}

// TestPlanWholeBuildPreservesCustomEntrypointsAndOverrides confirms that callers
// setting custom step entrypoints, resource limits, or environment overrides
// keep full control over generated Forge Targets.
func TestPlanWholeBuildPreservesCustomEntrypointsAndOverrides(t *testing.T) {
	// Configure explicit custom entrypoints, resources, and env overrides.
	tr := makeTestToolRoot(t)
	cfgRef := dummyPinnedRef(t, "cfg")
	customSolve := []string{"/bin/sh", "-ec", "echo custom-solve"}
	customCompile := []string{"/bin/sh", "-ec", "echo custom-compile"}
	customAssemble := []string{"/bin/sh", "-ec", "echo custom-assemble"}
	spec := &os_build.BuildSpec{
		WorkspaceKey:          "os/workspace/custom-entrypoints",
		WorkspaceRevision:     2,
		Board:                 "intel/x64",
		Layers:                []string{"intel/x64"},
		Mode:                  os_build.BuildModeWhole,
		SpaceID:               "01ma72avpxsrv258dne8q9nbqb",
		ToolRoot:              tr,
		BuildrootRevision:     "d5e940f5",
		BuildrootConfigDigest: "sha256-cfg",
		ContainerImageDigest:  tr.Digest,
		BuildEnvDigest:        "env-v1",
		ResolverVersion:       "v1",
		MilliCPU:              6000,
		MemoryBytes:           12 << 30,
		RequiredOutputs:       []string{"bzImage", "manifest.json"},
		RequiredImages: []os_build.ImageRequirement{
			{Path: "bzImage", Format: os_build.ImageFormatLinuxBzImage, MinBytes: 1 << 20},
		},
		Env: map[string]string{
			"HOME":          "/tmp/custom-home",
			"BR2_EXTERNAL":  "/tmp/in/cfg/ext1:/tmp/in/cfg/ext2",
			"SW_TARGET_OPT": "-O2",
		},
		Inputs: []os_build.PinnedInput{
			{Name: "cfg", SourceKey: "os/skiffos/cfg", RootRef: cfgRef, Digest: "d-cfg"},
		},
		SolveEntrypoint:    customSolve,
		CompileEntrypoint:  customCompile,
		AssembleEntrypoint: customAssemble,
	}
	plan, err := os_build.PlanWholeBuild(spec, "custom-1", "child-skiffos", map[string]*block.BlockRef{
		"cfg": cfgRef,
	})
	if err != nil {
		t.Fatalf("PlanWholeBuild custom failed: %v", err)
	}

	// Verify each step preserves its exact custom entrypoint, resources, and env overrides.
	wantCmds := map[string][]string{
		"solve":    customSolve,
		"compile":  customCompile,
		"assemble": customAssemble,
	}
	for stepName, wantCmd := range wantCmds {
		sb := decodeSandboxTargetConfig(t, plan.Targets[stepName]).GetSpec()
		gotCmd := append(slices.Clone(sb.GetEntrypoint()), sb.GetArgs()...)
		if !slices.Equal(gotCmd, wantCmd) {
			t.Fatalf("%s cmd=%v, want %v", stepName, gotCmd, wantCmd)
		}
		if sb.GetMilliCpu() != 6000 || sb.GetMemoryBytes() != 12<<30 {
			t.Fatalf("%s resources=(%d,%d), want (6000,%d)", stepName, sb.GetMilliCpu(), sb.GetMemoryBytes(), uint64(12<<30))
		}
		if sb.GetEnv()["HOME"] != "/tmp/custom-home" || sb.GetEnv()["BR2_EXTERNAL"] != "/tmp/in/cfg/ext1:/tmp/in/cfg/ext2" || sb.GetEnv()["SW_TARGET_OPT"] != "-O2" {
			t.Fatalf("%s env overrides lost: %v", stepName, sb.GetEnv())
		}
	}
}

// TestBoardSpecReusesUnmodifiedPlanWholeDefaults verifies that BuildWholeBoardSpec
// defines zero shadow scripts and reuses PlanWholeBuild's exact production
// solve, compile, and assemble defaults.
func TestBoardSpecReusesUnmodifiedPlanWholeDefaults(t *testing.T) {
	// Construct a whole-board BuildSpec via BoardSpecParams.
	tr := makeTestToolRoot(t)
	cfgRef := dummyPinnedRef(t, "cfg")
	skiffRef := dummyPinnedRef(t, "skiffos")
	dlRef := dummyPinnedRef(t, "dl")
	spec, err := (&os_build.BoardSpecParams{
		SpaceID:      "01ma72avpxsrv258dne8q9nbqb",
		ToolRoot:     tr,
		Prep:         &os_build.BoardPrepResult{BuildrootConfigDigest: "cfg-d", SkiffOSDigest: "skiff-d", DownloadsDigest: "dl-d"},
		CfgRef:       cfgRef,
		SkiffOSRef:   skiffRef,
		DownloadsRef: dlRef,
		ExtraEnv: map[string]string{
			"BR2_EXTERNAL":  "/tmp/in/skiffos/configs-base/pre/buildroot_ext:/tmp/in/cfg/extra_ext",
			"SW_TARGET_OPT": "-Os",
		},
	}).BuildWholeBoardSpec()
	if err != nil {
		t.Fatalf("BuildWholeBoardSpec failed: %v", err)
	}
	if len(spec.SolveEntrypoint) != 0 || len(spec.CompileEntrypoint) != 0 || len(spec.AssembleEntrypoint) != 0 {
		t.Fatalf("BuildWholeBoardSpec must leave entrypoints empty to reuse production plan.go defaults")
	}
	if spec.Reproducible {
		t.Fatal("BuildWholeBoardSpec must default Reproducible to false matching clean 216-package .config")
	}

	// Plan the board build and verify Target scripts match production PlanWholeBuild defaults.
	plan, err := os_build.PlanWholeBuild(spec, "board-parity-1", "child-skiffos", map[string]*block.BlockRef{
		"cfg":     cfgRef,
		"skiffos": skiffRef,
		"dl":      dlRef,
	})
	if err != nil {
		t.Fatalf("PlanWholeBuild on board spec failed: %v", err)
	}
	compileSB := decodeSandboxTargetConfig(t, plan.Targets["compile"]).GetSpec()
	if compileSB.GetEnv()["BR2_EXTERNAL"] != "/tmp/in/skiffos/configs-base/pre/buildroot_ext:/tmp/in/cfg/extra_ext" {
		t.Fatalf("board spec lost multi-layer BR2_EXTERNAL: %q", compileSB.GetEnv()["BR2_EXTERNAL"])
	}
	if compileSB.GetEnv()["SW_TARGET_OPT"] != "-Os" {
		t.Fatalf("board spec lost SW_TARGET_OPT: %q", compileSB.GetEnv()["SW_TARGET_OPT"])
	}
	if strings.Contains(strings.Join(compileSB.GetArgs(), " "), "BR2_REPRODUCIBLE=y") {
		t.Fatal("board compile target unexpectedly forces BR2_REPRODUCIBLE=y")
	}
}

// TestPlanGraphAndWholeKbuildEvidenceAndParityDefaults verifies D5 and D6 on
// generated Forge Targets: whole compile exports Kbuild linux.config and
// kernel.release, and graph package/assemble steps declare disk-backed
// /tmp/out/.work env, clean scratch on EXIT, preserve /tmp/work and libtool
// paths, propagate SW_TARGET_OPT, and export Kbuild outputs without cfg fallback.
func TestPlanGraphAndWholeKbuildEvidenceAndParityDefaults(t *testing.T) {
	// Plan a graph build with SW_TARGET_OPT and a linux package plus rootfs target.
	tr := makeTestToolRoot(t)
	cfgRef := dummyPinnedRef(t, "kbuild-cfg")
	graph, err := os_build_showinfo.ParseShowInfo([]byte(`{
		"linux": {"type": "target", "version": "6.12.1", "build_dir": "build/linux-6.12.1", "dependencies": [], "install_images": true},
		"rootfs-cpio": {"type": "rootfs", "version": "", "dependencies": ["linux"]}
	}`), &os_build_showinfo.BuildPins{
		GlobalConfigDigest:   "cfg-1",
		BuildrootRevision:    "br-1",
		ContainerImageDigest: tr.Digest,
		BuildEnvDigest:       "env-1",
		ResolverVersion:      "v1",
	})
	if err != nil {
		t.Fatalf("Parse show-info: %v", err)
	}
	spec := &os_build.BuildSpec{
		WorkspaceKey:          "os/workspace/kbuild-parity",
		WorkspaceRevision:     1,
		Board:                 "intel/x64",
		Layers:                []string{"intel/x64"},
		Mode:                  os_build.BuildModeGraph,
		SpaceID:               "01ma72avpxsrv258dne8q9nbqb",
		ToolRoot:              tr,
		BuildrootRevision:     "br-1",
		BuildrootConfigDigest: "cfg-1",
		ContainerImageDigest:  tr.Digest,
		BuildEnvDigest:        "env-1",
		ResolverVersion:       "v1",
		Env: map[string]string{
			"SW_TARGET_OPT": "-O2 -pipe",
		},
		Inputs: []os_build.PinnedInput{
			{Name: "cfg", SourceKey: "os/skiffos/cfg", RootRef: cfgRef, Digest: "d-cfg"},
		},
	}
	plan, err := os_build.PlanGraphBuild(
		spec,
		"kbuild-unit-1",
		"child-skiffos",
		map[string]*block.BlockRef{"cfg": cfgRef},
		graph,
		nil,
		nil,
		os_build.GraphPlanOptions{},
	)
	if err != nil {
		t.Fatalf("PlanGraphBuild failed: %v", err)
	}

	// Verify both package and assemble Targets declare disk-backed /tmp/out/.work env and SW_TARGET_OPT.
	for _, stepName := range []string{"pkg-linux", "assemble"} {
		sb := decodeSandboxTargetConfig(t, plan.Targets[stepName]).GetSpec()
		env := sb.GetEnv()
		for k, want := range map[string]string{
			"HOME":           "/tmp/out/.work/home",
			"TMPDIR":         "/tmp/out/.work",
			"BR2_CCACHE_DIR": "/tmp/out/.work/ccache",
			"SW_TARGET_OPT":  "-O2 -pipe",
		} {
			if env[k] != want {
				t.Fatalf("%s env[%s]=%q, want %q", stepName, k, env[k], want)
			}
		}
		script := strings.Join(sb.GetArgs(), " ")
		for _, needle := range []string{
			`WORK_ROOT="/tmp/out/.work"`,
			`ln -sfn "$WORK_ROOT" /tmp/work`,
			`rm -rf "$WORK_ROOT"`,
			`BR2_TARGET_OPTIMIZATION=${SW_TARGET_OPT}`,
			`O="$WORK_ROOT/out"`,
			`tmp/out/\.work`,
		} {
			if !strings.Contains(script, needle) {
				t.Fatalf("%s default script missing %q", stepName, needle)
			}
		}
	}

	// Verify pkg-linux script exports Kbuild linux.config and kernel.release with no cfg fallback.
	pkgScript := strings.Join(decodeSandboxTargetConfig(t, plan.Targets["pkg-linux"]).GetSpec().GetArgs(), " ")
	for _, needle := range []string{
		"/tmp/out/pkg/linux.config",
		"/tmp/out/pkg/kernel.release",
		"/tmp/in/cfg/linux.fragment",
		"linux-headers-*",
	} {
		if !strings.Contains(pkgScript, needle) {
			t.Fatalf("pkg-linux script missing %q", needle)
		}
	}
	if strings.Contains(pkgScript, "cp /tmp/in/cfg/linux.config /tmp/out/pkg/linux.config") ||
		strings.Contains(pkgScript, "cp /tmp/in/cfg/linux.fragment /tmp/out/pkg/linux.config") {
		t.Fatal("pkg-linux script must never fall back to copying /tmp/in/cfg/* to /tmp/out/pkg/linux.config")
	}

	// Verify whole-mode compile script exports Kbuild linux.config and kernel.release with no cfg fallback.
	wholeSpec := *spec
	wholeSpec.Mode = os_build.BuildModeWhole
	wholeSpec.RequiredImages = []os_build.ImageRequirement{
		{Path: "bzImage", Format: os_build.ImageFormatLinuxBzImage, MinBytes: 1 << 20},
	}
	wholePlan, err := os_build.PlanWholeBuild(&wholeSpec, "kbuild-whole-1", "child-skiffos", map[string]*block.BlockRef{"cfg": cfgRef})
	if err != nil {
		t.Fatalf("PlanWholeBuild failed: %v", err)
	}
	compileScript := strings.Join(decodeSandboxTargetConfig(t, wholePlan.Targets["compile"]).GetSpec().GetArgs(), " ")
	for _, needle := range []string{
		"/tmp/out/built/linux.config",
		"/tmp/out/built/kernel.release",
		"linux-headers-*",
	} {
		if !strings.Contains(compileScript, needle) {
			t.Fatalf("whole compile script missing %q", needle)
		}
	}
	if strings.Contains(compileScript, "cp /tmp/in/cfg/linux.config /tmp/out/built/linux.config") ||
		strings.Contains(compileScript, "cp /tmp/in/cfg/linux.fragment /tmp/out/built/linux.config") {
		t.Fatal("whole compile script must never fall back to copying /tmp/in/cfg/* to /tmp/out/built/linux.config")
	}
}
