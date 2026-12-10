package storage

import (
	"context"

	account_settings "github.com/s4wave/spacewave/core/account/settings"
)

// SpaceBackupProvider is a provider account that backs up its Spaces to its
// storage backends from this device.
type SpaceBackupProvider interface {
	// SetSpaceBackup creates or updates a backup of a Space to a storage
	// backend and returns it with its ID. An empty ID reuses the backup of
	// the same Space and backend, if any.
	SetSpaceBackup(ctx context.Context, conf *account_settings.SpaceBackup) (*account_settings.SpaceBackup, error)
	// RunSpaceBackup starts a pass of a backup, or joins the running one,
	// and calls emit with each state of that pass until it settles. Ending
	// ctx stops the stream, not the pass.
	RunSpaceBackup(ctx context.Context, id string, emit func(*account_settings.SpaceBackupState) error) error
	// WatchSpaceBackups calls emit with the state of every backup on this
	// device, then again on each change.
	WatchSpaceBackups(ctx context.Context, emit func(*account_settings.SpaceBackupList) error) error
}
