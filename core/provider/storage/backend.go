package storage

import (
	"context"
	"time"

	account_settings "github.com/s4wave/spacewave/core/account/settings"
	"github.com/s4wave/spacewave/core/provider/accountsettings"
	"github.com/s4wave/spacewave/db/block"
	block_store_s3 "github.com/s4wave/spacewave/db/block/store/s3"
)

// BackendStore is a block store backed by a user storage backend bucket or
// database.
type BackendStore interface {
	block.StoreOps
	// Reclaim drops blocks live reports dead, calling fence after listing and
	// before deleting. Returns the next scheduled reclaim time, or zero.
	Reclaim(
		ctx context.Context,
		fence func(context.Context) error,
		live func(context.Context, []*block.BlockRef) ([]bool, error),
	) (time.Time, error)
	// Close releases the store's open readers and connections.
	Close()
}

// BackendProvider is the provider-account capability interface for managing
// user storage backends and Space block-store placements.
type BackendProvider interface {
	accountsettings.StoreProvider
	accountsettings.Provider
	// SobjectBlockStoreID returns the block store ID for a SharedObject ID.
	SobjectBlockStoreID(sharedObjectID string) string
	// CheckStorageBackend runs the connectivity check against a saved backend.
	CheckStorageBackend(ctx context.Context, backendID string) (*block_store_s3.CheckResult, error)
	// AddStorageBackend probes and saves an S3 storage backend and its Secret.
	AddStorageBackend(
		ctx context.Context,
		displayName string,
		location *account_settings.S3Location,
		creds *block_store_s3.Credentials,
		setDefault bool,
	) (string, *block_store_s3.CheckResult, error)
	// RemoveStorageBackend removes an unused backend and deletes its Secret.
	RemoveStorageBackend(ctx context.Context, backendID string) error
	// SetDefaultStorageBackend selects the default backend for new Spaces.
	SetDefaultStorageBackend(ctx context.Context, backendID string) error
	// SetStorageBackendPricing overrides the reclaim price list for a backend.
	SetStorageBackendPricing(
		ctx context.Context,
		backendID string,
		pricing *block_store_s3.Pricing,
	) error
	// ResolveNewSpaceStorageBackend resolves the backend ID for a new Space.
	ResolveNewSpaceStorageBackend(
		ctx context.Context,
		requestedID string,
		accountStorage bool,
	) (string, error)
	// PlaceBlockStore updates a block store's placement in AccountSettings.
	PlaceBlockStore(ctx context.Context, placement *account_settings.BlockStorePlacement) error
	// WatchStorageUploadStatus streams upload progress for a SharedObject's block store.
	WatchStorageUploadStatus(
		ctx context.Context,
		sharedObjectID string,
		fn func(UploadStatus) error,
	) error
	// MoveStorage moves a SharedObject's blocks to backendID (or provider
	// default when empty) and streams progress.
	MoveStorage(
		ctx context.Context,
		sharedObjectID string,
		backendID string,
		fn func(MoveProgress) error,
	) error
}
