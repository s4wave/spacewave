package s4wave_backup_test

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/s4wave/spacewave/db/world"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	world_types "github.com/s4wave/spacewave/db/world/types"
	s4wave_backup "github.com/s4wave/spacewave/sdk/backup"
	s4wave_space "github.com/s4wave/spacewave/sdk/space"
	"github.com/sirupsen/logrus"
)

// TestMachineProfileRoundTripAndForbiddenGuard verifies that MachineProfile
// persists under backup/machine-profile and rejects overrides of ~/.spacewave.
func TestMachineProfileRoundTripAndForbiddenGuard(t *testing.T) {
	// Start an in-memory World testbed.
	ctx := t.Context()
	wtb := world_testbed.MustDefault(t, ctx)
	ws := world.NewEngineWorldState(wtb.Engine, true)

	// Reject any profile that attempts to back up ~/.spacewave.
	bad := &s4wave_backup.MachineProfile{
		MachineId: "mac-1",
		Folders: []*s4wave_backup.FolderRule{
			{
				Path:        ".spacewave",
				Disposition: s4wave_backup.FolderDisposition_FOLDER_DISPOSITION_PERSONAL_FILES,
			},
		},
	}
	if err := s4wave_backup.WriteMachineProfile(ctx, ws, s4wave_backup.DefaultMachineProfileKey, bad); !errors.Is(err, s4wave_backup.ErrForbiddenFolderOverride) {
		t.Fatalf("expected ErrForbiddenFolderOverride, got %v", err)
	}

	// Save a valid profile via SaveMachineProfileOp and verify readback and type ID.
	profile := &s4wave_backup.MachineProfile{
		MachineId:   "mac-1",
		MachineName: "workstation",
		HomeDir:     "/Users/alice",
		Folders: []*s4wave_backup.FolderRule{
			{
				Path:        ".spacewave",
				Disposition: s4wave_backup.FolderDisposition_FOLDER_DISPOSITION_EXCLUDE,
				Locked:      true,
				Reason:      "Spacewave state directory",
			},
			{
				Path:        "Documents",
				Disposition: s4wave_backup.FolderDisposition_FOLDER_DISPOSITION_PERSONAL_FILES,
			},
			{
				Path:        "company/repos/spacewave",
				Disposition: s4wave_backup.FolderDisposition_FOLDER_DISPOSITION_CROSS_SPACE,
				CrossSpaceRef: &s4wave_space.CrossSpaceRef{
					SpaceId:   "aperture",
					ObjectKey: "repo/spacewave",
				},
			},
		},
	}
	op := &s4wave_backup.SaveMachineProfileOp{
		ObjectKey: s4wave_backup.DefaultMachineProfileKey,
		Profile:   profile,
	}
	if _, err := op.ApplyWorldOp(ctx, logrus.NewEntry(logrus.New()), ws, ""); err != nil {
		t.Fatal(err)
	}
	gotType, err := world_types.GetObjectType(ctx, ws, s4wave_backup.DefaultMachineProfileKey)
	if err != nil || gotType != s4wave_backup.MachineProfileTypeID {
		t.Fatalf("object type = %q, err = %v; want %q", gotType, err, s4wave_backup.MachineProfileTypeID)
	}
	got, err := s4wave_backup.ReadMachineProfile(ctx, ws, s4wave_backup.DefaultMachineProfileKey)
	if err != nil {
		t.Fatal(err)
	}
	if !got.EqualVT(profile) {
		t.Fatalf("round-trip mismatch:\ngot:  %v\nwant: %v", got, profile)
	}
}

