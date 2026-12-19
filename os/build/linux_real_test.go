//go:build linux

package os_build_test

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_block "github.com/s4wave/spacewave/db/unixfs/block"
	unixfs_block_fs "github.com/s4wave/spacewave/db/unixfs/block/fs"
	unixfs_iofs "github.com/s4wave/spacewave/db/unixfs/iofs"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	sandbox_bwrap "github.com/s4wave/spacewave/forge/sandbox/bwrap"
	os_build "github.com/s4wave/spacewave/os/build"
	os_build_showinfo "github.com/s4wave/spacewave/os/build/showinfo"
)

// testOnlyGraphPkgScript is a test-only package script used exclusively by
// TestRealBwrapGraphInvalidationMatrixLinux to exercise Forge invalidation and
// reuse inside real Linux bwrap without compiling 217 Buildroot packages.
const testOnlyGraphPkgScript = `set -eu
mkdir -p /tmp/work /tmp/out/pkg/packages
{
  printf 'pkg=%s\n' "$SW_PKG_NAME"
  printf 'version=%s\n' "$SW_PKG_VERSION"
  printf 'type=%s\n' "$SW_PKG_TYPE"
  printf 'input=%s\n' "$SW_PKG_INPUT_DIGEST"
  printf 'global=%s\n' "$SW_GLOBAL_CFG_DIGEST"
  if [ -d /tmp/in/deps ]; then
    for d in $(ls /tmp/in/deps | sort); do
      printf 'dep=%s:%s\n' "$d" "$(cat "/tmp/in/deps/$d/packages/$d.stamp" 2>/dev/null || echo present)"
    done
  fi
} > "/tmp/out/pkg/packages/$SW_PKG_NAME.stamp"
printf 'built %s %s\n' "$SW_PKG_NAME" "$SW_PKG_VERSION" > /tmp/out/pkg.log
`

// testOnlyGraphAssembleScript is a test-only assembly script used exclusively
// by TestRealBwrapGraphInvalidationMatrixLinux.
const testOnlyGraphAssembleScript = `set -eu
mkdir -p /tmp/work /tmp/out/images/packages
if [ -d /tmp/in/pkgs ]; then
  for d in $(ls /tmp/in/pkgs | sort -V); do
    if [ -d "/tmp/in/pkgs/$d/packages" ]; then
      cp -R "/tmp/in/pkgs/$d/packages/." /tmp/out/images/packages/
    fi
  done
fi
printf '{"board":"%s","graph_digest":"%s","packages":"%s"}\n' \
  "$SW_BOARD" "$SW_GRAPH_DIGEST" "$SW_PKG_ORDER" > /tmp/out/images/manifest.json
cp /tmp/out/images/manifest.json /tmp/out/manifest.json
`

// requireBwrapAndToolRoot skips unless bwrap is on PATH and SW_REAL_TOOLROOT
// points to an isolated non-root tool directory, verifies make --version inside
// that dedicated toolroot, and returns its digest-pinned ToolRoot.
func requireBwrapAndToolRoot(t *testing.T) *os_build.ToolRoot {
	// Require trusted system bwrap on PATH and an explicit non-root ToolRoot.
	t.Helper()
	bwrapBin, err := exec.LookPath("bwrap")
	if err != nil {
		t.Skip("requires Linux bwrap binary on PATH")
	}
	rootDir := strings.TrimSpace(os.Getenv("SW_REAL_TOOLROOT"))
	if rootDir == "" {
		t.Skip("set SW_REAL_TOOLROOT to a declared non-root tool root directory")
	}

	// Smoke-check that the dedicated toolroot runs make --version offline
	// without falling back to host "/".
	smokeCmd := exec.Command(
		bwrapBin,
		"--ro-bind", rootDir, "/",
		"--tmpfs", "/tmp",
		"--proc", "/proc",
		"--dev", "/dev",
		"--unshare-net",
		"--clearenv",
		"--setenv", "PATH", "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin",
		"--setenv", "LC_ALL", "C",
		"/bin/sh", "-ec", "make --version",
	)
	smokeOut, smokeErr := smokeCmd.CombinedOutput()
	if smokeErr != nil || !strings.Contains(string(smokeOut), "GNU Make") {
		t.Fatalf("dedicated toolroot %q failed make --version smoke: %v\n%s", rootDir, smokeErr, string(smokeOut))
	}

	digest, err := os_build.ComputeToolRootDigest(rootDir)
	if err != nil {
		t.Fatalf("compute tool root digest for %q: %v", rootDir, err)
	}
	return &os_build.ToolRoot{HostPath: rootDir, Digest: digest}
}

