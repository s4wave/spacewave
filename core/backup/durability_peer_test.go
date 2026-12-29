//go:build !js && !wasm

package core_backup_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/aperturerobotics/controllerbus/config"
	"github.com/aperturerobotics/controllerbus/controller/resolver"
	storage_inmem "github.com/s4wave/spacewave/bldr/storage/inmem"
	core_backup "github.com/s4wave/spacewave/core/backup"
	"github.com/s4wave/spacewave/core/provider"
	provider_local "github.com/s4wave/spacewave/core/provider/local"
	provider_spacewave "github.com/s4wave/spacewave/core/provider/spacewave"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/core/space"
	space_sobject "github.com/s4wave/spacewave/core/space/sobject"
	space_world "github.com/s4wave/spacewave/core/space/world"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
	s4wave_backup "github.com/s4wave/spacewave/sdk/backup"
	s4wave_space "github.com/s4wave/spacewave/sdk/space"
	"github.com/s4wave/spacewave/testbed"
)

// TestTwoDevicePeerBackfillDurabilityReceipt proves end to end with two real
// Spacewave Devices sharing a Space over provider_local that:
//  1. Before backfill completes or while Holes > 0, DurabilityReceipt stays
//     non-Protected (Only on this Mac).
//  2. Local self-backfill on the same Device is rejected as non-off-Mac.
//  3. Once the second Device completes World backfill with Holes == 0,
//     DurabilityReceipt transitions cleanly to Protected.
func TestTwoDevicePeerBackfillDurabilityReceipt(t *testing.T) {
	// Start an in-memory testbed running provider_local and space_sobject.
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	tb, err := testbed.Default(ctx, testbed.WithStorages(storage_inmem.NewInmemStorage("default")))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)
	tb.StaticResolver.AddFactory(provider_local.NewFactory(tb.Bus))
	tb.StaticResolver.AddFactory(space_sobject.NewFactory(tb.Bus))
	loadLocalConfig(ctx, t, tb, &provider_local.Config{
		ProviderId: "local",
		PeerId:     tb.Volume.GetPeerID().String(),
		StorageId:  tb.StorageID,
	})
	loadLocalConfig(ctx, t, tb, &space_sobject.Config{})

	// Create two Devices (Mac A and second computer B) with active transports.
	deviceA, sessionA := setupPeerDevice(ctx, t, tb)
	deviceB, sessionB := setupPeerDevice(ctx, t, tb)
	peerA := sessionA.GetPeerId().String()
	peerB := sessionB.GetPeerId().String()

	// Create a Personal Backup Space on Device A and write an immutable BackupSnapshot.
	spaceMeta := mustSpaceMetaBytes(t)
	refA, err := deviceA.CreateSharedObject(ctx, "personal-backup", spaceMeta, "", "")
	if err != nil {
		t.Fatal(err)
	}
	spaceID := refA.GetProviderResourceRef().GetId()
	snap, headRoot, headSeqno := writeBackupSnapshotToSpace(ctx, t, tb, refA, "mac-a")

	// Invite Device B to the Space and join via direct invite.
	soA, releaseSOA, err := deviceA.MountSharedObject(ctx, refA, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(releaseSOA)
	hostA := soA.(*provider_local.SharedObject)
	invite, err := hostA.CreateSOInviteOp(ctx, hostA.GetPrivKey(), "local", &sobject.SOInvite{
		Role: sobject.SOParticipantRole_SOParticipantRole_WRITER,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := deviceA.PrepareDirectInvite(ctx, sessionA.GetPrivKey(), hostA.GetPrivKey(), invite); err != nil {
		t.Fatal(err)
	}
	if _, err := deviceB.JoinViaInvite(ctx, sessionB.GetPrivKey(), invite, ""); err != nil {
		t.Fatal(err)
	}

	// Mount the joined Space body on Device B and locate its BackfillEngine.
	refB := waitListedSpaceRef(ctx, t, deviceB, spaceID)
	bodyB, releaseBodyB, err := space.ExMountSpaceSoBody(ctx, tb.Bus, refB, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(releaseBodyB.Release)

	// Verify non-Protected before backfill runs and while Holes > 0.
	holedState := &space_world.BackfillState{
		Root:  headRoot,
		Seqno: headSeqno,
		Holes: 2,
	}
	evalHoled, err := core_backup.EvaluateSnapshotDurabilityTargets(ctx, core_backup.DurabilityProbeOptions{
		BackupSpaceID:         spaceID,
		RequiredBackupSeqno:   headSeqno,
		Snapshot:              snap,
		RecoveryKeyRegistered: true,
		LocalPeerID:           peerA,
		PeerBackfills: []core_backup.PeerBackfillTarget{
			{SpaceID: spaceID, PeerID: peerB, State: holedState},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if evalHoled.GetState() != s4wave_backup.ProtectionState_PROTECTION_STATE_ONLY_ON_THIS_MAC {
		t.Fatalf("while Holes=2: got state=%v (%q), want ONLY_ON_THIS_MAC", evalHoled.GetState(), evalHoled.GetSummary())
	}

	// Verify self-device backfill on Device A never satisfies off-Mac protection.
	selfComplete := &space_world.BackfillState{
		Root:  headRoot,
		Seqno: headSeqno,
		Holes: 0,
	}
	evalSelf, err := core_backup.EvaluateSnapshotDurabilityTargets(ctx, core_backup.DurabilityProbeOptions{
		BackupSpaceID:         spaceID,
		RequiredBackupSeqno:   headSeqno,
		Snapshot:              snap,
		RecoveryKeyRegistered: true,
		LocalPeerID:           peerA,
		PeerBackfills: []core_backup.PeerBackfillTarget{
			{SpaceID: spaceID, PeerID: peerA, State: selfComplete},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if evalSelf.GetState() != s4wave_backup.ProtectionState_PROTECTION_STATE_ONLY_ON_THIS_MAC {
		t.Fatalf("self-device backfill: got state=%v, want ONLY_ON_THIS_MAC", evalSelf.GetState())
	}

	// Enable World backfill on Device B and wait until Holes == 0 covers headSeqno.
	var evalProtected *s4wave_backup.DurabilityEvaluation
	var evalNoKey *s4wave_backup.DurabilityEvaluation
	err = world.AccessEngine(ctx, bodyB.GetSharedObjectBody().GetWorldEngine(), func(ctx context.Context, eng world.Engine) error {
		be, ok := eng.(space_world.BackfillEngine)
		if !ok {
			return errors.New("space engine does not implement BackfillEngine")
		}

		// Before enabling backfill, BackfillState is nil so evaluation stays non-Protected.
		before, err := core_backup.EvaluateSnapshotDurabilityTargets(ctx, core_backup.DurabilityProbeOptions{
			BackupSpaceID:         spaceID,
			RequiredBackupSeqno:   headSeqno,
			Snapshot:              snap,
			RecoveryKeyRegistered: true,
			LocalPeerID:           peerA,
			PeerBackfills: []core_backup.PeerBackfillTarget{
				{SpaceID: spaceID, PeerID: peerB, Engine: be},
			},
		})
		if err != nil {
			return err
		}
		if before.GetState() != s4wave_backup.ProtectionState_PROTECTION_STATE_ONLY_ON_THIS_MAC {
			return errors.New("expected ONLY_ON_THIS_MAC before backfill finishes")
		}

		// Enable backfill following head and wait for zero holes at >= headSeqno.
		be.SetBackfillFollowsHead(true)
		if err := be.SetBackfill(ctx, true); err != nil {
			return err
		}
		state, err := be.GetBackfillState().WaitValueWithValidator(ctx, func(st *space_world.BackfillState) (bool, error) {
			return st.IsComplete() && st.GetSeqno() >= headSeqno, nil
		}, nil)
		if err != nil {
			return err
		}
		if state.GetHoles() != 0 || !state.IsComplete() {
			return errors.New("backfill state reported holes")
		}

		// Evaluate DurabilityReceipt with and without a registered recovery key.
		evalProtected, err = core_backup.EvaluateSnapshotDurabilityTargets(ctx, core_backup.DurabilityProbeOptions{
			BackupSpaceID:         spaceID,
			RequiredBackupSeqno:   headSeqno,
			Snapshot:              snap,
			RecoveryKeyRegistered: true,
			LocalPeerID:           peerA,
			PeerBackfills: []core_backup.PeerBackfillTarget{
				{SpaceID: spaceID, PeerID: peerB, Engine: be},
			},
		})
		if err != nil {
			return err
		}
		evalNoKey, err = core_backup.EvaluateSnapshotDurabilityTargets(ctx, core_backup.DurabilityProbeOptions{
			BackupSpaceID:         spaceID,
			RequiredBackupSeqno:   headSeqno,
			Snapshot:              snap,
			RecoveryKeyRegistered: false,
			LocalPeerID:           peerA,
			PeerBackfills: []core_backup.PeerBackfillTarget{
				{SpaceID: spaceID, PeerID: peerB, Engine: be},
			},
		})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}

	// Confirm peer backfill with Holes == 0 transitions DurabilityReceipt to Protected.
	if evalProtected.GetState() != s4wave_backup.ProtectionState_PROTECTION_STATE_PROTECTED {
		t.Fatalf("after Device B backfill Holes==0: got state=%v (%q), want PROTECTED", evalProtected.GetState(), evalProtected.GetSummary())
	}
	if evalProtected.GetBackupSpaceReceipt().GetTargetKind() != s4wave_backup.DurabilityTargetKind_DURABILITY_TARGET_KIND_PEER_BACKFILL {
		t.Fatalf("receipt target kind = %v, want PEER_BACKFILL", evalProtected.GetBackupSpaceReceipt().GetTargetKind())
	}
	if evalProtected.GetBackupSpaceReceipt().GetTargetId() != peerB {
		t.Fatalf("receipt target id = %q, want %q", evalProtected.GetBackupSpaceReceipt().GetTargetId(), peerB)
	}
	if evalNoKey.GetState() != s4wave_backup.ProtectionState_PROTECTION_STATE_COPIED_NO_RECOVERY_KIT {
		t.Fatalf("without recovery key: got state=%v, want COPIED_NO_RECOVERY_KIT", evalNoKey.GetState())
	}
}

// TestCloudDurabilityFenceAndAnyTargetWins verifies that Spacewave Cloud
// CheckDurabilityFence and peer BackfillState integrate cleanly into
// DurabilityReceipt so any one settled off-Mac target makes Backup Protected,
// while unsettled or errored fences fail closed.
func TestCloudDurabilityFenceAndAnyTargetWins(t *testing.T) {
	// Prepare a snapshot referencing one delegated company Space.
	ctx := t.Context()
	snap := &s4wave_backup.BackupSnapshot{
		SnapshotId:    "snap-cloud-1",
		CreatedUnixMs: 1700000100000,
		WorldSeqno:    8,
		DelegatedFolders: []*s4wave_backup.DelegatedFolder{
			{
				Path: "company/repos/spacewave",
				Ref:  &s4wave_space.CrossSpaceRef{SpaceId: "aperture", ObjectKey: "repo/spacewave"},
			},
		},
	}
	checker := newFakeCloudFenceChecker()
	fixedNow := func() time.Time { return time.Unix(1700000500, 0).UTC() }

	// Verify unsettled linked chunks, pending dirty blocks, and flush errors fail closed.
	unsettledCases := []provider_spacewave.DurabilityFenceStatus{
		{Settled: false, LinkedPendingCount: 3},
		{Settled: true, LinkedPendingCount: 1},
		{Settled: true, LinkedReconciling: true},
		{Settled: true, DirtyPendingCount: 2},
		{Settled: true, PendingPublications: 1},
		{Settled: true, FlushErr: errors.New("upload timeout")},
		{Settled: true, LinkedErr: errors.New("linked upload failed")},
	}
	for i, st := range unsettledCases {
		checker.SetStatus("personal-backup", st, nil)
		got, err := core_backup.EvaluateSnapshotDurabilityTargets(ctx, core_backup.DurabilityProbeOptions{
			BackupSpaceID:         "personal-backup",
			RequiredBackupSeqno:   8,
			Snapshot:              snap,
			RecoveryKeyRegistered: true,
			CloudChecker:          checker,
			CloudTargetID:         "spacewave-cloud",
			CloudSpaceSeqnos:      map[string]uint64{"personal-backup": 8},
			Now:                   fixedNow,
		})
		if err != nil {
			t.Fatalf("case %d unexpected err: %v", i, err)
		}
		if got.GetState() != s4wave_backup.ProtectionState_PROTECTION_STATE_ONLY_ON_THIS_MAC {
			t.Fatalf("case %d unsettled cloud fence: got state=%v, want ONLY_ON_THIS_MAC", i, got.GetState())
		}
	}

	// Verify Spacewave Cloud settled for backup Space + BYO writeback settled
	// for referenced Space reaches Protected.
	checker.SetStatus("personal-backup", provider_spacewave.DurabilityFenceStatus{
		Settled:         true,
		CatalogSequence: 44,
	}, nil)
	checker.SetStatus("aperture", provider_spacewave.DurabilityFenceStatus{
		Settled:         true,
		CatalogSequence: 0,
	}, nil)
	gotCloud, err := core_backup.EvaluateSnapshotDurabilityTargets(ctx, core_backup.DurabilityProbeOptions{
		BackupSpaceID:            "personal-backup",
		RequiredBackupSeqno:      8,
		Snapshot:                 snap,
		RecoveryKeyRegistered:    true,
		RequiredReferencedSeqnos: map[string]uint64{"aperture": 5},
		CloudChecker:             checker,
		CloudTargetID:            "spacewave-cloud",
		CloudSpaceSeqnos:         map[string]uint64{"personal-backup": 8, "aperture": 5},
		Now:                      fixedNow,
	})
	if err != nil {
		t.Fatal(err)
	}
	if gotCloud.GetState() != s4wave_backup.ProtectionState_PROTECTION_STATE_PROTECTED {
		t.Fatalf("settled cloud fences: got state=%v (%q), want PROTECTED", gotCloud.GetState(), gotCloud.GetSummary())
	}
	if gotCloud.GetBackupSpaceReceipt().GetTargetKind() != s4wave_backup.DurabilityTargetKind_DURABILITY_TARGET_KIND_SPACEWAVE_CLOUD {
		t.Fatalf("backup target kind = %v, want SPACEWAVE_CLOUD", gotCloud.GetBackupSpaceReceipt().GetTargetKind())
	}
	if gotCloud.GetBackupSpaceReceipt().GetIndexKey() != "cloud/catalog/44" {
		t.Fatalf("backup cloud index key = %q, want cloud/catalog/44", gotCloud.GetBackupSpaceReceipt().GetIndexKey())
	}

	// Verify any one configured target suffices: Cloud is unavailable for
	// aperture while peer backfill covers aperture with Holes == 0.
	checker.SetStatus("aperture", provider_spacewave.DurabilityFenceStatus{}, provider_spacewave.ErrDurabilityFenceUnavailable)
	refRoot, err := block.BuildBlockRef([]byte("aperture-root"), nil)
	if err != nil {
		t.Fatal(err)
	}
	gotAnyOne, err := core_backup.EvaluateSnapshotDurabilityTargets(ctx, core_backup.DurabilityProbeOptions{
		BackupSpaceID:            "personal-backup",
		RequiredBackupSeqno:      8,
		Snapshot:                 snap,
		RecoveryKeyRegistered:    true,
		RequiredReferencedSeqnos: map[string]uint64{"aperture": 5},
		LocalPeerID:              "mac-local",
		CloudChecker:             checker,
		CloudTargetID:            "spacewave-cloud",
		CloudSpaceSeqnos:         map[string]uint64{"personal-backup": 8},
		PeerBackfills: []core_backup.PeerBackfillTarget{
			{
				SpaceID: "aperture",
				PeerID:  "mac-studio-peer",
				State:   &space_world.BackfillState{Root: refRoot, Seqno: 6, Holes: 0},
			},
		},
		Now: fixedNow,
	})
	if err != nil {
		t.Fatal(err)
	}
	if gotAnyOne.GetState() != s4wave_backup.ProtectionState_PROTECTION_STATE_PROTECTED {
		t.Fatalf("cloud backup + peer referenced Space: got state=%v (%q), want PROTECTED", gotAnyOne.GetState(), gotAnyOne.GetSummary())
	}
}

// loadLocalConfig loads one controller config on tb and releases it on cleanup.
func loadLocalConfig(ctx context.Context, t *testing.T, tb *testbed.Testbed, conf config.Config) {
	t.Helper()
	_, ref, err := tb.Bus.AddDirective(ctx, resolver.NewLoadControllerWithConfig(conf), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(ref.Release)
}

// setupPeerDevice creates one local account, mounts its Session, and starts its
// Session transport on tb.
func setupPeerDevice(ctx context.Context, t *testing.T, tb *testbed.Testbed) (*provider_local.ProviderAccount, *provider_local.Session) {
	// Look up the local provider on the testbed bus.
	t.Helper()
	prov, provRef, err := provider.ExLookupProvider(ctx, tb.Bus, "local", false, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(provRef.Release)

	// Create and mount the account and its Session transport.
	sessRef, err := prov.(*provider_local.Provider).CreateLocalAccountAndSession(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	accIface, releaseAcc, err := prov.(*provider_local.Provider).AccessProviderAccount(ctx, sessRef.GetProviderResourceRef().GetProviderAccountId(), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(releaseAcc)
	acc := accIface.(*provider_local.ProviderAccount)
	sess, releaseSess, err := acc.MountSession(ctx, sessRef, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(releaseSess)
	localSess := sess.(*provider_local.Session)
	if err := acc.EnsureConfiguredSessionTransport(ctx, localSess.GetPrivKey()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(acc.StopSessionTransport)
	t.Cleanup(acc.StopP2PSync)
	return acc, localSess
}

// mustSpaceMetaBytes returns SharedObjectMeta describing a Space body.
func mustSpaceMetaBytes(t *testing.T) *sobject.SharedObjectMeta {
	t.Helper()
	meta, err := space.NewSharedObjectMeta("Personal Backup")
	if err != nil {
		t.Fatal(err)
	}
	return meta
}

// writeBackupSnapshotToSpace commits one immutable BackupSnapshot into ref and
// returns the snapshot alongside the Space World head root and seqno.
func writeBackupSnapshotToSpace(
	ctx context.Context,
	t *testing.T,
	tb *testbed.Testbed,
	ref *sobject.SharedObjectRef,
	machineID string,
) (*s4wave_backup.BackupSnapshot, *block.BlockRef, uint64) {
	// Mount the Space body and write an immutable BackupSnapshot World object.
	t.Helper()
	body, bodyRef, err := space.ExMountSpaceSoBody(ctx, tb.Bus, ref, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer bodyRef.Release()

	snap := &s4wave_backup.BackupSnapshot{
		SnapshotId:    "snap-peer-1",
		MachineId:     machineID,
		MachineName:   machineID,
		CreatedUnixMs: time.Now().UTC().UnixMilli(),
	}
	if err := world.ExecTransaction(ctx, body.GetSharedObjectBody().GetWorldEngine(), true, func(ctx context.Context, ws world.WorldState) error {
		return s4wave_backup.CreateBackupSnapshot(ctx, ws, s4wave_backup.SnapshotObjectKey(snap.GetSnapshotId()), snap)
	}); err != nil {
		t.Fatal(err)
	}

	// Read the committed head root and seqno from the Space's BackfillEngine.
	var headRoot *block.BlockRef
	var headSeqno uint64
	if err := world.AccessEngine(ctx, body.GetSharedObjectBody().GetWorldEngine(), func(ctx context.Context, eng world.Engine) error {
		be, ok := eng.(space_world.BackfillEngine)
		if !ok {
			return errors.New("space engine does not implement BackfillEngine")
		}
		var err error
		headRoot, headSeqno, err = be.GetHead(ctx)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	snap.WorldSeqno = headSeqno
	return snap, headRoot, headSeqno
}

// waitListedSpaceRef waits until acc lists spaceID and returns its SharedObjectRef.
func waitListedSpaceRef(ctx context.Context, t *testing.T, acc *provider_local.ProviderAccount, spaceID string) *sobject.SharedObjectRef {
	t.Helper()
	list, err := acc.GetSOListCtr().WaitValueWithValidator(ctx, func(list *sobject.SharedObjectList) (bool, error) {
		for _, entry := range list.GetSharedObjects() {
			if entry.GetRef().GetProviderResourceRef().GetId() == spaceID {
				return true, nil
			}
		}
		return false, nil
	}, nil)
	if err != nil {
		t.Fatalf("account did not list Space %s: %v", spaceID, err)
	}
	for _, entry := range list.GetSharedObjects() {
		if entry.GetRef().GetProviderResourceRef().GetId() == spaceID {
			return entry.GetRef()
		}
	}
	t.Fatalf("Space %s disappeared from account list", spaceID)
	return nil
}
