package os_build_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	forge_lib_sandbox "github.com/s4wave/spacewave/forge/lib/sandbox"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	os_build "github.com/s4wave/spacewave/os/build"
	os_build_showinfo "github.com/s4wave/spacewave/os/build/showinfo"
)

// makeTestToolRoot creates a temporary isolated non-root tool directory and
// returns its verified ToolRoot pin.
func makeTestToolRoot(t *testing.T) *os_build.ToolRoot {
	// Populate a deterministic isolated directory distinct from host "/".
	t.Helper()
	dir := filepath.Join(t.TempDir(), "toolroot")
	if err := os.MkdirAll(filepath.Join(dir, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "bin", "sh"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	digest, err := os_build.ComputeToolRootDigest(dir)
	if err != nil {
		t.Fatal(err)
	}
	return &os_build.ToolRoot{HostPath: dir, Digest: digest}
}

// makeValidTestShowInfoJSON returns a Buildroot show-info JSON payload with
// real Buildroot metadata fields (package_dir, stamp_dir, build_dir, source_dir).
func makeValidTestShowInfoJSON() []byte {
	return []byte(`{
		"host-skeleton": {
			"type": "host",
			"name": "skeleton",
			"virtual": false,
			"version": "2026.08",
			"package_dir": "package/skeleton",
			"stamp_dir": "build/host-skeleton-2026.08",
			"source_dir": "build/host-skeleton-2026.08",
			"build_dir": "build/host-skeleton-2026.08/",
			"dependencies": [],
			"reverse_dependencies": ["busybox"]
		},
		"busybox": {
			"type": "target",
			"name": "busybox",
			"virtual": false,
			"version": "1.38.0",
			"package_dir": "package/busybox",
			"stamp_dir": "build/busybox-1.38.0",
			"source_dir": "build/busybox-1.38.0",
			"build_dir": "build/busybox-1.38.0/",
			"install_target": true,
			"dependencies": ["host-skeleton"],
			"reverse_dependencies": []
		}
	}`)
}

// makeTestBzImageBytes returns minimal bytes with valid x86 Linux bzImage boot
// signature (0x55 0xaa at offset 510 and "HdrS" at offset 0x202).
func makeTestBzImageBytes(extra []byte) []byte {
	buf := make([]byte, 1024+len(extra))
	buf[510] = 0x55
	buf[511] = 0xaa
	copy(buf[0x202:0x206], []byte("HdrS"))
	copy(buf[1024:], extra)
	return buf
}

// makeTestCpioBytes returns minimal bytes with valid newc cpio magic ("070701").
func makeTestCpioBytes() []byte {
	buf := make([]byte, 256)
	copy(buf[:6], []byte("070701"))
	return buf
}

// makeTestELFBytes returns minimal bytes with valid ELF magic (\x7fELF).
func makeTestELFBytes() []byte {
	buf := make([]byte, 256)
	copy(buf[:4], []byte{0x7f, 'E', 'L', 'F'})
	return buf
}

// TestToolRootGuardsFailClosed confirms missing, host "/", symlink-to-"/",
// unpinned, and tampered ToolRoots all fail closed, and that generated
// SandboxSpecs bind the declared ToolRoot with empty BwrapPath.
func TestToolRootGuardsFailClosed(t *testing.T) {
	// Set up harness and valid base spec.
	rt := newScriptedSandboxRuntime(newWholeBuildHandler(false))
	h := newBuildHarness(t, harnessOptions{runtime: rt})
	ts := time.Unix(1700000000, 0).UTC()
	spec := seedParentWholeInputs(t, h, ts)
	matInputs, err := h.child.MaterializePinnedInputs(h.ctx, h.parentTB.WorldState, spec.Inputs, ts)
	if err != nil {
		t.Fatal(err)
	}

	// Case 1: nil ToolRoot fails closed.
	nilSpec := *spec
	nilSpec.ToolRoot = nil
	if _, err := os_build.PlanWholeBuild(&nilSpec, "tr-nil", h.child.Policy.ChildSpaceID, matInputs); !errors.Is(err, os_build.ErrToolRootRequired) {
		t.Fatalf("nil toolroot err = %v, want ErrToolRootRequired", err)
	}

	// Case 2: host "/" ToolRoot fails closed.
	hostRootSpec := *spec
	hostRootSpec.ToolRoot = &os_build.ToolRoot{HostPath: "/", Digest: spec.ToolRoot.Digest}
	if _, err := os_build.PlanWholeBuild(&hostRootSpec, "tr-host-root", h.child.Policy.ChildSpaceID, matInputs); !errors.Is(err, os_build.ErrToolRootInvalid) {
		t.Fatalf("host / toolroot err = %v, want ErrToolRootInvalid", err)
	}

	// Case 3: symlink aliasing host "/" fails closed.
	linkPath := filepath.Join(t.TempDir(), "root-alias")
	if err := os.Symlink("/", linkPath); err != nil {
		t.Fatal(err)
	}
	symlinkSpec := *spec
	symlinkSpec.ToolRoot = &os_build.ToolRoot{HostPath: linkPath, Digest: spec.ToolRoot.Digest}
	if _, err := os_build.PlanWholeBuild(&symlinkSpec, "tr-symlink-root", h.child.Policy.ChildSpaceID, matInputs); !errors.Is(err, os_build.ErrToolRootInvalid) {
		t.Fatalf("symlink / toolroot err = %v, want ErrToolRootInvalid", err)
	}

	// Case 4: missing directory on disk fails closed.
	missingSpec := *spec
	missingSpec.ToolRoot = &os_build.ToolRoot{HostPath: filepath.Join(t.TempDir(), "does-not-exist"), Digest: spec.ToolRoot.Digest}
	if _, err := os_build.PlanWholeBuild(&missingSpec, "tr-missing", h.child.Policy.ChildSpaceID, matInputs); !errors.Is(err, os_build.ErrToolRootInvalid) {
		t.Fatalf("missing toolroot err = %v, want ErrToolRootInvalid", err)
	}

	// Case 5: missing or malformed digest fails closed.
	badDigestSpec := *spec
	badDigestSpec.ToolRoot = &os_build.ToolRoot{HostPath: spec.ToolRoot.HostPath, Digest: "not-a-sha256"}
	if _, err := os_build.PlanWholeBuild(&badDigestSpec, "tr-bad-digest", h.child.Policy.ChildSpaceID, matInputs); !errors.Is(err, os_build.ErrToolRootRequired) {
		t.Fatalf("bad digest err = %v, want ErrToolRootRequired", err)
	}

	// Case 6: generated SandboxSpec binds ToolRoot explicitly and keeps BwrapPath empty.
	plan, err := os_build.PlanWholeBuild(spec, "tr-valid", h.child.Policy.ChildSpaceID, matInputs)
	if err != nil {
		t.Fatalf("valid plan failed: %v", err)
	}
	var decodedCfg forge_lib_sandbox.Config
	if err := decodedCfg.UnmarshalJSON(plan.Targets["solve"].GetExec().GetController().GetConfig()); err != nil {
		t.Fatalf("unmarshal solve sandbox config: %v", err)
	}
	if got := decodedCfg.GetSpec().GetRoot().GetHost().GetHostPath(); got != spec.ToolRoot.HostPath {
		t.Fatalf("sandbox root = %q, want %q", got, spec.ToolRoot.HostPath)
	}
	if got := decodedCfg.GetSpec().GetBwrap().GetBwrapPath(); got != "" {
		t.Fatalf("sandbox bwrap_path = %q, want empty (trusted Worker bwrap only)", got)
	}

	// Case 7: tampering with ToolRoot after planning makes Runner.Submit fail closed.
	if err := os.WriteFile(filepath.Join(spec.ToolRoot.HostPath, "bin", "sh"), []byte("#!/bin/sh\necho tampered\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	snap, err := h.runner.Submit(h.ctx, plan, spec.WorkspaceRevision, spec.InputDigest(), ts)
	if !errors.Is(err, os_build.ErrToolRootDigestMismatch) || snap.Phase != os_build.PhaseAccessDenied {
		t.Fatalf("tampered toolroot submit = (%s, %v), want (access_denied, ErrToolRootDigestMismatch)", snap.Phase, err)
	}
	if rt.Starts() != 0 {
		t.Fatalf("tampered toolroot launched %d sandboxes, want 0", rt.Starts())
	}
}

// TestWholeBuildRejectsFakeShowInfoJSON verifies that synthetic stub JSON,
// malformed JSON, and unresolved dependency edges in solve's show-info.json
// are rejected before PhaseSucceeded.
func TestWholeBuildRejectsFakeShowInfoJSON(t *testing.T) {
	cases := []struct {
		name    string
		payload []byte
	}{
		{name: "synthetic-stub", payload: []byte(`{"busybox":{"type":"target","version":"1.38.0"}}`)},
		{name: "malformed-json", payload: []byte(`not-valid-json`)},
		{name: "unresolved-dep", payload: []byte(`{"busybox":{"type":"target","version":"1.38.0","package_dir":"package/busybox","stamp_dir":"build/busybox-1.38.0","dependencies":["missing-lib"]}}`)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			base := newWholeBuildHandler(false)
			rt := newScriptedSandboxRuntime(func(ctx context.Context, req *forge_sandbox.StartRequest, inMounts map[string]string, outDir string) (int, string, error) {
				code, out, err := base(ctx, req, inMounts, outDir)
				if req.Spec.GetEnv()["SW_STEP"] == "solve" && code == 0 {
					_ = writeFileRel(outDir, "show-info.json", tc.payload, 0o644)
				}
				return code, out, err
			})
			h := newBuildHarness(t, harnessOptions{runtime: rt})
			ts := time.Unix(1700000000, 0).UTC()
			spec := seedParentWholeInputs(t, h, ts)
			matInputs, err := h.child.MaterializePinnedInputs(h.ctx, h.parentTB.WorldState, spec.Inputs, ts)
			if err != nil {
				t.Fatal(err)
			}
			plan, err := os_build.PlanWholeBuild(spec, "fake-si-"+tc.name, h.child.Policy.ChildSpaceID, matInputs)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := h.runner.Submit(h.ctx, plan, spec.WorkspaceRevision, spec.InputDigest(), ts); err != nil {
				t.Fatal(err)
			}
			snap, err := h.runner.Wait(h.ctx, plan)
			if !errors.Is(err, os_build.ErrInvalidShowInfo) || snap.Phase != os_build.PhaseFailed || snap.OutputsVerified {
				t.Fatalf("fake show-info (%s) = (%s, verified=%v, err=%v), want failed/false/ErrInvalidShowInfo", tc.name, snap.Phase, snap.OutputsVerified, err)
			}
			if _, promErr := h.child.PromoteVerifiedOutputs(h.ctx, h.parentTB.Engine, snap, "images", "os/artifacts/qemu-x64", ts); promErr == nil {
				t.Fatal("expected promotion refused when show-info.json is fake")
			}
		})
	}
}

// TestWholeBuildRejectsMissingOrFakeImage verifies that whole builds reject
// omitted images, plain text stubs masquerading as bzImage/ELF/archive, and
// specs with no RequiredImages declared.
func TestWholeBuildRejectsMissingOrFakeImage(t *testing.T) {
	ts := time.Unix(1700000000, 0).UTC()

	// Case 1: whole build spec without RequiredImages fails spec validation.
	t.Run("missing-required-images-decl", func(t *testing.T) {
		rt := newScriptedSandboxRuntime(newWholeBuildHandler(false))
		h := newBuildHarness(t, harnessOptions{runtime: rt})
		spec := seedParentWholeInputs(t, h, ts)
		spec.RequiredImages = nil
		matInputs, err := h.child.MaterializePinnedInputs(h.ctx, h.parentTB.WorldState, spec.Inputs, ts)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := os_build.PlanWholeBuild(spec, "no-req-img", h.child.Policy.ChildSpaceID, matInputs); !errors.Is(err, os_build.ErrInvalidSpec) {
			t.Fatalf("empty RequiredImages err = %v, want ErrInvalidSpec", err)
		}
	})

	// Case 2: missing bzImage in assembled output tree fails with ErrOutputIncomplete.
	t.Run("missing-actual-image", func(t *testing.T) {
		base := newWholeBuildHandler(false)
		rt := newScriptedSandboxRuntime(func(ctx context.Context, req *forge_sandbox.StartRequest, inMounts map[string]string, outDir string) (int, string, error) {
			code, out, err := base(ctx, req, inMounts, outDir)
			if req.Spec.GetEnv()["SW_STEP"] == "assemble" && code == 0 {
				_ = os.Remove(filepath.Join(outDir, "images", "bzImage"))
			}
			return code, out, err
		})
		h := newBuildHarness(t, harnessOptions{runtime: rt})
		spec := seedParentWholeInputs(t, h, ts)
		spec.RequiredOutputs = nil
		matInputs, err := h.child.MaterializePinnedInputs(h.ctx, h.parentTB.WorldState, spec.Inputs, ts)
		if err != nil {
			t.Fatal(err)
		}
		plan, err := os_build.PlanWholeBuild(spec, "missing-img", h.child.Policy.ChildSpaceID, matInputs)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := h.runner.Submit(h.ctx, plan, spec.WorkspaceRevision, spec.InputDigest(), ts); err != nil {
			t.Fatal(err)
		}
		snap, err := h.runner.Wait(h.ctx, plan)
		if !errors.Is(err, os_build.ErrOutputIncomplete) || snap.Phase != os_build.PhaseFailed || snap.OutputsVerified {
			t.Fatalf("missing image = (%s, verified=%v, err=%v), want failed/false/ErrOutputIncomplete", snap.Phase, snap.OutputsVerified, err)
		}
	})

	// Case 3: fake text stub masquerading as bzImage fails with ErrInvalidArtifact.
	t.Run("fake-bzimage-stub", func(t *testing.T) {
		base := newWholeBuildHandler(false)
		rt := newScriptedSandboxRuntime(func(ctx context.Context, req *forge_sandbox.StartRequest, inMounts map[string]string, outDir string) (int, string, error) {
			code, out, err := base(ctx, req, inMounts, outDir)
			if req.Spec.GetEnv()["SW_STEP"] == "assemble" && code == 0 {
				_ = writeFileRel(outDir, "images/bzImage", []byte("BZIMAGE:fake-text-stub-not-a-kernel"), 0o644)
			}
			return code, out, err
		})
		h := newBuildHarness(t, harnessOptions{runtime: rt})
		spec := seedParentWholeInputs(t, h, ts)
		matInputs, err := h.child.MaterializePinnedInputs(h.ctx, h.parentTB.WorldState, spec.Inputs, ts)
		if err != nil {
			t.Fatal(err)
		}
		plan, err := os_build.PlanWholeBuild(spec, "fake-img", h.child.Policy.ChildSpaceID, matInputs)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := h.runner.Submit(h.ctx, plan, spec.WorkspaceRevision, spec.InputDigest(), ts); err != nil {
			t.Fatal(err)
		}
		snap, err := h.runner.Wait(h.ctx, plan)
		if !errors.Is(err, os_build.ErrInvalidArtifact) || snap.Phase != os_build.PhaseFailed || snap.OutputsVerified {
			t.Fatalf("fake bzImage = (%s, verified=%v, err=%v), want failed/false/ErrInvalidArtifact", snap.Phase, snap.OutputsVerified, err)
		}
	})

	// Case 4: fake text stub masquerading as ELF fails with ErrInvalidArtifact.
	t.Run("fake-elf-stub", func(t *testing.T) {
		req := os_build.ImageRequirement{Path: "bin/busybox", Format: os_build.ImageFormatELF, MinBytes: 64}
		if err := req.ValidateHeader(256, []byte("not-an-elf-binary")); !errors.Is(err, os_build.ErrInvalidArtifact) {
			t.Fatalf("fake ELF err = %v, want ErrInvalidArtifact", err)
		}
		if err := req.ValidateHeader(256, makeTestELFBytes()); err != nil {
			t.Fatalf("valid ELF err = %v, want nil", err)
		}
	})
}

// TestSolveMakeFailurePreservesDeclaredLogAndBoundedTail verifies that when
// solve fails with a non-zero exit code (such as make olddefconfig failing),
// the declared solve.log output is preserved on the Execution, readable from
// TaskSnapshot.OutputRefs, partial resolved output_trees stay private, and
// TaskSnapshot.LogTail / RunSnapshot.FailureLogTail expose a bounded tail
// containing the actual failing command diagnostic.
func TestSolveMakeFailurePreservesDeclaredLogAndBoundedTail(t *testing.T) {
	// Simulate a large (>8 KiB) make olddefconfig failure log written to /tmp/out/solve.log.
	ts := time.Unix(1700000000, 0).UTC()
	var logBuilder strings.Builder
	for i := 0; i < 160; i++ {
		logBuilder.WriteString("make[1]: entering support/kconfig line padding for bounded tail check\n")
	}
	const sentinelErr = "make: *** [Makefile:1042: olddefconfig] Error 2: BR2_BROKEN_SYMBOL_TEST"
	logBuilder.WriteString(sentinelErr + "\n")
	fullFailLog := logBuilder.String()

	rt := newScriptedSandboxRuntime(func(_ context.Context, req *forge_sandbox.StartRequest, _ map[string]string, outDir string) (int, string, error) {
		if req.Spec.GetEnv()["SW_STEP"] == "solve" {
			_ = writeFileRel(outDir, "resolved/partial.config", []byte("partial"), 0o644)
			_ = writeFileRel(outDir, "solve.log", []byte(fullFailLog), 0o644)
			return 2, sentinelErr + "\n", nil
		}
		return 0, "", nil
	})
	h := newBuildHarness(t, harnessOptions{runtime: rt})
	spec := seedParentWholeInputs(t, h, ts)
	matInputs, err := h.child.MaterializePinnedInputs(h.ctx, h.parentTB.WorldState, spec.Inputs, ts)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := os_build.PlanWholeBuild(spec, "solve-make-fail", h.child.Policy.ChildSpaceID, matInputs)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.runner.Submit(h.ctx, plan, spec.WorkspaceRevision, spec.InputDigest(), ts); err != nil {
		t.Fatal(err)
	}

	// Wait must fail cleanly while preserving solve.log and exposing its bounded tail.
	snap, err := h.runner.Wait(h.ctx, plan)
	if !errors.Is(err, os_build.ErrBuildFailed) || snap.Phase != os_build.PhaseFailed || snap.OutputsVerified {
		t.Fatalf("solve make failure = (%s, verified=%v, err=%v), want failed/false/ErrBuildFailed", snap.Phase, snap.OutputsVerified, err)
	}
	solveTask := snap.Tasks["solve"]
	if solveTask == nil || !solveTask.Failed {
		t.Fatalf("expected solve task failed, got %+v", solveTask)
	}
	if _, leaked := solveTask.OutputRefs["resolved"]; leaked {
		t.Fatal("partial resolved output_tree leaked on non-zero solve exit")
	}
	logRef := solveTask.OutputRefs["solve.log"]
	if logRef == nil || logRef.GetEmpty() {
		t.Fatalf("declared solve.log output missing on failed solve: %+v", solveTask.OutputRefs)
	}
	rawLog, err := os_build.ReadBlockOutput(h.ctx, h.childTB.WorldState, logRef)
	if err != nil {
		t.Fatalf("read declared solve.log block: %v", err)
	}
	if string(rawLog) != fullFailLog {
		t.Fatalf("declared solve.log length = %d, want %d", len(rawLog), len(fullFailLog))
	}
	if len(solveTask.LogTail) == 0 || len(solveTask.LogTail) > os_build.MaxLogTailBytes {
		t.Fatalf("solveTask.LogTail length = %d, want 1..%d", len(solveTask.LogTail), os_build.MaxLogTailBytes)
	}
	if !strings.HasPrefix(solveTask.LogTail, "...(truncated)\n") || !strings.Contains(solveTask.LogTail, sentinelErr) {
		t.Fatalf("solveTask.LogTail missing truncation marker or make error: %q", solveTask.LogTail)
	}
	if snap.FailureLogTail != solveTask.LogTail {
		t.Fatalf("RunSnapshot.FailureLogTail != solveTask.LogTail")
	}
}

// TestDefaultPlanScriptsDeclareLogsAndKernelConfig verifies that default native
// solve, compile, package, and assemble targets declare .log outputs, never
// redirect olddefconfig to a discarded work file, and wire pinned linux.config
// into Buildroot make in solve, compile, and per-package builds.
func TestDefaultPlanScriptsDeclareLogsAndKernelConfig(t *testing.T) {
	// Plan a default whole build without test entrypoint overrides.
	ts := time.Unix(1700000000, 0).UTC()
	h := newBuildHarness(t, harnessOptions{runtime: newScriptedSandboxRuntime(newWholeBuildHandler(false))})
	spec := seedParentWholeInputs(t, h, ts)
	matInputs, err := h.child.MaterializePinnedInputs(h.ctx, h.parentTB.WorldState, spec.Inputs, ts)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := os_build.PlanWholeBuild(spec, "inspect-defaults", h.child.Policy.ChildSpaceID, matInputs)
	if err != nil {
		t.Fatal(err)
	}

	// Decode solve and compile configs and verify declared logs and kernel config wiring.
	decodeCfg := func(stepName string) *forge_lib_sandbox.Config {
		t.Helper()
		raw := plan.Targets[stepName].GetExec().GetController().GetConfig()
		cfg := &forge_lib_sandbox.Config{}
		if err := cfg.UnmarshalJSON(raw); err != nil {
			t.Fatalf("decode %s sandbox config: %v", stepName, err)
		}
		return cfg
	}
	solveCfg := decodeCfg("solve")
	if !slices.Contains(solveCfg.GetOutputs(), "solve.log") {
		t.Fatalf("solve outputs = %v, want solve.log declared", solveCfg.GetOutputs())
	}
	solveScript := strings.Join(solveCfg.GetSpec().GetArgs(), " ")
	if strings.Contains(solveScript, "/tmp/work/olddefconfig.log") {
		t.Fatal("solve script still redirects olddefconfig to discarded /tmp/work/olddefconfig.log")
	}
	if !strings.Contains(solveScript, "/tmp/out/solve.log") || !strings.Contains(solveScript, "BR2_LINUX_KERNEL_CUSTOM_CONFIG_FILE=/tmp/work/linux.config") {
		t.Fatal("solve script must log to /tmp/out/solve.log and wire linux.config")
	}
	compileCfg := decodeCfg("compile")
	if !slices.Contains(compileCfg.GetOutputs(), "build.log") {
		t.Fatalf("compile outputs = %v, want build.log declared", compileCfg.GetOutputs())
	}
	compileScript := strings.Join(compileCfg.GetSpec().GetArgs(), " ")
	for _, want := range []string{
		"/tmp/in/resolved/linux.config",
		"BR2_LINUX_KERNEL_USE_DEFCONFIG=",
		"BR2_LINUX_KERNEL_USE_ARCH_DEFAULT_CONFIG=",
		"BR2_LINUX_KERNEL_USE_CUSTOM_CONFIG=y",
		"BR2_LINUX_KERNEL_CUSTOM_CONFIG_FILE=/tmp/work/linux.config",
		"/tmp/out/build.log",
	} {
		if !strings.Contains(compileScript, want) {
			t.Fatalf("compile script missing %q", want)
		}
	}
	assembleCfg := decodeCfg("assemble")
	if !slices.Contains(assembleCfg.GetOutputs(), "assemble.log") {
		t.Fatalf("assemble outputs = %v, want assemble.log declared", assembleCfg.GetOutputs())
	}

	// Verify graph package and assemble defaults also wire linux.config and logs.
	pins := &os_build_showinfo.BuildPins{
		GlobalConfigDigest:   spec.CombinedConfigDigest(),
		BuildrootRevision:    spec.BuildrootRevision,
		SkiffOSRevision:      spec.SkiffOSRevision,
		ContainerImageDigest: spec.ToolRoot.Digest,
		BuildEnvDigest:       spec.BuildEnvDigest,
		ResolverVersion:      spec.ResolverVersion,
	}
	graph, err := os_build_showinfo.ParseShowInfo(makeValidTestShowInfoJSON(), pins)
	if err != nil {
		t.Fatal(err)
	}
	graphSpec := *spec
	graphSpec.Mode = os_build.BuildModeGraph
	graphSpec.RequiredOutputs = []string{"manifest.json"}
	graphSpec.RequiredImages = nil
	graphPlan, err := os_build.PlanGraphBuild(&graphSpec, "inspect-graph-defaults", h.child.Policy.ChildSpaceID, matInputs, graph, nil, nil, os_build.GraphPlanOptions{})
	if err != nil {
		t.Fatal(err)
	}
	pkgCfg := &forge_lib_sandbox.Config{}
	if err := pkgCfg.UnmarshalJSON(graphPlan.Targets["pkg-busybox"].GetExec().GetController().GetConfig()); err != nil {
		t.Fatal(err)
	}
	pkgScript := strings.Join(pkgCfg.GetSpec().GetArgs(), " ")
	if !strings.Contains(pkgScript, `BR2_LINUX_KERNEL_CUSTOM_CONFIG_FILE="$WORK_ROOT/linux.config"`) || !slices.Contains(pkgCfg.GetOutputs(), "pkg.log") {
		t.Fatal("graph package script missing linux.config wiring or pkg.log output")
	}
}