// TestRealBwrapWholeBuildLifecycleLinux executes Acceptance 2 inside real Linux
// Bubblewrap bound to an isolated non-root ToolRoot (never host "/"), proving
// UnixFS round-trip, zero-pass cache hit, promotion, fake JSON refusal, missing
// image refusal, failed compile privacy, PolicyConsent denial, and cancellation.
func TestRealBwrapWholeBuildLifecycleLinux(t *testing.T) {
	// Initialize trusted system bwrap runtime and digest-verified non-root ToolRoot.
	toolRoot := requireBwrapAndToolRoot(t)
	ts := time.Unix(1700000000, 0).UTC()
	h := newBuildHarness(t, harnessOptions{runtime: sandbox_bwrap.NewRuntime("", nil)})
	spec := seedParentWholeInputs(t, h, ts)
	spec.ToolRoot = toolRoot
	spec.RequiredOutputs = []string{"bzImage", "rootfs.cpio", "manifest.json"}
	spec.RequiredImages = []os_build.ImageRequirement{
		{Path: "bzImage", Format: os_build.ImageFormatLinuxBzImage, MinBytes: 1024},
		{Path: "rootfs.cpio", Format: os_build.ImageFormatArchive, MinBytes: 64},
	}

	// Store real binary fixtures and real Buildroot show-info metadata in parent
	// Space so test-only bwrap steps never synthesize fake headers or stubs.
	bzBytes := makeTestBzImageBytes([]byte("real-bwrap-test"))
	cpioBytes := makeTestCpioBytes()
	showInfoBytes := makeValidTestShowInfoJSON()
	artRef, err := os_build.StoreBytesMapAsUnixFS(h.ctx, h.parentTB.Engine, "os/fixture/cfg", map[string][]byte{
		"buildroot.config": []byte("BR2_x86_64=y\nBR2_PACKAGE_BUSYBOX=y\n"),
		"linux.config":     []byte("CONFIG_WIREGUARD=m\n"),
		"show-info.json":   showInfoBytes,
		"bzImage.bin":      bzBytes,
		"rootfs.cpio":      cpioBytes,
	}, ts)
	if err != nil {
		t.Fatal(err)
	}
	spec.Inputs[1].RootRef = artRef
	spec.SolveEntrypoint = []string{"/bin/sh", "-ec", `
mkdir -p /tmp/work /tmp/out/resolved
cp /tmp/in/cfg/buildroot.config /tmp/out/resolved/buildroot.config
cp /tmp/in/cfg/show-info.json /tmp/out/show-info.json
`}
	spec.CompileEntrypoint = []string{"/bin/sh", "-ec", `
mkdir -p /tmp/work /tmp/out/built
cp /tmp/in/cfg/bzImage.bin /tmp/out/built/bzImage
cp /tmp/in/cfg/rootfs.cpio /tmp/out/built/rootfs.cpio
printf 'real bwrap compile ok\n' > /tmp/out/build.log
`}
	spec.AssembleEntrypoint = []string{"/bin/sh", "-ec", `
mkdir -p /tmp/work /tmp/out/images
cp /tmp/in/built/bzImage /tmp/out/images/bzImage
cp /tmp/in/built/rootfs.cpio /tmp/out/images/rootfs.cpio
printf '{"board":"%s","runtime":"bwrap"}\n' "$SW_BOARD" > /tmp/out/images/manifest.json
cp /tmp/out/images/manifest.json /tmp/out/manifest.json
`}

	// Materialize pinned inputs, run whole build, verify outputs + promotion + zero-pass cache hit.
	matInputs, err := h.child.MaterializePinnedInputs(h.ctx, h.parentTB.WorldState, spec.Inputs, ts)
	if err != nil {
		t.Fatal(err)
	}
	plan1, err := os_build.PlanWholeBuild(spec, "bwrap-whole-1", h.child.Policy.ChildSpaceID, matInputs)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.runner.Submit(h.ctx, plan1, spec.WorkspaceRevision, spec.InputDigest(), ts); err != nil {
		t.Fatal(err)
	}
	snap1, err := h.runner.Wait(h.ctx, plan1)
	if err != nil {
		t.Fatalf("real bwrap run-1 failed: %v (snap=%+v)", err, snap1)
	}
	if snap1.Phase != os_build.PhaseSucceeded || !snap1.OutputsVerified {
		t.Fatalf("run-1 phase=%s verified=%v", snap1.Phase, snap1.OutputsVerified)
	}
	img1 := snap1.Artifacts["images"]
	promotedRef, err := h.child.PromoteVerifiedOutputs(h.ctx, h.parentTB.Engine, snap1, "images", "os/artifacts/qemu-x64", ts)
	if err != nil {
		t.Fatalf("promote real bwrap outputs: %v", err)
	}
	promotedManifest, err := os_build.InspectUnixFSTree(h.ctx, h.parentTB.WorldState, "images", promotedRef)
	if err != nil {
		t.Fatal(err)
	}
	if promotedManifest.Digest != img1.Digest {
		t.Fatalf("promoted digest %s != %s", promotedManifest.Digest, img1.Digest)
	}

	// Repeat with identical inputs and verify real Forge zero-pass cache hit.
	plan2, err := os_build.PlanWholeBuild(spec, "bwrap-whole-2-cached", h.child.Policy.ChildSpaceID, matInputs)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.runner.Submit(h.ctx, plan2, spec.WorkspaceRevision, spec.InputDigest(), ts); err != nil {
		t.Fatal(err)
	}
	snap2, err := h.runner.Wait(h.ctx, plan2)
	if err != nil {
		t.Fatalf("real bwrap run-2 failed: %v", err)
	}
	for _, stepName := range plan2.Order {
		tsSnap := snap2.Tasks[stepName]
		if tsSnap.CachedFromTask == "" || tsSnap.PassCount != 0 {
			t.Fatalf("step %s cachedFrom=%q passes=%d, want zero-pass cache hit", stepName, tsSnap.CachedFromTask, tsSnap.PassCount)
		}
	}

	// Negative check 1 in real bwrap: fake show-info.json is rejected with ErrInvalidShowInfo.
	fakeShowInfoSpec := *spec
	fakeShowInfoSpec.WorkspaceRevision = 2
	fakeShowInfoSpec.SolveEntrypoint = []string{"/bin/sh", "-ec", `
mkdir -p /tmp/out/resolved
cp /tmp/in/cfg/buildroot.config /tmp/out/resolved/buildroot.config
printf '{"busybox":{"type":"target","version":"1.38.0"}}\n' > /tmp/out/show-info.json
`}
	fakeSIPlan, err := os_build.PlanWholeBuild(&fakeShowInfoSpec, "bwrap-fake-si", h.child.Policy.ChildSpaceID, matInputs)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.runner.Submit(h.ctx, fakeSIPlan, fakeShowInfoSpec.WorkspaceRevision, fakeShowInfoSpec.InputDigest(), ts); err != nil {
		t.Fatal(err)
	}
	fakeSISnap, err := h.runner.Wait(h.ctx, fakeSIPlan)
	if !errors.Is(err, os_build.ErrInvalidShowInfo) || fakeSISnap.Phase != os_build.PhaseFailed || fakeSISnap.OutputsVerified {
		t.Fatalf("real bwrap fake show-info = (%s, verified=%v, err=%v), want failed/false/ErrInvalidShowInfo", fakeSISnap.Phase, fakeSISnap.OutputsVerified, err)
	}

	// Negative check 2 in real bwrap: missing actual image is rejected with ErrOutputIncomplete.
	missingImgSpec := *spec
	missingImgSpec.WorkspaceRevision = 3
	missingImgSpec.RequiredOutputs = nil
	missingImgSpec.AssembleEntrypoint = []string{"/bin/sh", "-ec", `
mkdir -p /tmp/out/images
cp /tmp/in/built/rootfs.cpio /tmp/out/images/rootfs.cpio
printf '{"board":"%s"}\n' "$SW_BOARD" > /tmp/out/images/manifest.json
cp /tmp/out/images/manifest.json /tmp/out/manifest.json
`}
	missingImgPlan, err := os_build.PlanWholeBuild(&missingImgSpec, "bwrap-missing-img", h.child.Policy.ChildSpaceID, matInputs)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.runner.Submit(h.ctx, missingImgPlan, missingImgSpec.WorkspaceRevision, missingImgSpec.InputDigest(), ts); err != nil {
		t.Fatal(err)
	}
	missingImgSnap, err := h.runner.Wait(h.ctx, missingImgPlan)
	if !errors.Is(err, os_build.ErrOutputIncomplete) || missingImgSnap.Phase != os_build.PhaseFailed || missingImgSnap.OutputsVerified {
		t.Fatalf("real bwrap missing image = (%s, verified=%v, err=%v), want failed/false/ErrOutputIncomplete", missingImgSnap.Phase, missingImgSnap.OutputsVerified, err)
	}

	// Negative check 3 in real bwrap: failed compile keeps output_trees private.
	failSpec := *spec
	failSpec.WorkspaceRevision = 4
	failSpec.CompileEntrypoint = []string{"/bin/sh", "-ec", `
mkdir -p /tmp/out/built
printf 'partial-binary\n' > /tmp/out/built/partial.o
printf 'real compiler error at line 42\n' > /tmp/out/build.log
printf 'real compiler error at line 42\n' >&2
exit 2
`}
	failPlan, err := os_build.PlanWholeBuild(&failSpec, "bwrap-whole-fail", h.child.Policy.ChildSpaceID, matInputs)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.runner.Submit(h.ctx, failPlan, failSpec.WorkspaceRevision, failSpec.InputDigest(), ts); err != nil {
		t.Fatal(err)
	}
	failSnap, err := h.runner.Wait(h.ctx, failPlan)
	if !errors.Is(err, os_build.ErrBuildFailed) || failSnap.Phase != os_build.PhaseFailed || failSnap.OutputsVerified {
		t.Fatalf("fail compile = (%s, verified=%v, err=%v)", failSnap.Phase, failSnap.OutputsVerified, err)
	}
	if _, leaked := failSnap.Tasks["compile"].OutputRefs["built"]; leaked {
		t.Fatal("real bwrap leaked partial built output_tree on non-zero exit")
	}

	// Negative check 4 in real bwrap: PolicyConsent denial fails closed.
	deniedH := newBuildHarness(t, harnessOptions{
		runtime: sandbox_bwrap.NewRuntime("", denyConsent{}),
		consent: denyConsent{},
	})
	deniedSpec := seedParentWholeInputs(t, deniedH, ts)
	deniedSpec.ToolRoot = toolRoot
	deniedMat, err := deniedH.child.MaterializePinnedInputs(deniedH.ctx, deniedH.parentTB.WorldState, deniedSpec.Inputs, ts)
	if err != nil {
		t.Fatal(err)
	}
	deniedPlan, err := os_build.PlanWholeBuild(deniedSpec, "bwrap-denied", deniedH.child.Policy.ChildSpaceID, deniedMat)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := deniedH.runner.Submit(deniedH.ctx, deniedPlan, deniedSpec.WorkspaceRevision, deniedSpec.InputDigest(), ts); err != nil {
		t.Fatal(err)
	}
	deniedSnap, err := deniedH.runner.Wait(deniedH.ctx, deniedPlan)
	if !errors.Is(err, os_build.ErrAccessDenied) || deniedSnap.Phase != os_build.PhaseAccessDenied {
		t.Fatalf("denied real bwrap = (%s, %v), want access_denied/ErrAccessDenied", deniedSnap.Phase, err)
	}

	// Negative check 5 in real bwrap: cancellation drains an active process cleanly.
	cancelSpec := *spec
	cancelSpec.WorkspaceRevision = 5
	cancelSpec.SolveEntrypoint = []string{"/bin/sh", "-ec", "sleep 30"}
	cancelPlan, err := os_build.PlanWholeBuild(&cancelSpec, "bwrap-cancel", h.child.Policy.ChildSpaceID, matInputs)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.runner.Submit(h.ctx, cancelPlan, cancelSpec.WorkspaceRevision, cancelSpec.InputDigest(), ts); err != nil {
		t.Fatal(err)
	}
	cancelSnap, err := h.runner.Cancel(h.ctx, cancelPlan, "cancel real bwrap")
	if !errors.Is(err, os_build.ErrBuildCanceled) || cancelSnap.Phase != os_build.PhaseCanceled {
		t.Fatalf("cancel real bwrap = (%s, %v), want canceled/ErrBuildCanceled", cancelSnap.Phase, err)
	}

	// Negative check 6 in real bwrap: default nativeWholeSolveScript failing on
	// make olddefconfig preserves solve.log as a declared output and exposes its
	// bounded tail on TaskSnapshot and RunSnapshot.
	t.Run("native-make-olddefconfig-failure", func(t *testing.T) {
		failH := newBuildHarness(t, harnessOptions{
			runtime: sandbox_bwrap.NewRuntime("", nil),
			policy: &os_build.ChildSpacePolicy{
				ChildSpaceID:        "child-space-fixture-make-fail",
				ParentSpaceID:       "01testfixtureosbuild000001",
				ReadInputs:          map[string]struct{}{"os/fixture/br-fail": {}, "os/fixture/cfg-fail": {}},
				WriteOutputPrefixes: []string{"forge/job/os-"},
				AllowedBackends:     map[string]struct{}{forge_sandbox.BackendBwrap: {}},
				PromoteTargets:      map[string]struct{}{"os/artifacts/qemu-x64": {}},
			},
		})
		const makeErrMarker = "MAKE_OLDDEFCONFIG_FAIL_MARKER_7391"
		brFailRef, err := os_build.StoreBytesMapAsUnixFS(failH.ctx, failH.parentTB.Engine, "os/fixture/br-fail", map[string][]byte{
			"Makefile": []byte("olddefconfig:\n\t@echo '" + makeErrMarker + "' >&2\n\t@exit 2\n"),
		}, ts)
		if err != nil {
			t.Fatal(err)
		}
		cfgFailRef, err := os_build.StoreBytesMapAsUnixFS(failH.ctx, failH.parentTB.Engine, "os/fixture/cfg-fail", map[string][]byte{
			"buildroot.config": []byte("BR2_x86_64=y\n"),
		}, ts)
		if err != nil {
			t.Fatal(err)
		}
		failMakeSpec := &os_build.BuildSpec{
			WorkspaceKey:          "os/workspace/fixture-fail",
			WorkspaceRevision:     1,
			Board:                 "intel/x64",
			Layers:                []string{"intel/x64"},
			Mode:                  os_build.BuildModeWhole,
			SpaceID:               "01testfixtureosbuild000001",
			ToolRoot:              toolRoot,
			BuildrootRevision:     "fixture-br-fail",
			BuildrootConfigDigest: "sha256-fail-cfg",
			ContainerImageDigest:  toolRoot.Digest,
			BuildEnvDigest:        "fixture-env",
			ResolverVersion:       "v1",
			Reproducible:          true,
			RequiredOutputs:       []string{"bin/busybox"},
			RequiredImages: []os_build.ImageRequirement{
				{Path: "bin/busybox", Format: os_build.ImageFormatELF, MinBytes: 64},
			},
			Inputs: []os_build.PinnedInput{
				{Name: "buildroot", SourceKey: "os/fixture/br-fail", RootRef: brFailRef, Digest: "br-fail-1"},
				{Name: "cfg", SourceKey: "os/fixture/cfg-fail", RootRef: cfgFailRef, Digest: "cfg-fail-1"},
			},
		}
		failMat, err := failH.child.MaterializePinnedInputs(failH.ctx, failH.parentTB.WorldState, failMakeSpec.Inputs, ts)
		if err != nil {
			t.Fatal(err)
		}
		failPlan, err := os_build.PlanWholeBuild(failMakeSpec, "bwrap-make-fail", failH.child.Policy.ChildSpaceID, failMat)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := failH.runner.Submit(failH.ctx, failPlan, failMakeSpec.WorkspaceRevision, failMakeSpec.InputDigest(), ts); err != nil {
			t.Fatal(err)
		}
		failSnap, err := failH.runner.Wait(failH.ctx, failPlan)
		if !errors.Is(err, os_build.ErrBuildFailed) || failSnap.Phase != os_build.PhaseFailed || failSnap.OutputsVerified {
			t.Fatalf("native make fail = (%s, verified=%v, err=%v), want failed/false/ErrBuildFailed", failSnap.Phase, failSnap.OutputsVerified, err)
		}
		solveSnap := failSnap.Tasks["solve"]
		if solveSnap == nil || solveSnap.OutputRefs["solve.log"] == nil {
			t.Fatalf("expected declared solve.log preserved on make failure, got %+v", solveSnap)
		}
		if !strings.Contains(solveSnap.LogTail, makeErrMarker) || !strings.Contains(failSnap.FailureLogTail, makeErrMarker) {
			t.Fatalf("make error marker missing from LogTail=%q FailureLogTail=%q", solveSnap.LogTail, failSnap.FailureLogTail)
		}
	})

	// Native default script check in real bwrap: verify PlanWholeBuild's default
	// solve + compile + assemble scripts consume pinned linux.config during compile.
	t.Run("native-compile-consumes-linux-config", func(t *testing.T) {
		kH := newBuildHarness(t, harnessOptions{
			runtime: sandbox_bwrap.NewRuntime("", nil),
			policy: &os_build.ChildSpacePolicy{
				ChildSpaceID:        "child-space-fixture-kcfg",
				ParentSpaceID:       "01testfixtureosbuild000001",
				ReadInputs:          map[string]struct{}{"os/fixture/br-kcfg": {}, "os/fixture/cfg-kcfg": {}},
				WriteOutputPrefixes: []string{"forge/job/os-"},
				AllowedBackends:     map[string]struct{}{forge_sandbox.BackendBwrap: {}},
				PromoteTargets:      map[string]struct{}{"os/artifacts/qemu-x64": {}},
			},
		})
		const kernelCfgBody = "CONFIG_SPACEWAVE_KERNEL_SENTINEL=y\n"
		makefile := strings.Join([]string{
			"olddefconfig:",
			"\t@test \"$(BR2_LINUX_KERNEL_USE_CUSTOM_CONFIG)\" = \"y\"",
			"\t@grep -q 'CONFIG_SPACEWAVE_KERNEL_SENTINEL=y' \"$(BR2_LINUX_KERNEL_CUSTOM_CONFIG_FILE)\"",
			"show-info:",
			"\t@cat show-info.fixture.json",
			"all:",
			"\t@test \"$(BR2_LINUX_KERNEL_USE_CUSTOM_CONFIG)\" = \"y\"",
			"\t@test -z \"$(BR2_LINUX_KERNEL_USE_DEFCONFIG)\"",
			"\t@grep -q 'CONFIG_SPACEWAVE_KERNEL_SENTINEL=y' \"$(BR2_LINUX_KERNEL_CUSTOM_CONFIG_FILE)\"",
			"\t@mkdir -p \"$(O)/images\"",
			"\t@printf '\\177ELF\\002\\001\\001\\000' > \"$(O)/images/kernel.elf\"",
			"\t@dd if=/dev/zero bs=1 count=128 >> \"$(O)/images/kernel.elf\" 2>/dev/null",
			"",
		}, "\n")
		brRef, err := os_build.StoreBytesMapAsUnixFS(kH.ctx, kH.parentTB.Engine, "os/fixture/br-kcfg", map[string][]byte{
			"Makefile":               []byte(makefile),
			"show-info.fixture.json": makeValidTestShowInfoJSON(),
		}, ts)
		if err != nil {
			t.Fatal(err)
		}
		cfgRef, err := os_build.StoreBytesMapAsUnixFS(kH.ctx, kH.parentTB.Engine, "os/fixture/cfg-kcfg", map[string][]byte{
			"buildroot.config": []byte("BR2_x86_64=y\nBR2_LINUX_KERNEL=y\nBR2_LINUX_KERNEL_USE_DEFCONFIG=y\n"),
			"linux.config":     []byte(kernelCfgBody),
		}, ts)
		if err != nil {
			t.Fatal(err)
		}
		kSpec := &os_build.BuildSpec{
			WorkspaceKey:          "os/workspace/fixture-kcfg",
			WorkspaceRevision:     1,
			Board:                 "intel/x64",
			Layers:                []string{"intel/x64"},
			Mode:                  os_build.BuildModeWhole,
			SpaceID:               "01testfixtureosbuild000001",
			ToolRoot:              toolRoot,
			BuildrootRevision:     "fixture-br-kcfg",
			BuildrootConfigDigest: "sha256-br-kcfg",
			LinuxConfigDigest:     "sha256-linux-kcfg",
			ContainerImageDigest:  toolRoot.Digest,
			BuildEnvDigest:        "fixture-env",
			ResolverVersion:       "v1",
			Reproducible:          true,
			RequiredOutputs:       []string{"kernel.elf", "SHA256SUMS", "manifest.json"},
			RequiredImages: []os_build.ImageRequirement{
				{Path: "kernel.elf", Format: os_build.ImageFormatELF, MinBytes: 64},
			},
			Inputs: []os_build.PinnedInput{
				{Name: "buildroot", SourceKey: "os/fixture/br-kcfg", RootRef: brRef, Digest: "br-kcfg-1"},
				{Name: "cfg", SourceKey: "os/fixture/cfg-kcfg", RootRef: cfgRef, Digest: "cfg-kcfg-1"},
			},
		}
		kMat, err := kH.child.MaterializePinnedInputs(kH.ctx, kH.parentTB.WorldState, kSpec.Inputs, ts)
		if err != nil {
			t.Fatal(err)
		}
		kPlan, err := os_build.PlanWholeBuild(kSpec, "bwrap-kcfg", kH.child.Policy.ChildSpaceID, kMat)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := kH.runner.Submit(kH.ctx, kPlan, kSpec.WorkspaceRevision, kSpec.InputDigest(), ts); err != nil {
			t.Fatal(err)
		}
		kSnap, err := kH.runner.Wait(kH.ctx, kPlan)
		if err != nil || kSnap.Phase != os_build.PhaseSucceeded || !kSnap.OutputsVerified {
			t.Fatalf("native compile linux.config test failed: phase=%s verified=%v err=%v logTail=%q", kSnap.Phase, kSnap.OutputsVerified, err, kSnap.FailureLogTail)
		}
	})
}

