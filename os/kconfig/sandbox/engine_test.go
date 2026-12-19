package os_kconfig_sandbox

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	device_policy "github.com/s4wave/spacewave/core/device/policy"
	forge_runtime "github.com/s4wave/spacewave/forge/runtime"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	os_kconfig "github.com/s4wave/spacewave/os/kconfig"
)

// fixtureSpaceID is a synthetic Space ID used for unit tests.
const fixtureSpaceID = "fixture-space-000000000000000001"

// fakeSandboxRuntime records Start and Stop calls and runs an optional hook
// simulating the sandboxed helper process.
type fakeSandboxRuntime struct {
	// caps reports the backend capabilities returned by Capabilities.
	caps *forge_sandbox.BackendCapabilities
	// startCalls counts how many times Start was invoked.
	startCalls int
	// stopCalls counts how many times Stop was invoked.
	stopCalls int
	// lastReq retains the most recent StartRequest for assertions.
	lastReq *forge_sandbox.StartRequest
	// onStart optionally inspects the request and writes response.pb.
	onStart func(ctx context.Context, req *forge_sandbox.StartRequest) (int, string, error)
}

// Capabilities returns the configured fake backend capabilities.
func (f *fakeSandboxRuntime) Capabilities(context.Context) (*forge_sandbox.BackendCapabilities, error) {
	if f.caps != nil {
		return f.caps, nil
	}
	return &forge_sandbox.BackendCapabilities{
		BackendId:      forge_sandbox.BackendBwrap,
		IsolationFloor: forge_sandbox.IsolationFloor_ISOLATION_FLOOR_PROCESS_BWRAP,
		SupportedNetworkModes: []forge_sandbox.NetworkMode{
			forge_sandbox.NetworkMode_NETWORK_MODE_NONE,
		},
	}, nil
}

// Start records the StartRequest and invokes onStart when provided.
func (f *fakeSandboxRuntime) Start(ctx context.Context, req *forge_sandbox.StartRequest) (*forge_sandbox.StartResult, error) {
	f.startCalls++
	f.lastReq = req
	return &forge_sandbox.StartResult{
		Identity: &forge_runtime.BackendRuntimeIdentity{
			Backend: forge_sandbox.BackendBwrap,
			Id:      req.RuntimeID,
		},
		Wait: func(waitCtx context.Context) (int, string, error) {
			if f.onStart != nil {
				return f.onStart(waitCtx, req)
			}
			return 0, "", nil
		},
	}, nil
}

// Stop records cleanup and returns a confirmed CleanupReceipt.
func (f *fakeSandboxRuntime) Stop(_ context.Context, runtimeID string) (*forge_runtime.CleanupReceipt, error) {
	f.stopCalls++
	return &forge_runtime.CleanupReceipt{
		RuntimeIdentity: runtimeID,
		RuntimeStopped:  true,
		Reason:          forge_runtime.CleanupReason_CLEANUP_REASON_STOPPED,
	}, nil
}

// Attach is unsupported in fakeSandboxRuntime.
func (f *fakeSandboxRuntime) Attach(context.Context, string, *forge_sandbox.Attachment) (*forge_sandbox.AttachSession, error) {
	return nil, forge_sandbox.ErrUnsupportedOperation
}

// Snapshot is unsupported in fakeSandboxRuntime.
func (f *fakeSandboxRuntime) Snapshot(context.Context, string) (*forge_sandbox.SnapshotResult, error) {
	return nil, forge_sandbox.ErrUnsupportedOperation
}

// Restore is unsupported in fakeSandboxRuntime.
func (f *fakeSandboxRuntime) Restore(context.Context, *forge_sandbox.RestoreRequest) (*forge_sandbox.StartResult, error) {
	return nil, forge_sandbox.ErrUnsupportedOperation
}

// Reconcile reports stopped in fakeSandboxRuntime.
func (f *fakeSandboxRuntime) Reconcile(context.Context, *forge_runtime.BackendRuntimeIdentity) (*forge_sandbox.ReconcileResult, error) {
	return &forge_sandbox.ReconcileResult{Running: false}, nil
}

// findMount locates the Mount matching target inside spec.
func findMount(spec *forge_sandbox.SandboxSpec, target string) *forge_sandbox.Mount {
	for _, m := range spec.GetMounts() {
		if m.GetTarget() == target {
			return m
		}
	}
	return nil
}

// makePolicyGate creates a DevicePolicyGate approving only spaceID for bwrap.
func makePolicyGate(spaceID string) *forge_sandbox.DevicePolicyGate {
	return forge_sandbox.NewDevicePolicyGate(
		func() *device_policy.DevicePolicy {
			return &device_policy.DevicePolicy{
				ServedSpace: []*device_policy.ServedSpace{{SpaceId: spaceID}},
			}
		},
		[]string{forge_sandbox.BackendBwrap},
		true,
	)
}

