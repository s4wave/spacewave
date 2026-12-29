package core_backup

import (
	"bytes"
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/pkg/errors"
	account_settings "github.com/s4wave/spacewave/core/account/settings"
	provider_spacewave "github.com/s4wave/spacewave/core/provider/spacewave"
	space_backup "github.com/s4wave/spacewave/core/space/backup"
	space_world "github.com/s4wave/spacewave/core/space/world"
	block_store_s3 "github.com/s4wave/spacewave/db/block/store/s3"
	"github.com/s4wave/spacewave/net/peer"
	s4wave_backup "github.com/s4wave/spacewave/sdk/backup"
)

// CloudDurabilityFenceChecker inspects whether a mounted Spacewave Cloud
// SharedObject block store has durably stored every local dirty block, pending
// SharedObject publication, and linked-file chunk.
type CloudDurabilityFenceChecker interface {
	// CheckDurabilityFence inspects upload durability for sharedObjectID
	// without starting new network uploads.
	CheckDurabilityFence(ctx context.Context, sharedObjectID string) (provider_spacewave.DurabilityFenceStatus, error)
}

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

// ReceiptFromCloudDurabilityFence converts a Spacewave Cloud
// DurabilityFenceStatus into a DurabilityReceipt, failing closed (returning
// nil) whenever any dirty block, pending publication, linked chunk, reconcile
// pass, or upload error remains unsettled.
func ReceiptFromCloudDurabilityFence(
	spaceID string,
	targetID string,
	worldSeqno uint64,
	status provider_spacewave.DurabilityFenceStatus,
	observedAt time.Time,
) *s4wave_backup.DurabilityReceipt {
	// Fail closed unless the cloud fence reports every upload lane settled.
	cleanSpaceID := strings.TrimSpace(spaceID)
	if cleanSpaceID == "" || !status.Settled {
		return nil
	}
	if status.FlushErr != nil || status.LinkedErr != nil {
		return nil
	}
	if status.DirtyPendingCount > 0 || status.DirtyPendingBytes > 0 || status.PendingPublications > 0 {
		return nil
	}
	if status.LinkedPendingCount > 0 || status.LinkedReconciling {
		return nil
	}

	// Build a complete Spacewave Cloud receipt anchored to the catalog or writeback fence.
	indexKey := "cloud/writeback/settled"
	if status.CatalogSequence > 0 {
		indexKey = "cloud/catalog/" + strconv.FormatUint(status.CatalogSequence, 10)
	}
	var publishedUnix int64
	if !observedAt.IsZero() {
		publishedUnix = max(observedAt.UTC().Unix(), 0)
	}
	return &s4wave_backup.DurabilityReceipt{
		SpaceId:              cleanSpaceID,
		TargetKind:           s4wave_backup.DurabilityTargetKind_DURABILITY_TARGET_KIND_SPACEWAVE_CLOUD,
		TargetId:             strings.TrimSpace(targetID),
		IndexKey:             indexKey,
		Seqno:                worldSeqno,
		PublishedUnixSeconds: publishedUnix,
		Complete:             true,
	}
}

