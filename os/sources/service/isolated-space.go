package os_sources_service

import (
	"context"

	"github.com/s4wave/spacewave/db/world"
	"github.com/s4wave/spacewave/net/peer"
	os_sources "github.com/s4wave/spacewave/os/sources"
)

// IsolatedSourceSpace holds a mounted disposable child Space World and its
// Bubblewrap Forge Cluster/Worker used for one system-sources staging run.
type IsolatedSourceSpace struct {
	// ChildSpaceID is the provider resource ID of the disposable child Space.
	ChildSpaceID string
	// EngineID is the mounted WorldEngine ID of the child Space.
	EngineID string
	// Engine commits staged UnixFS trees, Forge Jobs, and HandoffRecord inside the child Space.
	Engine world.Engine
	// WorldState reads and watches revisions of the disposable child Space.
	WorldState world.WorldState
	// ClusterKey is the Forge Cluster object key inside the child Space.
	ClusterKey string
	// WorkerPeerID is the authenticated peer ID of the child Space's Forge Worker.
	WorkerPeerID string
	// Sender is the authenticated writer peer ID inside the child Space.
	Sender peer.ID
	// SandboxRunner optionally overrides ForgeSandboxExecutor in hermetic tests.
	SandboxRunner os_sources.SandboxExecutor
	// Release tears down the child Forge Worker controllers and unmounts the child Space.
	Release func()
}

// SubSpaceProvisioner creates and reopens isolated disposable child Spaces for
// system-sources staging and crash-safe HandoffRecord readback.
type SubSpaceProvisioner interface {
	// CreateSourceSpace creates and mounts a fresh disposable child Space with a
	// real Bubblewrap Forge Cluster and Worker.
	CreateSourceSpace(ctx context.Context, req CreateSourceSpaceRequest) (*IsolatedSourceSpace, error)
	// OpenSourceSpace mounts an existing disposable child Space read-only for
	// WatchHandoff, InspectHandoff, or PromoteHandoff readback.
	OpenSourceSpace(ctx context.Context, childSpaceID string) (world.WorldState, func(), error)
}
