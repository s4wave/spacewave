package provider_local

import (
	"context"
	"math"
	"time"

	"github.com/aperturerobotics/util/broadcast"
	"github.com/aperturerobotics/util/ccontainer"
	"github.com/aperturerobotics/util/routine"
	"github.com/pkg/errors"
	account_settings "github.com/s4wave/spacewave/core/account/settings"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/core/space"
	space_backup "github.com/s4wave/spacewave/core/space/backup"
	space_world "github.com/s4wave/spacewave/core/space/world"
	"github.com/s4wave/spacewave/core/space/world/optypes"
	"github.com/s4wave/spacewave/db/block"
	block_store_gdrive "github.com/s4wave/spacewave/db/block/store/gdrive"
	block_store_s3 "github.com/s4wave/spacewave/db/block/store/s3"
	"github.com/s4wave/spacewave/db/kvtx"
	"github.com/s4wave/spacewave/db/world"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/peer"
	s4wave_world "github.com/s4wave/spacewave/sdk/world"
)

// backupPinTries bounds the passes a backup starts when a newer checkpoint
// released the roots it was about to pin.
const backupPinTries = 8

// uploadLimitWait is how long a pass stopped by the daily upload limit
// waits. Drive does not say when the limit resets.
const uploadLimitWait = 24 * time.Hour

// defaultBackupMinInterval is the minimum interval of an automatic backup
// that names none.
const defaultBackupMinInterval = time.Hour

// maxBackupIntervalSeconds is the longest minimum interval a time.Duration
// holds, in seconds.
const maxBackupIntervalSeconds = math.MaxInt64 / uint64(time.Second)

// backupMinInterval returns the minimum interval of conf, capped at
// maxBackupIntervalSeconds.
func backupMinInterval(conf *account_settings.SpaceBackup) time.Duration {
	secs := min(conf.GetMinIntervalSeconds(), maxBackupIntervalSeconds)
	return time.Duration(int64(secs)) * time.Second //nolint:gosec // secs is capped to fit.
}

// spaceBackupWatchFunc calls changed with the seqno of the backup's Space's
// installed checkpoint, then again each time the checkpoint may have
// changed, until ctx ends.
type spaceBackupWatchFunc func(
	ctx context.Context,
	conf *account_settings.SpaceBackup,
	changed func(seqno uint64),
) error

// backupClock is the clock the automatic schedule reads and arms its timer
// on.
type backupClock interface {
	// Now returns the current time.
	Now() time.Time
	// NewTimer returns a channel that receives once d has passed, and a
	// function that stops it.
	NewTimer(d time.Duration) (<-chan time.Time, func())
}

// systemBackupClock is the backupClock of the system's time.
type systemBackupClock struct{}

// Now returns the system time.
func (systemBackupClock) Now() time.Time {
	return time.Now()
}

// NewTimer starts a system timer.
func (systemBackupClock) NewTimer(d time.Duration) (<-chan time.Time, func()) {
	t := time.NewTimer(d)
	return t.C, func() { t.Stop() }
}

// spaceBackupRunFunc runs one pass of a backup and returns its settled state,
// calling progress while it copies.
type spaceBackupRunFunc func(
	ctx context.Context,
	conf *account_settings.SpaceBackup,
	progress func(*account_settings.SpaceBackupProgress),
) *account_settings.SpaceBackupState

// spaceBackup runs the passes of one backup in one routine and holds its
// watched state. While the backup is automatic, a second routine watches the
// Space's checkpoints and requests passes. The account's lifecycle owns both
// routines, so a caller that stops following a pass does not stop it.
type spaceBackup struct {
	// state is the watched state.
	state *ccontainer.CContainer[*account_settings.SpaceBackupState]
	// runs runs the pass of the requested sequence, zero for none.
	runs *routine.StateRoutineContainer[uint64]
	// auto runs the automatic schedule while the backup is automatic.
	auto *routine.StateRoutineContainer[bool]
	// run runs one pass.
	run spaceBackupRunFunc
	// watch follows the Space's checkpoints for the automatic schedule.
	watch spaceBackupWatchFunc
	// clock is the clock of the automatic schedule.
	clock backupClock
	// save records a settled state, so it survives a restart.
	save func(ctx context.Context, state *account_settings.SpaceBackupState) error
	// notify wakes the account's registry watches.
	notify func()
	// bcast guards the fields below and broadcasts their changes and each
	// change of state.
	bcast broadcast.Broadcast
	// conf is the backup's configuration.
	conf *account_settings.SpaceBackup
	// requested is the newest requested pass sequence.
	requested uint64
	// head is the newest checkpoint seqno the watch saw.
	head uint64
	// passHead is head when the newest pass started.
	passHead uint64
	// lastStart is when the newest pass started, zero for none.
	lastStart time.Time
}

