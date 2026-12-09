package storage

import (
	account_settings "github.com/s4wave/spacewave/core/account/settings"
	block_store_writeback "github.com/s4wave/spacewave/db/block/store/writeback"
)

// UploadStatus describes a block store's active storage backend and upload
// queue state.
type UploadStatus struct {
	// Backend is the storage backend holding the store, or nil when the store
	// uses the provider's default storage.
	Backend *account_settings.StorageBackend
	// Status is the writeback upload queue status.
	block_store_writeback.Status
}
