package provider_local

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/aperturerobotics/util/ulid"
	"github.com/pkg/errors"
	account_settings "github.com/s4wave/spacewave/core/account/settings"
	"github.com/s4wave/spacewave/db/kvtx"
	kvtx_prefixer "github.com/s4wave/spacewave/db/kvtx/prefixer"
	kvtx_volume "github.com/s4wave/spacewave/db/volume/common/kvtx"
)

// spaceBackupConfigPrefix prefixes the registry rows that hold each backup's
// SpaceBackup configuration, by backup ID.
const spaceBackupConfigPrefix = "config/"

// spaceBackupStatePrefix prefixes the registry rows that hold each backup's
// last settled SpaceBackupState, by backup ID.
const spaceBackupStatePrefix = "state/"

// spaceBackupRegistryStore returns the account's backup registry on this
// device's volume. Its rows never sync to a Space or another device.
func (a *ProviderAccount) spaceBackupRegistryStore() (kvtx.Store, error) {
	// Prefix the volume's store with the account.
	vol, ok := a.vol.(kvtx_volume.KvtxVolume)
	if !ok {
		return nil, errors.New("this device's volume cannot hold backups")
	}
	prefix := "account-space-backups/" + a.GetProviderID() + "/" + a.GetAccountID() + "/"
	return kvtx_prefixer.NewPrefixer(vol.GetKvtxStore(), []byte(prefix)), nil
}

// loadSpaceBackupsLocked reads the registry and starts each backup's actor
// on first use. The registry holds one row pair per backup the user added.
// Call with backupsMtx held.
func (a *ProviderAccount) loadSpaceBackupsLocked(ctx context.Context) error {
	// Skip a loaded registry.
	if a.backups != nil {
		return nil
	}
	store, err := a.spaceBackupRegistryStore()
	if err != nil {
		return err
	}

	// Read every configuration and its saved state in one read.
	confs := make(map[string]*account_settings.SpaceBackup)
	states := make(map[string]*account_settings.SpaceBackupState)
	tx, err := store.NewTransaction(ctx, false)
	if err != nil {
		return err
	}
	err = tx.ScanPrefix(ctx, nil, func(key, value []byte) error {
		switch k := string(key); {
		case strings.HasPrefix(k, spaceBackupConfigPrefix):
			conf := &account_settings.SpaceBackup{}
			if err := conf.UnmarshalVT(value); err != nil {
				return errors.Wrap(err, k)
			}
			confs[strings.TrimPrefix(k, spaceBackupConfigPrefix)] = conf
		case strings.HasPrefix(k, spaceBackupStatePrefix):
			state := &account_settings.SpaceBackupState{}
			if err := state.UnmarshalVT(value); err != nil {
				return errors.Wrap(err, k)
			}
			states[strings.TrimPrefix(k, spaceBackupStatePrefix)] = state
		}
		return nil
	})
	tx.Discard()
	if err != nil {
		return err
	}

	// Start an actor per configuration.
	a.backups = make(map[string]*spaceBackup, len(confs))
	for id, conf := range confs {
		a.installSpaceBackupLocked(id, conf, states[id])
	}
	return nil
}

// installSpaceBackupLocked starts the actor of a backup under the account's
// lifecycle. Call with backupsMtx held.
func (a *ProviderAccount) installSpaceBackupLocked(id string, conf *account_settings.SpaceBackup, saved *account_settings.SpaceBackupState) *spaceBackup {
	// Build the actor, saving its settled states to the registry.
	save := func(ctx context.Context, state *account_settings.SpaceBackupState) error {
		return a.writeSpaceBackupRow(ctx, spaceBackupStatePrefix+id, state)
	}
	b := newSpaceBackup(conf, saved, a.runSpaceBackupPass, a.watchSpaceBackupHead, systemBackupClock{}, save, a.notifySpaceBackups)

	// Add it to the registry and start its routines.
	a.backupsBcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		a.backups[id] = b
		broadcast()
	})
	b.setContext(a.lifecycleCtx)
	return b
}

// notifySpaceBackups wakes the registry's watches.
func (a *ProviderAccount) notifySpaceBackups() {
	a.backupsBcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		broadcast()
	})
}

// writeSpaceBackupRow writes one registry row.
func (a *ProviderAccount) writeSpaceBackupRow(ctx context.Context, key string, msg interface{ MarshalVT() ([]byte, error) }) error {
	// Encode the row before opening the write.
	data, err := msg.MarshalVT()
	if err != nil {
		return err
	}
	store, err := a.spaceBackupRegistryStore()
	if err != nil {
		return err
	}

	// Write it in one short transaction.
	open := func(ctx context.Context) (kvtx.Tx, error) { return store.NewTransaction(ctx, true) }
	return kvtx.RunTransaction(ctx, true, open, func(ctx context.Context, tx kvtx.Tx) error {
		return tx.Set(ctx, []byte(key), data)
	})
}

// lookupSpaceBackup returns the actor of a backup, loading the registry.
func (a *ProviderAccount) lookupSpaceBackup(ctx context.Context, id string) (*spaceBackup, error) {
	// Load the registry.
	unlock, err := a.backupsMtx.Lock(ctx)
	if err != nil {
		return nil, err
	}
	defer unlock()
	if err := a.loadSpaceBackupsLocked(ctx); err != nil {
		return nil, err
	}

	// Find the backup.
	var b *spaceBackup
	a.backupsBcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		b = a.backups[id]
	})
	if b == nil {
		return nil, errors.Errorf("no backup %q on this device", id)
	}
	return b, nil
}

