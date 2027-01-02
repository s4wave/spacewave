package provider_spacebackup

import (
	"context"
	"math"
	"time"

	"github.com/aperturerobotics/util/backoff"
	"github.com/aperturerobotics/util/broadcast"
	"github.com/aperturerobotics/util/ccontainer"
	"github.com/aperturerobotics/util/routine"
	"github.com/pkg/errors"
	account_settings "github.com/s4wave/spacewave/core/account/settings"
	"golang.org/x/sync/semaphore"
)

// defaultMinInterval is the minimum interval of an automatic backup
// that names none.
const defaultMinInterval = time.Hour

// maxIntervalSeconds is the longest minimum interval a time.Duration
// holds, in seconds.
const maxIntervalSeconds = math.MaxInt64 / uint64(time.Second)

// minInterval returns the minimum interval of conf, capped at
// maxIntervalSeconds.
func minInterval(conf *account_settings.SpaceBackup) time.Duration {
	secs := min(conf.GetMinIntervalSeconds(), maxIntervalSeconds)
	return time.Duration(int64(secs)) * time.Second //nolint:gosec // secs is capped to fit.
}

// backup runs the passes of one backup in one routine and holds its
// watched state. While the backup is automatic, a second routine watches the
// Space's checkpoints and requests passes. The account's lifecycle owns both
// routines, so a caller that stops following a pass does not stop it.
type backup struct {
	// state is the watched state.
	state *ccontainer.CContainer[*account_settings.SpaceBackupState]
	// runs runs the pass of the requested sequence, zero for none.
	runs *routine.StateRoutineContainer[uint64]
	// auto runs the automatic schedule while the backup is automatic.
	auto *routine.StateRoutineContainer[bool]
	// source runs passes and follows the Space's checkpoints.
	source Source
	// slot is held while a pass runs, as New describes.
	slot *semaphore.Weighted
	// clock is the clock of the automatic schedule.
	clock clock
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

// newBackup builds the backup's actor from its configuration and its
// saved state, nil for none. Its routine starts with SetContext.
func newBackup(
	conf *account_settings.SpaceBackup,
	saved *account_settings.SpaceBackupState,
	source Source,
	slot *semaphore.Weighted,
	retry *backoff.Backoff,
	clock clock,
	save func(context.Context, *account_settings.SpaceBackupState) error,
	notify func(),
) *backup {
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
	b := &backup{
		state:     ccontainer.NewCContainerVT(initial),
		source:    source,
		slot:      slot,
		clock:     clock,
		save:      save,
		notify:    notify,
		conf:      conf.CloneVT(),
		requested: initial.GetRunSequence(),
		lastStart: lastStart,
	}
	b.runs = routine.NewStateRoutineContainer(func(a, b uint64) bool { return a == b }, routine.WithRetry(retry))
	b.runs.SetStateRoutine(b.execute)

	// Run the automatic schedule while the switch is on.
	b.auto = routine.NewStateRoutineContainer(func(a, b bool) bool { return a == b }, routine.WithRetry(retry))
	b.auto.SetStateRoutine(b.schedule)
	b.auto.SetState(conf.GetAutomatic())
	return b
}

// setContext starts the backup's routines under ctx, the account's
// lifecycle.
func (b *backup) setContext(ctx context.Context) {
	b.runs.SetContext(ctx, false)
	b.auto.SetContext(ctx, false)
}

// config returns the backup's configuration.
func (b *backup) config() *account_settings.SpaceBackup {
	// Copy it under the lock.
	var conf *account_settings.SpaceBackup
	b.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		conf = b.conf.CloneVT()
	})
	return conf
}

