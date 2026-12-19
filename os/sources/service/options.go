package os_sources_service

import (
	"context"
	"time"

	"github.com/s4wave/spacewave/db/world"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	"github.com/s4wave/spacewave/net/peer"
	os_sources "github.com/s4wave/spacewave/os/sources"
	"github.com/sirupsen/logrus"
)

// Authorizer enforces SpaceResource caller binding and writer role checks on
// every OSSourcesService RPC.
type Authorizer interface {
	// CheckCaller returns nil only for host-set callers or plugins bound to this Space.
	CheckCaller(ctx context.Context) error
	// CheckWriter returns nil only when this mounted Space holds writer or owner authority.
	CheckWriter(ctx context.Context) error
	// WriterPeerID returns the authenticated writer peer ID, or empty on read-only mounts.
	WriterPeerID() peer.ID
}

// Options configures a Space-scoped OSSourcesService instance.
type Options struct {
	// Logger receives structured service diagnostics.
	Logger *logrus.Entry
	// ParentSpaceID is the provider resource ID identifying this Space.
	ParentSpaceID string
	// ParentEngineID is the WorldEngine ID of this Space.
	ParentEngineID string
	// ParentEngine commits authorized SaveWorkspaceOp and PromoteHandoff transactions.
	ParentEngine world.Engine
	// ParentWorldState reads pinned workspaces, Devices, and source trees from this Space.
	ParentWorldState world.WorldState
	// Authorizer enforces Space caller binding and writer authority.
	Authorizer Authorizer
	// Provisioner creates and reopens isolated disposable child sub-Spaces.
	Provisioner SubSpaceProvisioner
	// Consent enforces local DevicePolicy approval for Bubblewrap execution.
	Consent forge_sandbox.PolicyConsent
	// Registry supplies the five os/sources providers (defaults to os_sources_all.NewDefaultRegistry()).
	Registry *os_sources.Registry
	// Verifier verifies Ed25519 and isolated OpenPGP signatures (defaults to NewCompositeTrustVerifier()).
	Verifier os_sources.TrustVerifier
	// ToolRoot is the server-owned non-host Forge Sandbox toolroot for staging.
	ToolRoot *forge_sandbox.SandboxRoot
	// ToolRootGuard enforces symlink-aware dedicated trusted toolroot confinement.
	ToolRootGuard *os_sources.TrustedToolRootGuard
	// StageMode overrides production StageModeSandbox only in explicit hermetic unit tests.
	StageMode os_sources.StageMode
	// DefaultClusterKey optionally overrides the default child Space Forge Cluster key.
	DefaultClusterKey string
	// Now optionally supplies deterministic timestamps in tests.
	Now func() time.Time
	// NewHandoffID optionally supplies deterministic ULIDs in tests.
	NewHandoffID func() string
}