// SetSpaceBackup creates or updates a backup of a Space to a Google Drive
// backend and returns it with its ID. An empty ID reuses the backup of the
// same Space and backend. An automatic backup that names no minimum
// interval gets defaultBackupMinInterval.
func (a *ProviderAccount) SetSpaceBackup(ctx context.Context, conf *account_settings.SpaceBackup) (*account_settings.SpaceBackup, error) {
	// Check the Space and the backend.
	if conf.GetSpaceId() == "" || conf.GetStorageBackendId() == "" {
		return nil, errors.New("a backup needs a Space and a storage backend")
	}
	if a.lookupSharedObjectBlockStoreID(conf.GetSpaceId()) == "" {
		return nil, errors.Errorf("no Space %q in this account", conf.GetSpaceId())
	}
	settings, err := a.readAccountSettings(ctx)
	if err != nil {
		return nil, err
	}
	if settings.FindStorageBackend(conf.GetStorageBackendId()).GetGdrive().SizeVT() == 0 {
		return nil, errors.New("a backup needs an existing Google Drive backend")
	}

	// Load the registry.
	unlock, err := a.backupsMtx.Lock(ctx)
	if err != nil {
		return nil, err
	}
	defer unlock()
	if err := a.loadSpaceBackupsLocked(ctx); err != nil {
		return nil, err
	}

	// Resolve the backup, keeping each ID on its Space and backend.
	conf = conf.CloneVT()
	if conf.GetAutomatic() && conf.GetMinIntervalSeconds() == 0 {
		conf.MinIntervalSeconds = uint64(defaultBackupMinInterval / time.Second)
	}
	var existing *spaceBackup
	a.backupsBcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		if conf.GetId() != "" {
			existing = a.backups[conf.GetId()]
			return
		}
		for id, b := range a.backups {
			if bc := b.config(); bc.GetSpaceId() == conf.GetSpaceId() && bc.GetStorageBackendId() == conf.GetStorageBackendId() {
				conf.Id, existing = id, b
				return
			}
		}
	})
	switch {
	case existing != nil && (existing.config().GetSpaceId() != conf.GetSpaceId() || existing.config().GetStorageBackendId() != conf.GetStorageBackendId()):
		return nil, errors.New("add a new backup to change its Space or backend")
	case existing == nil && conf.GetId() != "":
		return nil, errors.Errorf("no backup %q on this device", conf.GetId())
	case existing == nil:
		conf.Id = ulid.NewULID()
	}

	// Save the configuration, then start or update the actor.
	if err := a.writeSpaceBackupRow(ctx, spaceBackupConfigPrefix+conf.GetId(), conf); err != nil {
		return nil, err
	}
	if existing != nil {
		existing.configure(conf)
	} else {
		a.installSpaceBackupLocked(conf.GetId(), conf, nil)
	}
	return conf, nil
}

// RunSpaceBackup starts a pass of a backup, or joins the running one, and
// calls emit with each state of that pass until it settles. Ending ctx stops
// the stream, not the pass.
func (a *ProviderAccount) RunSpaceBackup(ctx context.Context, id string, emit func(*account_settings.SpaceBackupState) error) error {
	// Request the pass.
	b, err := a.lookupSpaceBackup(ctx, id)
	if err != nil {
		return err
	}
	seq := b.request()

	// Follow the pass's states until it settles.
	var state *account_settings.SpaceBackupState
	for {
		state, err = b.state.WaitValueChange(ctx, state, nil)
		if err != nil {
			return err
		}
		if state.GetRunSequence() < seq {
			continue
		}
		if err := emit(state.CloneVT()); err != nil {
			return err
		}
		if state.GetCopying() == nil {
			return nil
		}
	}
}

// WatchSpaceBackups calls emit with the state of every backup on this
// device, sorted by ID, then again on each change.
func (a *ProviderAccount) WatchSpaceBackups(ctx context.Context, emit func(*account_settings.SpaceBackupList) error) error {
	// Load the registry.
	unlock, err := a.backupsMtx.Lock(ctx)
	if err != nil {
		return err
	}
	err = a.loadSpaceBackupsLocked(ctx)
	unlock()
	if err != nil {
		return err
	}

	// Emit each changed list.
	var prev *account_settings.SpaceBackupList
	for {
		// Snapshot the states and the wake channel together.
		list := &account_settings.SpaceBackupList{}
		var wait <-chan struct{}
		a.backupsBcast.HoldLock(func(_ func(), getWaitCh func() <-chan struct{}) {
			wait = getWaitCh()
			for _, b := range a.backups {
				list.Backups = append(list.Backups, b.state.GetValue().CloneVT())
			}
		})
		slices.SortFunc(list.Backups, func(x, y *account_settings.SpaceBackupState) int {
			return strings.Compare(x.GetBackup().GetId(), y.GetBackup().GetId())
		})

		// Emit the list when it changed, then wait for the next change.
		if prev == nil || !prev.EqualVT(list) {
			if err := emit(list); err != nil {
				return err
			}
			prev = list
		}
		select {
		case <-ctx.Done():
			return context.Cause(ctx)
		case <-wait:
		}
	}
}
