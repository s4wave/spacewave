package storage

import (
	provider_spacebackup "github.com/s4wave/spacewave/core/provider/spacebackup"
)

// SpaceBackupProvider is a provider account that backs up its Spaces to its
// storage backends from this device.
type SpaceBackupProvider interface {
	// SpaceBackups returns the backups kept on this device.
	SpaceBackups() *provider_spacebackup.Backups
}
