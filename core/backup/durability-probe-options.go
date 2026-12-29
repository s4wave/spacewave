package core_backup

import (
	"time"

	block_store_s3 "github.com/s4wave/spacewave/db/block/store/s3"
	s4wave_backup "github.com/s4wave/spacewave/sdk/backup"
)

// DurabilityProbeOptions configures multi-target off-Mac durability evaluation
// across Google Drive, Spacewave Cloud durability fences, and second-computer
// peer World backfill engines.
type DurabilityProbeOptions struct {
	// BackupSpaceID is the ID of the Personal Backup Space.
	BackupSpaceID string
	// RequiredBackupSeqno is the minimum World seqno the backup Space receipt
	// must cover.
	RequiredBackupSeqno uint64
	// Snapshot supplies DelegatedFolders referencing external Spaces.
	Snapshot *s4wave_backup.BackupSnapshot
	// RecoveryKeyRegistered reports whether the account has at least one
	// registered recovery key.
	RecoveryKeyRegistered bool
	// RequiredReferencedSeqnos optionally specifies minimum World seqnos for
	// referenced CrossSpaceRef Spaces, keyed by Space ID.
	RequiredReferencedSeqnos map[string]uint64
	// LocalPeerID identifies this Mac so local self-backfill is never counted
	// as an off-Mac DurabilityReceipt.
	LocalPeerID string

	// DriveObjects optionally probes Google Drive or S3 published SpaceBackup indexes.
	DriveObjects block_store_s3.ObjectStore
	// DriveBucket is the bucket or Drive folder ID used with DriveObjects.
	DriveBucket string
	// DriveTargetID identifies the Google Drive storage backend in emitted receipts.
	DriveTargetID string

	// CloudChecker optionally probes Spacewave Cloud durability fences covering
	// dirty blocks, pending publications, and linked-file chunks.
	CloudChecker CloudDurabilityFenceChecker
	// CloudTargetID identifies the Spacewave Cloud target in emitted receipts.
	CloudTargetID string
	// CloudSpaceSeqnos supplies the observed World seqno for each Space whose
	// Spacewave Cloud block store is checked via CloudChecker.
	CloudSpaceSeqnos map[string]uint64

	// PeerBackfills lists off-Mac second-computer peers running World backfill.
	PeerBackfills []PeerBackfillTarget
	// ExtraReceipts supplies any pre-collected receipts (such as cached
	// SpaceBackupState or Published records) alongside probed targets.
	ExtraReceipts []*s4wave_backup.DurabilityReceipt
	// Now optionally supplies the observation clock for Cloud and peer receipts.
	Now func() time.Time
}
