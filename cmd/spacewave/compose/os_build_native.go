//go:build !js

package spacewave_compose

import (
	"path/filepath"
	"strings"
	"sync"

	"github.com/aperturerobotics/starpc/srpc"
	device_policy "github.com/s4wave/spacewave/core/device/policy"
	resource_space "github.com/s4wave/spacewave/core/resource/space"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	sandbox_bwrap "github.com/s4wave/spacewave/forge/sandbox/bwrap"
	os_build "github.com/s4wave/spacewave/os/build"
	os_build_service "github.com/s4wave/spacewave/os/build/service"
	os_sources "github.com/s4wave/spacewave/os/sources"
)

// osBuildServiceOnce ensures the Space-scoped OSBuildService registrar is
// registered at most once per host process.
var osBuildServiceOnce sync.Once

// NewOSBuildSpaceRegistrar constructs the Space-scoped, authorized,
// World-pinned, Forge-Bubblewrap-isolated OSBuildService registrar backed by
// devicePolicy and server-owned native runtime config (SPACEWAVE_OS_BUILD_TOOL_ROOT
// and SPACEWAVE_OS_BUILD_TOOL_ROOT_DIGEST). When runtime config is unset or
// invalid, ToolRoot stays nil so PlanBuild fails closed without host "/" fallback.
func NewOSBuildSpaceRegistrar(devicePolicy *device_policy.PolicyStore) resource_space.SpaceServiceRegistrar {
	// Gate every Bubblewrap execution through local DevicePolicy and load server-owned config per mount.
	consent := forge_sandbox.NewDevicePolicyGate(
		devicePolicy.Snapshot,
		[]string{forge_sandbox.BackendBwrap},
		true,
	)
	runtime := sandbox_bwrap.NewRuntime("", consent)
	return func(r *resource_space.SpaceResource, mux srpc.Mux) error {
		cfg, err := LoadNativeOSBuildConfig()
		if err != nil {
			cfg = NativeOSBuildConfig{}
		}
		reg := os_build_service.NewSpaceServiceRegistrar(
			os_build_service.SpaceRegistrarConfig{
				Runtime:               runtime,
				Consent:               consent,
				ToolRoot:              cfg.ToolRoot,
				DownloadFetcher:       &os_build_service.HTTPDownloadFetcher{},
				DefaultBuildEnvDigest: cfg.DefaultBuildEnvDigest,
				SourcesToolRoot:       cfg.SourcesToolRoot,
				SourcesToolRootGuard:  cfg.SourcesToolRootGuard,
			},
		)
		return reg(r, mux)
	}
}

// NewOSBuildSpaceRegistrarWithConfig constructs the Space-scoped OSBuildService
// registrar with an explicit server-owned NativeOSBuildConfig. Any invalid or
// host "/" ToolRoot is dropped so PlanBuild fails closed.
func NewOSBuildSpaceRegistrarWithConfig(
	devicePolicy *device_policy.PolicyStore,
	cfg NativeOSBuildConfig,
) resource_space.SpaceServiceRegistrar {
	// Gate every Bubblewrap execution through local DevicePolicy.
	consent := forge_sandbox.NewDevicePolicyGate(
		devicePolicy.Snapshot,
		[]string{forge_sandbox.BackendBwrap},
		true,
	)
	runtime := cfg.Runtime
	if runtime == nil {
		runtime = sandbox_bwrap.NewRuntime("", consent)
	}

	// Retain only a statically valid non-root server-owned ToolRoot and digest.
	var toolRoot *os_build.ToolRoot
	envDigest := strings.TrimSpace(cfg.DefaultBuildEnvDigest)
	if cfg.ToolRoot != nil && cfg.ToolRoot.ValidatePath() == nil {
		toolRoot = &os_build.ToolRoot{
			HostPath: cfg.ToolRoot.HostPath,
			Digest:   cfg.ToolRoot.Digest,
		}
		if envDigest == "" {
			envDigest = toolRoot.Digest
		}
	}

	// Validate SourcesToolRoot through the shared guard helper, dropping unguarded or invalid HostRoot values (F10),
	// while preserving a valid fallback SourcesToolRootGuard bound to toolRoot when SourcesToolRoot is nil (PP9).
	var sourcesRoot *forge_sandbox.SandboxRoot
	var sourcesGuard *os_sources.TrustedToolRootGuard
	if cfg.SourcesToolRoot != nil {
		if validRoot, validGuard, err := os_build_service.ValidateSourcesToolRoot(cfg.SourcesToolRoot, cfg.SourcesToolRootGuard); err == nil {
			sourcesRoot = validRoot
			sourcesGuard = validGuard
		}
	} else if cfg.SourcesToolRootGuard != nil && toolRoot != nil {
		fallbackRoot := &forge_sandbox.SandboxRoot{
			Source: &forge_sandbox.SandboxRoot_Host{
				Host: &forge_sandbox.HostRoot{HostPath: filepath.Clean(toolRoot.HostPath)},
			},
		}
		if _, validGuard, err := os_build_service.ValidateSourcesToolRoot(fallbackRoot, cfg.SourcesToolRootGuard); err == nil {
			sourcesGuard = validGuard
		}
	}
	return os_build_service.NewSpaceServiceRegistrar(
		os_build_service.SpaceRegistrarConfig{
			Runtime:               runtime,
			Consent:               consent,
			ToolRoot:              toolRoot,
			DownloadFetcher:       &os_build_service.HTTPDownloadFetcher{},
			DefaultBuildEnvDigest: envDigest,
			SourcesToolRoot:       sourcesRoot,
			SourcesToolRootGuard:  sourcesGuard,
		},
	)
}

// RegisterOSBuildService registers the Space-scoped, Forge-Bubblewrap-isolated
// OSBuildService onto every mounted SpaceResource mux once per process.
func RegisterOSBuildService(devicePolicy *device_policy.PolicyStore) {
	osBuildServiceOnce.Do(func() {
		resource_space.RegisterSpaceServiceRegistrar(NewOSBuildSpaceRegistrar(devicePolicy))
	})
}
