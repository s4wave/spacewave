//go:build !js && !tinygo

package os_workspace_authoring_bridge

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/aperturerobotics/starpc/srpc"
	"github.com/pkg/errors"
	resource_space "github.com/s4wave/spacewave/core/resource/space"
	"github.com/s4wave/spacewave/db/world"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	"github.com/s4wave/spacewave/net/peer"
	os_kconfig "github.com/s4wave/spacewave/os/kconfig"
	os_kconfig_sandbox "github.com/s4wave/spacewave/os/kconfig/sandbox"
	os_workspace "github.com/s4wave/spacewave/os/workspace"
)

// SpaceRegistrarConfig configures registration of the Forge-sandboxed
// WorkspaceAuthoringService onto SpaceResource muxes.
type SpaceRegistrarConfig struct {
	// Runtime runs Kconfig solving strictly inside Forge Bubblewrap isolation.
	Runtime forge_sandbox.SandboxRuntime
	// Consent enforces DevicePolicy approval for each Space before solving.
	Consent forge_sandbox.PolicyConsent
	// ToolRoot is the explicit dedicated trusted read-only root directory bound
	// as / inside Bubblewrap (never host / or user home).
	ToolRoot string
	// HelperBinary locates spacewave-kconfig-eval on the host; when empty,
	// sibling lookup beside os.Executable() is attempted.
	HelperBinary string
	// BuildrootHostDir optionally points to a trusted worker-local read-only
	// Buildroot host/ sysroot containing the pinned cross-toolchain and
	// host-pahole for final Linux board parity. When empty,
	// SPACEWAVE_KCONFIG_BUILDROOT_HOST_DIR is checked and otherwise Linux runs
	// in explicit linux-preview mode. Never populated from Space RPC requests.
	BuildrootHostDir string
	// StagingRoot holds server-owned verified read-only World checkouts.
	StagingRoot string
	// ScratchRoot holds server-owned isolated writable scratch directories.
	ScratchRoot string
	// LinuxSourceRef optionally names a pinned Space World Linux source key@rev.
	LinuxSourceRef string
	// LinuxTarballRef optionally names a pinned Space World Linux tarball key@rev.
	LinuxTarballRef string
	// Now optionally supplies deterministic timestamps in tests.
	Now func() time.Time
	// EngineFactory optionally constructs the per-Space os_kconfig.Engine in
	// tests; production leaves this nil so os_kconfig_sandbox.Engine is always used.
	EngineFactory func(spaceID string) os_kconfig.Engine
}

// spaceResourceAuthorizer enforces SpaceResource caller binding and writer
// role checks on every WorkspaceAuthoringService RPC.
type spaceResourceAuthorizer struct {
	// spaceRes is the mounted SpaceResource owning this RPC mux.
	spaceRes *resource_space.SpaceResource
}

// CheckCaller enforces host-set or Space-bound plugin access.
func (a *spaceResourceAuthorizer) CheckCaller(ctx context.Context) error {
	return a.spaceRes.CheckSpaceCaller(ctx)
}

// CheckWriter enforces writable Space session and writer/owner role authority.
func (a *spaceResourceAuthorizer) CheckWriter(ctx context.Context) error {
	_, err := a.spaceRes.CheckSpaceWriter(ctx)
	return err
}

// WriterPeerID returns the decoded session peer ID, or empty on read-only mounts.
func (a *spaceResourceAuthorizer) WriterPeerID() peer.ID {
	// Decode the mounted session peer ID, returning empty on read-only or invalid values.
	raw := a.spaceRes.GetSessionPeerID()
	if raw == "" {
		return ""
	}
	id, err := peer.IDB58Decode(raw)
	if err != nil {
		return ""
	}
	return id
}

