package os_build_service

import (
	"context"
	"time"

	"github.com/s4wave/spacewave/db/world"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	os_build "github.com/s4wave/spacewave/os/build"
	os_sources "github.com/s4wave/spacewave/os/sources"
	os_space "github.com/s4wave/spacewave/os/space"
	"github.com/sirupsen/logrus"
)

// Options configures one Space-scoped OSBuildService instance.
type Options struct {
	// Logger records build service lifecycle events.
	Logger *logrus.Entry
	// ParentSpaceID is the parent Space SharedObject ID owning the workspaces.
	ParentSpaceID string
	// ParentEngineID is the parent Space World engine ID.
	ParentEngineID string
	// ParentEngine commits explicitly authorized post-success promotions to the parent Space.
	ParentEngine world.Engine
	// ParentWorldState reads saved workspaces, devices, and pinned sources from the parent Space.
	ParentWorldState world.WorldState
	// Authorizer enforces caller binding and writer authority (required; fails closed if nil).
	Authorizer os_space.Authorizer
	// Provisioner creates and opens isolated disposable run sub-Spaces.
	Provisioner SubSpaceProvisioner
	// Consent enforces local DevicePolicy approval for Bubblewrap sandbox execution.
	Consent forge_sandbox.PolicyConsent
	// SandboxRuntime supplies the Bubblewrap SandboxRuntime for make show-info evaluation.
	SandboxRuntime forge_sandbox.SandboxRuntime
	// ShowInfoEvaluator optionally overrides Bubblewrap make show-info execution.
	ShowInfoEvaluator ShowInfoEvaluator
	// DownloadFetcher optionally overrides HTTP archive fetching for the growing downloads cache.
	DownloadFetcher DownloadFetcher
	// DefaultBuildEnvDigest supplies a fallback build environment pin when omitted in requests.
	DefaultBuildEnvDigest string
	// DefaultResolverVersion identifies the plan resolver version.
	DefaultResolverVersion string
	// DefaultClusterKey names the default Forge Cluster inside isolated run sub-Spaces.
	DefaultClusterKey string
	// SolveEntrypoint optionally overrides the whole-build solve step entrypoint.
	SolveEntrypoint []string
	// CompileEntrypoint optionally overrides the whole-build compile step entrypoint.
	CompileEntrypoint []string
	// AssembleEntrypoint optionally overrides the whole/graph assembly step entrypoint.
	AssembleEntrypoint []string
	// PackageEntrypoint optionally overrides per-package graph step entrypoints.
	PackageEntrypoint []string
	// ToolRoot pins the server-owned isolated read-only build tool root filesystem
	// by SHA-256 digest. Host "/" fallback is forbidden.
	ToolRoot *os_build.ToolRoot
	// SourcesToolRoot optionally pins a dedicated server-owned SandboxRoot for
	// os/sources/service.AssembleForBuildRun (falls back to ToolRoot with guard).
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
	// SourcesBoardRoleOutputsFn optionally overrides board role StagedOutput
	// construction from the completed board Forge Job.
	SourcesBoardRoleOutputsFn func(ctx context.Context, rawSnap *os_build.RunSnapshot, profile *os_sources.TargetProfile) ([]*os_sources.StagedOutput, error)
	// Now optionally supplies deterministic timestamps in tests.
	Now func() time.Time
	// NewRunID optionally supplies deterministic run IDs in tests.
	NewRunID func() string
}