// newSpaceBackup builds the backup's actor from its configuration and its
// saved state, nil for none. Its routine starts with SetContext.
func newSpaceBackup(
	conf *account_settings.SpaceBackup,
	saved *account_settings.SpaceBackupState,
	run spaceBackupRunFunc,
	watch spaceBackupWatchFunc,
	clock backupClock,
	save func(context.Context, *account_settings.SpaceBackupState) error,
	notify func(),
) *spaceBackup {
	// Start from the saved state, idle when there is none.
	initial := saved.CloneVT()
	if initial == nil || initial.GetState() == nil || initial.GetCopying() != nil {
		initial = &account_settings.SpaceBackupState{
			RunSequence: saved.GetRunSequence(),
			NewestIndex: saved.GetNewestIndex(),
			State:       &account_settings.SpaceBackupState_Idle{Idle: &account_settings.SpaceBackupIdle{}},
		}
	}
	initial.Backup = conf.CloneVT()

	// Count the interval from when the newest index was published.
	var lastStart time.Time
	if published := initial.GetNewestIndex().GetPublishedUnixSeconds(); published != 0 {
		lastStart = time.Unix(published, 0)
	}

	// Run each requested pass in the routine.
	b := &spaceBackup{
		state:     ccontainer.NewCContainerVT(initial),
		run:       run,
		watch:     watch,
		clock:     clock,
		save:      save,
		notify:    notify,
		conf:      conf.CloneVT(),
		requested: initial.GetRunSequence(),
		lastStart: lastStart,
	}
	b.runs = routine.NewStateRoutineContainer(func(a, b uint64) bool { return a == b }, routine.WithRetry(providerBackoff))
	b.runs.SetStateRoutine(b.execute)

	// Run the automatic schedule while the switch is on.
	b.auto = routine.NewStateRoutineContainer(func(a, b bool) bool { return a == b }, routine.WithRetry(providerBackoff))
	b.auto.SetStateRoutine(b.schedule)
	b.auto.SetState(conf.GetAutomatic())
	return b
}

// setContext starts the backup's routines under ctx, the account's
// lifecycle.
func (b *spaceBackup) setContext(ctx context.Context) {
	b.runs.SetContext(ctx, false)
	b.auto.SetContext(ctx, false)
}

// config returns the backup's configuration.
func (b *spaceBackup) config() *account_settings.SpaceBackup {
	// Copy it under the lock.
	var conf *account_settings.SpaceBackup
	b.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		conf = b.conf.CloneVT()
	})
	return conf
}

// configure replaces the backup's configuration.
func (b *spaceBackup) configure(conf *account_settings.SpaceBackup) {
	// Store it and show it in the state.
	b.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		// Replace the configuration and the state's copy of it.
		b.conf = conf.CloneVT()
		state := b.state.GetValue().CloneVT()
		state.Backup = conf.CloneVT()
		b.state.SetValue(state)
		broadcast()
	})
	b.notify()

	// Start or stop the automatic schedule.
	b.auto.SetState(conf.GetAutomatic())
}

// request starts a pass, or joins the running one, and returns its sequence.
func (b *spaceBackup) request() uint64 {
	// Bump the sequence unless a pass is copying, showing the new pass.
	var seq uint64
	now := b.clock.Now()
	b.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		// Join a pass that is still copying.
		cur := b.state.GetValue()
		if cur.GetCopying() != nil && cur.GetRunSequence() == b.requested {
			seq = b.requested
			return
		}

		// Otherwise show a new pass copying the newest checkpoint.
		b.requested++
		seq = b.requested
		b.passHead, b.lastStart = b.head, now
		b.state.SetValue(&account_settings.SpaceBackupState{
			Backup:      b.conf.CloneVT(),
			RunSequence: seq,
			NewestIndex: cur.GetNewestIndex(),
			State:       &account_settings.SpaceBackupState_Copying{Copying: &account_settings.SpaceBackupProgress{}},
		})
		broadcast()
	})
	b.notify()

	// Hand the sequence to the routine.
	b.runs.SetState(seq)
	return seq
}