// TestBackupSnapshotImmutableAndExceedsRetainedRootsLimit verifies that
// BackupSnapshot objects refuse overwrites and retain more than 20 snapshots
// under the current World root.
func TestBackupSnapshotImmutableAndExceedsRetainedRootsLimit(t *testing.T) {
	// Start an in-memory World testbed.
	ctx := t.Context()
	wtb := world_testbed.MustDefault(t, ctx)
	ws := world.NewEngineWorldState(wtb.Engine, true)

	// Persist 24 immutable snapshots under the current World root.
	const count = 24
	for i := range count {
		id := "snap-" + strconv.Itoa(1000+i)
		key := s4wave_backup.SnapshotObjectKey(id)
		op := &s4wave_backup.CreateBackupSnapshotOp{
			ObjectKey: key,
			Snapshot: &s4wave_backup.BackupSnapshot{
				SnapshotId:       id,
				ProfileObjectKey: s4wave_backup.DefaultMachineProfileKey,
				MachineId:        "mac-1",
				CreatedUnixMs:    int64(1700000000000 + i*1000),
				WorldSeqno:       uint64(i + 1),
			},
		}
		if _, err := op.ApplyWorldOp(ctx, logrus.NewEntry(logrus.New()), ws, ""); err != nil {
			t.Fatalf("create snapshot %d: %v", i, err)
		}
	}

	// Reject overwriting an existing immutable snapshot.
	dupKey := s4wave_backup.SnapshotObjectKey("snap-1000")
	dup := &s4wave_backup.BackupSnapshot{
		SnapshotId:    "snap-1000",
		CreatedUnixMs: 1700000999000,
	}
	if err := s4wave_backup.CreateBackupSnapshot(ctx, ws, dupKey, dup); !errors.Is(err, s4wave_backup.ErrSnapshotImmutable) {
		t.Fatalf("expected ErrSnapshotImmutable on overwrite, got %v", err)
	}

	// Confirm every snapshot is listed and readable.
	keys, err := s4wave_backup.ListBackupSnapshotKeys(ctx, ws)
	if err != nil {
		t.Fatal(err)
	}
	if len(keys) != count {
		t.Fatalf("listed %d snapshots, want %d", len(keys), count)
	}
	first, err := s4wave_backup.ReadBackupSnapshot(ctx, ws, dupKey)
	if err != nil || first.GetCreatedUnixMs() != 1700000000000 {
		t.Fatalf("first snapshot corrupted: %v, err=%v", first, err)
	}
}

