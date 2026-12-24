package os_sources_service

import (
	"time"

	"github.com/aperturerobotics/starpc/srpc"
	"github.com/pkg/errors"
	resource_space "github.com/s4wave/spacewave/core/resource/space"
	"github.com/s4wave/spacewave/db/world"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	os_sources "github.com/s4wave/spacewave/os/sources"
	os_space "github.com/s4wave/spacewave/os/space"
)

// SpaceRegistrarConfig configures registration of the Space-scoped,
// Forge-Bubblewrap-isolated OSSourcesService onto SpaceResource muxes.
type SpaceRegistrarConfig struct {
	// Runtime executes Bubblewrap-isolated Forge Sandbox staging on Linux.
	Runtime forge_sandbox.SandboxRuntime
	// Consent enforces local DevicePolicy approval for each Space before staging.
	Consent forge_sandbox.PolicyConsent
	// ToolRoot pins the server-owned dedicated sandbox toolroot (never host /).
	ToolRoot *forge_sandbox.SandboxRoot
	// ToolRootGuard enforces symlink-aware dedicated trusted toolroot confinement.
	ToolRootGuard *os_sources.TrustedToolRootGuard
	// DefaultClusterKey optionally overrides the child Space Forge Cluster key.
	DefaultClusterKey string
	// Now optionally supplies deterministic timestamps in tests.
	Now func() time.Time
	// ProvisionerFactory optionally overrides SubSpaceProvisioner creation in tests;
	// production leaves this nil so SpacewaveSubSpaceProvisioner is always used.
	ProvisionerFactory func(r *resource_space.SpaceResource) SubSpaceProvisioner
	// StageMode overrides production StageModeSandbox only in explicit hermetic tests.
	StageMode os_sources.StageMode
}

// NewSpaceServiceRegistrar constructs a SpaceServiceRegistrar that registers
// the authorized, pinned, Forge-Bubblewrap-isolated OSSourcesService onto each
// SpaceResource mux. It refuses registration when neither a sandbox
// Runtime+Consent nor a test ProvisionerFactory is provided.
func NewSpaceServiceRegistrar(cfg SpaceRegistrarConfig) resource_space.SpaceServiceRegistrar {
	return func(r *resource_space.SpaceResource, mux srpc.Mux) error {
		// Refuse to register an unsandboxed endpoint lacking runtime and consent gates.
		if cfg.ProvisionerFactory == nil && (cfg.Runtime == nil || cfg.Consent == nil) {
			return errors.New("os/sources/service: Forge sandbox runtime and DevicePolicy consent are required")
		}
		if r == nil || r.GetWorldEngine() == nil || r.GetSpaceID() == "" {
			return nil
		}

		// Build the Space-scoped sub-Space provisioner and register OSSourcesService on mux.
		var provisioner SubSpaceProvisioner
		if cfg.ProvisionerFactory != nil {
			provisioner = cfg.ProvisionerFactory(r)
		} else {
			provisioner = NewSpacewaveSubSpaceProvisioner(
				r.GetLogger(),
				r.GetBus(),
				r.GetWorldEngineID(),
				cfg.Runtime,
				cfg.Consent,
			)
		}
		parentEngine := r.GetWorldEngine()
		parentWS := world.NewEngineWorldState(parentEngine, true)
		svc := NewService(Options{
			Logger:            r.GetLogger(),
			ParentSpaceID:     r.GetSpaceID(),
			ParentEngineID:    r.GetWorldEngineID(),
			ParentEngine:      parentEngine,
			ParentWorldState:  parentWS,
			Authorizer:        os_space.NewAuthorizer(r),
			Provisioner:       provisioner,
			Consent:           cfg.Consent,
			ToolRoot:          cfg.ToolRoot,
			ToolRootGuard:     cfg.ToolRootGuard,
			StageMode:         cfg.StageMode,
			DefaultClusterKey: cfg.DefaultClusterKey,
			Now:               cfg.Now,
		})
		if err := SRPCRegisterOSSourcesService(mux, svc); err != nil {
			svc.Close()
			return err
		}
		r.OnClose(svc.Close)
		return nil
	}
}
