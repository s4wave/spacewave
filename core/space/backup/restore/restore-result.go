package space_backup_restore

import space_backup "github.com/s4wave/spacewave/core/space/backup"

// RestoreResult summarizes what RestoreAll extracted from a MountedBackup.
type RestoreResult struct {
	// IndexKey is the snapshot key restored, relative to the backup prefix.
	IndexKey string
	// Seqno is the World seqno of the restored snapshot.
	Seqno uint64
	// UnixFS maps each restored UnixFS object key to its destination directory.
	UnixFS map[string]string
	// GitRepos maps each restored git/repo object key to its destination path.
	GitRepos map[string]string
	// Secrets lists the sorted object keys of sealed secrets in the snapshot.
	Secrets []string
	// SkippedSecrets records secrets that were unauthorized at backup time.
	SkippedSecrets []*space_backup.SkippedSecret
}
