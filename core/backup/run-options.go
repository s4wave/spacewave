package core_backup

import (
	"time"

	backup_gitscan "github.com/s4wave/spacewave/core/backup/gitscan"
	"github.com/s4wave/spacewave/db/unixfs/folder"
)

// RunOptions configures one Mac backup capture pass.
type RunOptions struct {
	// HomeDir is the machine home directory to classify and back up.
	HomeDir string
	// MachineID is the stable identifier stored in MachineProfile and BackupSnapshot.
	MachineID string
	// MachineName is the human-readable host name stored in profile and snapshot.
	MachineName string
	// ProfileObjectKey overrides DefaultMachineProfileKey when non-empty.
	ProfileObjectKey string
	// LiveFilesObjectKey overrides DefaultLiveFilesObjectKey when non-empty.
	LiveFilesObjectKey string
	// PersonalSpaceID is the Space ID of the Personal Backup Space.
	PersonalSpaceID string
	// Classify configures automatic home-folder classification.
	Classify ClassifyOptions
	// GitScan configures bounded-concurrency Git scanning.
	GitScan backup_gitscan.ScanOptions
	// FolderLinkOptions optionally overrides in-place capture flags (for example,
	// injecting a custom ReadXattrs callback in tests).
	FolderLinkOptions *folder.FolderLinkOptions
	// Now optionally supplies the clock for deterministic snapshot timestamps.
	Now func() time.Time
	// WorldSeqno optionally records the backup Space World seqno on the snapshot.
	WorldSeqno uint64
}
