package provider_local

import (
	"context"
	"time"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/pkg/errors"
	account_settings "github.com/s4wave/spacewave/core/account/settings"
	provider_spacebackup "github.com/s4wave/spacewave/core/provider/spacebackup"
	provider_storage "github.com/s4wave/spacewave/core/provider/storage"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/core/space"
	space_backup "github.com/s4wave/spacewave/core/space/backup"
	space_world "github.com/s4wave/spacewave/core/space/world"
	"github.com/s4wave/spacewave/core/space/world/optypes"
	"github.com/s4wave/spacewave/db/block"
	block_store_gdrive "github.com/s4wave/spacewave/db/block/store/gdrive"
	block_store_s3 "github.com/s4wave/spacewave/db/block/store/s3"
	"github.com/s4wave/spacewave/db/kvtx"
	kvtx_prefixer "github.com/s4wave/spacewave/db/kvtx/prefixer"
	kvtx_volume "github.com/s4wave/spacewave/db/volume/common/kvtx"
	"github.com/s4wave/spacewave/db/world"
	world_block "github.com/s4wave/spacewave/db/world/block"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/peer"
	s4wave_world "github.com/s4wave/spacewave/sdk/world"
	"github.com/sirupsen/logrus"
)

// backupPinTries bounds the passes a backup starts when a newer checkpoint
// released the roots it was about to pin.
const backupPinTries = 8

// uploadLimitWait is how long a pass stopped by the daily upload limit
// waits. Drive does not say when the limit resets.
const uploadLimitWait = 24 * time.Hour

// newSpaceBackups builds the account's Space backups, whose registry stays on
// this device's volume and never syncs to a Space or another device.
func (a *ProviderAccount) newSpaceBackups(ctx context.Context) *provider_spacebackup.Backups {
	// Keep each account's rows apart in the volume's store.
	var store kvtx.Store
	if vol, ok := a.vol.(kvtx_volume.KvtxVolume); ok {
		prefix := "account-space-backups/" + a.GetProviderID() + "/" + a.GetAccountID() + "/"
		store = kvtx_prefixer.NewPrefixer(vol.GetKvtxStore(), []byte(prefix))
	}
	source := spaceBackupSource{le: a.le, b: a.t.p.b, account: a, storage: a.storageManager}
	return provider_spacebackup.New(ctx, a.le, store, source, a.t.p.backupSlot, providerBackoff)
}

// SpaceBackups returns the account's Space backups.
func (a *ProviderAccount) SpaceBackups() *provider_spacebackup.Backups {
	return a.backups
}

// spaceBackupAccount is what backing up Spaces needs of the account.
type spaceBackupAccount interface {
	// GetProviderID returns the ID of the account's provider.
	GetProviderID() string
	// GetAccountID returns the account's ID.
	GetAccountID() string
	// readAccountSettings returns the current account settings.
	readAccountSettings(ctx context.Context) (*account_settings.AccountSettings, error)
	// lookupSharedObjectBlockStoreID returns the block store of a Space the
	// account holds, or an empty ID.
	lookupSharedObjectBlockStoreID(spaceID string) string
}

// spaceBackupSource backs up its account's Spaces to Google Drive.
type spaceBackupSource struct {
	// le is the logger.
	le *logrus.Entry
	// b mounts the Spaces.
	b bus.Bus
	// account holds the Spaces and the backends.
	account spaceBackupAccount
	// storage reads the backends' credentials.
	storage *provider_storage.Manager
}

// CheckBackup returns an error unless the account holds the backup's Space and
// its Google Drive backend.
func (s spaceBackupSource) CheckBackup(ctx context.Context, conf *account_settings.SpaceBackup) error {
	// Check the Space.
	if s.account.lookupSharedObjectBlockStoreID(conf.GetSpaceId()) == "" {
		return errors.Errorf("no Space %q in this account", conf.GetSpaceId())
	}

	// Check the backend.
	settings, err := s.account.readAccountSettings(ctx)
	if err != nil {
		return err
	}
	if settings.FindStorageBackend(conf.GetStorageBackendId()).GetGdrive().SizeVT() == 0 {
		return errors.New("a backup needs an existing Google Drive backend")
	}
	return nil
}

