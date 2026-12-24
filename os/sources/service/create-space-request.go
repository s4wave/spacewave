package os_sources_service

import (
	"context"

	"github.com/s4wave/spacewave/net/peer"
	os_space "github.com/s4wave/spacewave/os/space"
)

// CreateSourceSpaceRequest specifies the inputs required to provision an
// isolated disposable child Space for one system-sources staging run.
type CreateSourceSpaceRequest struct {
	// LifecycleCtx governs the lifetime of the mounted child Space and Forge Worker.
	LifecycleCtx context.Context
	// HandoffID is the unique ULID identifying this staging run.
	HandoffID string
	// ParentSpaceID is the parent Space SharedObject ID.
	ParentSpaceID string
	// ClusterKey is the child Space Forge Cluster key.
	ClusterKey string
	// Device is the approved Space Device and Forge Worker metadata.
	Device *os_space.ApprovedDevice
	// Sender is the authenticated writer peer ID.
	Sender peer.ID
}