// TestRealBwrapGraphInvalidationMatrixLinux executes Acceptance 3's full
// invalidation matrix inside real Linux Bubblewrap bound to an isolated non-root
// ToolRoot.
func TestRealBwrapGraphInvalidationMatrixLinux(t *testing.T) {
	// Set up trusted system bwrap runtime and digest-verified non-root ToolRoot.
	toolRoot := requireBwrapAndToolRoot(t)
	ts := time.Unix(1700000000, 0).UTC()
	h := newBuildHarness(t, harnessOptions{runtime: sandbox_bwrap.NewRuntime("", nil)})
	spec := seedParentWholeInputs(t, h, ts)
	spec.Mode = os_build.BuildModeGraph
	spec.ToolRoot = toolRoot
	spec.RequiredOutputs = []string{"manifest.json", "packages/busybox.stamp"}
	spec.RequiredImages = nil
	spec.PackageEntrypoint = []string{"/bin/sh", "-ec", testOnlyGraphPkgScript}
	spec.AssembleEntrypoint = []string{"/bin/sh", "-ec", testOnlyGraphAssembleScript}
	matInputs, err := h.child.MaterializePinnedInputs(h.ctx, h.parentTB.WorldState, spec.Inputs, ts)
	if err != nil {
		t.Fatal(err)
	}
	makePins := func(globalCfg, bbPatch string) *os_build_showinfo.BuildPins {
		return &os_build_showinfo.BuildPins{
			GlobalConfigDigest:   globalCfg,
			BuildrootRevision:    spec.BuildrootRevision,
			SkiffOSRevision:      spec.SkiffOSRevision,
			ContainerImageDigest: toolRoot.Digest,
			BuildEnvDigest:       spec.BuildEnvDigest,
			ResolverVersion:      spec.ResolverVersion,
			PatchDigests:         map[string]string{"package/busybox/0001-fix.patch": bbPatch},
		}
	}

	// Run BusyBox subgraph, then full graph, leaf edit, library bump, global edit, and removal.
	g1, err := os_build_showinfo.ParseShowInfo([]byte(sampleShowInfoV1), makePins("g-cfg-1", "bb-p1"))
	if err != nil {
		t.Fatal(err)
	}
	bbSub, err := g1.Subgraph([]string{"busybox"})
	if err != nil {
		t.Fatal(err)
	}
	runGraph := func(runID string, g, prev *os_build_showinfo.PackageGraph, cache map[string]os_build_showinfo.CachedArtifact, wantReuse, wantBuild int) (*os_build.Plan, *os_build.RunSnapshot) {
		p, err := os_build.PlanGraphBuild(spec, runID, h.child.Policy.ChildSpaceID, matInputs, g, prev, cache, os_build.GraphPlanOptions{})
		if err != nil {
			t.Fatalf("%s plan: %v", runID, err)
		}
		if p.Preview.ReuseCount != wantReuse || p.Preview.BuildCount != wantBuild {
			t.Fatalf("%s preview reuse=%d build=%d, want %d/%d", runID, p.Preview.ReuseCount, p.Preview.BuildCount, wantReuse, wantBuild)
		}
		if _, err := h.runner.Submit(h.ctx, p, spec.WorkspaceRevision, spec.InputDigest(), ts); err != nil {
			t.Fatalf("%s submit: %v", runID, err)
		}
		s, err := h.runner.Wait(h.ctx, p)
		if err != nil {
			t.Fatalf("%s wait: %v (snap=%+v)", runID, err, s)
		}
		audit, err := os_build.AuditGraphRun(p, s)
		if err != nil {
			t.Fatalf("%s audit: %v", runID, err)
		}
		if audit.ReusedCount != wantReuse || audit.CompiledCount != wantBuild {
			t.Fatalf("%s audit reused=%d compiled=%d, want %d/%d", runID, audit.ReusedCount, audit.CompiledCount, wantReuse, wantBuild)
		}
		return p, s
	}

	pSub, sSub := runGraph("bwrap-sub", bbSub, nil, nil, 0, 4)
	pFull, sFull := runGraph("bwrap-full", g1, bbSub, collectCacheFromSnapshot(pSub, sSub), 4, 3)

	gLeaf, err := os_build_showinfo.ParseShowInfo([]byte(sampleShowInfoV1), makePins("g-cfg-1", "bb-p2"))
	if err != nil {
		t.Fatal(err)
	}
	pLeaf, sLeaf := runGraph("bwrap-leaf", gLeaf, g1, collectCacheFromSnapshot(pFull, sFull), 6, 1)

	gLib, err := os_build_showinfo.ParseShowInfo([]byte(sampleShowInfoZlibBump), makePins("g-cfg-1", "bb-p2"))
	if err != nil {
		t.Fatal(err)
	}
	pLib, sLib := runGraph("bwrap-lib", gLib, gLeaf, collectCacheFromSnapshot(pLeaf, sLeaf), 3, 4)

	gGlobal, err := os_build_showinfo.ParseShowInfo([]byte(sampleShowInfoZlibBump), makePins("g-cfg-2", "bb-p2"))
	if err != nil {
		t.Fatal(err)
	}
	pGlobal, sGlobal := runGraph("bwrap-global", gGlobal, gLib, collectCacheFromSnapshot(pLib, sLib), 0, 7)

	gRemoved, err := os_build_showinfo.ParseShowInfo([]byte(sampleShowInfoRemoved), makePins("g-cfg-2", "bb-p2"))
	if err != nil {
		t.Fatal(err)
	}
	_, sRemoved := runGraph("bwrap-removed", gRemoved, gGlobal, collectCacheFromSnapshot(pGlobal, sGlobal), 6, 0)
	if _, leaked := sRemoved.Artifacts["images"].FindEntry("packages/extra-tool.stamp"); leaked {
		t.Fatal("removed extra-tool leaked into real bwrap assembled images")
	}
}