// RunPass mounts the backup's Space and runs one pass to its backend, mapping
// every outcome to a settled state.
func (s spaceBackupSource) RunPass(
	ctx context.Context,
	conf *account_settings.SpaceBackup,
	progress func(*account_settings.SpaceBackupProgress),
) *account_settings.SpaceBackupState {
	// Resolve the backend.
	settings, err := s.account.readAccountSettings(ctx)
	if err != nil {
		return backupFailure(err)
	}
	backend := settings.FindStorageBackend(conf.GetStorageBackendId())
	if backend.GetGdrive().SizeVT() == 0 {
		return backupFailure(errors.New("the backup's Google Drive backend no longer exists"))
	}

	// Resolve the entity keys the index is sealed to.
	recipients, err := entityRecipients(settings)
	if err != nil {
		return backupFailure(err)
	}

	// Run the pass on the Space's served World engine.
	var settled *account_settings.SpaceBackupState
	err = s.accessBackupEngine(ctx, conf.GetSpaceId(), func(ctx context.Context, be space_world.BackupEngine, source block.StoreOps) error {
		settled, err = s.runBackupOnEngine(ctx, conf, backend.GetId(), backend.GetGdrive(), be, source, recipients, progress)
		return err
	})
	if err != nil {
		return backupFailure(err)
	}
	return settled
}

// WatchHead mounts the backup's Space and calls changed with its
// installed checkpoint's seqno each time the World engine's checkpoint
// broadcast fires, until ctx ends. It keeps the Space mounted meanwhile.
func (s spaceBackupSource) WatchHead(ctx context.Context, conf *account_settings.SpaceBackup, changed func(seqno uint64)) error {
	return s.accessBackupEngine(ctx, conf.GetSpaceId(), func(ctx context.Context, be space_world.BackupEngine, _ block.StoreOps) error {
		for {
			// Report the installed checkpoint, if any.
			head, wait := be.GetBackupHead()
			if head != nil {
				changed(head.Seqno)
			}

			// Wait for the next checkpoint change.
			select {
			case <-ctx.Done():
				return context.Cause(ctx)
			case <-wait:
			}
		}
	})
}

// accessBackupEngine mounts a Space of the account and calls cb with its
// served World engine and its block store while the Space stays mounted.
func (s spaceBackupSource) accessBackupEngine(
	ctx context.Context,
	spaceID string,
	cb func(ctx context.Context, be space_world.BackupEngine, source block.StoreOps) error,
) error {
	// Mount the Space.
	blockStoreID := s.account.lookupSharedObjectBlockStoreID(spaceID)
	if blockStoreID == "" {
		return errors.New("the backup's Space is not in this account")
	}
	ref := sobject.NewSharedObjectRef(s.account.GetProviderID(), s.account.GetAccountID(), spaceID, blockStoreID)
	mounted, mountRef, err := space.ExMountSpaceSoBody(ctx, s.b, ref, false, nil)
	if err != nil {
		return err
	}
	defer mountRef.Release()

	// Call cb on the Space's served World engine.
	body := mounted.GetSharedObjectBody()
	return world.AccessEngine(ctx, body.GetWorldEngine(), func(ctx context.Context, eng world.Engine) error {
		be, ok := eng.(space_world.BackupEngine)
		if !ok {
			return errors.New("the Space's World cannot be backed up from this device")
		}
		return cb(ctx, be, body.GetSharedObject().GetBlockStore())
	})
}

