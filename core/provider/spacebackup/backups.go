// Package provider_spacebackup runs the Space backups of a provider account.
package provider_spacebackup

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/aperturerobotics/util/backoff"
	"github.com/aperturerobotics/util/broadcast"
	"github.com/aperturerobotics/util/csync"
	"github.com/aperturerobotics/util/routine"
	"github.com/aperturerobotics/util/ulid"
	"github.com/pkg/errors"
	account_settings "github.com/s4wave/spacewave/core/account/settings"
	"github.com/s4wave/spacewave/db/kvtx"
	"github.com/sirupsen/logrus"
	"golang.org/x/sync/semaphore"
)

// configPrefix prefixes the registry rows that hold each backup's
// SpaceBackup configuration, by backup ID.
const configPrefix = "config/"

// statePrefix prefixes the registry rows that hold each backup's
// last settled SpaceBackupState, by backup ID.
const statePrefix = "state/"

// Backups holds the Space backups an account keeps on this device and runs
// each one's passes.
type Backups struct {
	// ctx is the account's lifecycle, which bounds every pass.
	ctx context.Context
	// store holds the registry's rows, or is nil on a volume that cannot.
	store kvtx.Store
	// source reads the account's Spaces and writes their backups.
	source Source
	// slot is held while a pass runs, as New describes.
	slot *semaphore.Weighted
	// retry paces the retries of a failed load or pass.
	retry *backoff.Backoff
	// loader loads the registry once Start is called.
	loader *routine.RoutineContainer

	// mtx serializes loading the registry and changing it.
	mtx csync.Mutex
	// bcast guards backups and wakes the watches.
	bcast broadcast.Broadcast
	// backups holds each backup by ID, nil until the registry loads.
	backups map[string]*backup
}

// New builds the Space backups of an account whose lifecycle is ctx. A nil store
// is a volume that cannot hold backups, on which every call fails.
//
// A pass runs only while it holds slot, and waits its turn for it. A pass keeps
// whole packs of blocks in memory, so accounts of one process share one slot to
// bound that memory by one pass, however many Spaces they back up.
func New(ctx context.Context, le *logrus.Entry, store kvtx.Store, source Source, slot *semaphore.Weighted, retry *backoff.Backoff) *Backups {
	return &Backups{
		ctx:    ctx,
		store:  store,
		source: source,
		slot:   slot,
		retry:  retry,
		loader: routine.NewRoutineContainerWithLogger(le.WithField("routine", "space-backups"), routine.WithRetry(retry)),
	}
}

// Start resumes the automatic backups, so they run after a restart without
// anyone opening them.
func (r *Backups) Start() {
	if r.store == nil {
		return
	}
	r.loader.SetRoutine(r.load)
	r.loader.SetContext(r.ctx, true)
}

// load loads the registry.
func (r *Backups) load(ctx context.Context) error {
	unlock, err := r.mtx.Lock(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	return r.loadLocked(ctx)
}

// loadLocked reads the registry and starts each backup's actor
// on first use. The registry holds one row pair per backup the user added.
// Call with mtx held.
func (r *Backups) loadLocked(ctx context.Context) error {
	// Skip a loaded registry.
	if r.backups != nil {
		return nil
	}
	if r.store == nil {
		return errors.New("this device's volume cannot hold backups")
	}

	// Read every configuration and its saved state in one read.
	confs := make(map[string]*account_settings.SpaceBackup)
	states := make(map[string]*account_settings.SpaceBackupState)
	tx, err := r.store.NewTransaction(ctx, false)
	if err != nil {
		return err
	}
	err = tx.ScanPrefix(ctx, nil, func(key, value []byte) error {
		switch k := string(key); {
		case strings.HasPrefix(k, configPrefix):
			conf := &account_settings.SpaceBackup{}
			if err := conf.UnmarshalVT(value); err != nil {
				return errors.Wrap(err, k)
			}
			confs[strings.TrimPrefix(k, configPrefix)] = conf
		case strings.HasPrefix(k, statePrefix):
			state := &account_settings.SpaceBackupState{}
			if err := state.UnmarshalVT(value); err != nil {
				return errors.Wrap(err, k)
			}
			states[strings.TrimPrefix(k, statePrefix)] = state
		}
		return nil
	})
	tx.Discard()
	if err != nil {
		return err
	}

	// Start an actor per configuration.
	r.backups = make(map[string]*backup, len(confs))
	for id, conf := range confs {
		r.installLocked(id, conf, states[id])
	}
	return nil
}

// installLocked starts the actor of a backup under the account's
// lifecycle. Call with mtx held.
func (r *Backups) installLocked(id string, conf *account_settings.SpaceBackup, saved *account_settings.SpaceBackupState) *backup {
	// Build the actor, saving its settled states to the registry.
	save := func(ctx context.Context, state *account_settings.SpaceBackupState) error {
		return r.writeRow(ctx, statePrefix+id, state)
	}
	b := newBackup(conf, saved, r.source, r.slot, r.retry, systemClock{}, save, r.notify)

	// Add it to the registry and start its routines.
	r.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		r.backups[id] = b
		broadcast()
	})
	b.setContext(r.ctx)
	return b
}

