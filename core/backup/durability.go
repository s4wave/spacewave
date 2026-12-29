package core_backup

import (
	"bytes"
	"context"
	"strings"

	"github.com/pkg/errors"
	account_settings "github.com/s4wave/spacewave/core/account/settings"
	space_backup "github.com/s4wave/spacewave/core/space/backup"
	block_store_s3 "github.com/s4wave/spacewave/db/block/store/s3"
	"github.com/s4wave/spacewave/net/peer"
	s4wave_backup "github.com/s4wave/spacewave/sdk/backup"
)

// ReceiptFromPublished converts a local space_backup.Published record into a
// Google Drive DurabilityReceipt, or returns nil when published is incomplete.
func ReceiptFromPublished(spaceID, targetID string, published *space_backup.Published) *s4wave_backup.DurabilityReceipt {
	// Require a published index key and sealed World root snapshot.
	if strings.TrimSpace(spaceID) == "" || published == nil || published.GetKey() == "" || published.GetSnapshot().GetWorld().SizeVT() == 0 {
		return nil
	}
	seqno := published.GetSnapshot().GetWorld().GetSeqno()
	if seqno == 0 {
		if parsed, ok := s4wave_backup.ParseIndexSeqno(published.GetKey()); ok {
			seqno = parsed
		}
	}
	return &s4wave_backup.DurabilityReceipt{
		SpaceId:              spaceID,
		TargetKind:           s4wave_backup.DurabilityTargetKind_DURABILITY_TARGET_KIND_GOOGLE_DRIVE,
		TargetId:             targetID,
		IndexKey:             published.GetKey(),
		Seqno:                seqno,
		PublishedUnixSeconds: published.GetPublishedUnixSeconds(),
		RecipientFingerprint: bytes.Clone(published.GetRecipientFingerprint()),
		Complete:             true,
	}
}

// ReceiptFromSpaceBackupState extracts a complete Google Drive DurabilityReceipt
// from an account SpaceBackupState, or returns nil when no index has been
// published or the backup is in a failed, incomplete, or waiting state.
func ReceiptFromSpaceBackupState(state *account_settings.SpaceBackupState) *s4wave_backup.DurabilityReceipt {
	// Reject missing states and any degraded, failed, incomplete, or waiting state.
	if state == nil || strings.TrimSpace(state.GetBackup().GetSpaceId()) == "" {
		return nil
	}
	switch state.GetState().(type) {
	case *account_settings.SpaceBackupState_Failed,
		*account_settings.SpaceBackupState_Incomplete,
		*account_settings.SpaceBackupState_WaitingSignIn,
		*account_settings.SpaceBackupState_WaitingQuota,
		*account_settings.SpaceBackupState_WaitingUploadLimit:
		return nil
	}

	// Read the newest published index from either UpToDate or NewestIndex.
	info := state.GetUpToDate()
	if info == nil {
		info = state.GetNewestIndex()
	}
	if info == nil || info.GetKey() == "" {
		return nil
	}
	seqno := info.GetSeqno()
	if seqno == 0 {
		if parsed, ok := s4wave_backup.ParseIndexSeqno(info.GetKey()); ok {
			seqno = parsed
		}
	}
	return &s4wave_backup.DurabilityReceipt{
		SpaceId:              state.GetBackup().GetSpaceId(),
		TargetKind:           s4wave_backup.DurabilityTargetKind_DURABILITY_TARGET_KIND_GOOGLE_DRIVE,
		TargetId:             state.GetBackup().GetStorageBackendId(),
		IndexKey:             info.GetKey(),
		Seqno:                seqno,
		PublishedUnixSeconds: info.GetPublishedUnixSeconds(),
		Complete:             true,
	}
}

// HasRegisteredRecoveryKey reports whether settings carries at least one valid
// account entity keypair that can unseal off-Mac SpaceBackup indexes.
func HasRegisteredRecoveryKey(settings *account_settings.AccountSettings) bool {
	if settings == nil {
		return false
	}
	for _, kp := range settings.GetEntityKeypairs() {
		if kp == nil || strings.TrimSpace(kp.GetPeerId()) == "" {
			continue
		}
		if _, _, err := peer.ParsePeerIDWithPubKey(kp.GetPeerId()); err == nil {
			return true
		}
	}
	return false
}