// entityRecipients returns the public keys of the account's entity, which
// the backup index is sealed to.
func entityRecipients(settings *account_settings.AccountSettings) ([]crypto.PubKey, error) {
	// Parse each entity keypair's peer ID.
	recipients := make([]crypto.PubKey, 0, len(settings.GetEntityKeypairs()))
	for _, kp := range settings.GetEntityKeypairs() {
		_, pub, err := peer.ParsePeerIDWithPubKey(kp.GetPeerId())
		if err != nil {
			return nil, errors.Wrap(err, "account entity key")
		}
		recipients = append(recipients, pub)
	}
	return recipients, nil
}

// runBackupOnEngine runs one pass of the Space's checkpoint, pinning its
// roots for the pass and moving the backup's hold to them once published.
// A pin that a newer checkpoint beat starts over from that checkpoint.
func (s spaceBackupSource) runBackupOnEngine(
	ctx context.Context,
	conf *account_settings.SpaceBackup,
	backendID string,
	location *account_settings.GdriveLocation,
	be space_world.BackupEngine,
	source block.StoreOps,
	recipients []crypto.PubKey,
	progress func(*account_settings.SpaceBackupProgress),
) (*account_settings.SpaceBackupState, error) {
	// Open the local store of the proofs and the published records.
	local, release, err := be.AccessBackupStateStore(ctx)
	if err != nil {
		return nil, err
	}
	defer release()

	// Run passes until one pins its checkpoint.
	prefix := space_backup.SpacePrefix(conf.GetSpaceId())
	for try := 1; ; try++ {
		// Snapshot the checkpoint's roots.
		head, _ := be.GetBackupHead()
		if head == nil {
			return nil, errors.New("the Space has no checkpoint to back up yet")
		}
		if head.World.GetTransformConf().GetEmpty() {
			return nil, errors.New("the Space's checkpoint names no inline transform")
		}

		// Collect authorized spacewave/secret payloads at the checkpointed root.
		secrets, skippedSecrets, err := s.collectCheckpointSecrets(ctx, source, head)
		if err != nil {
			return backupFailure(err), nil
		}
		snapshot := &space_backup.Snapshot{
			World:          &s4wave_world.WorldRootSnapshot{RootRef: head.World, Seqno: head.Seqno},
			RetainedRoots:  head.Retained,
			Secrets:        secrets,
			SkippedSecrets: skippedSecrets,
		}

		// Run the pass and scrub plaintext secret payloads once sealed.
		pass := &space_backup.Pass{
			Log:               s.le.WithField("space-backup", conf.GetId()),
			Snapshot:          snapshot,
			Source:            source,
			Local:             local,
			Destination:       backendID + "/" + location.GetRootFolderId() + "/" + conf.GetSpaceId(),
			Prefix:            prefix,
			Pin:               func(ctx context.Context) error { return be.PinBackup(ctx, conf.GetId(), head) },
			Open:              s.openBackupTarget(location, backendID, prefix),
			RootTypes:         optypes.BlockConstructors(ctx),
			ProviderAccountID: s.account.GetAccountID(),
			EntityID:          s.account.GetAccountID(),
			Recipients:        recipients,
		}
		out, err := pass.Run(ctx, progress)
		space_backup.ScrubSnapshotSecrets(snapshot)
		if errors.Is(err, block.ErrRootNotHeld) && try < backupPinTries {
			continue
		}

		// Drop the pin of a pass that published nothing.
		if out == nil || (out.Published == nil && !out.Unchanged) {
			if uerr := be.UnpinBackup(ctx, conf.GetId()); uerr != nil && err == nil {
				err = uerr
			}
		}
		if err != nil {
			return backupFailure(err), nil
		}
		if out.Incomplete != nil {
			return &account_settings.SpaceBackupState{State: &account_settings.SpaceBackupState_Incomplete{Incomplete: out.Incomplete}}, nil
		}

		// Move the hold onto the published roots.
		if !out.Unchanged {
			if err := be.PublishBackup(ctx, conf.GetId(), head); err != nil {
				return backupFailure(err), nil
			}
		}
		info := &account_settings.SpaceBackupIndexInfo{
			Key:                  out.Published.GetKey(),
			Seqno:                out.Published.GetSnapshot().GetWorld().GetSeqno(),
			PublishedUnixSeconds: out.Published.GetPublishedUnixSeconds(),
		}
		return &account_settings.SpaceBackupState{
			NewestIndex: info,
			State:       &account_settings.SpaceBackupState_UpToDate{UpToDate: info},
		}, nil
	}
}