// ProbeCloudDurabilityReceipt inspects checker for spaceID and returns a
// verified Spacewave Cloud DurabilityReceipt, or (nil, nil) when the store is
// not mounted, not configured, or still has unsettled uploads.
func ProbeCloudDurabilityReceipt(
	ctx context.Context,
	checker CloudDurabilityFenceChecker,
	spaceID string,
	targetID string,
	worldSeqno uint64,
	observedAt time.Time,
) (*s4wave_backup.DurabilityReceipt, error) {
	// Require a checker and Space identifier before probing.
	if checker == nil || strings.TrimSpace(spaceID) == "" {
		return nil, nil
	}

	// Query the cloud durability fence without triggering new network uploads.
	status, err := checker.CheckDurabilityFence(ctx, spaceID)
	if err != nil {
		if errors.Is(err, provider_spacewave.ErrDurabilityFenceUnavailable) {
			return nil, nil
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errors.Wrapf(err, "check Spacewave Cloud durability fence for space %q", spaceID)
	}
	return ReceiptFromCloudDurabilityFence(spaceID, targetID, worldSeqno, status, observedAt), nil
}

// ReceiptFromPeerBackfillState converts a second personal computer's World
// BackfillState into a DurabilityReceipt. It fails closed whenever state is
// nil, Holes > 0 (!state.IsComplete()), no World root or seqno was covered, or
// peerID matches localPeerID.
func ReceiptFromPeerBackfillState(
	spaceID string,
	peerID string,
	localPeerID string,
	state *space_world.BackfillState,
	observedAt time.Time,
) *s4wave_backup.DurabilityReceipt {
	// Reject empty identifiers, same-machine self-backfill, and incomplete states.
	cleanSpaceID := strings.TrimSpace(spaceID)
	cleanPeerID := strings.TrimSpace(peerID)
	cleanLocalID := strings.TrimSpace(localPeerID)
	if cleanSpaceID == "" || cleanPeerID == "" {
		return nil
	}
	if cleanLocalID != "" && cleanPeerID == cleanLocalID {
		return nil
	}
	if state == nil || !state.IsComplete() {
		return nil
	}
	if state.GetRoot().GetEmpty() && state.GetSeqno() == 0 {
		return nil
	}

	// Build a complete peer-backfill receipt proving zero missing blocks at Seqno.
	indexKey := "peer-backfill/" + cleanPeerID
	if !state.GetRoot().GetEmpty() {
		indexKey += "/" + state.GetRoot().MarshalString()
	}
	var publishedUnix int64
	if !observedAt.IsZero() {
		publishedUnix = max(observedAt.UTC().Unix(), 0)
	}
	return &s4wave_backup.DurabilityReceipt{
		SpaceId:              cleanSpaceID,
		TargetKind:           s4wave_backup.DurabilityTargetKind_DURABILITY_TARGET_KIND_PEER_BACKFILL,
		TargetId:             cleanPeerID,
		IndexKey:             indexKey,
		Seqno:                state.GetSeqno(),
		PublishedUnixSeconds: publishedUnix,
		Complete:             true,
	}
}

// ProbePeerBackfillReceipt reads the latest BackfillState from an off-Mac
// peer's BackfillEngine and returns a complete DurabilityReceipt only when
// Holes == 0.
func ProbePeerBackfillReceipt(
	spaceID string,
	peerID string,
	localPeerID string,
	engine space_world.BackfillEngine,
	observedAt time.Time,
) *s4wave_backup.DurabilityReceipt {
	if engine == nil {
		return nil
	}
	return ReceiptFromPeerBackfillState(spaceID, peerID, localPeerID, engine.GetBackfillState().GetValue(), observedAt)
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
	return EvaluateSnapshotDurabilityTargets(ctx, DurabilityProbeOptions{
		BackupSpaceID:            backupSpaceID,
		RequiredBackupSeqno:      requiredBackupSeqno,
		Snapshot:                 snapshot,
		RecoveryKeyRegistered:    recoveryKeyRegistered,
		RequiredReferencedSeqnos: requiredReferencedSeqnos,
		DriveObjects:             objects,
		DriveBucket:              bucket,
		DriveTargetID:            targetID,
	})
}

// EvaluateSnapshotDurabilityTargets probes every configured off-Mac target
// (Google Drive, Spacewave Cloud durability fence, and second-computer peer
// World backfill) for the backup Space and every referenced CrossSpaceRef
// Space, returning Protected as soon as any one target proves each Space and
// a recovery key is registered.
func EvaluateSnapshotDurabilityTargets(
	ctx context.Context,
	opts DurabilityProbeOptions,
) (*s4wave_backup.DurabilityEvaluation, error) {
	// Resolve observation clock and collect the unique Space IDs to evaluate.
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	observedAt := nowFn().UTC()
	spaceIDs := collectDurabilitySpaceIDs(opts.BackupSpaceID, opts.Snapshot)

	// Start with any pre-collected receipts provided by the caller.
	receipts := make([]*s4wave_backup.DurabilityReceipt, 0, len(opts.ExtraReceipts)+len(spaceIDs)*2+len(opts.PeerBackfills))
	for _, r := range opts.ExtraReceipts {
		if r != nil {
			receipts = append(receipts, r)
		}
	}

	// Probe Google Drive published indexes when an object store is configured.
	if opts.DriveObjects != nil {
		for _, spaceID := range spaceIDs {
			receipt, err := ProbeDriveReceipt(ctx, opts.DriveObjects, opts.DriveBucket, spaceID, opts.DriveTargetID)
			if err != nil {
				return nil, err
			}
			if receipt != nil {
				receipts = append(receipts, receipt)
			}
		}
	}

	// Probe Spacewave Cloud durability fences when a cloud checker is configured.
	if opts.CloudChecker != nil {
		for _, spaceID := range spaceIDs {
			worldSeqno := opts.CloudSpaceSeqnos[spaceID]
			receipt, err := ProbeCloudDurabilityReceipt(
				ctx,
				opts.CloudChecker,
				spaceID,
				opts.CloudTargetID,
				worldSeqno,
				observedAt,
			)
			if err != nil {
				return nil, err
			}
			if receipt != nil {
				receipts = append(receipts, receipt)
			}
		}
	}

	// Probe every off-Mac second-computer peer running World backfill.
	for _, target := range opts.PeerBackfills {
		var receipt *s4wave_backup.DurabilityReceipt
		if target.Engine != nil {
			receipt = ProbePeerBackfillReceipt(target.SpaceID, target.PeerID, opts.LocalPeerID, target.Engine, observedAt)
		} else {
			receipt = ReceiptFromPeerBackfillState(target.SpaceID, target.PeerID, opts.LocalPeerID, target.State, observedAt)
		}
		if receipt != nil {
			receipts = append(receipts, receipt)
		}
	}

	// Evaluate final protection state across every collected receipt.
	return s4wave_backup.EvaluateDurability(s4wave_backup.DurabilityInput{
		BackupSpaceID:            opts.BackupSpaceID,
		RequiredBackupSeqno:      opts.RequiredBackupSeqno,
		Snapshot:                 opts.Snapshot,
		RecoveryKeyRegistered:    opts.RecoveryKeyRegistered,
		Receipts:                 receipts,
		RequiredReferencedSeqnos: opts.RequiredReferencedSeqnos,
	}), nil
}

// collectDurabilitySpaceIDs returns the deduplicated Space IDs covering
// backupSpaceID and every DelegatedFolder in snapshot.
func collectDurabilitySpaceIDs(backupSpaceID string, snapshot *s4wave_backup.BackupSnapshot) []string {
	// Deduplicate the backup Space ID and every delegated folder Space ID.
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
	return spaceIDs
}

// _ is a type assertion
var _ CloudDurabilityFenceChecker = ((*provider_spacewave.ProviderAccount)(nil))
