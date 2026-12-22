package storage

import (
	"context"

	"github.com/s4wave/spacewave/core/provider/accountsettings"
	"github.com/s4wave/spacewave/db/block"
)

// BackendStore is a block store backed by a user storage backend bucket or
// database.
type BackendStore interface {
	block.StoreOps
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
	// StorageBackends returns the manager of the account's storage backends,
	// their credentials and the block stores placed on them.
	StorageBackends() *Manager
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
