//go:build !js

package spacewave_compose

import (
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/aperturerobotics/starpc/srpc"
	device_policy "github.com/s4wave/spacewave/core/device/policy"
	resource_space "github.com/s4wave/spacewave/core/resource/space"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	sandbox_bwrap "github.com/s4wave/spacewave/forge/sandbox/bwrap"
	os_sources "github.com/s4wave/spacewave/os/sources"
	os_sources_service "github.com/s4wave/spacewave/os/sources/service"
)

const (
	// EnvOSSourcesToolRoot configures the server-owned dedicated read-only
	// sandbox toolroot directory for OSSourcesService staging. Host "/" and
	// user directories are forbidden and rejected fail-closed.
	EnvOSSourcesToolRoot = "SPACEWAVE_OS_SOURCES_TOOL_ROOT"
	// EnvOSSourcesToolRootBaseDirs lists os.PathListSeparator-delimited parent
	// directories permitted to hold dedicated guarded sandbox toolroots.
	EnvOSSourcesToolRootBaseDirs = "SPACEWAVE_OS_SOURCES_TOOL_ROOT_BASE_DIRS"
)

// osSourcesServiceOnce ensures the Space-scoped OSSourcesService registrar is
// registered at most once per host process.
var osSourcesServiceOnce sync.Once

// NativeOSSourcesConfig holds server-owned native runtime settings for
// OSSourcesService. None of these fields are ever accepted from RPC callers.
type NativeOSSourcesConfig struct {
	// ToolRoot pins the server-owned dedicated sandbox toolroot (never host /).
	ToolRoot *forge_sandbox.SandboxRoot
	// ToolRootGuard enforces symlink-aware dedicated trusted toolroot confinement.
	ToolRootGuard *os_sources.TrustedToolRootGuard
	// Runtime optionally overrides the Bubblewrap SandboxRuntime in tests.
	Runtime forge_sandbox.SandboxRuntime
}

// LoadNativeOSSourcesConfig reads and validates server-owned OSSourcesService
// runtime configuration from process environment variables. It fails closed
// when the toolroot is unset, relative, host "/", inside $HOME, or missing
// the dedicated .spacewave-toolroot marker.
func LoadNativeOSSourcesConfig() (NativeOSSourcesConfig, error) {
	// Read dedicated toolroot path and trusted base directories from environment.
	rawRoot := strings.TrimSpace(os.Getenv(EnvOSSourcesToolRoot))
	if rawRoot == "" {
		return NativeOSSourcesConfig{}, os_sources_service.ErrToolRootRequired
	}
	var baseDirs []string
	if rawBases := strings.TrimSpace(os.Getenv(EnvOSSourcesToolRootBaseDirs)); rawBases != "" {
		for _, part := range filepath.SplitList(rawBases) {
			if trimmed := strings.TrimSpace(part); trimmed != "" {
				baseDirs = append(baseDirs, trimmed)
			}
		}
	}
	if len(baseDirs) == 0 {
		baseDirs = []string{filepath.Dir(filepath.Clean(rawRoot))}
	}

	// Enforce symlink-aware trusted toolroot confinement before exposing ToolRoot.
	guard := os_sources.NewTrustedToolRootGuard(baseDirs...)
	resolved, err := guard.ValidateToolRoot(rawRoot)
	if err != nil {
		return NativeOSSourcesConfig{}, err
	}
	return NativeOSSourcesConfig{
		ToolRoot: &forge_sandbox.SandboxRoot{
			Source: &forge_sandbox.SandboxRoot_Host{
				Host: &forge_sandbox.HostRoot{HostPath: resolved},
			},
		},
		ToolRootGuard: guard,
	}, nil
}

// NewOSSourcesSpaceRegistrar constructs the Space-scoped, authorized,
// World-pinned, Forge-Bubblewrap-isolated OSSourcesService registrar backed by
// devicePolicy and server-owned native runtime config. When runtime config is
// unset or invalid, ToolRoot stays nil so StageAndAssembleHandoff fails closed
// without host "/" fallback.
func NewOSSourcesSpaceRegistrar(devicePolicy *device_policy.PolicyStore) resource_space.SpaceServiceRegistrar {
	// Gate every Bubblewrap execution through local DevicePolicy and load server-owned config per mount.
	consent := forge_sandbox.NewDevicePolicyGate(
		devicePolicy.Snapshot,
		[]string{forge_sandbox.BackendBwrap},
		true,
	)
	runtime := sandbox_bwrap.NewRuntime("", consent)
	return func(r *resource_space.SpaceResource, mux srpc.Mux) error {
		cfg, err := LoadNativeOSSourcesConfig()
		if err != nil {
			cfg = NativeOSSourcesConfig{}
		}
		reg := os_sources_service.NewSpaceServiceRegistrar(
			os_sources_service.SpaceRegistrarConfig{
				Runtime:       runtime,
				Consent:       consent,
				ToolRoot:      cfg.ToolRoot,
				ToolRootGuard: cfg.ToolRootGuard,
			},
		)
		return reg(r, mux)
	}
}

// NewOSSourcesSpaceRegistrarWithConfig constructs the Space-scoped
// OSSourcesService registrar with an explicit server-owned config. Any invalid
// or unguarded HostRoot is dropped so StageAndAssembleHandoff fails closed.
func NewOSSourcesSpaceRegistrarWithConfig(
	devicePolicy *device_policy.PolicyStore,
	cfg NativeOSSourcesConfig,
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

	// Retain ToolRoot only when it passes non-host or guarded HostRoot validation.
	toolRoot := cfg.ToolRoot
	if hr := toolRoot.GetHost(); hr != nil {
		if cfg.ToolRootGuard == nil {
			toolRoot = nil
		} else if resolved, err := cfg.ToolRootGuard.ValidateToolRoot(hr.GetHostPath()); err != nil {
			toolRoot = nil
		} else {
			toolRoot = &forge_sandbox.SandboxRoot{
				Source: &forge_sandbox.SandboxRoot_Host{
					Host: &forge_sandbox.HostRoot{HostPath: resolved},
				},
			}
		}
	}
	return os_sources_service.NewSpaceServiceRegistrar(
		os_sources_service.SpaceRegistrarConfig{
			Runtime:       runtime,
			Consent:       consent,
			ToolRoot:      toolRoot,
			ToolRootGuard: cfg.ToolRootGuard,
		},
	)
}

// RegisterOSSourcesService registers the Space-scoped, Forge-Bubblewrap-isolated
// OSSourcesService onto every mounted SpaceResource mux once per process.
func RegisterOSSourcesService(devicePolicy *device_policy.PolicyStore) {
	osSourcesServiceOnce.Do(func() {
		resource_space.RegisterSpaceServiceRegistrar(NewOSSourcesSpaceRegistrar(devicePolicy))
	})
}
