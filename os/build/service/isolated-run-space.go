package os_build_service

import (
	"context"

	os_build "github.com/s4wave/spacewave/os/build"
)

// IsolatedRunSpace holds one provisioned disposable child Space, its grant
// boundary, its Forge Cluster key, and cleanup/worker-loss handles.
type IsolatedRunSpace struct {
	// Child is the grant-enforcing os_build.ChildSpace wrapper.
	Child *os_build.ChildSpace
	// ChildSpaceID is the isolated sub-Space SharedObject ID.
	ChildSpaceID string
	// EngineID is the child Space World engine ID on the ControllerBus.
	EngineID string
	// ClusterKey is the Forge Cluster key inside the child Space.
	ClusterKey string
	// WorkerPeerID is the authenticated Worker peer ID linked inside the child Space.
	WorkerPeerID string
	// WorkerLostCh closes if the child Space's Forge Worker stops unexpectedly.
	WorkerLostCh <-chan struct{}
	// Release tears down the child Space mount and any local Forge controllers.
	Release func()
}

// SubSpaceProvisioner creates and reopens isolated disposable run sub-Spaces
// for OS build runs.
type SubSpaceProvisioner interface {
	// CreateRunSpace allocates and mounts a new isolated run sub-Space with
	// least-privilege ChildSpacePolicy and Forge execution wiring.
	CreateRunSpace(ctx context.Context, req CreateRunSpaceRequest) (*IsolatedRunSpace, error)
	// OpenRunSpace mounts an existing disposable run sub-Space for reconnect or
	// read-only artifact inspection.
	OpenRunSpace(ctx context.Context, childSpaceID string) (*os_build.ChildSpace, func(), error)
}
