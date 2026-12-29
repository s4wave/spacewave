package s4wave_backup

import (
	"cmp"
	"slices"
	"strconv"
	"strings"
)

// DurabilityInput holds the facts needed to compute an honest
// DurabilityEvaluation for one BackupSnapshot.
type DurabilityInput struct {
	// BackupSpaceID is the ID of the Personal Backup Space.
	BackupSpaceID string
	// RequiredBackupSeqno is the minimum World seqno the backup Space receipt
	// must cover. Zero accepts any complete published receipt.
	RequiredBackupSeqno uint64
	// Snapshot supplies the DelegatedFolders referencing other Spaces.
	Snapshot *BackupSnapshot
	// RecoveryKeyRegistered is true only when the account has at least one
	// registered recovery key capable of unsealing off-Mac copies.
	RecoveryKeyRegistered bool
	// Receipts lists off-Mac DurabilityReceipts gathered across targets
	// (Google Drive, Spacewave Cloud, or second-computer peer backfill).
	Receipts []*DurabilityReceipt
	// RequiredReferencedSeqnos optionally specifies minimum World seqnos for
	// referenced CrossSpaceRef Spaces, keyed by Space ID.
	RequiredReferencedSeqnos map[string]uint64
}

// EvaluateDurability computes the honest ProtectionState for a BackupSnapshot.
// It reports ProtectionState_PROTECTION_STATE_PROTECTED as soon as any one
// configured off-Mac target (Google Drive, Spacewave Cloud, or a second
// personal computer running World backfill with zero holes) proves the backup
// Space and every referenced CrossSpaceRef Space and a recovery key is
// registered.
func EvaluateDurability(in DurabilityInput) *DurabilityEvaluation {
	// Index the best complete off-Mac receipt per Space ID across all targets.
	best := make(map[string]*DurabilityReceipt, len(in.Receipts))
	for _, r := range in.Receipts {
		if !isUsableReceipt(r) {
			continue
		}
		cur := best[r.GetSpaceId()]
		if cur == nil || receiptBetter(r, cur) {
			best[r.GetSpaceId()] = r.CloneVT()
		}
	}

	// Inspect the backup Space receipt and every delegated folder's owning Space.
	requiredBackupSeqno := max(in.RequiredBackupSeqno, in.Snapshot.GetWorldSeqno())
	backupReceipt := best[in.BackupSpaceID]
	backupCovered := backupReceipt != nil && backupReceipt.GetSeqno() >= requiredBackupSeqno
	unprotected, refReceipts := evaluateReferencedFolders(in.Snapshot, best, in.RequiredReferencedSeqnos)

	// Build the evaluation with exact state transitions matching the vision.
	eval := &DurabilityEvaluation{
		RecoveryKeyRegistered:   in.RecoveryKeyRegistered,
		BackupSpaceReceipt:      backupReceipt,
		ReferencedSpaceReceipts: refReceipts,
		UnprotectedFolders:      unprotected,
	}
	if !backupCovered {
		eval.State = ProtectionState_PROTECTION_STATE_ONLY_ON_THIS_MAC
		eval.Summary = "Only on this Mac"
		return eval
	}
	if !in.RecoveryKeyRegistered {
		eval.State = ProtectionState_PROTECTION_STATE_COPIED_NO_RECOVERY_KIT
		eval.Summary = "Copied, no recovery kit yet"
		return eval
	}
	if len(unprotected) > 0 {
		eval.State = ProtectionState_PROTECTION_STATE_PROTECTED_EXCEPT_FOLDERS
		if len(unprotected) == 1 {
			eval.Summary = "Protected, except 1 folder"
		} else {
			eval.Summary = "Protected, except " + strconv.Itoa(len(unprotected)) + " folders"
		}
		return eval
	}
	eval.State = ProtectionState_PROTECTION_STATE_PROTECTED
	eval.Summary = "Protected"
	return eval
}

