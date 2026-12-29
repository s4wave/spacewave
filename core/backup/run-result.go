package core_backup

import s4wave_backup "github.com/s4wave/spacewave/sdk/backup"

// RunResult is the output of one finished Mac backup pass.
type RunResult struct {
	// Profile is the MachineProfile persisted to the World.
	Profile *s4wave_backup.MachineProfile
	// Snapshot is the immutable BackupSnapshot persisted to the World.
	Snapshot *s4wave_backup.BackupSnapshot
	// SnapshotObjectKey is the World object key of Snapshot.
	SnapshotObjectKey string
	// SnapshotFilesObjectKey is the immutable UnixFS World object key pinned by Snapshot.
	SnapshotFilesObjectKey string
}