// TestEvaluateDurabilityTransitions verifies every state transition of
// EvaluateDurability: Only on this Mac -> Copied, no recovery kit yet ->
// Protected, except N folders -> Protected.
func TestEvaluateDurabilityTransitions(t *testing.T) {
	// Prepare a snapshot referencing two external Spaces.
	snap := &s4wave_backup.BackupSnapshot{
		SnapshotId: "snap-1",
		WorldSeqno: 10,
		DelegatedFolders: []*s4wave_backup.DelegatedFolder{
			{
				Path: "company/repos/spacewave",
				Ref:  &s4wave_space.CrossSpaceRef{SpaceId: "aperture", ObjectKey: "repo/spacewave"},
			},
			{
				Path: "company/logbook",
				Ref:  &s4wave_space.CrossSpaceRef{SpaceId: "logbook", ObjectKey: "logbook/git"},
			},
		},
	}
	backupReceipt := &s4wave_backup.DurabilityReceipt{
		SpaceId:              "personal-backup",
		TargetKind:           s4wave_backup.DurabilityTargetKind_DURABILITY_TARGET_KIND_GOOGLE_DRIVE,
		IndexKey:             "space-backups/personal-backup/snapshots/00000000000000000010-01J00000000000000000000001",
		Seqno:                10,
		PublishedUnixSeconds: 1700000100,
		Complete:             true,
	}
	staleBackupReceipt := &s4wave_backup.DurabilityReceipt{
		SpaceId:  "personal-backup",
		IndexKey: "space-backups/personal-backup/snapshots/00000000000000000009-01J00000000000000000000000",
		Seqno:    9,
		Complete: true,
	}
	apertureReceipt := &s4wave_backup.DurabilityReceipt{
		SpaceId:  "aperture",
		IndexKey: "space-backups/aperture/snapshots/00000000000000000005-01J00000000000000000000002",
		Seqno:    5,
		Complete: true,
	}
	logbookReceipt := &s4wave_backup.DurabilityReceipt{
		SpaceId:  "logbook",
		IndexKey: "space-backups/logbook/snapshots/00000000000000000003-01J00000000000000000000003",
		Seqno:    3,
		Complete: true,
	}

	// Verify no receipt or a stale receipt reports Only on this Mac.
	for _, receipts := range [][]*s4wave_backup.DurabilityReceipt{nil, {staleBackupReceipt}} {
		got := s4wave_backup.EvaluateDurability(s4wave_backup.DurabilityInput{
			BackupSpaceID:         "personal-backup",
			RequiredBackupSeqno:   10,
			Snapshot:              snap,
			RecoveryKeyRegistered: true,
			Receipts:              receipts,
		})
		if got.GetState() != s4wave_backup.ProtectionState_PROTECTION_STATE_ONLY_ON_THIS_MAC || got.GetSummary() != "Only on this Mac" {
			t.Fatalf("got state=%v summary=%q, want ONLY_ON_THIS_MAC", got.GetState(), got.GetSummary())
		}
	}

	// Verify complete backup receipt without recovery key reports Copied, no recovery kit yet.
	noKey := s4wave_backup.EvaluateDurability(s4wave_backup.DurabilityInput{
		BackupSpaceID:         "personal-backup",
		RequiredBackupSeqno:   10,
		Snapshot:              snap,
		RecoveryKeyRegistered: false,
		Receipts:              []*s4wave_backup.DurabilityReceipt{backupReceipt, apertureReceipt, logbookReceipt},
	})
	if noKey.GetState() != s4wave_backup.ProtectionState_PROTECTION_STATE_COPIED_NO_RECOVERY_KIT || noKey.GetSummary() != "Copied, no recovery kit yet" {
		t.Fatalf("got state=%v summary=%q, want COPIED_NO_RECOVERY_KIT", noKey.GetState(), noKey.GetSummary())
	}

	// Verify missing referenced Space indices report Protected, except N folders.
	missingTwo := s4wave_backup.EvaluateDurability(s4wave_backup.DurabilityInput{
		BackupSpaceID:         "personal-backup",
		RequiredBackupSeqno:   10,
		Snapshot:              snap,
		RecoveryKeyRegistered: true,
		Receipts:              []*s4wave_backup.DurabilityReceipt{backupReceipt},
	})
	if missingTwo.GetState() != s4wave_backup.ProtectionState_PROTECTION_STATE_PROTECTED_EXCEPT_FOLDERS || missingTwo.GetSummary() != "Protected, except 2 folders" {
		t.Fatalf("got state=%v summary=%q, want Protected, except 2 folders", missingTwo.GetState(), missingTwo.GetSummary())
	}
	missingOne := s4wave_backup.EvaluateDurability(s4wave_backup.DurabilityInput{
		BackupSpaceID:         "personal-backup",
		RequiredBackupSeqno:   10,
		Snapshot:              snap,
		RecoveryKeyRegistered: true,
		Receipts:              []*s4wave_backup.DurabilityReceipt{backupReceipt, apertureReceipt},
	})
	if missingOne.GetState() != s4wave_backup.ProtectionState_PROTECTION_STATE_PROTECTED_EXCEPT_FOLDERS || missingOne.GetSummary() != "Protected, except 1 folder" {
		t.Fatalf("got state=%v summary=%q, want Protected, except 1 folder", missingOne.GetState(), missingOne.GetSummary())
	}

	// Verify Protected requires backup Space + every referenced Space + recovery key.
	full := s4wave_backup.EvaluateDurability(s4wave_backup.DurabilityInput{
		BackupSpaceID:         "personal-backup",
		RequiredBackupSeqno:   10,
		Snapshot:              snap,
		RecoveryKeyRegistered: true,
		Receipts:              []*s4wave_backup.DurabilityReceipt{backupReceipt, apertureReceipt, logbookReceipt},
	})
	if full.GetState() != s4wave_backup.ProtectionState_PROTECTION_STATE_PROTECTED || full.GetSummary() != "Protected" {
		t.Fatalf("got state=%v summary=%q, want PROTECTED", full.GetState(), full.GetSummary())
	}
	if len(full.GetUnprotectedFolders()) != 0 || len(full.GetReferencedSpaceReceipts()) != 2 {
		t.Fatalf("unexpected receipt counts: unprotected=%d referenced=%d", len(full.GetUnprotectedFolders()), len(full.GetReferencedSpaceReceipts()))
	}
}