// ParseIndexSeqno extracts the zero-padded World seqno from a SpaceBackup
// index key such as "space-backups/<id>/snapshots/<20-digit-seqno>-<ulid>" or
// "snapshots/<20-digit-seqno>-<ulid>".
func ParseIndexSeqno(indexKey string) (uint64, bool) {
	// Isolate the trailing filename after the final slash.
	name := indexKey
	if idx := strings.LastIndex(name, "/"); idx >= 0 {
		name = name[idx+1:]
	}

	// Parse the 20-digit zero-padded sequence number prefix before the dash.
	seqStr, rest, ok := strings.Cut(name, "-")
	if !ok || len(seqStr) != 20 || rest == "" {
		return 0, false
	}
	seqno, err := strconv.ParseUint(seqStr, 10, 64)
	if err != nil {
		return 0, false
	}
	return seqno, true
}

// isUsableReceipt reports whether r represents a complete off-Mac proof for
// one Space.
func isUsableReceipt(r *DurabilityReceipt) bool {
	if r == nil || !r.GetComplete() || strings.TrimSpace(r.GetSpaceId()) == "" {
		return false
	}
	return r.GetIndexKey() != "" || r.GetSeqno() > 0
}

// receiptBetter reports whether candidate proves a newer revision than current,
// breaking ties deterministically across target kind and target ID.
func receiptBetter(candidate, current *DurabilityReceipt) bool {
	// Prefer the receipt covering the higher World seqno.
	if candidate.GetSeqno() != current.GetSeqno() {
		return candidate.GetSeqno() > current.GetSeqno()
	}

	// Break seqno ties by publication timestamp, then target kind and target ID.
	if candidate.GetPublishedUnixSeconds() != current.GetPublishedUnixSeconds() {
		return candidate.GetPublishedUnixSeconds() > current.GetPublishedUnixSeconds()
	}
	if candidate.GetTargetKind() != current.GetTargetKind() {
		return candidate.GetTargetKind() < current.GetTargetKind()
	}
	return candidate.GetTargetId() < current.GetTargetId()
}

// evaluateReferencedFolders checks every DelegatedFolder in snapshot against
// the best complete receipts and returns unprotected folders and matched
// referenced Space receipts in deterministic order.
func evaluateReferencedFolders(
	snapshot *BackupSnapshot,
	best map[string]*DurabilityReceipt,
	requiredSeqnos map[string]uint64,
) ([]*UnprotectedFolder, []*DurabilityReceipt) {
	// Return empty slices when the snapshot delegates no folders.
	if snapshot == nil || len(snapshot.GetDelegatedFolders()) == 0 {
		return nil, nil
	}

	// Check each delegated folder and deduplicate matched Space receipts.
	var unprotected []*UnprotectedFolder
	matchedSpaces := make(map[string]*DurabilityReceipt)
	for _, df := range snapshot.GetDelegatedFolders() {
		spaceID := strings.TrimSpace(df.GetRef().GetSpaceId())
		if spaceID == "" {
			unprotected = append(unprotected, &UnprotectedFolder{
				Path:   df.GetPath(),
				Reason: "missing owning Space reference",
			})
			continue
		}
		receipt := best[spaceID]
		if receipt == nil {
			unprotected = append(unprotected, &UnprotectedFolder{
				Path:    df.GetPath(),
				SpaceId: spaceID,
				Reason:  "no published off-Mac backup index",
			})
			continue
		}
		matchedSpaces[spaceID] = receipt
		reqSeqno := requiredSeqnos[spaceID]
		if receipt.GetSeqno() < reqSeqno {
			unprotected = append(unprotected, &UnprotectedFolder{
				Path:    df.GetPath(),
				SpaceId: spaceID,
				Reason:  "published backup index is behind current Space revision",
			})
		}
	}

	// Sort unprotected folders by path and referenced receipts by Space ID.
	slices.SortFunc(unprotected, func(a, b *UnprotectedFolder) int {
		if c := cmp.Compare(a.GetPath(), b.GetPath()); c != 0 {
			return c
		}
		return cmp.Compare(a.GetSpaceId(), b.GetSpaceId())
	})
	refReceipts := make([]*DurabilityReceipt, 0, len(matchedSpaces))
	for _, r := range matchedSpaces {
		refReceipts = append(refReceipts, r.CloneVT())
	}
	slices.SortFunc(refReceipts, func(a, b *DurabilityReceipt) int {
		return cmp.Compare(a.GetSpaceId(), b.GetSpaceId())
	})
	return unprotected, refReceipts
}
