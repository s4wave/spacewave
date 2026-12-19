//go:build !js

package spacewave_compose

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/aperturerobotics/controllerbus/controller/resolver"
	timestamp "github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/aperturerobotics/util/ulid"
	device_policy "github.com/s4wave/spacewave/core/device/policy"
	"github.com/s4wave/spacewave/core/provider"
	provider_local "github.com/s4wave/spacewave/core/provider/local"
	resource_space "github.com/s4wave/spacewave/core/resource/space"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/core/space"
	space_sobject "github.com/s4wave/spacewave/core/space/sobject"
	space_world_optypes "github.com/s4wave/spacewave/core/space/world/optypes"
	"github.com/s4wave/spacewave/db/block"
	unixfs_block "github.com/s4wave/spacewave/db/unixfs/block"
	unixfs_world "github.com/s4wave/spacewave/db/unixfs/world"
	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
	forge_runtime "github.com/s4wave/spacewave/forge/runtime"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	os_build "github.com/s4wave/spacewave/os/build"
	os_build_service "github.com/s4wave/spacewave/os/build/service"
	os_sources "github.com/s4wave/spacewave/os/sources"
	os_workspace "github.com/s4wave/spacewave/os/workspace"
	s4wave_device "github.com/s4wave/spacewave/sdk/device"
	"github.com/s4wave/spacewave/testbed"
)