// makeFixtureToolRoot creates a dedicated directory outside $HOME for unit tests.
func makeFixtureToolRoot(t *testing.T, base string) string {
	t.Helper()
	dir := filepath.Join(base, "trusted-toolroot")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

// makeFixtureBuildrootHost creates a valid Buildroot host/ sysroot fixture with
// relative toolchain symlinks and Buildroot's intra-root share/gettext symlink.
func makeFixtureBuildrootHost(t *testing.T, base string) string {
	t.Helper()
	dir := filepath.Join(base, "buildroot-host")
	binDir := filepath.Join(dir, "bin")
	shareDir := filepath.Join(dir, "share")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(shareDir, "gettext-tiny"), 0o755); err != nil {
		t.Fatal(err)
	}
	wrapper := filepath.Join(binDir, "toolchain-wrapper")
	if err := os.WriteFile(wrapper, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("toolchain-wrapper", filepath.Join(binDir, "x86_64-buildroot-linux-gnu-gcc")); err != nil {
		t.Fatal(err)
	}
	realDir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(realDir, "share", "gettext-tiny"), filepath.Join(shareDir, "gettext")); err != nil {
		t.Fatal(err)
	}
	return dir
}

// TestEngineEnforcesIsolationAndTranslatesPaths verifies that Engine binds
// only the dedicated ToolRoot (never host /), projects trusted BuildrootHostDir
// strictly read-only for Linux, carries all fixup layers and pinned metadata
// via generated protobuf EvaluateRequest, enforces bwrap isolation,
// NETWORK_MODE_NONE, read-only mounts, and Stop cleanup.
func TestEngineEnforcesIsolationAndTranslatesPaths(t *testing.T) {
	// Prepare isolated host source, extra config, tool root, trusted host sysroot, scratch, and helper fixtures.
	tmp := t.TempDir()
	toolRoot := makeFixtureToolRoot(t, tmp)
	brHostDir := makeFixtureBuildrootHost(t, tmp)
	srcDir := filepath.Join(tmp, "staged-src")
	inTreeLayer := filepath.Join(srcDir, "configs", "virt", "qemu")
	inTreeOverlay := filepath.Join(srcDir, "configs-base", "pre", "root_overlay")
	inTreePatches := filepath.Join(srcDir, "configs-base", "pre", "kernel_patches")
	extraDir := filepath.Join(tmp, "staged-extra")
	scratchDir := filepath.Join(tmp, "scratch")
	helperPath := filepath.Join(tmp, "spacewave-kconfig-eval")
	for _, d := range []string{inTreeLayer, inTreeOverlay, inTreePatches, extraDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(helperPath, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	// Wire a fake SandboxRuntime that verifies the generated protobuf request.pb and writes response.pb.
	var decodedReq *os_kconfig.EvaluateRequest
	var rawProtoReq *EvaluateRequest
	rt := &fakeSandboxRuntime{
		onStart: func(_ context.Context, req *forge_sandbox.StartRequest) (int, string, error) {
			ioMount := findMount(req.Spec, sandboxIOTarget)
			if ioMount == nil {
				t.Fatal("missing /tmp/kconfig/io mount")
			}
			rawReq, err := os.ReadFile(filepath.Join(ioMount.GetSource(), sandboxRequestFile))
			if err != nil {
				t.Fatalf("read request.pb: %v", err)
			}
			rawProtoReq = new(EvaluateRequest)
			if err := rawProtoReq.UnmarshalVT(rawReq); err != nil {
				t.Fatalf("unmarshal generated protobuf EvaluateRequest: %v", err)
			}
			decodedReq, err = UnmarshalEvaluateRequest(rawReq)
			if err != nil {
				t.Fatalf("UnmarshalEvaluateRequest: %v", err)
			}
			out := &os_kconfig.DomainResolution{
				Domain:                os_kconfig.KconfigDomain_KCONFIG_DOMAIN_LINUX,
				SourcePin:             decodedReq.SourcePin,
				DraftRevision:         decodedReq.DraftRevision,
				EffectiveConfigDigest: "abcd1234",
				RoundtripConfigDigest: "abcd1234",
				RoundtripVerified:     true,
				MinimalFragment:       "CONFIG_WIREGUARD=m\n",
			}
			rawOut, err := out.MarshalVT()
			if err != nil {
				t.Fatalf("marshal response: %v", err)
			}
			if err := os.WriteFile(filepath.Join(ioMount.GetSource(), sandboxResponseFile), rawOut, 0o600); err != nil {
				t.Fatalf("write response.pb: %v", err)
			}
			return 0, "", nil
		},
	}

	// Execute Evaluate with trusted worker BuildrootHostDir and full fixup metadata.
	eng := NewEngine(Config{
		Runtime:          rt,
		Consent:          makePolicyGate(fixtureSpaceID),
		SpaceID:          fixtureSpaceID,
		ToolRoot:         toolRoot,
		HelperBinary:     helperPath,
		BuildrootHostDir: brHostDir,
		WorkBaseDir:      filepath.Join(tmp, "io"),
	})
	brCfg := []byte("BR2_LINUX_KERNEL_LZ4=y\nBR2_LINUX_KERNEL_NEEDS_HOST_PAHOLE=y\n")
	res, err := eng.Evaluate(t.Context(), &os_kconfig.EvaluateRequest{
		Domain:                os_kconfig.KconfigDomain_KCONFIG_DOMAIN_LINUX,
		SourceRoot:            srcDir,
		ScratchDir:            scratchDir,
		WorkspaceName:         "skiffos",
		Arch:                  "x86_64",
		DraftRevision:         7,
		BuildrootConfig:       brCfg,
		BuildrootExternalDirs: []string{inTreeLayer, extraDir},
		BuildrootPatchesDirs:  []string{extraDir},
		KernelPatchesDirs:     []string{inTreePatches},
		UbootPatchesDirs:      []string{extraDir},
		RootOverlayDirs:       []string{inTreeOverlay},
		TargetOptimization:    "-falign-functions=32",
		SkiffVersion:          "2026.08-78-g88fedcca",
		SkiffVersionCommit:    "88fedcca",
		Layers: []*os_kconfig.FragmentLayer{
			{Name: "virt/qemu", Origin: os_kconfig.ValueOrigin_VALUE_ORIGIN_LAYER, Dir: inTreeLayer, Files: []os_kconfig.FragmentFile{{RelPath: "kernel/qemu", Content: "CONFIG_X=y\n"}}},
			{Name: "custom/ext", Origin: os_kconfig.ValueOrigin_VALUE_ORIGIN_LAYER, Dir: extraDir},
		},
		BuildrootLayers: []*os_kconfig.FragmentLayer{
			{Name: "configs-base/pre", Origin: os_kconfig.ValueOrigin_VALUE_ORIGIN_BASE_PRE, Dir: inTreeLayer, Files: []os_kconfig.FragmentFile{{RelPath: "buildroot/base", Content: "BR2_PACKAGE_SYSTEMD=y\n"}}},
		},
		Edits: []*os_kconfig.KconfigEdit{
			{Domain: os_kconfig.KconfigDomain_KCONFIG_DOMAIN_LINUX, SymbolName: "CONFIG_WIREGUARD", Value: "m"},
		},
		ExistingOverrideFragment: "CONFIG_FOO=y\n",
		FragmentTargetPath:       "overrides/workspaces/skiffos/kernel/config",
		SourcePin:                &os_kconfig.SourcePin{SourceId: "linux", Revision: "7.3.9", Arch: "x86_64"},
	})
	if err != nil {
		t.Fatalf("Evaluate failed: %v", err)
	}
	if rt.startCalls != 1 || rt.stopCalls != 1 {
		t.Fatalf("expected 1 start and 1 stop call, got start=%d stop=%d", rt.startCalls, rt.stopCalls)
	}
	if res.GetEffectiveConfigDigest() != "abcd1234" || !res.GetRoundtripVerified() {
		t.Fatalf("unexpected resolution: %+v", res)
	}

	// Assert dedicated ToolRoot, isolation floor, NETWORK_MODE_NONE, and read-only mounts including BuildrootHostDir.
	spec := rt.lastReq.Spec
	realToolRoot, err := filepath.EvalSymlinks(toolRoot)
	if err != nil {
		t.Fatal(err)
	}
	realBrHost, err := filepath.EvalSymlinks(brHostDir)
	if err != nil {
		t.Fatal(err)
	}
	if gotRoot := spec.GetRoot().GetHost().GetHostPath(); gotRoot != realToolRoot || gotRoot == "/" {
		t.Fatalf("HostRoot = %q, want dedicated toolRoot %q (never /)", gotRoot, realToolRoot)
	}
	if spec.GetIsolationFloor() != forge_sandbox.IsolationFloor_ISOLATION_FLOOR_PROCESS_BWRAP {
		t.Fatalf("unexpected isolation floor: %v", spec.GetIsolationFloor())
	}
	if spec.GetNetworkMode() != forge_sandbox.NetworkMode_NETWORK_MODE_NONE {
		t.Fatalf("unexpected network mode: %v", spec.GetNetworkMode())
	}
	if m := findMount(spec, sandboxSourceTarget); m == nil || !m.GetReadOnly() {
		t.Fatalf("expected read-only %s mount, got %+v", sandboxSourceTarget, m)
	}
	if m := findMount(spec, sandboxHelperTarget); m == nil || !m.GetReadOnly() {
		t.Fatalf("expected read-only %s mount, got %+v", sandboxHelperTarget, m)
	}
	if m := findMount(spec, sandboxBuildrootHostTarget); m == nil || !m.GetReadOnly() || m.GetSource() != realBrHost {
		t.Fatalf("expected read-only %s mount from %q, got %+v", sandboxBuildrootHostTarget, realBrHost, m)
	}
	if m := findMount(spec, "/tmp"); m == nil || m.GetKind() != forge_sandbox.MountKind_MOUNT_KIND_TMPFS {
		t.Fatalf("expected tmpfs /tmp mount, got %+v", m)
	}

	// Assert every translated path, fixup layer, BuildrootConfig, and pinned metadata survived protobuf round-trip.
	if decodedReq.SourceRoot != sandboxSourceTarget || decodedReq.ScratchDir != sandboxScratchTarget || decodedReq.BuildrootHostDir != sandboxBuildrootHostTarget {
		t.Fatalf("unexpected container roots: src=%q scratch=%q brHost=%q", decodedReq.SourceRoot, decodedReq.ScratchDir, decodedReq.BuildrootHostDir)
	}
	if !bytes.Equal(decodedReq.BuildrootConfig, brCfg) {
		t.Fatalf("BuildrootConfig mismatch: got %q want %q", decodedReq.BuildrootConfig, brCfg)
	}
	if len(decodedReq.BuildrootLayers) != 1 || decodedReq.BuildrootLayers[0].Dir != "/tmp/kconfig/src/configs/virt/qemu" || decodedReq.BuildrootLayers[0].Files[0].Content != "BR2_PACKAGE_SYSTEMD=y\n" {
		t.Fatalf("unexpected translated BuildrootLayers: %+v", decodedReq.BuildrootLayers)
	}
	if !slices.Equal(decodedReq.BuildrootExternalDirs, []string{"/tmp/kconfig/src/configs/virt/qemu", "/tmp/kconfig/extra/0"}) {
		t.Fatalf("unexpected translated external dirs: %v", decodedReq.BuildrootExternalDirs)
	}
	if !slices.Equal(decodedReq.KernelPatchesDirs, []string{"/tmp/kconfig/src/configs-base/pre/kernel_patches"}) ||
		!slices.Equal(decodedReq.RootOverlayDirs, []string{"/tmp/kconfig/src/configs-base/pre/root_overlay"}) ||
		!slices.Equal(decodedReq.BuildrootPatchesDirs, []string{"/tmp/kconfig/extra/0"}) ||
		!slices.Equal(decodedReq.UbootPatchesDirs, []string{"/tmp/kconfig/extra/0"}) {
		t.Fatalf("unexpected translated SkiffOS dirs: br=%v krn=%v ub=%v ovl=%v",
			decodedReq.BuildrootPatchesDirs, decodedReq.KernelPatchesDirs, decodedReq.UbootPatchesDirs, decodedReq.RootOverlayDirs)
	}
	if decodedReq.TargetOptimization != "-falign-functions=32" ||
		decodedReq.SkiffVersion != "2026.08-78-g88fedcca" ||
		decodedReq.SkiffVersionCommit != "88fedcca" ||
		decodedReq.SourcePin.GetRevision() != "7.3.9" ||
		rawProtoReq.GetBuildrootHostDir() != sandboxBuildrootHostTarget {
		t.Fatalf("pinned metadata lost across protobuf wire: %+v", decodedReq)
	}

	// Verify Buildroot domain omits BuildrootHostDir mount (least privilege) and preview mode omits it on Linux.
	brRT := &fakeSandboxRuntime{
		onStart: func(_ context.Context, req *forge_sandbox.StartRequest) (int, string, error) {
			ioMount := findMount(req.Spec, sandboxIOTarget)
			out := &os_kconfig.DomainCatalog{Domain: os_kconfig.KconfigDomain_KCONFIG_DOMAIN_BUILDROOT}
			rawOut, err := out.MarshalVT()
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(ioMount.GetSource(), sandboxResponseFile), rawOut, 0o600); err != nil {
				t.Fatal(err)
			}
			return 0, "", nil
		},
	}
	brEng := NewEngine(Config{
		Runtime:          brRT,
		Consent:          makePolicyGate(fixtureSpaceID),
		SpaceID:          fixtureSpaceID,
		ToolRoot:         toolRoot,
		HelperBinary:     helperPath,
		BuildrootHostDir: brHostDir,
	})
	if _, err := brEng.Catalog(t.Context(), &os_kconfig.EvaluateRequest{
		Domain:     os_kconfig.KconfigDomain_KCONFIG_DOMAIN_BUILDROOT,
		SourceRoot: srcDir,
		ScratchDir: scratchDir,
	}); err != nil {
		t.Fatalf("Buildroot Catalog failed: %v", err)
	}
	if m := findMount(brRT.lastReq.Spec, sandboxBuildrootHostTarget); m != nil {
		t.Fatalf("Buildroot sandbox should not mount BuildrootHostDir, got %+v", m)
	}
}

// TestEngineRejectsForbiddenToolRootsAndSymlinkEscapes verifies that missing
// tool root, host /, user home, ancestor of home, symlink to /, and escaping
// source symlinks are all refused before Runtime.Start is ever invoked.
func TestEngineRejectsForbiddenToolRootsAndSymlinkEscapes(t *testing.T) {
	// Prepare valid helper, source dir, and dedicated toolroot fixtures.
	tmp := t.TempDir()
	validToolRoot := makeFixtureToolRoot(t, tmp)
	srcDir := filepath.Join(tmp, "src")
	if err := os.MkdirAll(srcDir, 0o755); err != nil {
		t.Fatal(err)
	}
	helperPath := filepath.Join(tmp, "kconfig-eval")
	if err := os.WriteFile(helperPath, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	req := &os_kconfig.EvaluateRequest{
		Domain:     os_kconfig.KconfigDomain_KCONFIG_DOMAIN_BUILDROOT,
		SourceRoot: srcDir,
		ScratchDir: filepath.Join(tmp, "scratch"),
	}

	// Refuse empty ToolRoot with ErrToolRootRequired.
	rt := &fakeSandboxRuntime{}
	noRootEng := NewEngine(Config{
		Runtime:      rt,
		Consent:      makePolicyGate(fixtureSpaceID),
		SpaceID:      fixtureSpaceID,
		HelperBinary: helperPath,
	})
	if _, err := noRootEng.Catalog(t.Context(), req); !errors.Is(err, ErrToolRootRequired) {
		t.Fatalf("empty ToolRoot expected ErrToolRootRequired, got %v", err)
	}

	// Refuse host /, symlink to /, home dir, parent of home, and /tmp itself.
	rootLink := filepath.Join(tmp, "link-to-root")
	if err := os.Symlink("/", rootLink); err != nil {
		t.Fatal(err)
	}
	forbiddenRoots := []string{"/", rootLink, "/tmp"}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		forbiddenRoots = append(forbiddenRoots, home, filepath.Dir(home))
	}
	for _, badRoot := range forbiddenRoots {
		eng := NewEngine(Config{
			Runtime:      rt,
			Consent:      makePolicyGate(fixtureSpaceID),
			SpaceID:      fixtureSpaceID,
			ToolRoot:     badRoot,
			HelperBinary: helperPath,
		})
		if _, err := eng.Catalog(t.Context(), req); !errors.Is(err, ErrToolRootInvalid) {
			t.Fatalf("ToolRoot=%q expected ErrToolRootInvalid, got %v", badRoot, err)
		}
		if err := eng.SmokeCheck(t.Context()); !errors.Is(err, ErrToolRootInvalid) {
			t.Fatalf("SmokeCheck(ToolRoot=%q) expected ErrToolRootInvalid, got %v", badRoot, err)
		}
	}

	// Refuse an escaping symlink inside SourceRoot and inside an extra config dir.
	badSrc := filepath.Join(tmp, "bad-src")
	if err := os.MkdirAll(badSrc, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/etc/hosts", filepath.Join(badSrc, "leak")); err != nil {
		t.Fatal(err)
	}
	validEng := NewEngine(Config{
		Runtime:      rt,
		Consent:      makePolicyGate(fixtureSpaceID),
		SpaceID:      fixtureSpaceID,
		ToolRoot:     validToolRoot,
		HelperBinary: helperPath,
	})
	badReq := &os_kconfig.EvaluateRequest{
		Domain:     os_kconfig.KconfigDomain_KCONFIG_DOMAIN_BUILDROOT,
		SourceRoot: badSrc,
		ScratchDir: filepath.Join(tmp, "scratch"),
	}
	if _, err := validEng.Evaluate(t.Context(), badReq); !errors.Is(err, ErrSourceSymlinkEscape) {
		t.Fatalf("escaping source symlink expected ErrSourceSymlinkEscape, got %v", err)
	}

	badExtra := filepath.Join(tmp, "bad-extra")
	if err := os.MkdirAll(badExtra, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../../outside", filepath.Join(badExtra, "escape")); err != nil {
		t.Fatal(err)
	}
	extraReq := &os_kconfig.EvaluateRequest{
		Domain:                os_kconfig.KconfigDomain_KCONFIG_DOMAIN_BUILDROOT,
		SourceRoot:            srcDir,
		ScratchDir:            filepath.Join(tmp, "scratch"),
		BuildrootExternalDirs: []string{badExtra},
	}
	if _, err := validEng.Evaluate(t.Context(), extraReq); !errors.Is(err, ErrSourceSymlinkEscape) {
		t.Fatalf("escaping extra symlink expected ErrSourceSymlinkEscape, got %v", err)
	}
	if rt.startCalls != 0 {
		t.Fatalf("expected 0 Start calls across all rejected inputs, got %d", rt.startCalls)
	}
}

// TestEngineRejectsUntrustedHostPathsAndMissingPins verifies fail-closed
// enforcement for missing Linux version pins, client-chosen BuildrootHostDir
// overrides, invalid/escaping BuildrootHostDir trees, wire path escapes, and
// helper-side ErrMissingSource propagation.
func TestEngineRejectsUntrustedHostPathsAndMissingPins(t *testing.T) {
	// Prepare valid source, toolroot, trusted BuildrootHostDir, and helper fixtures.
	tmp := t.TempDir()
	toolRoot := makeFixtureToolRoot(t, tmp)
	brHostDir := makeFixtureBuildrootHost(t, tmp)
	otherHostDir := makeFixtureBuildrootHost(t, filepath.Join(tmp, "other"))
	srcDir := filepath.Join(tmp, "src")
	if err := os.MkdirAll(srcDir, 0o755); err != nil {
		t.Fatal(err)
	}
	helperPath := filepath.Join(tmp, "kconfig-eval")
	if err := os.WriteFile(helperPath, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	rt := &fakeSandboxRuntime{}

	// 1. Missing Linux version pin fails closed with ErrMissingPin and os_kconfig.ErrMissingSource.
	previewEng := NewEngine(Config{
		Runtime:      rt,
		Consent:      makePolicyGate(fixtureSpaceID),
		SpaceID:      fixtureSpaceID,
		ToolRoot:     toolRoot,
		HelperBinary: helperPath,
	})
	if _, err := previewEng.Catalog(t.Context(), &os_kconfig.EvaluateRequest{
		Domain:     os_kconfig.KconfigDomain_KCONFIG_DOMAIN_LINUX,
		SourceRoot: srcDir,
		ScratchDir: filepath.Join(tmp, "scratch"),
	}); !errors.Is(err, ErrMissingPin) || !errors.Is(err, os_kconfig.ErrMissingSource) {
		t.Fatalf("missing linux pin expected ErrMissingPin/ErrMissingSource, got %v", err)
	}

	// 2. Client-chosen req.BuildrootHostDir is rejected when worker configured none or another dir.
	if _, err := previewEng.Catalog(t.Context(), &os_kconfig.EvaluateRequest{
		Domain:           os_kconfig.KconfigDomain_KCONFIG_DOMAIN_LINUX,
		SourceRoot:       srcDir,
		ScratchDir:       filepath.Join(tmp, "scratch"),
		BuildrootHostDir: brHostDir,
		SourcePin:        &os_kconfig.SourcePin{SourceId: "linux", Revision: "7.3.9"},
	}); !errors.Is(err, ErrUntrustedHostPath) {
		t.Fatalf("client-chosen BuildrootHostDir in preview engine expected ErrUntrustedHostPath, got %v", err)
	}
	pinnedEng := NewEngine(Config{
		Runtime:          rt,
		Consent:          makePolicyGate(fixtureSpaceID),
		SpaceID:          fixtureSpaceID,
		ToolRoot:         toolRoot,
		HelperBinary:     helperPath,
		BuildrootHostDir: brHostDir,
	})
	if _, err := pinnedEng.Catalog(t.Context(), &os_kconfig.EvaluateRequest{
		Domain:           os_kconfig.KconfigDomain_KCONFIG_DOMAIN_LINUX,
		SourceRoot:       srcDir,
		ScratchDir:       filepath.Join(tmp, "scratch"),
		BuildrootHostDir: otherHostDir,
		SourcePin:        &os_kconfig.SourcePin{SourceId: "linux", Revision: "7.3.9"},
	}); !errors.Is(err, ErrUntrustedHostPath) {
		t.Fatalf("mismatched req.BuildrootHostDir expected ErrUntrustedHostPath, got %v", err)
	}

	// 3. Invalid BuildrootHostDir (empty dir, forbidden /, escaping symlink, absolute bin/ symlink) fails closed.
	emptyHost := filepath.Join(tmp, "empty-host")
	if err := os.MkdirAll(emptyHost, 0o755); err != nil {
		t.Fatal(err)
	}
	absBinHost := makeFixtureBuildrootHost(t, filepath.Join(tmp, "abs-bin"))
	if err := os.Symlink("/usr/bin/gcc", filepath.Join(absBinHost, "bin", "evil-gcc")); err != nil {
		t.Fatal(err)
	}
	escRelHost := makeFixtureBuildrootHost(t, filepath.Join(tmp, "esc-rel"))
	if err := os.Symlink("../../../etc/passwd", filepath.Join(escRelHost, "bin", "escape")); err != nil {
		t.Fatal(err)
	}
	for _, badHost := range []string{emptyHost, "/", absBinHost, escRelHost, filepath.Join(tmp, "missing-host")} {
		badEng := NewEngine(Config{
			Runtime:          rt,
			Consent:          makePolicyGate(fixtureSpaceID),
			SpaceID:          fixtureSpaceID,
			ToolRoot:         toolRoot,
			HelperBinary:     helperPath,
			BuildrootHostDir: badHost,
		})
		if _, err := badEng.Catalog(t.Context(), &os_kconfig.EvaluateRequest{
			Domain:     os_kconfig.KconfigDomain_KCONFIG_DOMAIN_LINUX,
			SourceRoot: srcDir,
			ScratchDir: filepath.Join(tmp, "scratch"),
			SourcePin:  &os_kconfig.SourcePin{SourceId: "linux", Revision: "7.3.9"},
		}); !errors.Is(err, ErrBuildrootHostInvalid) || !errors.Is(err, os_kconfig.ErrMissingSource) {
			t.Fatalf("bad BuildrootHostDir=%q expected ErrBuildrootHostInvalid/ErrMissingSource, got %v", badHost, err)
		}
	}
	if rt.startCalls != 0 {
		t.Fatalf("expected 0 Start calls across all fail-closed pin/host checks, got %d", rt.startCalls)
	}

	// 4. Direct wire codec refuses non-container host paths on both Marshal and Unmarshal.
	if _, err := MarshalEvaluateRequest(&os_kconfig.EvaluateRequest{
		Domain:     os_kconfig.KconfigDomain_KCONFIG_DOMAIN_LINUX,
		SourceRoot: "/etc",
		ScratchDir: sandboxScratchTarget,
	}); !errors.Is(err, ErrUntrustedHostPath) {
		t.Fatalf("MarshalEvaluateRequest host path expected ErrUntrustedHostPath, got %v", err)
	}
	evilProto := &EvaluateRequest{
		Domain:           os_kconfig.KconfigDomain_KCONFIG_DOMAIN_LINUX,
		SourceRoot:       sandboxSourceTarget,
		ScratchDir:       sandboxScratchTarget,
		BuildrootHostDir: "/usr",
	}
	evilBytes, err := evilProto.MarshalVT()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := UnmarshalEvaluateRequest(evilBytes); !errors.Is(err, ErrUntrustedHostPath) {
		t.Fatalf("UnmarshalEvaluateRequest host buildroot_host_dir expected ErrUntrustedHostPath, got %v", err)
	}

	// 5. Helper-side ErrMissingSource stderr propagates as errors.Is(err, os_kconfig.ErrMissingSource).
	missingToolRT := &fakeSandboxRuntime{
		onStart: func(context.Context, *forge_sandbox.StartRequest) (int, string, error) {
			return 1, "spacewave-kconfig-eval: pinned cross-compiler missing: " + os_kconfig.ErrMissingSource.Error(), nil
		},
	}
	missingToolEng := NewEngine(Config{
		Runtime:          missingToolRT,
		Consent:          makePolicyGate(fixtureSpaceID),
		SpaceID:          fixtureSpaceID,
		ToolRoot:         toolRoot,
		HelperBinary:     helperPath,
		BuildrootHostDir: brHostDir,
	})
	if _, err := missingToolEng.Catalog(t.Context(), &os_kconfig.EvaluateRequest{
		Domain:     os_kconfig.KconfigDomain_KCONFIG_DOMAIN_LINUX,
		SourceRoot: srcDir,
		ScratchDir: filepath.Join(tmp, "scratch"),
		SourcePin:  &os_kconfig.SourcePin{SourceId: "linux", Revision: "7.3.9"},
	}); !errors.Is(err, os_kconfig.ErrMissingSource) {
		t.Fatalf("helper ErrMissingSource stderr expected errors.Is(ErrMissingSource), got %v", err)
	}
}

// TestEngineRejectsDeniedPolicyAndWeakIsolation verifies fail-closed refusal
// when DevicePolicy denies the Space, runtime is nil, or isolation is weak,
// and confirms SmokeCheck runs make --version against the dedicated ToolRoot.
func TestEngineRejectsDeniedPolicyAndWeakIsolation(t *testing.T) {
	// Prepare valid source, toolroot, and helper paths so only policy/isolation gates fail.
	tmp := t.TempDir()
	toolRoot := makeFixtureToolRoot(t, tmp)
	srcDir := filepath.Join(tmp, "src")
	if err := os.MkdirAll(srcDir, 0o755); err != nil {
		t.Fatal(err)
	}
	helperPath := filepath.Join(tmp, "kconfig-eval")
	if err := os.WriteFile(helperPath, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	req := &os_kconfig.EvaluateRequest{
		Domain:     os_kconfig.KconfigDomain_KCONFIG_DOMAIN_BUILDROOT,
		SourceRoot: srcDir,
		ScratchDir: filepath.Join(tmp, "scratch"),
	}

	// Refuse execution when DevicePolicy does not approve the target Space.
	rt := &fakeSandboxRuntime{}
	deniedEng := NewEngine(Config{
		Runtime:      rt,
		Consent:      makePolicyGate(fixtureSpaceID),
		SpaceID:      "fixture-space-unauthorized-999",
		ToolRoot:     toolRoot,
		HelperBinary: helperPath,
	})
	if _, err := deniedEng.Catalog(t.Context(), req); !errors.Is(err, forge_sandbox.ErrPolicyDenied) {
		t.Fatalf("expected ErrPolicyDenied, got %v", err)
	}
	if err := deniedEng.SmokeCheck(t.Context()); !errors.Is(err, forge_sandbox.ErrPolicyDenied) {
		t.Fatalf("SmokeCheck expected ErrPolicyDenied, got %v", err)
	}
	if rt.startCalls != 0 {
		t.Fatalf("expected 0 Start calls after policy denial, got %d", rt.startCalls)
	}

	// Refuse execution when no Forge SandboxRuntime is configured.
	nilRtEng := NewEngine(Config{
		Consent:      makePolicyGate(fixtureSpaceID),
		SpaceID:      fixtureSpaceID,
		ToolRoot:     toolRoot,
		HelperBinary: helperPath,
	})
	if _, err := nilRtEng.Evaluate(t.Context(), req); !errors.Is(err, ErrSandboxRequired) {
		t.Fatalf("expected ErrSandboxRequired, got %v", err)
	}

	// Refuse execution when runtime lacks process bwrap isolation floor.
	weakRt := &fakeSandboxRuntime{
		caps: &forge_sandbox.BackendCapabilities{
			BackendId:             forge_sandbox.BackendBwrap,
			IsolationFloor:        forge_sandbox.IsolationFloor_ISOLATION_FLOOR_UNKNOWN,
			SupportedNetworkModes: []forge_sandbox.NetworkMode{forge_sandbox.NetworkMode_NETWORK_MODE_NONE},
		},
	}
	weakEng := NewEngine(Config{
		Runtime:      weakRt,
		Consent:      makePolicyGate(fixtureSpaceID),
		SpaceID:      fixtureSpaceID,
		ToolRoot:     toolRoot,
		HelperBinary: helperPath,
	})
	if _, err := weakEng.Evaluate(t.Context(), req); !errors.Is(err, forge_sandbox.ErrIsolationFloorUnmet) {
		t.Fatalf("expected ErrIsolationFloorUnmet, got %v", err)
	}
	if weakRt.startCalls != 0 {
		t.Fatalf("expected 0 Start calls on weak isolation, got %d", weakRt.startCalls)
	}

	// Verify SmokeCheck runs make --version against the dedicated ToolRoot.
	smokeRT := &fakeSandboxRuntime{
		onStart: func(_ context.Context, req *forge_sandbox.StartRequest) (int, string, error) {
			if !slices.Equal(req.Spec.GetEntrypoint(), []string{"make"}) || !slices.Equal(req.Spec.GetArgs(), []string{"--version"}) {
				t.Fatalf("unexpected smoke command: %v %v", req.Spec.GetEntrypoint(), req.Spec.GetArgs())
			}
			return 0, "GNU Make 4.4.1\n", nil
		},
	}
	smokeEng := NewEngine(Config{
		Runtime:  smokeRT,
		Consent:  makePolicyGate(fixtureSpaceID),
		SpaceID:  fixtureSpaceID,
		ToolRoot: toolRoot,
	})
	if err := smokeEng.SmokeCheck(t.Context()); err != nil {
		t.Fatalf("SmokeCheck failed: %v", err)
	}
	if smokeRT.startCalls != 1 || smokeRT.stopCalls != 1 {
		t.Fatalf("expected 1 start and 1 stop call, got start=%d stop=%d", smokeRT.startCalls, smokeRT.stopCalls)
	}
}

// TestEngineRejectsSymlinkResponse verifies that a symlink planted at
// response.pb inside /tmp/kconfig/io is refused rather than followed on the host.
func TestEngineRejectsSymlinkResponse(t *testing.T) {
	// Prepare host secret file and valid staging directories.
	tmp := t.TempDir()
	toolRoot := makeFixtureToolRoot(t, tmp)
	srcDir := filepath.Join(tmp, "src")
	if err := os.MkdirAll(srcDir, 0o755); err != nil {
		t.Fatal(err)
	}
	helperPath := filepath.Join(tmp, "kconfig-eval")
	if err := os.WriteFile(helperPath, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	hostSecret := filepath.Join(tmp, "host-secret")
	if err := os.WriteFile(hostSecret, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Plant a symlink as response.pb during the fake sandbox run.
	rt := &fakeSandboxRuntime{
		onStart: func(_ context.Context, req *forge_sandbox.StartRequest) (int, string, error) {
			ioMount := findMount(req.Spec, sandboxIOTarget)
			if err := os.Symlink(hostSecret, filepath.Join(ioMount.GetSource(), sandboxResponseFile)); err != nil {
				t.Fatalf("create symlink: %v", err)
			}
			return 0, "", nil
		},
	}
	eng := NewEngine(Config{
		Runtime:      rt,
		Consent:      makePolicyGate(fixtureSpaceID),
		SpaceID:      fixtureSpaceID,
		ToolRoot:     toolRoot,
		HelperBinary: helperPath,
	})
	_, err := eng.Catalog(t.Context(), &os_kconfig.EvaluateRequest{
		Domain:     os_kconfig.KconfigDomain_KCONFIG_DOMAIN_BUILDROOT,
		SourceRoot: srcDir,
		ScratchDir: filepath.Join(tmp, "scratch"),
	})
	if err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Fatalf("expected symlink rejection error, got %v", err)
	}
}
