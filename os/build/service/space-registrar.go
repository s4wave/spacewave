package os_build_service

import (
	"context"
	"time"

	"github.com/aperturerobotics/starpc/srpc"
	"github.com/pkg/errors"
	resource_space "github.com/s4wave/spacewave/core/resource/space"
	"github.com/s4wave/spacewave/db/world"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	"github.com/s4wave/spacewave/net/peer"
	os_build "github.com/s4wave/spacewave/os/build"
	os_sources "github.com/s4wave/spacewave/os/sources"
)

// startupRecoveryTimeout bounds synchronous boot recovery before serving RPCs.
const startupRecoveryTimeout = 5 * time.Second

// SpaceRegistrarConfig configures registration of the Space-scoped,
// Forge-Bubblewrap-isolated OSBuildService onto SpaceResource muxes.
type SpaceRegistrarConfig struct {
	// Runtime executes Bubblewrap-isolated Forge Sandbox builds and make show-info.
	Runtime forge_sandbox.SandboxRuntime
	// Consent enforces local DevicePolicy approval for each Space before execution.
	Consent forge_sandbox.PolicyConsent
	// DefaultBuildEnvDigest optionally supplies a default pinned build environment digest.
	DefaultBuildEnvDigest string
	// DefaultResolverVersion optionally overrides the resolver version pin.
	DefaultResolverVersion string
	// DefaultClusterKey optionally overrides the default child Space Forge Cluster key.
	DefaultClusterKey string
	// ToolRoot pins the server-owned isolated read-only build tool root filesystem
	// by SHA-256 digest. Host "/" fallback is forbidden.
	ToolRoot *os_build.ToolRoot
	// SourcesToolRoot optionally pins a dedicated server-owned SandboxRoot for
	// os/sources/service.AssembleForBuildRun.
	SourcesToolRoot *forge_sandbox.SandboxRoot
	// SourcesToolRootGuard enforces dedicated trusted toolroot confinement for
	// provider staging Forge Jobs.
	SourcesToolRootGuard *os_sources.TrustedToolRootGuard
	// SourcesVerifier optionally overrides os_sources.NewCompositeTrustVerifier.
	SourcesVerifier os_sources.TrustVerifier
	// SourcesRegistry optionally overrides os_sources_all.NewDefaultRegistry.
	SourcesRegistry *os_sources.Registry
	// SourcesSandboxRunner optionally overrides ForgeSandboxExecutor in tests.
	SourcesSandboxRunner os_sources.SandboxExecutor
	// SourcesStageMode defaults to StageModeSandbox (fail-closed).
	SourcesStageMode os_sources.StageMode
	// SourcesBoardRoleOutputsFn optionally overrides board role StagedOutput derivation.
	SourcesBoardRoleOutputsFn func(ctx context.Context, rawSnap *os_build.RunSnapshot, profile *os_sources.TargetProfile) ([]*os_sources.StagedOutput, error)
	// Now optionally supplies deterministic timestamps in tests.
	Now func() time.Time
	// ProvisionerFactory optionally overrides SubSpaceProvisioner creation in tests;
	// production leaves this nil so SpacewaveSubSpaceProvisioner is always used.
	ProvisionerFactory func(r *resource_space.SpaceResource) SubSpaceProvisioner
	// ShowInfoEvaluatorFactory optionally overrides ShowInfoEvaluator creation in tests.
	ShowInfoEvaluatorFactory func(r *resource_space.SpaceResource) ShowInfoEvaluator
	// DownloadFetcher optionally enables upstream HTTP(S) archive fetching for
	// the Space's growing UnixFS downloads cache.
	DownloadFetcher DownloadFetcher
}

// spaceResourceAuthorizer enforces SpaceResource caller binding and writer
// role checks on every OSBuildService RPC.
type spaceResourceAuthorizer struct {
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
	// Decode the mounted session peer ID when this Space is writable.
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
// the authorized, pinned, Forge-Bubblewrap-isolated OSBuildService onto each
// SpaceResource mux. It refuses registration when neither a sandbox
// Runtime+Consent nor a test ProvisionerFactory is provided.
func NewSpaceServiceRegistrar(cfg SpaceRegistrarConfig) resource_space.SpaceServiceRegistrar {
	return func(r *resource_space.SpaceResource, mux srpc.Mux) error {
		// Refuse to register an unsandboxed endpoint lacking runtime and consent gates.
		if cfg.ProvisionerFactory == nil && (cfg.Runtime == nil || cfg.Consent == nil) {
			return errors.New("os/build/service: Forge sandbox runtime and DevicePolicy consent are required")
		}
		if r == nil || r.GetWorldEngine() == nil || r.GetSpaceID() == "" {
			return nil
		}

		// Build the Space-scoped sub-Space provisioner and optional show-info evaluator.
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
		var showInfoEval ShowInfoEvaluator
		if cfg.ShowInfoEvaluatorFactory != nil {
			showInfoEval = cfg.ShowInfoEvaluatorFactory(r)
		}

		// Register the authorized Space-scoped OSBuildService on mux.
		parentEngine := r.GetWorldEngine()
		parentWS := world.NewEngineWorldState(parentEngine, true)
		svc := NewService(Options{
			Logger:                    r.GetLogger(),
			ParentSpaceID:             r.GetSpaceID(),
			ParentEngineID:            r.GetWorldEngineID(),
			ParentEngine:              parentEngine,
			ParentWorldState:          parentWS,
			Authorizer:                &spaceResourceAuthorizer{spaceRes: r},
			Provisioner:               provisioner,
			Consent:                   cfg.Consent,
			SandboxRuntime:            cfg.Runtime,
			ShowInfoEvaluator:         showInfoEval,
			DownloadFetcher:           cfg.DownloadFetcher,
			DefaultBuildEnvDigest:     cfg.DefaultBuildEnvDigest,
			DefaultResolverVersion:    cfg.DefaultResolverVersion,
			DefaultClusterKey:         cfg.DefaultClusterKey,
			ToolRoot:                  cfg.ToolRoot,
			SourcesToolRoot:           cfg.SourcesToolRoot,
			SourcesToolRootGuard:      cfg.SourcesToolRootGuard,
			SourcesVerifier:           cfg.SourcesVerifier,
			SourcesRegistry:           cfg.SourcesRegistry,
			SourcesSandboxRunner:      cfg.SourcesSandboxRunner,
			SourcesStageMode:          cfg.SourcesStageMode,
			SourcesBoardRoleOutputsFn: cfg.SourcesBoardRoleOutputsFn,
			Now:                       cfg.Now,
		})

		// Claim a live writable mount slot and run startup recovery synchronously
		// only on the 0 -> 1 transition before serving RPCs on mux.
		releaseMount := func() {}
		if hostPeer := svc.hostPeerID(); hostPeer != "" {
			var isFirst bool
			isFirst, releaseMount = defaultHostRecoveryGate.acquireMount(svc.parentSpaceID, hostPeer)
			if isFirst {
				recCtx, recCancel := context.WithTimeout(svc.opCtx, startupRecoveryTimeout)
				_ = svc.RecoverPersistedOperations(recCtx)
				recCancel()
			}
		}
		if err := SRPCRegisterOSBuildService(mux, svc); err != nil {
			svc.Close()
			releaseMount()
			return err
		}
		r.OnClose(func() {
			svc.Close()
			releaseMount()
		})
		return nil
	}
}

// _ enforces Authorizer interface compliance at compile time.
var _ Authorizer = (*spaceResourceAuthorizer)(nil)
