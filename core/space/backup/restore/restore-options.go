package space_backup_restore

import (
	space_backup "github.com/s4wave/spacewave/core/space/backup"
	unixfs_sync "github.com/s4wave/spacewave/db/unixfs/sync"
)

// RestoreOptions configures whole-Space restoration from a MountedBackup.
type RestoreOptions struct {
	// UnixFSOptions controls metadata restoration on extracted UnixFS trees.
	UnixFSOptions unixfs_sync.SyncOptions
	// BareGitRepos extracts git/repo objects as bare repositories when set;
	// otherwise the default HEAD working tree is checked out as well.
	BareGitRepos bool
	// OnSecret receives a cloned, decrypted SecretBackupEntry for each sealed
	// secret in the snapshot. RestoreAll scrubs the clone once OnSecret
	// returns and never writes plaintext secrets to disk on its own.
	OnSecret func(entry *space_backup.SecretBackupEntry) error
}

// DefaultRestoreOptions returns RestoreOptions configured for full-fidelity
// backup restoration with extended attributes and verbatim symlink targets.
func DefaultRestoreOptions() RestoreOptions {
	return RestoreOptions{
		UnixFSOptions: unixfs_sync.SyncOptions{
			PreserveXattrs:     true,
			PreserveLinkTarget: true,
		},
	}
}