// configure replaces the backup's configuration.
func (b *backup) configure(conf *account_settings.SpaceBackup) {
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
func (b *backup) request() uint64 {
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

// follow calls emit with each state of the pass seq, or of the pass that
// replaced it, until it settles.
func (b *backup) follow(ctx context.Context, seq uint64, emit func(*account_settings.SpaceBackupState) error) error {
	var state *account_settings.SpaceBackupState
	for {
		// Wait for the next state, skipping those of an earlier pass.
		var err error
		state, err = b.state.WaitValueChange(ctx, state, nil)
		if err != nil {
			return err
		}
		if state.GetRunSequence() < seq {
			continue
		}

		// Show it, and stop once the pass settled.
		if err := emit(state.CloneVT()); err != nil {
			return err
		}
		if state.GetCopying() == nil {
			return nil
		}
	}
}

// snapshot returns the current state.
func (b *backup) snapshot() *account_settings.SpaceBackupState {
	return b.state.GetValue().CloneVT()
}

// execute runs the pass of sequence seq and settles its state.
func (b *backup) execute(ctx context.Context, seq uint64) error {
	// Run the pass in its turn.
	settled, err := b.runPass(ctx, seq)
	if err != nil {
		return err
	}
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

// runPass waits for the slot, runs the pass of sequence seq and returns its
// settled state. It shows the pass as queued while another backup holds the
// slot. It fails only when ctx ends before the pass starts.
func (b *backup) runPass(ctx context.Context, seq uint64) (*account_settings.SpaceBackupState, error) {
	// Show progress as the state of this pass.
	show := func(progress *account_settings.SpaceBackupProgress) {
		b.publish(seq, &account_settings.SpaceBackupState{State: &account_settings.SpaceBackupState_Copying{Copying: progress}})
	}

	// Take the slot, in the order the passes asked for it.
	if !b.slot.TryAcquire(1) {
		show(&account_settings.SpaceBackupProgress{Queued: true})
		if err := b.slot.Acquire(ctx, 1); err != nil {
			return nil, err
		}
		show(&account_settings.SpaceBackupProgress{})
	}
	defer b.slot.Release(1)

	// Run with the configuration as it is now that the wait is over.
	return b.source.RunPass(ctx, b.config(), show), nil
}

// publish shows state as the state of pass seq, keeping the newest index
// unless state names a newer one. It returns the shown state, nil when seq
// is no longer the requested pass.
func (b *backup) publish(seq uint64, state *account_settings.SpaceBackupState) *account_settings.SpaceBackupState {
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
func (b *backup) observeHead(seqno uint64) {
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
func (b *backup) schedule(ctx context.Context, automatic bool) error {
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
		watchErr <- b.source.WatchHead(ctx, conf, b.observeHead)
	}()

	// Keep at most one timer, armed for the next due pass.
	var armed time.Time
	var firedDue time.Time
	var fire <-chan time.Time
	stop := func() {}
	defer func() { stop() }()

	// Start each due pass, then wait for a change, the timer or the watch.
	for {
		// Start the pass once it is due.
		now := b.clock.Now()
		due, wait := b.nextAutoPass(now, firedDue)
		firedDue = time.Time{}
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
			firedDue = armed
			armed, fire, stop = time.Time{}, nil, func() {}
		}
	}
}

// nextAutoPass returns when the automatic schedule's next pass is due, zero
// for none, and the channel closed when that may change. A pass is wanted
// for a checkpoint newer than the last pass's or than the newest index, or
// to resume a pass waiting on the upload limit. It is due once the minimum
// interval since the last pass, any upload limit reset, and any configured
// daily time of day have been met, and never while a pass is copying or the
// automatic switch is off.
func (b *backup) nextAutoPass(now, firedDue time.Time) (time.Time, <-chan struct{}) {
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
		var floor time.Time
		if !b.lastStart.IsZero() {
			floor = b.lastStart.Add(minInterval(b.conf))
		}
		if resume := limited.GetResumeUnixSeconds(); resume != 0 && time.Unix(resume, 0).After(floor) {
			floor = time.Unix(resume, 0)
		}

		// Without a time of day, run as soon as the floor has passed.
		tod := b.conf.GetScheduleTimeOfDay()
		if tod == "" {
			if floor.IsZero() {
				due = time.Unix(0, 0)
			} else {
				due = floor
			}
			return
		}

		// With a time of day, schedule the next wall-clock occurrence at or
		// after both now (or the just-fired deadline) and the floor.
		hour, minute, err := ParseScheduleTimeOfDay(tod)
		if err != nil {
			return
		}
		base := now
		if !firedDue.IsZero() && !firedDue.After(now) {
			base = firedDue
		}
		if !floor.IsZero() && floor.After(base) {
			base = floor
		}
		base = base.In(now.Location())
		if !b.lastStart.IsZero() && !base.After(b.lastStart) {
			due = NextTimeOfDay(base, hour, minute)
			return
		}
		due = nextTimeOfDayAtOrAfter(base, hour, minute)
	})
	return due, wait
}