// TestRealNativeMakeShowInfoAndBusyBoxLinux runs PlanWholeBuild's production
// native solve (real Buildroot make olddefconfig + make show-info) and real
// native BusyBox cross-compilation inside a Forge Bubblewrap sandbox bound to
// an isolated digest-verified ToolRoot (never host "/").
func TestRealNativeMakeShowInfoAndBusyBoxLinux(t *testing.T) {
	// Require isolated ToolRoot plus real Buildroot config and source paths.
	toolRoot := requireBwrapAndToolRoot(t)
	brDir := strings.TrimSpace(os.Getenv("SW_REAL_BUILDROOT_DIR"))
	brCfgPath := strings.TrimSpace(os.Getenv("SW_REAL_BUILDROOT_CONFIG"))
	bbSrcDir := strings.TrimSpace(os.Getenv("SW_REAL_BUSYBOX_SRC"))
	if brDir == "" || brCfgPath == "" || bbSrcDir == "" {
		t.Skip("set SW_REAL_TOOLROOT, SW_REAL_BUILDROOT_DIR, SW_REAL_BUILDROOT_CONFIG, SW_REAL_BUSYBOX_SRC")
	}
	cfgBytes, err := os.ReadFile(brCfgPath)
	if err != nil {
		t.Fatal(err)
	}
	cfgSum := sha256.Sum256(cfgBytes)
	cfgDigest := hex.EncodeToString(cfgSum[:])

	// Set up isolated parent/child Spaces and trusted system bwrap runtime.
	ts := time.Unix(1700000000, 0).UTC()
	h := newBuildHarness(t, harnessOptions{
		runtime: sandbox_bwrap.NewRuntime("", nil),
		policy: &os_build.ChildSpacePolicy{
			ChildSpaceID:        "child-space-fixture-native-make",
			ParentSpaceID:       "01testfixtureosbuild000001",
			ReadInputs:          map[string]struct{}{"os/fixture/cfg": {}, "os/fixture/busybox-src": {}},
			WriteOutputPrefixes: []string{"forge/job/os-"},
			AllowedBackends:     map[string]struct{}{forge_sandbox.BackendBwrap: {}},
			PromoteTargets:      map[string]struct{}{"os/artifacts/busybox-native": {}},
		},
	})
	cfgRef, err := os_build.StoreBytesMapAsUnixFS(h.ctx, h.parentTB.Engine, "os/fixture/cfg", map[string][]byte{
		"buildroot.config": cfgBytes,
	}, ts)
	if err != nil {
		t.Fatal(err)
	}
	bbSrcRef, err := os_build.StoreDirAsUnixFS(h.ctx, h.parentTB.Engine, "os/fixture/busybox-src", bbSrcDir, ts)
	if err != nil {
		t.Fatal(err)
	}

	// Build using PlanWholeBuild's unmodified production nativeWholeSolveScript
	// (SolveEntrypoint == nil) to run real native make olddefconfig + make
	// show-info against /opt/buildroot inside the digest-verified ToolRoot, then
	// cross-compile real BusyBox using Buildroot's /opt/toolchain cross-compiler.
	spec := &os_build.BuildSpec{
		WorkspaceKey:          "os/workspace/qemu-x64",
		WorkspaceRevision:     1,
		Board:                 "intel/x64",
		Layers:                []string{"intel/x64", "virt/qemu"},
		Mode:                  os_build.BuildModeWhole,
		SpaceID:               "01testfixtureosbuild000001",
		ToolRoot:              toolRoot,
		SkiffOSRevision:       "88fedcca73774216f34d75bb2b67a535f769c384",
		BuildrootRevision:     "d5e940f5f5dbe297d623ea54544ea8956068ea11",
		BuildrootConfigDigest: cfgDigest,
		ContainerImageDigest:  toolRoot.Digest,
		BuildEnvDigest:        "thumper-toolroot-bwrap",
		ResolverVersion:       "v1",
		Reproducible:          true,
		BuildJobs:             4,
		MilliCPU:              2000,
		MemoryBytes:           2 << 30,
		RequiredOutputs:       []string{"bin/busybox", "SHA256SUMS", "manifest.json"},
		RequiredImages: []os_build.ImageRequirement{
			{Path: "bin/busybox", Format: os_build.ImageFormatELF, MinBytes: 100000},
		},
		Inputs: []os_build.PinnedInput{
			{Name: "cfg", SourceKey: "os/fixture/cfg", RootRef: cfgRef, Digest: cfgDigest},
			{Name: "bbsrc", SourceKey: "os/fixture/busybox-src", RootRef: bbSrcRef, Digest: "real-busybox-1.38.0"},
		},
		CompileEntrypoint: []string{"/bin/sh", "-ec", `set -eu
mkdir -p /tmp/work/bb /tmp/out/built
cp -R /tmp/in/bbsrc/. /tmp/work/bb/
make -C /tmp/work/bb KCONFIG_NOTIMESTAMP=1 allnoconfig >/dev/null
sed -i 's/# CONFIG_STATIC is not set/CONFIG_STATIC=y/; s/# CONFIG_SH_IS_ASH is not set/CONFIG_SH_IS_ASH=y/; s/CONFIG_SH_IS_NONE=y/# CONFIG_SH_IS_NONE is not set/; s/# CONFIG_ASH is not set/CONFIG_ASH=y/; s/# CONFIG_ECHO is not set/CONFIG_ECHO=y/; s/# CONFIG_UNAME is not set/CONFIG_UNAME=y/; s/# CONFIG_POWEROFF is not set/CONFIG_POWEROFF=y/; s/# CONFIG_HALT is not set/CONFIG_HALT=y/; s/# CONFIG_INIT is not set/CONFIG_INIT=y/; s/# CONFIG_MOUNT is not set/CONFIG_MOUNT=y/' /tmp/work/bb/.config
yes "" | make -C /tmp/work/bb KCONFIG_NOTIMESTAMP=1 oldconfig >/dev/null
make -C /tmp/work/bb -j4 \
  CROSS_COMPILE=/opt/toolchain/bin/x86_64-buildroot-linux-gnu- \
  KBUILD_BUILD_TIMESTAMP="Thu Jan 01 00:00:00 UTC 1970" \
  KBUILD_BUILD_USER=spacewave \
  KBUILD_BUILD_HOST=forge \
  busybox > /tmp/out/build.log 2>&1
cp /tmp/work/bb/busybox /tmp/out/built/busybox
chmod 0755 /tmp/out/built/busybox
`},
		AssembleEntrypoint: []string{"/bin/sh", "-ec", `set -eu
mkdir -p /tmp/work /tmp/out/images/bin
cp /tmp/in/built/busybox /tmp/out/images/bin/busybox
chmod 0755 /tmp/out/images/bin/busybox
(cd /tmp/out/images && sha256sum bin/busybox > SHA256SUMS)
printf '{"board":"%s","toolroot_digest":"%s"}\n' "$SW_BOARD" "$SW_TOOLROOT_DIGEST" > /tmp/out/images/manifest.json
cp /tmp/out/images/manifest.json /tmp/out/manifest.json
`},
	}

	// Execute real native make show-info + real BusyBox compile inside isolated ToolRoot bwrap.
	matInputs, err := h.child.MaterializePinnedInputs(h.ctx, h.parentTB.WorldState, spec.Inputs, ts)
	if err != nil {
		t.Fatal(err)
	}
	plan1, err := os_build.PlanWholeBuild(spec, "native-real-1", h.child.Policy.ChildSpaceID, matInputs)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.runner.Submit(h.ctx, plan1, spec.WorkspaceRevision, spec.InputDigest(), ts); err != nil {
		t.Fatal(err)
	}
	snap1, err := h.runner.Wait(h.ctx, plan1)
	if err != nil {
		t.Fatalf("native make show-info + busybox failed: %v (solve=%v compile=%v)", err, snap1.Tasks["solve"].Logs, snap1.Tasks["compile"].Logs)
	}
	if snap1.Phase != os_build.PhaseSucceeded || !snap1.OutputsVerified {
		t.Fatalf("native real phase=%s verified=%v", snap1.Phase, snap1.OutputsVerified)
	}

	// Confirm the real show-info.json emitted by native make show-info parsed >100 packages.
	rawSI, err := os_build.ReadBlockOutput(h.ctx, h.child.WorldState, snap1.Tasks["solve"].OutputRefs["show-info.json"])
	if err != nil {
		t.Fatalf("read native show-info.json: %v", err)
	}
	graph, err := os_build.ValidateRealShowInfo(rawSI, plan1.ShowInfoPins)
	if err != nil {
		t.Fatalf("validate native show-info.json: %v", err)
	}
	if len(graph.Order) < 100 {
		t.Fatalf("expected >100 packages from native make show-info, got %d", len(graph.Order))
	}
	bbEntry, ok := snap1.Artifacts["images"].FindEntry("bin/busybox")
	if !ok {
		t.Fatal("missing verified bin/busybox entry")
	}

	// Export the verified static BusyBox ELF when requested for QEMU boot check.
	if outDir := strings.TrimSpace(os.Getenv("SW_REAL_BUSYBOX_EXPORT_DIR")); outDir != "" {
		if err := os.MkdirAll(outDir, 0o755); err != nil {
			t.Fatal(err)
		}
		imgRef := snap1.Tasks["assemble"].OutputRefs["images"]
		if err := h.child.WorldState.AccessWorldState(h.ctx, nil, func(cs *bucket_lookup.Cursor) error {
			// Open the verified images UnixFS tree and read bin/busybox.
			treeCs := cs.Clone()
			treeCs.SetRootRef(imgRef)
			treeFS := unixfs_block_fs.NewFS(h.ctx, unixfs_block.NodeType_NodeType_DIRECTORY, treeCs, nil)
			defer treeFS.Release()
			handle, err := unixfs.NewFSHandle(treeFS)
			if err != nil {
				return err
			}
			defer handle.Release()
			f, err := unixfs_iofs.NewFS(h.ctx, handle).Open("bin/busybox")
			if err != nil {
				return err
			}
			defer f.Close()
			rawBB, err := io.ReadAll(f)
			if err != nil {
				return err
			}
			return os.WriteFile(filepath.Join(outDir, "busybox"), rawBB, 0o755)
		}); err != nil {
			t.Fatalf("export verified busybox ELF: %v", err)
		}
	}

	// Repeat with identical inputs and verify real Forge zero-pass cache hit.
	plan2, err := os_build.PlanWholeBuild(spec, "native-real-2-cached", h.child.Policy.ChildSpaceID, matInputs)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.runner.Submit(h.ctx, plan2, spec.WorkspaceRevision, spec.InputDigest(), ts); err != nil {
		t.Fatal(err)
	}
	snap2, err := h.runner.Wait(h.ctx, plan2)
	if err != nil {
		t.Fatalf("native real cache hit failed: %v", err)
	}
	for _, stepName := range plan2.Order {
		if snap2.Tasks[stepName].PassCount != 0 || snap2.Tasks[stepName].CachedFromTask == "" {
			t.Fatalf("native real repeat step %s did not hit cache: %+v", stepName, snap2.Tasks[stepName])
		}
	}
	t.Logf(
		"NATIVE MAKE SHOW-INFO + BUSYBOX PASS: packages=%d graph_digest=%s toolroot_digest=%s busybox_size=%d busybox_sha256=%s cached_passes=0",
		len(graph.Order),
		graph.GraphDigest[:16],
		toolRoot.Digest[:16],
		bbEntry.Size,
		bbEntry.SHA256,
	)
}