// execute runs the pass of sequence seq and settles its state.
func (b *spaceBackup) execute(ctx context.Context, seq uint64) error {
	// Read the configuration the pass runs with.
	var conf *account_settings.SpaceBackup
	b.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		conf = b.conf.CloneVT()
	})

	// Run the pass, showing its progress.
	settled := b.run(ctx, conf, func(progress *account_settings.SpaceBackupProgress) {
		b.publish(seq, &account_settings.SpaceBackupState{State: &account_settings.SpaceBackupState_Copying{Copying: progress}})
	})
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}

	// Record the settled state, then show it.
	settled = b.publish(seq, settled)
	if settled == nil {
		return nil
	}
	return b.save(ctx, settled)
}

// publish shows state as the state of pass seq, keeping the newest index
// unless state names a newer one. It returns the shown state, nil when seq
// is no longer the requested pass.
func (b *spaceBackup) publish(seq uint64, state *account_settings.SpaceBackupState) *account_settings.SpaceBackupState {
	// Fill in the backup, the sequence and the newest index.
	var shown *account_settings.SpaceBackupState
	b.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		// Drop the state of a superseded pass.
		if seq != b.requested {
			return
		}

		// Show the state with the backup and the newest index.
		shown = state.CloneVT()
		shown.Backup = b.conf.CloneVT()
		shown.RunSequence = seq
		if shown.GetNewestIndex() == nil {
			shown.NewestIndex = b.state.GetValue().GetNewestIndex()
		}
		b.state.SetValue(shown)
		broadcast()
	})
	b.notify()
	return shown
}

// observeHead records seqno as the Space's installed checkpoint, waking the
// automatic schedule when it is newer than the last one seen.
func (b *spaceBackup) observeHead(seqno uint64) {
	b.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		if seqno > b.head {
			b.head = seqno
			broadcast()
		}
	})
}

// schedule runs the automatic schedule while automatic is set. It watches
// the Space's checkpoints and starts a pass for a new one once the minimum
// interval since the last pass has passed, and resumes a pass waiting on the
// upload limit at its reset time. One timer covers the next due pass, so
// checkpoints inside the interval coalesce into one pass at its end.
func (b *spaceBackup) schedule(ctx context.Context, automatic bool) error {
	// Run nothing while the automatic switch is off.
	if !automatic {
		return nil
	}

	// Watch the Space's checkpoints beside the schedule.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	watchErr := make(chan error, 1)
	conf := b.config()
	go func() {
		watchErr <- b.watch(ctx, conf, b.observeHead)
	}()

	// Keep at most one timer, armed for the next due pass.
	var armed time.Time
	var fire <-chan time.Time
	stop := func() {}
	defer func() { stop() }()

	// Start each due pass, then wait for a change, the timer or the watch.
	for {
		// Start the pass once it is due.
		due, wait := b.nextAutoPass()
		now := b.clock.Now()
		if !due.IsZero() && !now.Before(due) {
			b.request()
			continue
		}

		// Arm the timer for a pass due later, keeping one already armed.
		if !due.Equal(armed) {
			stop()
			armed, fire, stop = due, nil, func() {}
			if !due.IsZero() {
				fire, stop = b.clock.NewTimer(due.Sub(now))
			}
		}

		// Wait for the next event.
		select {
		case <-ctx.Done():
			return context.Cause(ctx)
		case err := <-watchErr:
			if err == nil {
				err = errors.New("the Space's checkpoint watch ended")
			}
			return err
		case <-wait:
		case <-fire:
			armed, fire, stop = time.Time{}, nil, func() {}
		}
	}
}

// nextAutoPass returns when the automatic schedule's next pass is due, zero
// for none, and the channel closed when that may change. A pass is wanted
// for a checkpoint newer than the last pass's or than the newest index, or
// to resume a pass waiting on the upload limit. It is due once the minimum
// interval since the last pass and any upload limit reset have passed, and
// never while a pass is copying or the automatic switch is off.
func (b *spaceBackup) nextAutoPass() (time.Time, <-chan struct{}) {
	// Read the schedule's inputs and the wait channel together.
	var due time.Time
	var wait <-chan struct{}
	b.bcast.HoldLock(func(_ func(), getWaitCh func() <-chan struct{}) {
		// Skip while a pass copies, whose settled state wakes the schedule,
		// and once the switch is off.
		wait = getWaitCh()
		cur := b.state.GetValue()
		if cur.GetCopying() != nil || !b.conf.GetAutomatic() {
			return
		}

		// Want a pass for a new checkpoint or to resume after the upload limit.
		covered := max(b.passHead, cur.GetNewestIndex().GetSeqno())
		limited := cur.GetWaitingUploadLimit()
		if b.head <= covered && limited == nil {
			return
		}

		// Wait out the minimum interval and the upload limit's reset.
		due = b.lastStart.Add(backupMinInterval(b.conf))
		if resume := limited.GetResumeUnixSeconds(); resume != 0 && time.Unix(resume, 0).After(due) {
			due = time.Unix(resume, 0)
		}
		if due.IsZero() {
			due = time.Unix(0, 0)
		}
	})
	return due, wait
}