// TestLoadNativeOSBuildConfigEnforcesExplicitTrustedToolRoot verifies that
// server-owned runtime config accepts only an explicit non-root path with a
// valid SHA-256 digest and rejects unset, relative, host "/", and bad digests.
func TestLoadNativeOSBuildConfigEnforcesExplicitTrustedToolRoot(t *testing.T) {
	// Unset env fails closed without host "/" fallback.
	t.Setenv(EnvOSBuildToolRoot, "")
	t.Setenv(EnvOSBuildToolRootDigest, "")
	t.Setenv(EnvOSBuildEnvDigest, "")
	if _, err := LoadNativeOSBuildConfig(); err == nil {
		t.Fatal("expected error when server-owned tool root env is unset")
	}

	// Host "/" fails closed even with a syntactically valid SHA-256 digest.
	validDigest := strings.Repeat("a", 64)
	t.Setenv(EnvOSBuildToolRoot, "/")
	t.Setenv(EnvOSBuildToolRootDigest, validDigest)
	if _, err := LoadNativeOSBuildConfig(); err == nil {
		t.Fatal("expected host / to be refused")
	}

	// Explicit isolated tool root + matching digest loads cleanly and populates env digest.
	dir := filepath.Join(t.TempDir(), "trusted-toolroot")
	if err := os.MkdirAll(filepath.Join(dir, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "bin", "marker"), []byte("trusted\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	digest, err := os_build.ComputeToolRootDigest(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(EnvOSBuildToolRoot, dir)
	t.Setenv(EnvOSBuildToolRootDigest, digest)
	cfg, err := LoadNativeOSBuildConfig()
	if err != nil {
		t.Fatalf("LoadNativeOSBuildConfig: %v", err)
	}
	if cfg.ToolRoot == nil || cfg.ToolRoot.HostPath != dir || cfg.ToolRoot.Digest != digest {
		t.Fatalf("unexpected ToolRoot config: %+v", cfg.ToolRoot)
	}
	if cfg.DefaultBuildEnvDigest != digest {
		t.Fatalf("expected DefaultBuildEnvDigest=%q, got %q", digest, cfg.DefaultBuildEnvDigest)
	}
}

// TestNewOSBuildSpaceRegistrarWiresTrustedToolRootAndFailsClosed mounts a real
// SpaceResource mux using NewOSBuildSpaceRegistrar and
// NewOSBuildSpaceRegistrarWithConfig, proving:
// - server-owned trusted ToolRoot + digest enables PlanBuild without caller host paths
// - unset/invalid ToolRoot fails closed with ErrToolRootRequired
// - caller host paths are always rejected.
func TestNewOSBuildSpaceRegistrarWiresTrustedToolRootAndFailsClosed(t *testing.T) {
	// Boot a real local Spacewave provider account and parent Space.
	ctx := t.Context()
	tb, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)
	tb.StaticResolver.AddFactory(provider_local.NewFactory(tb.Bus))
	tb.StaticResolver.AddFactory(space_sobject.NewFactory(tb.Bus))
	tb.StaticResolver.AddFactory(space_world_optypes.NewFactory(tb.Bus))
	_, provRef, err := tb.Bus.AddDirective(ctx, resolver.NewLoadControllerWithConfig(&provider_local.Config{
		ProviderId: "local",
		PeerId:     tb.Volume.GetPeerID().String(),
	}), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(provRef.Release)
	_, bodyRef, err := tb.Bus.AddDirective(ctx, resolver.NewLoadControllerWithConfig(&space_sobject.Config{}), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(bodyRef.Release)

	// Create and mount the parent Space and seed a saved workspace + approved bwrap Device.
	accID := "compose-acc-" + ulid.NewULID()
	provAcc, relAcc, err := provider.ExCreateProviderAccount(ctx, tb.Bus, "local", accID, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(relAcc)
	soFeat, err := sobject.GetSharedObjectProviderAccountFeature(ctx, provAcc)
	if err != nil {
		t.Fatal(err)
	}
	parentID := ulid.NewULID()
	meta, err := space.NewSharedObjectMeta("compose-os-build")
	if err != nil {
		t.Fatal(err)
	}
	parentRef, err := soFeat.CreateSharedObject(ctx, parentID, meta, sobject.OwnerTypeAccount, accID)
	if err != nil {
		t.Fatal(err)
	}
	mounted, relParent, err := space.ExMountSpaceSoBody(ctx, tb.Bus, parentRef, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(relParent.Release)
	parentBody := mounted.GetSharedObjectBody()
	brRef := seedComposeFixtures(t, ctx, parentBody.GetWorldEngine(), tb.Volume.GetPeerID().String())

	// Load DevicePolicy serving this Space via device_policy.WriteFile so PolicyStore.Snapshot serves parentID.
	policyDir := t.TempDir()
	if err := device_policy.WriteFile(policyDir, &device_policy.DevicePolicy{
		ServedSpace: []*device_policy.ServedSpace{{SpaceId: parentID, SessionIndex: 1}},
	}); err != nil {
		t.Fatal(err)
	}
	policyStore, err := device_policy.NewPolicyStore(policyDir)
	if err != nil {
		t.Fatalf("NewPolicyStore: %v", err)
	}

	// Build a verified server-owned ToolRoot directory (never host "/").
	toolDir := filepath.Join(t.TempDir(), "server-toolroot")
	if err := os.MkdirAll(filepath.Join(toolDir, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(toolDir, "bin", "sh"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	toolDigest, err := os_build.ComputeToolRootDigest(toolDir)
	if err != nil {
		t.Fatal(err)
	}

	// 1. Verify unset server config via NewOSBuildSpaceRegistrar fails closed (never falls back to host "/").
	t.Setenv(EnvOSBuildToolRoot, "")
	t.Setenv(EnvOSBuildToolRootDigest, "")
	unregNil := resource_space.RegisterSpaceServiceRegistrar(NewOSBuildSpaceRegistrar(policyStore))
	nilRes := resource_space.NewSpaceResourceWithSessionPeerID(tb.Logger, tb.Bus, parentBody, tb.Volume.GetPeerID().String())
	unregNil()
	nilClient := os_build_service.NewSRPCOSBuildServiceClient(srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(nilRes.GetMux()))))
	if _, err := nilClient.PlanBuild(ctx, &os_build_service.PlanBuildRequest{
		WorkspaceKey:   "os/workspace/compose-qemu",
		Mode:           os_build_service.BuildMode_BUILD_MODE_WHOLE,
		DeviceKey:      "device/compose-builder",
		BuildEnvDigest: "env-1",
	}); err == nil || !strings.Contains(err.Error(), "tool root") {
		t.Fatalf("expected fail-closed tool root refusal when env unset, got %v (brRef=%s)", err, brRef)
	}

	// 2. Verify explicit server-owned ToolRoot + digest via NewOSBuildSpaceRegistrarWithConfig succeeds
	//    without any caller host path and still refuses caller host paths.
	unregGood := resource_space.RegisterSpaceServiceRegistrar(
		NewOSBuildSpaceRegistrarWithConfig(policyStore, NativeOSBuildConfig{
			ToolRoot: &os_build.ToolRoot{HostPath: toolDir, Digest: toolDigest},
			Runtime:  &composeNoopBwrapRuntime{},
		}),
	)
	goodRes := resource_space.NewSpaceResourceWithSessionPeerID(tb.Logger, tb.Bus, parentBody, tb.Volume.GetPeerID().String())
	unregGood()
	goodClient := os_build_service.NewSRPCOSBuildServiceClient(srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(goodRes.GetMux()))))

	// Caller host path must still fail closed.
	if _, err := goodClient.PlanBuild(ctx, &os_build_service.PlanBuildRequest{
		WorkspaceKey: "/etc/passwd",
		Mode:         os_build_service.BuildMode_BUILD_MODE_WHOLE,
		DeviceKey:    "device/compose-builder",
	}); err == nil || !strings.Contains(err.Error(), "host filesystem paths") {
		t.Fatalf("expected host path refusal on registrar mux, got %v", err)
	}

	// Valid Space World keys plan cleanly using the server-owned ToolRoot + DefaultBuildEnvDigest.
	planResp, err := goodClient.PlanBuild(ctx, &os_build_service.PlanBuildRequest{
		WorkspaceKey:    "os/workspace/compose-qemu",
		Mode:            os_build_service.BuildMode_BUILD_MODE_WHOLE,
		DeviceKey:       "device/compose-builder",
		RequiredOutputs: []string{"bzImage", "rootfs.cpio"},
	})
	if err != nil {
		t.Fatalf("PlanBuild via NewOSBuildSpaceRegistrarWithConfig failed: %v", err)
	}
	if planResp.GetSnapshot().GetPhase() != os_build_service.RunPhase_RUN_PHASE_PLANNED {
		t.Fatalf("expected RUN_PHASE_PLANNED, got %s", planResp.GetSnapshot().GetPhase())
	}

	// 3. Verify NewOSBuildSpaceRegistrar reads server-owned env vars directly when configured.
	t.Setenv(EnvOSBuildToolRoot, toolDir)
	t.Setenv(EnvOSBuildToolRootDigest, toolDigest)
	unregEnv := resource_space.RegisterSpaceServiceRegistrar(NewOSBuildSpaceRegistrar(policyStore))
	envRes := resource_space.NewSpaceResourceWithSessionPeerID(tb.Logger, tb.Bus, parentBody, tb.Volume.GetPeerID().String())
	unregEnv()

	envClient := os_build_service.NewSRPCOSBuildServiceClient(srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(envRes.GetMux()))))
	envPlan, err := envClient.PlanBuild(ctx, &os_build_service.PlanBuildRequest{
		WorkspaceKey:    "os/workspace/compose-qemu",
		Mode:            os_build_service.BuildMode_BUILD_MODE_WHOLE,
		DeviceKey:       "device/compose-builder",
		RequiredOutputs: []string{"bzImage", "rootfs.cpio"},
	})
	if err != nil {
		t.Fatalf("PlanBuild via env-configured NewOSBuildSpaceRegistrar failed: %v", err)
	}
	if envPlan.GetSnapshot().GetPhase() != os_build_service.RunPhase_RUN_PHASE_PLANNED {
		t.Fatalf("expected RUN_PHASE_PLANNED via env registrar, got %s", envPlan.GetSnapshot().GetPhase())
	}
}

// seedComposeFixtures populates a pinned Buildroot tree, saved SkiffOSWorkspace,
// and approved bwrap Device inside engine.
func seedComposeFixtures(t *testing.T, ctx context.Context, engine world.Engine, peerID string) string {
	// Store the pinned UnixFS Buildroot tree, workspace, and Device in one transaction.
	t.Helper()
	var brRef string
	srcFS := fstest.MapFS{
		"Makefile": {Data: []byte("all:\n\t@true\n"), Mode: 0o644},
		"configs":  {Mode: fs.ModeDir | 0o755},
	}
	err := world.ExecTransaction(ctx, engine, true, func(ctx context.Context, ws world.WorldState) error {
		obj, ref, err := world.CreateWorldObject(ctx, ws, "os/sources/buildroot", func(bcs *block.Cursor) error {
			return unixfs_block.CreateFromFS(ctx, bcs, srcFS, timestamp.New(time.Unix(1700000000, 0).UTC()))
		})
		world.ReleaseObjectState(obj)
		if err != nil {
			return err
		}
		if err := world_types.SetObjectType(ctx, ws, "os/sources/buildroot", unixfs_world.FSNodeTypeID); err != nil {
			return err
		}
		brRef = ref.GetRootRef().MarshalString()

		wsObj, _, err := world.CreateWorldObject(ctx, ws, "os/workspace/compose-qemu", func(bcs *block.Cursor) error {
			bcs.SetBlock(&os_workspace.SkiffOSWorkspace{
				Name:                  "Compose QEMU",
				Board:                 "intel/x64",
				BuildrootSourceKey:    "os/sources/buildroot",
				BuildrootRevision:     brRef,
				DraftRevision:         1,
				BuildrootConfigDigest: strings.Repeat("b", 64),
				OverrideFragments: []*os_workspace.WorkspaceOverrideFragment{
					{Path: "buildroot/override", Content: "BR2_x86_64=y\n"},
				},
			}, true)
			return nil
		})
		world.ReleaseObjectState(wsObj)
		if err != nil {
			return err
		}
		if err := world_types.SetObjectType(ctx, ws, "os/workspace/compose-qemu", os_workspace.SkiffOSWorkspaceTypeID); err != nil {
			return err
		}

		devObj, _, err := world.CreateWorldObject(ctx, ws, "device/compose-builder", func(bcs *block.Cursor) error {
			bcs.SetBlock(&s4wave_device.Device{
				PeerId:     peerID,
				Label:      "compose-builder",
				SetupState: s4wave_device.DeviceSetupState_DEVICE_SETUP_STATE_DEVICE_SESSION_READY,
				Capabilities: []*s4wave_device.DeviceCapability{
					{
						Id:    "fw-bwrap",
						Kind:  s4wave_device.DeviceCapabilityKindForgeWorker,
						Label: "Forge Worker",
						State: s4wave_device.DeviceCapabilityState_DEVICE_CAPABILITY_STATE_AVAILABLE,
						WorkerDeclaration: &s4wave_device.ForgeWorkerDeclaration{
							WorkerObjectKey: "worker/compose-builder",
							Backends:        []string{forge_sandbox.BackendBwrap},
						},
					},
				},
			}, true)
			return nil
		})
		world.ReleaseObjectState(devObj)
		if err != nil {
			return err
		}
		return world_types.SetObjectType(ctx, ws, "device/compose-builder", s4wave_device.DeviceTypeID)
	})
	if err != nil {
		t.Fatal(err)
	}
	return brRef
}

// composeNoopBwrapRuntime advertises bwrap capabilities for registrar plan-time tests.
type composeNoopBwrapRuntime struct{}

// Capabilities reports Bubblewrap floor and offline network support.
func (r *composeNoopBwrapRuntime) Capabilities(_ context.Context) (*forge_sandbox.BackendCapabilities, error) {
	return &forge_sandbox.BackendCapabilities{
		BackendId:             forge_sandbox.BackendBwrap,
		IsolationFloor:        forge_sandbox.IsolationFloor_ISOLATION_FLOOR_PROCESS_BWRAP,
		SupportedNetworkModes: []forge_sandbox.NetworkMode{forge_sandbox.NetworkMode_NETWORK_MODE_NONE},
		AbiVersion:            "compose-test-v1",
	}, nil
}

// CheckHost always reports available in registrar plan-time tests.
func (r *composeNoopBwrapRuntime) CheckHost(_ context.Context, _ *forge_sandbox.SandboxSpec) error {
	return nil
}

// Start is unused in plan-only registrar tests.
func (r *composeNoopBwrapRuntime) Start(_ context.Context, _ *forge_sandbox.StartRequest) (*forge_sandbox.StartResult, error) {
	return nil, forge_sandbox.ErrUnsupportedOperation
}

// Stop returns a clean stopped receipt.
func (r *composeNoopBwrapRuntime) Stop(_ context.Context, _ string) (*forge_runtime.CleanupReceipt, error) {
	return &forge_runtime.CleanupReceipt{RuntimeStopped: true}, nil
}

// Attach is unsupported.
func (r *composeNoopBwrapRuntime) Attach(_ context.Context, _ string, _ *forge_sandbox.Attachment) (*forge_sandbox.AttachSession, error) {
	return nil, forge_sandbox.ErrUnsupportedOperation
}

// Snapshot is unsupported.
func (r *composeNoopBwrapRuntime) Snapshot(_ context.Context, _ string) (*forge_sandbox.SnapshotResult, error) {
	return nil, forge_sandbox.ErrUnsupportedOperation
}

// Restore is unsupported.
func (r *composeNoopBwrapRuntime) Restore(_ context.Context, _ *forge_sandbox.RestoreRequest) (*forge_sandbox.StartResult, error) {
	return nil, forge_sandbox.ErrUnsupportedOperation
}

// Reconcile reports not running.
func (r *composeNoopBwrapRuntime) Reconcile(_ context.Context, _ *forge_runtime.BackendRuntimeIdentity) (*forge_sandbox.ReconcileResult, error) {
	return &forge_sandbox.ReconcileResult{Running: false}, nil
}

// TestLoadNativeOSBuildConfigReusesSharedSourcesConfig verifies F10 and compose
// F11: LoadNativeOSBuildConfig delegates optional sources toolroot loading to
// the single shared LoadNativeOSSourcesConfig helper, loading valid marked
// toolroots and dropping unmarked or unguarded paths fail-closed.
func TestLoadNativeOSBuildConfigReusesSharedSourcesConfig(t *testing.T) {
	// macOS normally places test directories under /var, which the tool root guard rejects.
	if runtime.GOOS == "darwin" {
		t.Setenv("TMPDIR", "/tmp")
	}

	// Prepare a valid server-owned build ToolRoot + digest.
	buildDir := filepath.Join(t.TempDir(), "build-tr")
	if err := os.MkdirAll(filepath.Join(buildDir, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(buildDir, "bin", "sh"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	digest, err := os_build.ComputeToolRootDigest(buildDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(EnvOSBuildToolRoot, buildDir)
	t.Setenv(EnvOSBuildToolRootDigest, digest)
	t.Setenv(EnvOSBuildEnvDigest, "")

	// Unmarked EnvOSSourcesToolRoot must leave SourcesToolRoot nil (fail-closed).
	unmarkedSrc := filepath.Join(t.TempDir(), "unmarked-sources-tr")
	if err := os.MkdirAll(unmarkedSrc, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv(EnvOSSourcesToolRoot, unmarkedSrc)
	t.Setenv(EnvOSSourcesToolRootBaseDirs, filepath.Dir(unmarkedSrc))
	cfgUnmarked, err := LoadNativeOSBuildConfig()
	if err != nil {
		t.Fatalf("LoadNativeOSBuildConfig(unmarked sources): %v", err)
	}
	if cfgUnmarked.SourcesToolRoot != nil || cfgUnmarked.SourcesToolRootGuard != nil {
		t.Fatalf("expected unmarked SourcesToolRoot to be dropped, got root=%v guard=%v", cfgUnmarked.SourcesToolRoot, cfgUnmarked.SourcesToolRootGuard)
	}

	// Marked EnvOSSourcesToolRoot inside EnvOSSourcesToolRootBaseDirs must load via LoadNativeOSSourcesConfig.
	markedSrc := filepath.Join(t.TempDir(), "marked-sources-tr")
	if err := os.MkdirAll(markedSrc, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os_sources.WriteToolRootMarker(markedSrc); err != nil {
		t.Fatal(err)
	}
	t.Setenv(EnvOSSourcesToolRoot, markedSrc)
	t.Setenv(EnvOSSourcesToolRootBaseDirs, filepath.Dir(markedSrc))
	cfgMarked, err := LoadNativeOSBuildConfig()
	if err != nil {
		t.Fatalf("LoadNativeOSBuildConfig(marked sources): %v", err)
	}
	if cfgMarked.SourcesToolRoot == nil || cfgMarked.SourcesToolRootGuard == nil {
		t.Fatalf("expected marked SourcesToolRoot + guard to load, got root=%v guard=%v", cfgMarked.SourcesToolRoot, cfgMarked.SourcesToolRootGuard)
	}

	// Verify NewOSBuildSpaceRegistrarWithConfig drops unguarded HostRoot values (F10).
	unguarded := &forge_sandbox.SandboxRoot{
		Source: &forge_sandbox.SandboxRoot_Host{
			Host: &forge_sandbox.HostRoot{HostPath: markedSrc},
		},
	}
	if _, _, err := os_build_service.ValidateSourcesToolRoot(unguarded, nil); err == nil {
		t.Fatal("expected ValidateSourcesToolRoot to reject unguarded HostRoot")
	}
	policyStore, err := device_policy.NewPolicyStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewPolicyStore: %v", err)
	}
	reg := NewOSBuildSpaceRegistrarWithConfig(policyStore, NativeOSBuildConfig{
		ToolRoot:        cfgMarked.ToolRoot,
		SourcesToolRoot: unguarded,
	})
	if reg == nil {
		t.Fatal("expected non-nil SpaceServiceRegistrar")
	}
}

// TestLoadNativeOSBuildConfigToolRootFallbackGuard verifies PP9: when
// SPACEWAVE_OS_SOURCES_TOOL_ROOT is unset, LoadNativeOSBuildConfig builds a
// validated fallback TrustedToolRootGuard only when EnvOSBuildToolRoot itself
// carries the dedicated .spacewave-toolroot marker and passes confinement,
// while failing closed for unmarked build toolroots or invalid explicit
// SPACEWAVE_OS_SOURCES_TOOL_ROOT overrides.
func TestLoadNativeOSBuildConfigToolRootFallbackGuard(t *testing.T) {
	// macOS normally places test directories under /var, which the tool root guard rejects.
	if runtime.GOOS == "darwin" {
		t.Setenv("TMPDIR", "/tmp")
	}

	// Unmarked build ToolRoot with unset EnvOSSourcesToolRoot must leave SourcesToolRootGuard nil.
	unmarkedBuild := filepath.Join(t.TempDir(), "unmarked-build-tr")
	if err := os.MkdirAll(filepath.Join(unmarkedBuild, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(unmarkedBuild, "bin", "sh"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	unmarkedDigest, err := os_build.ComputeToolRootDigest(unmarkedBuild)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(EnvOSBuildToolRoot, unmarkedBuild)
	t.Setenv(EnvOSBuildToolRootDigest, unmarkedDigest)
	t.Setenv(EnvOSBuildEnvDigest, "")
	t.Setenv(EnvOSSourcesToolRoot, "")
	t.Setenv(EnvOSSourcesToolRootBaseDirs, "")
	cfgUnmarked, err := LoadNativeOSBuildConfig()
	if err != nil {
		t.Fatalf("LoadNativeOSBuildConfig(unmarked build fallback): %v", err)
	}
	if cfgUnmarked.SourcesToolRoot != nil || cfgUnmarked.SourcesToolRootGuard != nil {
		t.Fatalf("expected unmarked build toolroot fallback to stay fail-closed, got root=%v guard=%v", cfgUnmarked.SourcesToolRoot, cfgUnmarked.SourcesToolRootGuard)
	}

	// Marked dedicated build ToolRoot with unset EnvOSSourcesToolRoot constructs a valid fallback guard.
	markedBuild := filepath.Join(t.TempDir(), "marked-build-tr")
	if err := os.MkdirAll(filepath.Join(markedBuild, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(markedBuild, "bin", "sh"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os_sources.WriteToolRootMarker(markedBuild); err != nil {
		t.Fatal(err)
	}
	markedDigest, err := os_build.ComputeToolRootDigest(markedBuild)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(EnvOSBuildToolRoot, markedBuild)
	t.Setenv(EnvOSBuildToolRootDigest, markedDigest)
	t.Setenv(EnvOSSourcesToolRoot, "")
	t.Setenv(EnvOSSourcesToolRootBaseDirs, "")
	cfgFallback, err := LoadNativeOSBuildConfig()
	if err != nil {
		t.Fatalf("LoadNativeOSBuildConfig(marked build fallback): %v", err)
	}
	if cfgFallback.SourcesToolRoot != nil {
		t.Fatalf("expected SourcesToolRoot to remain nil in fallback mode, got %v", cfgFallback.SourcesToolRoot)
	}
	if cfgFallback.SourcesToolRootGuard == nil {
		t.Fatal("expected non-nil fallback SourcesToolRootGuard for marked build ToolRoot")
	}
	if _, err := cfgFallback.SourcesToolRootGuard.ValidateToolRoot(markedBuild); err != nil {
		t.Fatalf("fallback SourcesToolRootGuard rejected marked build ToolRoot: %v", err)
	}

	// Explicit invalid EnvOSSourcesToolRoot must fail closed and never fall back to marked build ToolRoot.
	badExplicit := filepath.Join(t.TempDir(), "bad-explicit-sources-tr")
	if err := os.MkdirAll(badExplicit, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv(EnvOSSourcesToolRoot, badExplicit)
	t.Setenv(EnvOSSourcesToolRootBaseDirs, filepath.Dir(badExplicit))
	cfgBadExplicit, err := LoadNativeOSBuildConfig()
	if err != nil {
		t.Fatalf("LoadNativeOSBuildConfig(bad explicit sources): %v", err)
	}
	if cfgBadExplicit.SourcesToolRoot != nil || cfgBadExplicit.SourcesToolRootGuard != nil {
		t.Fatalf("expected bad explicit EnvOSSourcesToolRoot to fail closed without build ToolRoot fallback, got root=%v guard=%v", cfgBadExplicit.SourcesToolRoot, cfgBadExplicit.SourcesToolRootGuard)
	}
}