// notify wakes the registry's watches.
func (r *Backups) notify() {
	r.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		broadcast()
	})
}

// writeRow writes one registry row.
func (r *Backups) writeRow(ctx context.Context, key string, msg interface{ MarshalVT() ([]byte, error) }) error {
	// Encode the row before opening the write.
	data, err := msg.MarshalVT()
	if err != nil {
		return err
	}

	// Write it in one short transaction.
	open := func(ctx context.Context) (kvtx.Tx, error) { return r.store.NewTransaction(ctx, true) }
	return kvtx.RunTransaction(ctx, true, open, func(ctx context.Context, tx kvtx.Tx) error {
		return tx.Set(ctx, []byte(key), data)
	})
}

// lookup returns the actor of a backup, loading the registry.
func (r *Backups) lookup(ctx context.Context, id string) (*backup, error) {
	// Load the registry.
	unlock, err := r.mtx.Lock(ctx)
	if err != nil {
		return nil, err
	}
	defer unlock()
	if err := r.loadLocked(ctx); err != nil {
		return nil, err
	}

	// Find the backup.
	var b *backup
	r.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		b = r.backups[id]
	})
	if b == nil {
		return nil, errors.Errorf("no backup %q on this device", id)
	}
	return b, nil
}

// Set creates or updates a backup of a Space to a Google Drive
// backend and returns it with its ID. An empty ID reuses the backup of the
// same Space and backend. An automatic backup that names neither a minimum
// interval nor a daily time of day gets defaultMinInterval.
func (r *Backups) Set(ctx context.Context, conf *account_settings.SpaceBackup) (*account_settings.SpaceBackup, error) {
	// Check the Space, backend and optional time-of-day schedule.
	if conf.GetSpaceId() == "" || conf.GetStorageBackendId() == "" {
		return nil, errors.New("a backup needs a Space and a storage backend")
	}
	if tod := conf.GetScheduleTimeOfDay(); tod != "" {
		if _, _, err := ParseScheduleTimeOfDay(tod); err != nil {
			return nil, err
		}
	}
	if err := r.source.CheckBackup(ctx, conf); err != nil {
		return nil, err
	}

	// Load the registry.
	unlock, err := r.mtx.Lock(ctx)
	if err != nil {
		return nil, err
	}
	defer unlock()
	if err := r.loadLocked(ctx); err != nil {
		return nil, err
	}

	// Resolve the backup, keeping each ID on its Space and backend.
	conf = conf.CloneVT()
	if conf.GetAutomatic() && conf.GetMinIntervalSeconds() == 0 && conf.GetScheduleTimeOfDay() == "" {
		conf.MinIntervalSeconds = uint64(defaultMinInterval / time.Second)
	}
	var existing *backup
	r.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		if conf.GetId() != "" {
			existing = r.backups[conf.GetId()]
			return
		}
		for id, b := range r.backups {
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
	if err := r.writeRow(ctx, configPrefix+conf.GetId(), conf); err != nil {
		return nil, err
	}
	if existing != nil {
		existing.configure(conf)
	} else {
		r.installLocked(conf.GetId(), conf, nil)
	}
	return conf, nil
}

// Run starts a pass of a backup, or joins the running one, and
// calls emit with each state of that pass until it settles. Ending ctx stops
// the stream, not the pass.
func (r *Backups) Run(ctx context.Context, id string, emit func(*account_settings.SpaceBackupState) error) error {
	// Request the pass.
	b, err := r.lookup(ctx, id)
	if err != nil {
		return err
	}
	seq := b.request()

	// Follow it until it settles.
	return b.follow(ctx, seq, emit)
}

// Watch calls emit with the state of every backup on this
// device, sorted by ID, then again on each change.
func (r *Backups) Watch(ctx context.Context, emit func(*account_settings.SpaceBackupList) error) error {
	// Load the registry.
	if err := r.load(ctx); err != nil {
		return err
	}

	// Emit each changed list.
	var prev *account_settings.SpaceBackupList
	for {
		// Snapshot the states and the wake channel together.
		list := &account_settings.SpaceBackupList{}
		var wait <-chan struct{}
		r.bcast.HoldLock(func(_ func(), getWaitCh func() <-chan struct{}) {
			wait = getWaitCh()
			for _, b := range r.backups {
				list.Backups = append(list.Backups, b.snapshot())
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
