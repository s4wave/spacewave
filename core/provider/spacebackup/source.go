package provider_spacebackup

import (
	"context"

	account_settings "github.com/s4wave/spacewave/core/account/settings"
)

// Source reads the account's Spaces and writes their backups.
type Source interface {
	// CheckBackup returns an error unless the account holds the Space and the
	// storage backend a backup names, and the backend can hold backups.
	CheckBackup(ctx context.Context, conf *account_settings.SpaceBackup) error
	// RunPass runs one pass of a backup and returns its settled state, calling
	// progress while it copies.
	RunPass(
		ctx context.Context,
		conf *account_settings.SpaceBackup,
		progress func(*account_settings.SpaceBackupProgress),
	) *account_settings.SpaceBackupState
	// WatchHead calls changed with the seqno of the installed checkpoint of the
	// backup's Space, then again each time the checkpoint may have changed,
	// until ctx ends.
	WatchHead(ctx context.Context, conf *account_settings.SpaceBackup, changed func(seqno uint64)) error
}
