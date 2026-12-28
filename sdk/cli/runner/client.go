package runner

import (
	"context"

	"github.com/aperturerobotics/cli"
	s4wave_session "github.com/s4wave/spacewave/sdk/session"
	s4wave_status "github.com/s4wave/spacewave/sdk/status"
)

// ClientFactory opens a command-scoped Spacewave SDK client for the selected transport.
type ClientFactory interface {
	// NewClient opens a command-scoped Spacewave SDK client.
	NewClient(ctx context.Context, c *cli.Context) (Client, error)
	// StatusEndpoint returns the endpoint displayed in status output.
	StatusEndpoint(ctx context.Context, c *cli.Context) (string, error)
}

// Client is the minimal Spacewave session surface needed by shared CLI commands.
type Client interface {
	// Close releases the underlying client connection.
	Close()
	// MountSession mounts the session at idx.
	MountSession(ctx context.Context, idx uint32) (Session, error)
}

// Session is the minimal mounted session surface needed by shared CLI commands.
type Session interface {
	// Release releases the mounted session reference.
	Release()
	// GetSessionInfo fetches metadata for the mounted session.
	GetSessionInfo(ctx context.Context) (*s4wave_session.GetSessionInfoResponse, error)
	// WatchResourcesList opens a stream of session resource lists.
	WatchResourcesList(ctx context.Context) (ResourcesListStream, error)
	// WatchLockState opens a stream of session lock-state updates.
	WatchLockState(ctx context.Context) (LockStateStream, error)
	// WatchRecoveryStatus returns the session recovery status.
	WatchRecoveryStatus(ctx context.Context) (*s4wave_status.RecoveryStatus, error)
}

// ResourcesListStream streams session resource-list snapshots.
type ResourcesListStream interface {
	// Close closes the resource-list stream.
	Close() error
	// Recv receives the next resource-list snapshot.
	Recv() (*s4wave_session.WatchResourcesListResponse, error)
}

// LockStateStream streams session lock-state snapshots.
type LockStateStream interface {
	// Close closes the lock-state stream.
	Close() error
	// Recv receives the next lock-state snapshot.
	Recv() (*s4wave_session.WatchLockStateResponse, error)
}