// runSpaceBackupPass mounts the backup's Space and runs one pass to its
// backend, mapping every outcome to a settled state.
func (a *ProviderAccount) runSpaceBackupPass(
	ctx context.Context,
	conf *account_settings.SpaceBackup,
	progress func(*account_settings.SpaceBackupProgress),
) *account_settings.SpaceBackupState {
	// Resolve the backend.
	settings, err := a.readAccountSettings(ctx)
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
	err = a.accessBackupEngine(ctx, conf.GetSpaceId(), func(ctx context.Context, be space_world.BackupEngine, source block.StoreOps) error {
		settled, err = a.runBackupOnEngine(ctx, conf, backend.GetId(), backend.GetGdrive(), be, source, recipients, progress)
		return err
	})
	if err != nil {
		return backupFailure(err)
	}
	return settled
}

// watchSpaceBackupHead mounts the backup's Space and calls changed with its
// installed checkpoint's seqno each time the World engine's checkpoint
// broadcast fires, until ctx ends. It keeps the Space mounted meanwhile.
func (a *ProviderAccount) watchSpaceBackupHead(ctx context.Context, conf *account_settings.SpaceBackup, changed func(seqno uint64)) error {
	return a.accessBackupEngine(ctx, conf.GetSpaceId(), func(ctx context.Context, be space_world.BackupEngine, _ block.StoreOps) error {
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
func (a *ProviderAccount) accessBackupEngine(
	ctx context.Context,
	spaceID string,
	cb func(ctx context.Context, be space_world.BackupEngine, source block.StoreOps) error,
) error {
	// Mount the Space.
	blockStoreID := a.lookupSharedObjectBlockStoreID(spaceID)
	if blockStoreID == "" {
		return errors.New("the backup's Space is not in this account")
	}
	ref := sobject.NewSharedObjectRef(a.GetProviderID(), a.GetAccountID(), spaceID, blockStoreID)
	mounted, mountRef, err := space.ExMountSpaceSoBody(ctx, a.t.p.b, ref, false, nil)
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
func (a *ProviderAccount) runBackupOnEngine(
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

		// Run the pass.
		pass := &space_backup.Pass{
			Log: a.le.WithField("space-backup", conf.GetId()),
			Snapshot: &space_backup.Snapshot{
				World:         &s4wave_world.WorldRootSnapshot{RootRef: head.World, Seqno: head.Seqno},
				RetainedRoots: head.Retained,
			},
			Source:            source,
			Local:             local,
			Destination:       backendID + "/" + location.GetRootFolderId() + "/" + conf.GetSpaceId(),
			Prefix:            prefix,
			Pin:               func(ctx context.Context) error { return be.PinBackup(ctx, conf.GetId(), head) },
			Open:              a.openBackupTarget(location, backendID, prefix),
			RootTypes:         optypes.BlockConstructors(ctx),
			ProviderAccountID: a.GetAccountID(),
			EntityID:          a.GetAccountID(),
			Recipients:        recipients,
		}
		out, err := pass.Run(ctx, progress)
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

// openBackupTarget returns the opener of a backup's append-only pack store
// on a Drive backend, signing in only when the pass needs the destination.
func (a *ProviderAccount) openBackupTarget(location *account_settings.GdriveLocation, backendID, prefix string) space_backup.OpenTarget {
	return func(ctx context.Context, index kvtx.Store) (*block_store_s3.PackStore, block_store_s3.ObjectStore, func(), error) {
		// Read the backend's sign-in.
		settings, err := a.readAccountSettings(ctx)
		if err != nil {
			return nil, nil, nil, err
		}
		backend := settings.FindStorageBackend(backendID)
		if backend == nil {
			return nil, nil, nil, errors.New("the backup's storage backend no longer exists")
		}
		creds, err := a.ReadStorageCredentials(ctx, backend)
		if err != nil {
			return nil, nil, nil, err
		}

		// Open the client and a pack store that only ever adds packs.
		client, err := block_store_gdrive.NewSignedInClient(location.GetRootFolderId(), creds.GetGdriveRefreshToken())
		if err != nil {
			return nil, nil, nil, err
		}
		store := block_store_s3.NewPackStore(a.le, client, "", prefix, &block_store_s3.PackStoreOptions{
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