// NewSpaceServiceRegistrar constructs a SpaceServiceRegistrar that registers
// the authorized, World-pinned, Forge-sandboxed WorkspaceAuthoringService onto
// each SpaceResource mux. It refuses registration when neither a sandbox
// Runtime+Consent nor a test EngineFactory is provided.
func NewSpaceServiceRegistrar(cfg SpaceRegistrarConfig) resource_space.SpaceServiceRegistrar {
	return func(r *resource_space.SpaceResource, mux srpc.Mux) error {
		// Refuse to register an unsandboxed native endpoint.
		if cfg.EngineFactory == nil && (cfg.Runtime == nil || cfg.Consent == nil) {
			return errors.New("authoring bridge: Forge sandbox runtime and DevicePolicy consent are required")
		}
		if r == nil || r.GetWorldEngine() == nil {
			return nil
		}

		// Build the Space-scoped Forge-sandboxed Kconfig engine.
		spaceID := r.GetSpaceID()
		if spaceID == "" || sanitizeSpaceSegment(spaceID) != spaceID {
			// An unbound mount cannot authorize execution or own a staging tree.
			return nil
		}
		var engine os_kconfig.Engine
		if cfg.EngineFactory != nil {
			engine = cfg.EngineFactory(spaceID)
		} else {
			helperPath := resolveHelperBinary(cfg.HelperBinary)
			buildrootHostDir := resolveBuildrootHostDir(cfg.BuildrootHostDir)
			engine = os_kconfig_sandbox.NewEngine(os_kconfig_sandbox.Config{
				Runtime:          cfg.Runtime,
				Consent:          cfg.Consent,
				SpaceID:          spaceID,
				BackendID:        forge_sandbox.BackendBwrap,
				ToolRoot:         cfg.ToolRoot,
				HelperBinary:     helperPath,
				BuildrootHostDir: buildrootHostDir,
			})
		}

		// Scope staging and scratch paths per Space ID even when config roots are unset.
		baseStaging := strings.TrimSpace(cfg.StagingRoot)
		if baseStaging == "" {
			baseStaging = filepath.Join(os.TempDir(), "s4wave-os-authoring-stage")
		}
		stagingRoot := filepath.Join(baseStaging, spaceID)
		baseScratch := strings.TrimSpace(cfg.ScratchRoot)
		if baseScratch == "" {
			baseScratch = filepath.Join(os.TempDir(), "s4wave-os-authoring-scratch")
		}
		scratchRoot := filepath.Join(baseScratch, spaceID)

		// Register the authorized Space-scoped WorkspaceAuthoringService on mux.
		ws := world.NewEngineWorldState(r.GetWorldEngine(), true)
		svc := NewService(Options{
			Logger:          r.GetLogger(),
			WorldState:      ws,
			Engine:          engine,
			Authorizer:      &spaceResourceAuthorizer{spaceRes: r},
			SpaceID:         spaceID,
			StagingRoot:     stagingRoot,
			ScratchRoot:     scratchRoot,
			LinuxSourceRef:  cfg.LinuxSourceRef,
			LinuxTarballRef: cfg.LinuxTarballRef,
			Now:             cfg.Now,
		})
		return os_workspace.SRPCRegisterWorkspaceAuthoringService(mux, svc)
	}
}

// resolveHelperBinary returns configuredPath when set, then
// SPACEWAVE_KCONFIG_HELPER_BIN, or falls back to a sibling regular non-symlink
// spacewave-kconfig-eval binary beside the running executable.
func resolveHelperBinary(configuredPath string) string {
	// Prefer an explicitly configured helper binary path.
	if trimmed := strings.TrimSpace(configuredPath); trimmed != "" {
		return trimmed
	}
	if envPath := strings.TrimSpace(os.Getenv("SPACEWAVE_KCONFIG_HELPER_BIN")); envPath != "" {
		return envPath
	}

	// Fall back to a sibling spacewave-kconfig-eval regular file beside os.Executable.
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	candidate := filepath.Join(filepath.Dir(exe), "spacewave-kconfig-eval")
	if info, err := os.Lstat(candidate); err == nil && info.Mode().IsRegular() {
		return candidate
	}
	return ""
}

// resolveBuildrootHostDir returns configuredPath when set, or
// SPACEWAVE_KCONFIG_BUILDROOT_HOST_DIR from trusted worker environment.
// Empty selects explicit linux-preview mode without host fallback.
func resolveBuildrootHostDir(configuredPath string) string {
	if trimmed := strings.TrimSpace(configuredPath); trimmed != "" {
		return trimmed
	}
	return strings.TrimSpace(os.Getenv("SPACEWAVE_KCONFIG_BUILDROOT_HOST_DIR"))
}

// sanitizeSpaceSegment maps a Space ID into a safe single directory component.
func sanitizeSpaceSegment(spaceID string) string {
	// Fall back to "default" when no Space ID is present.
	trimmed := strings.TrimSpace(spaceID)
	if trimmed == "" {
		return "default"
	}

	// Retain only filesystem-safe ASCII characters in the path segment.
	var b strings.Builder
	for _, r := range trimmed {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	return b.String()
}

// _ is a type assertion.
var _ Authorizer = (*spaceResourceAuthorizer)(nil)