// TestMachineProfileRejectsSpacewaveStatePathOverride verifies that
// MachineProfile.Validate rejects rules overriding SPACEWAVE_STATE_PATH inside
// HomeDir unless they are excluded and locked.
func TestMachineProfileRejectsSpacewaveStatePathOverride(t *testing.T) {
	// Point SPACEWAVE_STATE_PATH at a custom directory inside a test home.
	home := t.TempDir()
	customState := filepath.Join(home, "custom-sw-state")
	if err := os.MkdirAll(customState, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SPACEWAVE_STATE_PATH", customState)

	// Reject a profile that attempts to back up SPACEWAVE_STATE_PATH or a subpath.
	for _, badPath := range []string{"custom-sw-state", "custom-sw-state/db"} {
		bad := &s4wave_backup.MachineProfile{
			MachineId: "mac-1",
			HomeDir:   home,
			Folders: []*s4wave_backup.FolderRule{
				{
					Path:        badPath,
					Disposition: s4wave_backup.FolderDisposition_FOLDER_DISPOSITION_PERSONAL_FILES,
				},
			},
		}
		if err := bad.Validate(); !errors.Is(err, s4wave_backup.ErrForbiddenFolderOverride) {
			t.Fatalf("path %q: expected ErrForbiddenFolderOverride, got %v", badPath, err)
		}
	}

	// Accept SPACEWAVE_STATE_PATH when marked EXCLUDE and Locked.
	okProfile := &s4wave_backup.MachineProfile{
		MachineId: "mac-1",
		HomeDir:   home,
		Folders: []*s4wave_backup.FolderRule{
			{
				Path:        "custom-sw-state",
				Disposition: s4wave_backup.FolderDisposition_FOLDER_DISPOSITION_EXCLUDE,
				Locked:      true,
			},
		},
	}
	if err := okProfile.Validate(); err != nil {
		t.Fatalf("expected locked EXCLUDE on SPACEWAVE_STATE_PATH to validate, got %v", err)
	}
}

// TestEvaluateDurabilityHonorsSnapshotWorldSeqnoWhenRequiredZero verifies that
// EvaluateDurability enforces Snapshot.WorldSeqno even when RequiredBackupSeqno
// is left at zero.
func TestEvaluateDurabilityHonorsSnapshotWorldSeqnoWhenRequiredZero(t *testing.T) {
	// Require a receipt covering snapshot WorldSeqno=15 when RequiredBackupSeqno=0.
	snap := &s4wave_backup.BackupSnapshot{
		SnapshotId: "snap-15",
		WorldSeqno: 15,
	}
	behind := &s4wave_backup.DurabilityReceipt{
		SpaceId:  "personal-backup",
		IndexKey: "space-backups/personal-backup/snapshots/00000000000000000014-01J00000000000000000000001",
		Seqno:    14,
		Complete: true,
	}
	gotBehind := s4wave_backup.EvaluateDurability(s4wave_backup.DurabilityInput{
		BackupSpaceID:         "personal-backup",
		RequiredBackupSeqno:   0,
		Snapshot:              snap,
		RecoveryKeyRegistered: true,
		Receipts:              []*s4wave_backup.DurabilityReceipt{behind},
	})
	if gotBehind.GetState() != s4wave_backup.ProtectionState_PROTECTION_STATE_ONLY_ON_THIS_MAC {
		t.Fatalf("stale receipt seqno 14 < snapshot seqno 15: got state=%v, want ONLY_ON_THIS_MAC", gotBehind.GetState())
	}

	// Verify a receipt at seqno 15 satisfies Snapshot.WorldSeqno and reaches Protected.
	current := behind.CloneVT()
	current.Seqno = 15
	gotCurrent := s4wave_backup.EvaluateDurability(s4wave_backup.DurabilityInput{
		BackupSpaceID:         "personal-backup",
		RequiredBackupSeqno:   0,
		Snapshot:              snap,
		RecoveryKeyRegistered: true,
		Receipts:              []*s4wave_backup.DurabilityReceipt{current},
	})
	if gotCurrent.GetState() != s4wave_backup.ProtectionState_PROTECTION_STATE_PROTECTED {
		t.Fatalf("receipt seqno 15 == snapshot seqno 15: got state=%v, want PROTECTED", gotCurrent.GetState())
	}
}

// TestEvaluateDurabilityAnyOffMacTarget verifies that any one complete off-Mac
// target (Google Drive, Spacewave Cloud, or peer backfill) makes a snapshot
// Protected when recovery keys are registered, while incomplete receipts are
// ignored.
func TestEvaluateDurabilityAnyOffMacTarget(t *testing.T) {
	// Prepare a snapshot referencing one external Space.
	snap := &s4wave_backup.BackupSnapshot{
		SnapshotId: "snap-multi",
		WorldSeqno: 12,
		DelegatedFolders: []*s4wave_backup.DelegatedFolder{
			{
				Path: "company/repos/spacewave",
				Ref:  &s4wave_space.CrossSpaceRef{SpaceId: "aperture", ObjectKey: "repo/spacewave"},
			},
		},
	}

	// Verify an incomplete peer backfill receipt does not count as off-Mac protection.
	incompletePeer := &s4wave_backup.DurabilityReceipt{
		SpaceId:    "personal-backup",
		TargetKind: s4wave_backup.DurabilityTargetKind_DURABILITY_TARGET_KIND_PEER_BACKFILL,
		TargetId:   "peer-mac-mini",
		IndexKey:   "peer-backfill/peer-mac-mini",
		Seqno:      12,
		Complete:   false,
	}
	gotIncomplete := s4wave_backup.EvaluateDurability(s4wave_backup.DurabilityInput{
		BackupSpaceID:         "personal-backup",
		Snapshot:              snap,
		RecoveryKeyRegistered: true,
		Receipts:              []*s4wave_backup.DurabilityReceipt{incompletePeer},
	})
	if gotIncomplete.GetState() != s4wave_backup.ProtectionState_PROTECTION_STATE_ONLY_ON_THIS_MAC {
		t.Fatalf("incomplete peer receipt: got %v, want ONLY_ON_THIS_MAC", gotIncomplete.GetState())
	}

	// Verify mixing Spacewave Cloud for the backup Space and peer backfill for
	// the referenced Space transitions to Protected.
	cloudBackup := &s4wave_backup.DurabilityReceipt{
		SpaceId:              "personal-backup",
		TargetKind:           s4wave_backup.DurabilityTargetKind_DURABILITY_TARGET_KIND_SPACEWAVE_CLOUD,
		TargetId:             "spacewave-cloud",
		IndexKey:             "cloud/catalog/42",
		Seqno:                12,
		PublishedUnixSeconds: 1700000200,
		Complete:             true,
	}
	peerAperture := &s4wave_backup.DurabilityReceipt{
		SpaceId:              "aperture",
		TargetKind:           s4wave_backup.DurabilityTargetKind_DURABILITY_TARGET_KIND_PEER_BACKFILL,
		TargetId:             "peer-mac-mini",
		IndexKey:             "peer-backfill/peer-mac-mini/root",
		Seqno:                7,
		PublishedUnixSeconds: 1700000200,
		Complete:             true,
	}
	gotMixed := s4wave_backup.EvaluateDurability(s4wave_backup.DurabilityInput{
		BackupSpaceID:            "personal-backup",
		Snapshot:                 snap,
		RecoveryKeyRegistered:    true,
		Receipts:                 []*s4wave_backup.DurabilityReceipt{incompletePeer, cloudBackup, peerAperture},
		RequiredReferencedSeqnos: map[string]uint64{"aperture": 7},
	})
	if gotMixed.GetState() != s4wave_backup.ProtectionState_PROTECTION_STATE_PROTECTED {
		t.Fatalf("mixed cloud+peer receipts: got %v (%q), want PROTECTED", gotMixed.GetState(), gotMixed.GetSummary())
	}
	if gotMixed.GetBackupSpaceReceipt().GetTargetKind() != s4wave_backup.DurabilityTargetKind_DURABILITY_TARGET_KIND_SPACEWAVE_CLOUD {
		t.Fatalf("backup target kind = %v, want SPACEWAVE_CLOUD", gotMixed.GetBackupSpaceReceipt().GetTargetKind())
	}
	if len(gotMixed.GetReferencedSpaceReceipts()) != 1 || gotMixed.GetReferencedSpaceReceipts()[0].GetTargetKind() != s4wave_backup.DurabilityTargetKind_DURABILITY_TARGET_KIND_PEER_BACKFILL {
		t.Fatalf("referenced receipts = %v, want 1 PEER_BACKFILL receipt", gotMixed.GetReferencedSpaceReceipts())
	}
}

// TestSaveMachineProfileIgnoresHostState checks that the operation applies alike
// on every replica, whatever the replica's own state path, while a direct write
// still protects this machine's state directory.
func TestSaveMachineProfileIgnoresHostState(t *testing.T) {
	// Keep the state of this machine where the profile backs up files.
	ctx := t.Context()
	wtb := world_testbed.MustDefault(t, ctx)
	ws := world.NewEngineWorldState(wtb.Engine, true)
	home := t.TempDir()
	t.Setenv("SPACEWAVE_STATE_PATH", filepath.Join(home, "state"))
	profile := &s4wave_backup.MachineProfile{
		MachineId: "mac-1",
		HomeDir:   home,
		Folders: []*s4wave_backup.FolderRule{{
			Path:        "state",
			Disposition: s4wave_backup.FolderDisposition_FOLDER_DISPOSITION_PERSONAL_FILES,
		}},
	}
	key := s4wave_backup.DefaultMachineProfileKey
	if err := s4wave_backup.WriteMachineProfile(ctx, ws, key, profile); !errors.Is(err, s4wave_backup.ErrForbiddenFolderOverride) {
		t.Fatalf("local write = %v, want ErrForbiddenFolderOverride", err)
	}

	// Apply the same profile as an operation from another machine.
	op := &s4wave_backup.SaveMachineProfileOp{ObjectKey: key, Profile: profile}
	if _, err := op.ApplyWorldOp(ctx, logrus.NewEntry(logrus.New()), ws, ""); err != nil {
		t.Fatalf("apply = %v", err)
	}
	got, err := s4wave_backup.ReadMachineProfile(ctx, ws, key)
	if err != nil || !got.EqualVT(profile) {
		t.Fatalf("profile = %v, %v", got, err)
	}

	// The operation still refuses the default state directory.
	profile.Folders[0].Path = ".spacewave/keys"
	if _, err := op.ApplyWorldOp(ctx, logrus.NewEntry(logrus.New()), ws, ""); !errors.Is(err, s4wave_backup.ErrForbiddenFolderOverride) {
		t.Fatalf("apply on .spacewave = %v, want ErrForbiddenFolderOverride", err)
	}
}
