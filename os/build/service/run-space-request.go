package os_build_service

import (
	"context"

	"github.com/s4wave/spacewave/net/peer"
	os_space "github.com/s4wave/spacewave/os/space"
)

// CreateRunSpaceRequest describes the isolated disposable run sub-Space to
// provision for one Spacewave OS build run.
type CreateRunSpaceRequest struct {
	// LifecycleCtx governs long-lived mounts and Forge Worker controllers for
	// the disposable run sub-Space so unary PlanBuild RPC return does not tear
	// them down. Defaults to context.WithoutCancel(ctx) when nil.
	LifecycleCtx context.Context
	// RunID uniquely identifies the build run.
	RunID string
	// ParentSpaceID is the parent Space SharedObject ID.
	ParentSpaceID string
	// ClusterKey is the Forge Cluster object key inside the disposable sub-Space.
	ClusterKey string
	// Device holds the validated, approved Space Device and Forge Worker metadata.
	Device *os_space.ApprovedDevice
	// ReadInputs lists exact parent Space object keys granted for read-only copy.
	ReadInputs map[string]struct{}
	// PromoteTargets lists exact parent Space object keys pre-authorized for promotion.
	PromoteTargets map[string]struct{}
	// Sender is the authenticated writer peer ID for child Space operations.
	Sender peer.ID
}