// ProbeDriveReceipt reads the newest published SpaceBackup index for spaceID
// from objects (Google Drive or S3 ObjectStore) and returns a verified
// DurabilityReceipt, or (nil, nil) when no valid published index exists yet.
// Transport, authentication, and permission errors from ListObjects or
// ReadIndex are returned rather than treated as missing backups.
func ProbeDriveReceipt(
	ctx context.Context,
	objects block_store_s3.ObjectStore,
	bucket string,
	spaceID string,
	targetID string,
) (*s4wave_backup.DurabilityReceipt, error) {
	// Require a backing object store and Space identifier.
	if objects == nil || strings.TrimSpace(spaceID) == "" {
		return nil, nil
	}

	// List published index keys under space-backups/<spaceID>/snapshots/ and
	// propagate any transport, auth, or permission error from ListObjects.
	prefix := space_backup.SpacePrefix(spaceID)
	dir := prefix + space_backup.IndexDir
	var newestKey string
	err := objects.ListObjects(ctx, bucket, dir, func(key string, _ int64) error {
		// Retain the lexicographically newest valid <seqno>-<ulid> index key.
		name := strings.TrimPrefix(key, dir)
		if name == key {
			return nil
		}
		if _, err := space_backup.IndexKeyOf(prefix, name); err != nil {
			return nil
		}
		if key > newestKey {
			newestKey = key
		}
		return nil
	})
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errors.Wrapf(err, "list published backup indexes for space %q", spaceID)
	}
	if newestKey == "" {
		return nil, nil
	}
	seqno, ok := s4wave_backup.ParseIndexSeqno(newestKey)
	if !ok {
		return nil, nil
	}

	// Read and structurally verify the sealed Index object before issuing a receipt.
	index, err := space_backup.ReadIndex(ctx, objects, bucket, newestKey)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errors.Wrapf(err, "read published index %q for space %q", newestKey, spaceID)
	}
	if index.GetEnvelope().SizeVT() == 0 || strings.TrimSpace(index.GetProviderAccountId()) == "" || strings.TrimSpace(index.GetEntityId()) == "" {
		return nil, nil
	}
	return &s4wave_backup.DurabilityReceipt{
		SpaceId:    spaceID,
		TargetKind: s4wave_backup.DurabilityTargetKind_DURABILITY_TARGET_KIND_GOOGLE_DRIVE,
		TargetId:   targetID,
		IndexKey:   newestKey,
		Seqno:      seqno,
		Complete:   true,
	}, nil
}

// EvaluateDriveDurability probes Google Drive for the backup Space and every
// referenced CrossSpaceRef Space in snapshot, then computes the honest
// DurabilityEvaluation.
func EvaluateDriveDurability(
	ctx context.Context,
	objects block_store_s3.ObjectStore,
	bucket string,
	backupSpaceID string,
	targetID string,
	requiredBackupSeqno uint64,
	snapshot *s4wave_backup.BackupSnapshot,
	recoveryKeyRegistered bool,
	requiredReferencedSeqnos map[string]uint64,
) (*s4wave_backup.DurabilityEvaluation, error) {
	// Collect the unique set of Spaces to probe on Google Drive.
	spaceIDs := make([]string, 0, 1+len(snapshot.GetDelegatedFolders()))
	seen := make(map[string]struct{}, 1+len(snapshot.GetDelegatedFolders()))
	addSpace := func(id string) {
		// Ignore blank or already-recorded Space identifiers.
		id = strings.TrimSpace(id)
		if id == "" {
			return
		}
		if _, ok := seen[id]; ok {
			return
		}
		seen[id] = struct{}{}
		spaceIDs = append(spaceIDs, id)
	}
	addSpace(backupSpaceID)
	for _, df := range snapshot.GetDelegatedFolders() {
		addSpace(df.GetRef().GetSpaceId())
	}

	// Probe each Space for its newest published SpaceBackup index.
	receipts := make([]*s4wave_backup.DurabilityReceipt, 0, len(spaceIDs))
	for _, spaceID := range spaceIDs {
		receipt, err := ProbeDriveReceipt(ctx, objects, bucket, spaceID, targetID)
		if err != nil {
			return nil, err
		}
		if receipt != nil {
			receipts = append(receipts, receipt)
		}
	}

	// Evaluate final protection state from the probed receipts and key status.
	return s4wave_backup.EvaluateDurability(s4wave_backup.DurabilityInput{
		BackupSpaceID:            backupSpaceID,
		RequiredBackupSeqno:      requiredBackupSeqno,
		Snapshot:                 snapshot,
		RecoveryKeyRegistered:    recoveryKeyRegistered,
		Receipts:                 receipts,
		RequiredReferencedSeqnos: requiredReferencedSeqnos,
	}), nil
}