// collectCheckpointSecrets reads authorized spacewave/secret payloads from the
// checkpointed World root so sealed secrets match the World snapshot exactly.
func (s spaceBackupSource) collectCheckpointSecrets(
	ctx context.Context,
	source block.StoreOps,
	head *space_world.BackupHead,
) ([]*space_backup.SecretBackupEntry, []*space_backup.SkippedSecret, error) {
	// Open a read-only view of the checkpointed World root.
	snapEngine, err := world_block.OpenSnapshot(ctx, s.le, source, head.World)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = snapEngine.Close() }()
	tx, err := snapEngine.NewTransaction(ctx, false)
	if err != nil {
		return nil, nil, err
	}
	defer tx.Discard()
	return space_backup.CollectSpaceSecrets(ctx, s.b, tx)
}

// openBackupTarget returns the opener of a backup's append-only pack store
// on a Drive backend, signing in only when the pass needs the destination.
func (s spaceBackupSource) openBackupTarget(location *account_settings.GdriveLocation, backendID, prefix string) space_backup.OpenTarget {
	return func(ctx context.Context, index kvtx.Store) (*block_store_s3.PackStore, block_store_s3.ObjectStore, func(), error) {
		// Read the backend's sign-in.
		settings, err := s.account.readAccountSettings(ctx)
		if err != nil {
			return nil, nil, nil, err
		}
		backend := settings.FindStorageBackend(backendID)
		if backend == nil {
			return nil, nil, nil, errors.New("the backup's storage backend no longer exists")
		}
		creds, err := s.storage.ReadStorageCredentials(ctx, backend)
		if err != nil {
			return nil, nil, nil, err
		}

		// Open the client and a pack store that only ever adds packs.
		client, err := signInGdrive(location, creds)
		if err != nil {
			return nil, nil, nil, err
		}
		store := block_store_s3.NewPackStore(s.le, client, "", prefix, &block_store_s3.PackStoreOptions{
			KeepPacks:  true,
			SoleWriter: true,
			Index:      index,
		})
		return store, client, store.Close, nil
	}
}

// backupFailure maps the error that ended a pass to its settled state: a
// wait for the upload limit, the quota or a sign-in, or a failure.
func backupFailure(err error) *account_settings.SpaceBackupState {
	switch {
	case errors.Is(err, block_store_gdrive.ErrUploadLimit):
		return &account_settings.SpaceBackupState{State: &account_settings.SpaceBackupState_WaitingUploadLimit{
			WaitingUploadLimit: &account_settings.SpaceBackupWaiting{ResumeUnixSeconds: time.Now().Add(uploadLimitWait).Unix()},
		}}
	case errors.Is(err, block_store_gdrive.ErrQuotaFull):
		return &account_settings.SpaceBackupState{State: &account_settings.SpaceBackupState_WaitingQuota{WaitingQuota: &account_settings.SpaceBackupWaiting{}}}
	case errors.Is(err, block_store_gdrive.ErrSignInAgain):
		return &account_settings.SpaceBackupState{State: &account_settings.SpaceBackupState_WaitingSignIn{WaitingSignIn: &account_settings.SpaceBackupWaiting{}}}
	default:
		return &account_settings.SpaceBackupState{State: &account_settings.SpaceBackupState_Failed{Failed: &account_settings.SpaceBackupFailure{Message: err.Error()}}}
	}
}

// _ is a type assertion
var _ provider_spacebackup.Source = spaceBackupSource{}
