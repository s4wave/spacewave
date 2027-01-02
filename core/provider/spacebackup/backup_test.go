package provider_spacebackup

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/aperturerobotics/util/backoff"
	account_settings "github.com/s4wave/spacewave/core/account/settings"
	"github.com/s4wave/spacewave/db/kvtx"
	store_kvtx_inmem "github.com/s4wave/spacewave/db/store/kvtx/inmem"
	"github.com/sirupsen/logrus"
	"golang.org/x/sync/semaphore"
)

// testRetry paces the retries of the tests' backups.
var testRetry = &backoff.Backoff{}

// testSource is a Source built from the functions a test gives.
type testSource struct {
	// run answers RunPass.
	run func(context.Context, *account_settings.SpaceBackup, func(*account_settings.SpaceBackupProgress)) *account_settings.SpaceBackupState
	// watch answers WatchHead.
	watch func(context.Context, *account_settings.SpaceBackup, func(uint64)) error
}

// CheckBackup accepts every backup.
func (s testSource) CheckBackup(context.Context, *account_settings.SpaceBackup) error { return nil }

// RunPass calls run.
func (s testSource) RunPass(ctx context.Context, conf *account_settings.SpaceBackup, progress func(*account_settings.SpaceBackupProgress)) *account_settings.SpaceBackupState {
	return s.run(ctx, conf, progress)
}

// WatchHead calls watch.
func (s testSource) WatchHead(ctx context.Context, conf *account_settings.SpaceBackup, changed func(uint64)) error {
	return s.watch(ctx, conf, changed)
}

// TestStartResumesAutomaticBackups proves an automatic backup runs after a
// restart although nobody lists or runs it.
func TestStartResumesAutomaticBackups(t *testing.T) {
	// Report each pass of a Space whose checkpoint is at seqno 1.
	passes := make(chan string, 4)
	source := testSource{
		run: func(_ context.Context, conf *account_settings.SpaceBackup, _ func(*account_settings.SpaceBackupProgress)) *account_settings.SpaceBackupState {
			passes <- conf.GetSpaceId()
			return upToDate(1, time.Now())
		},
		watch: func(ctx context.Context, conf *account_settings.SpaceBackup, changed func(uint64)) error {
			changed(1)
			<-ctx.Done()
			return context.Cause(ctx)
		},
	}

	// Save one automatic backup and one that is off, without running either.
	var store kvtx.Store = store_kvtx_inmem.NewStore()
	stopped, stop := context.WithCancel(t.Context())
	stop()
	before := New(stopped, logrus.NewEntry(logrus.New()), store, source, semaphore.NewWeighted(1), testRetry)
	for _, conf := range []*account_settings.SpaceBackup{
		{SpaceId: "on", StorageBackendId: "d", Automatic: true},
		{SpaceId: "off", StorageBackendId: "d"},
	} {
		if _, err := before.Set(t.Context(), conf); err != nil {
			t.Fatal(err)
		}
	}

	// Start again over the same registry.
	New(t.Context(), logrus.NewEntry(logrus.New()), store, source, semaphore.NewWeighted(1), testRetry).Start()
	select {
	case spaceID := <-passes:
		if spaceID != "on" {
			t.Fatalf("backed up %q, want the automatic backup", spaceID)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the automatic backup did not resume")
	}
}

// TestSpaceBackupRunJoinsAndSettles checks that a second request joins the
// running pass, that Run follows it until it settles, and that the
// settled state is saved and listed.
func TestSpaceBackupRunJoinsAndSettles(t *testing.T) {
	// Scope the account's lifecycle to the test.
	ctx := t.Context()

	// Build an account whose one backup runs a pass the test releases.
	release := make(chan struct{})
	passes := make(chan struct{}, 4)
	run := func(ctx context.Context, conf *account_settings.SpaceBackup, progress func(*account_settings.SpaceBackupProgress)) *account_settings.SpaceBackupState {
		// Report the pass and copy until the test releases it.
		passes <- struct{}{}
		progress(&account_settings.SpaceBackupProgress{Read: 1})
		select {
		case <-release:
		case <-ctx.Done():
		}

		// Settle up to date.
		info := &account_settings.SpaceBackupIndexInfo{Key: "snapshots/1", Seqno: 1}
		return &account_settings.SpaceBackupState{NewestIndex: info, State: &account_settings.SpaceBackupState_UpToDate{UpToDate: info}}
	}
	saved := make(chan *account_settings.SpaceBackupState, 4)
	save := func(_ context.Context, state *account_settings.SpaceBackupState) error {
		saved <- state
		return nil
	}

	// Install the backup in the account and start its routines.
	a := New(ctx, logrus.NewEntry(logrus.New()), nil, nil, semaphore.NewWeighted(1), testRetry)
	a.backups = make(map[string]*backup)
	conf := &account_settings.SpaceBackup{Id: "b", SpaceId: "s", StorageBackendId: "d"}
	b := newBackup(conf, nil, testSource{run: run}, semaphore.NewWeighted(1), testRetry, systemClock{}, save, a.notify)
	a.backups["b"] = b
	b.setContext(ctx)

	// Start the pass and join it with a second request.
	seq := b.request()
	<-passes
	if joined := b.request(); joined != seq {
		t.Fatalf("second request started pass %d, want to join %d", joined, seq)
	}

	// Follow the pass until it settles, after the test releases it.
	var states []*account_settings.SpaceBackupState
	done := make(chan error, 1)
	go func() {
		done <- a.Run(ctx, "b", func(state *account_settings.SpaceBackupState) error {
			states = append(states, state)
			if len(states) == 1 {
				close(release)
			}
			return nil
		})
	}()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	last := states[len(states)-1]
	if last.GetUpToDate().GetKey() != "snapshots/1" || last.GetRunSequence() != seq {
		t.Fatalf("settled state %v", last)
	}
	if got := <-saved; !got.EqualVT(last) {
		t.Fatalf("saved %v, want %v", got, last)
	}
	if len(passes) != 0 {
		t.Fatalf("%d extra passes ran", len(passes))
	}

	// List the settled backup.
	listed := make(chan *account_settings.SpaceBackupList, 1)
	lctx, lcancel := context.WithCancel(ctx)
	defer lcancel()
	go func() {
		_ = a.Watch(lctx, func(list *account_settings.SpaceBackupList) error {
			listed <- list
			lcancel()
			return nil
		})
	}()
	list := <-listed
	if len(list.GetBackups()) != 1 || !list.GetBackups()[0].EqualVT(last) {
		t.Fatalf("listed %v", list)
	}
}

// fakeClock is a clock the test advances by hand.
type fakeClock struct {
	// mtx guards now and timers.
	mtx sync.Mutex
	// now is the current time.
	now time.Time
	// timers are the armed timers by their channels.
	timers map[chan time.Time]time.Time
	// armed receives the deadline of each armed timer.
	armed chan time.Time
}

// newFakeClock returns a fake clock at start.
func newFakeClock(start time.Time) *fakeClock {
	return &fakeClock{now: start, timers: make(map[chan time.Time]time.Time), armed: make(chan time.Time, 16)}
}

// Now returns the fake time.
func (c *fakeClock) Now() time.Time {
	c.mtx.Lock()
	defer c.mtx.Unlock()
	return c.now
}

// NewTimer arms a timer that fires once Advance passes its deadline.
func (c *fakeClock) NewTimer(d time.Duration) (<-chan time.Time, func()) {
	// Register the timer at its deadline.
	ch := make(chan time.Time, 1)
	c.mtx.Lock()
	deadline := c.now.Add(d)
	c.timers[ch] = deadline
	c.mtx.Unlock()

	// Report it and return its stop.
	c.armed <- deadline
	return ch, func() {
		c.mtx.Lock()
		delete(c.timers, ch)
		c.mtx.Unlock()
	}
}

// Advance moves the clock forward by d and fires every timer now due.
func (c *fakeClock) Advance(d time.Duration) {
	// Move the time under the lock.
	c.mtx.Lock()
	defer c.mtx.Unlock()
	c.now = c.now.Add(d)

	// Fire and drop each due timer.
	for ch, deadline := range c.timers {
		if !deadline.After(c.now) {
			ch <- c.now
			delete(c.timers, ch)
		}
	}
}

// autoBackupFixture is a backup whose passes, checkpoints and clock the
// test drives.
type autoBackupFixture struct {
	// b is the backup.
	b *backup
	// clock is the schedule's clock.
	clock *fakeClock
	// passes receives the start time of each pass.
	passes chan time.Time
	// changed receives the watch's checkpoint callback when it starts.
	changed chan func(uint64)
}

// newAutoBackupFixture starts a backup with conf whose pass settles as
// settle returns for the nth pass, counting from one.
func newAutoBackupFixture(t *testing.T, conf *account_settings.SpaceBackup, settle func(n int, now time.Time) *account_settings.SpaceBackupState) *autoBackupFixture {
	return newAutoBackupFixtureAt(t, time.Unix(1_800_000_000, 0), conf, settle)
}

// newAutoBackupFixtureAt starts a backup with conf at start whose pass settles
// as settle returns for the nth pass, counting from one.
func newAutoBackupFixtureAt(
	t *testing.T,
	start time.Time,
	conf *account_settings.SpaceBackup,
	settle func(n int, now time.Time) *account_settings.SpaceBackupState,
) *autoBackupFixture {
	// Build the fixture's clock, passes and checkpoint watch.
	f := &autoBackupFixture{
		clock:   newFakeClock(start),
		passes:  make(chan time.Time, 16),
		changed: make(chan func(uint64), 4),
	}
	var count int
	run := func(_ context.Context, _ *account_settings.SpaceBackup, _ func(*account_settings.SpaceBackupProgress)) *account_settings.SpaceBackupState {
		// Report the pass's start time, then settle it.
		count++
		now := f.clock.Now()
		f.passes <- now
		return settle(count, now)
	}
	watch := func(ctx context.Context, _ *account_settings.SpaceBackup, changed func(uint64)) error {
		f.changed <- changed
		<-ctx.Done()
		return context.Cause(ctx)
	}

	// Start the backup under the test's lifecycle.
	save := func(context.Context, *account_settings.SpaceBackupState) error { return nil }
	f.b = newBackup(conf, nil, testSource{run: run, watch: watch}, semaphore.NewWeighted(1), testRetry, f.clock, save, func() {})
	f.b.setContext(t.Context())
	return f
}

// upToDate returns the settled state of a pass that published seqno.
func upToDate(seqno uint64, now time.Time) *account_settings.SpaceBackupState {
	info := &account_settings.SpaceBackupIndexInfo{Key: "snapshots/x", Seqno: seqno, PublishedUnixSeconds: now.Unix()}
	return &account_settings.SpaceBackupState{NewestIndex: info, State: &account_settings.SpaceBackupState_UpToDate{UpToDate: info}}
}

// waitSettled waits until pass seq of the backup settles and returns its
// state.
func (f *autoBackupFixture) waitSettled(t *testing.T, seq uint64) *account_settings.SpaceBackupState {
	// Bound the wait.
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	// Wait for a settled state of the pass or a later one.
	state, err := f.b.state.WaitValueWithValidator(ctx, func(s *account_settings.SpaceBackupState) (bool, error) {
		return s.GetRunSequence() >= seq && s.GetCopying() == nil, nil
	}, nil)
	if err != nil {
		t.Fatalf("pass %d did not settle: %v", seq, err)
	}
	return state
}

// waitPass waits for the next pass to start and returns its start time.
func (f *autoBackupFixture) waitPass(t *testing.T) time.Time {
	t.Helper()
	select {
	case at := <-f.passes:
		return at
	case <-time.After(10 * time.Second):
		t.Fatal("no pass started")
		return time.Time{}
	}
}

// waitArmed waits for the schedule to arm a timer and returns its deadline.
func (f *autoBackupFixture) waitArmed(t *testing.T) time.Time {
	t.Helper()
	select {
	case at := <-f.clock.armed:
		return at
	case <-time.After(10 * time.Second):
		t.Fatal("no timer armed")
		return time.Time{}
	}
}

// waitWatch waits for the checkpoint watch to start and returns its
// callback.
func (f *autoBackupFixture) waitWatch(t *testing.T) func(uint64) {
	t.Helper()
	select {
	case changed := <-f.changed:
		return changed
	case <-time.After(10 * time.Second):
		t.Fatal("the checkpoint watch did not start")
		return nil
	}
}

// assertNoPass fails when a pass starts within a short wait.
func (f *autoBackupFixture) assertNoPass(t *testing.T) {
	t.Helper()
	select {
	case at := <-f.passes:
		t.Fatalf("unexpected pass at %v", at)
	case <-time.After(100 * time.Millisecond):
	}
}

// TestSpaceBackupAutoCoalescesInsideInterval checks that an automatic
// backup runs a pass at a new checkpoint, and that two checkpoints inside
// the minimum interval produce exactly one pass at the interval's end.
func TestSpaceBackupAutoCoalescesInsideInterval(t *testing.T) {
	// Start an automatic backup with a ten minute interval.
	conf := &account_settings.SpaceBackup{Id: "b", SpaceId: "s", StorageBackendId: "d", Automatic: true, MinIntervalSeconds: 600}
	var seqno uint64
	f := newAutoBackupFixture(t, conf, func(_ int, now time.Time) *account_settings.SpaceBackupState {
		return upToDate(seqno, now)
	})
	changed := f.waitWatch(t)
	start := f.clock.Now()

	// The first checkpoint starts a pass at once.
	seqno = 1
	changed(1)
	if at := f.waitPass(t); !at.Equal(start) {
		t.Fatalf("first pass at %v, want %v", at, start)
	}
	f.waitSettled(t, 1)

	// Two checkpoints inside the interval arm one timer for its end.
	f.clock.Advance(time.Minute)
	seqno = 3
	changed(2)
	if at := f.waitArmed(t); !at.Equal(start.Add(10 * time.Minute)) {
		t.Fatalf("timer armed for %v, want the interval's end", at)
	}
	f.clock.Advance(time.Minute)
	changed(3)
	f.clock.Advance(7 * time.Minute)
	f.assertNoPass(t)

	// The interval's end runs exactly one pass covering both.
	f.clock.Advance(time.Minute)
	if at := f.waitPass(t); !at.Equal(start.Add(10 * time.Minute)) {
		t.Fatalf("second pass at %v, want the interval's end", at)
	}
	if settled := f.waitSettled(t, 2); settled.GetUpToDate().GetSeqno() != 3 {
		t.Fatalf("second pass settled %v", settled)
	}
	f.clock.Advance(time.Hour)
	f.assertNoPass(t)
	if len(f.clock.armed) != 0 {
		t.Fatalf("%d extra timers armed", len(f.clock.armed))
	}
}

// TestSpaceBackupAutoOffRunsNoPasses checks that a backup with the
// automatic switch off runs no pass at new checkpoints, and that turning it
// on starts the schedule.
func TestSpaceBackupAutoOffRunsNoPasses(t *testing.T) {
	// Start a backup with the switch off.
	conf := &account_settings.SpaceBackup{Id: "b", SpaceId: "s", StorageBackendId: "d", MinIntervalSeconds: 60}
	f := newAutoBackupFixture(t, conf, func(_ int, now time.Time) *account_settings.SpaceBackupState {
		return upToDate(2, now)
	})

	// Checkpoints and time run no pass and start no watch.
	f.b.observeHead(1)
	f.b.observeHead(2)
	f.clock.Advance(time.Hour)
	f.assertNoPass(t)
	if len(f.changed) != 0 || len(f.clock.armed) != 0 {
		t.Fatal("the switch is off, but the schedule ran")
	}

	// Turning the switch on runs a pass for the newest checkpoint.
	conf.Automatic = true
	f.b.configure(conf)
	f.waitWatch(t)
	f.waitPass(t)
	f.waitSettled(t, 1)

	// Turning it off again stops the schedule.
	conf.Automatic = false
	f.b.configure(conf)
	f.b.observeHead(3)
	f.clock.Advance(time.Hour)
	f.assertNoPass(t)
}

// TestSpaceBackupAutoResumesAfterUploadLimit checks that a pass that
// settles waiting on the upload limit resumes when its reset time comes.
func TestSpaceBackupAutoResumesAfterUploadLimit(t *testing.T) {
	// Start an automatic backup whose first pass meets the upload limit.
	conf := &account_settings.SpaceBackup{Id: "b", SpaceId: "s", StorageBackendId: "d", Automatic: true, MinIntervalSeconds: 60}
	f := newAutoBackupFixture(t, conf, func(n int, now time.Time) *account_settings.SpaceBackupState {
		if n == 1 {
			return &account_settings.SpaceBackupState{State: &account_settings.SpaceBackupState_WaitingUploadLimit{
				WaitingUploadLimit: &account_settings.SpaceBackupWaiting{ResumeUnixSeconds: now.Add(2 * time.Hour).Unix()},
			}}
		}
		return upToDate(1, now)
	})
	changed := f.waitWatch(t)
	start := f.clock.Now()

	// A checkpoint runs a pass that settles waiting on the upload limit.
	changed(1)
	f.waitPass(t)
	if settled := f.waitSettled(t, 1); settled.GetWaitingUploadLimit() == nil {
		t.Fatalf("first pass settled %v", settled)
	}

	// The schedule arms its timer for the reset time, not the interval.
	if at := f.waitArmed(t); !at.Equal(start.Add(2 * time.Hour)) {
		t.Fatalf("timer armed for %v, want the reset time", at)
	}
	f.clock.Advance(time.Hour)
	f.assertNoPass(t)

	// The reset time resumes the backup, which then is up to date.
	f.clock.Advance(time.Hour)
	if at := f.waitPass(t); !at.Equal(start.Add(2 * time.Hour)) {
		t.Fatalf("resumed at %v, want the reset time", at)
	}
	if settled := f.waitSettled(t, 2); settled.GetUpToDate() == nil {
		t.Fatalf("resumed pass settled %v", settled)
	}
}

// TestSpaceBackupAutoTimeOfDay checks that an automatic backup with a daily
// time of day waits until that wall-clock time, coalesces checkpoints before
// it, and waits until the next day's occurrence after the pass completes.
func TestSpaceBackupAutoTimeOfDay(t *testing.T) {
	// Start at 01:00 local time with a 02:00 daily schedule.
	loc, err := time.LoadLocation("America/Los_Angeles")
	if err != nil {
		t.Fatalf("load timezone: %v", err)
	}
	start := time.Date(2026, 3, 6, 1, 0, 0, 0, loc)
	conf := &account_settings.SpaceBackup{
		Id:                "b",
		SpaceId:           "s",
		StorageBackendId:  "d",
		Automatic:         true,
		ScheduleTimeOfDay: "02:00",
	}
	var seqno uint64
	f := newAutoBackupFixtureAt(t, start, conf, func(_ int, now time.Time) *account_settings.SpaceBackupState {
		return upToDate(seqno, now)
	})
	changed := f.waitWatch(t)

	// A checkpoint before 02:00 arms the timer for 02:00 today, not immediately.
	seqno = 2
	changed(1)
	wantToday := time.Date(2026, 3, 6, 2, 0, 0, 0, loc)
	if at := f.waitArmed(t); !at.Equal(wantToday) {
		t.Fatalf("timer armed for %v, want %v", at, wantToday)
	}
	f.clock.Advance(30 * time.Minute)
	changed(2)
	f.assertNoPass(t)

	// Advancing to 02:00 runs the pass covering both checkpoints.
	f.clock.Advance(30 * time.Minute)
	if at := f.waitPass(t); !at.Equal(wantToday) {
		t.Fatalf("first pass at %v, want %v", at, wantToday)
	}
	if settled := f.waitSettled(t, 1); settled.GetUpToDate().GetSeqno() != 2 {
		t.Fatalf("first pass settled %v", settled)
	}

	// A new checkpoint after 02:00 waits until 02:00 tomorrow.
	f.clock.Advance(5 * time.Minute)
	seqno = 3
	changed(3)
	wantTomorrow := time.Date(2026, 3, 7, 2, 0, 0, 0, loc)
	if at := f.waitArmed(t); !at.Equal(wantTomorrow) {
		t.Fatalf("second timer armed for %v, want %v", at, wantTomorrow)
	}
	f.clock.Advance(23*time.Hour + 50*time.Minute)
	f.assertNoPass(t)

	// Reaching 02:00 tomorrow runs the second pass.
	f.clock.Advance(5 * time.Minute)
	if at := f.waitPass(t); !at.Equal(wantTomorrow) {
		t.Fatalf("second pass at %v, want %v", at, wantTomorrow)
	}
	f.waitSettled(t, 2)
}

// TestSpaceBackupAutoTimeOfDayAfterAndMinInterval checks that a checkpoint
// arriving after today's HH:MM waits for tomorrow, and that MinIntervalSeconds
// is respected when both are set.
func TestSpaceBackupAutoTimeOfDayAfterAndMinInterval(t *testing.T) {
	// Start at 10:00 with a 02:00 daily schedule and a 48h minimum interval.
	loc, err := time.LoadLocation("America/Los_Angeles")
	if err != nil {
		t.Fatalf("load timezone: %v", err)
	}
	start := time.Date(2026, 3, 6, 10, 0, 0, 0, loc)
	conf := &account_settings.SpaceBackup{
		Id:                 "b",
		SpaceId:            "s",
		StorageBackendId:   "d",
		Automatic:          true,
		MinIntervalSeconds: 48 * 3600,
		ScheduleTimeOfDay:  "02:00",
	}
	var seqno uint64
	f := newAutoBackupFixtureAt(t, start, conf, func(_ int, now time.Time) *account_settings.SpaceBackupState {
		return upToDate(seqno, now)
	})
	changed := f.waitWatch(t)

	// A checkpoint at 10:00 arms for 02:00 tomorrow.
	seqno = 1
	changed(1)
	wantFirst := time.Date(2026, 3, 7, 2, 0, 0, 0, loc)
	if at := f.waitArmed(t); !at.Equal(wantFirst) {
		t.Fatalf("first timer armed for %v, want %v", at, wantFirst)
	}
	f.clock.Advance(16 * time.Hour)
	if at := f.waitPass(t); !at.Equal(wantFirst) {
		t.Fatalf("first pass at %v, want %v", at, wantFirst)
	}
	f.waitSettled(t, 1)

	// A checkpoint after the first pass waits at least 48h and aligns to 02:00
	// (crossing spring-forward DST on 2026-03-08 so 2026-03-09 02:00 PDT is 47h
	// after 2026-03-07 02:00 PST, pushing to 2026-03-10 02:00 PDT).
	f.clock.Advance(time.Hour)
	seqno = 2
	changed(2)
	wantSecond := time.Date(2026, 3, 10, 2, 0, 0, 0, loc)
	if at := f.waitArmed(t); !at.Equal(wantSecond) {
		t.Fatalf("second timer armed for %v, want %v", at, wantSecond)
	}
}

// TestSpaceBackupAutoTimeOfDayClear checks that clearing ScheduleTimeOfDay
// drops the pending time-of-day timer and runs the waiting checkpoint under
// the interval schedule.
func TestSpaceBackupAutoTimeOfDayClear(t *testing.T) {
	// Start at 10:00 with a 02:00 schedule so a checkpoint waits for tomorrow.
	loc, err := time.LoadLocation("America/Los_Angeles")
	if err != nil {
		t.Fatalf("load timezone: %v", err)
	}
	start := time.Date(2026, 3, 6, 10, 0, 0, 0, loc)
	conf := &account_settings.SpaceBackup{
		Id:                 "b",
		SpaceId:            "s",
		StorageBackendId:   "d",
		Automatic:          true,
		MinIntervalSeconds: 600,
		ScheduleTimeOfDay:  "02:00",
	}
	f := newAutoBackupFixtureAt(t, start, conf, func(_ int, now time.Time) *account_settings.SpaceBackupState {
		return upToDate(1, now)
	})
	changed := f.waitWatch(t)
	changed(1)
	wantTomorrow := time.Date(2026, 3, 7, 2, 0, 0, 0, loc)
	if at := f.waitArmed(t); !at.Equal(wantTomorrow) {
		t.Fatalf("timer armed for %v, want %v", at, wantTomorrow)
	}

	// Clearing ScheduleTimeOfDay runs the waiting pass immediately.
	conf.ScheduleTimeOfDay = ""
	f.b.configure(conf)
	if at := f.waitPass(t); !at.Equal(start) {
		t.Fatalf("pass after clear at %v, want %v", at, start)
	}
	f.waitSettled(t, 1)
}

// TestSpaceBackupSetValidatesTimeOfDay checks that Backups.Set rejects invalid
// schedule times and keeps MinIntervalSeconds zero when only ScheduleTimeOfDay
// is configured.
func TestSpaceBackupSetValidatesTimeOfDay(t *testing.T) {
	// Build a registry backed by an in-memory store.
	var store kvtx.Store = store_kvtx_inmem.NewStore()
	source := testSource{
		run: func(_ context.Context, _ *account_settings.SpaceBackup, _ func(*account_settings.SpaceBackupProgress)) *account_settings.SpaceBackupState {
			return upToDate(1, time.Now())
		},
		watch: func(ctx context.Context, _ *account_settings.SpaceBackup, _ func(uint64)) error {
			<-ctx.Done()
			return context.Cause(ctx)
		},
	}
	r := New(t.Context(), logrus.NewEntry(logrus.New()), store, source, semaphore.NewWeighted(1), testRetry)

	// Reject malformed time-of-day strings before persisting.
	if _, err := r.Set(t.Context(), &account_settings.SpaceBackup{
		SpaceId:           "s1",
		StorageBackendId:  "d1",
		Automatic:         true,
		ScheduleTimeOfDay: "24:00",
	}); err == nil {
		t.Fatal("Set with 24:00: want error, got nil")
	}

	// Accept a valid HH:MM without forcing defaultMinInterval.
	saved, err := r.Set(t.Context(), &account_settings.SpaceBackup{
		SpaceId:           "s1",
		StorageBackendId:  "d1",
		Automatic:         true,
		ScheduleTimeOfDay: "02:00",
	})
	if err != nil {
		t.Fatalf("Set with 02:00: %v", err)
	}
	if saved.GetScheduleTimeOfDay() != "02:00" || saved.GetMinIntervalSeconds() != 0 {
		t.Fatalf("saved %v, want schedule_time_of_day=02:00 and min_interval_seconds=0", saved)
	}

	// Clearing ScheduleTimeOfDay while automatic with zero interval restores defaultMinInterval.
	saved.ScheduleTimeOfDay = ""
	cleared, err := r.Set(t.Context(), saved)
	if err != nil {
		t.Fatalf("Set clearing schedule_time_of_day: %v", err)
	}
	if cleared.GetScheduleTimeOfDay() != "" || cleared.GetMinIntervalSeconds() != uint64(defaultMinInterval/time.Second) {
		t.Fatalf("cleared %v, want empty schedule_time_of_day and defaultMinInterval", cleared)
	}
}

// TestBackupsRunOnePassAtATime checks that two accounts sharing a slot never
// run two passes together, that the waiting pass shows as queued, that ending
// its account gives its place up, and that a later pass still gets the slot.
func TestBackupsRunOnePassAtATime(t *testing.T) {
	// Report each pass's Space and hold it until the test releases it.
	started := make(chan string, 4)
	release := make(chan struct{})
	source := testSource{
		run: func(ctx context.Context, conf *account_settings.SpaceBackup, _ func(*account_settings.SpaceBackupProgress)) *account_settings.SpaceBackupState {
			started <- conf.GetSpaceId()
			select {
			case <-release:
			case <-ctx.Done():
			}
			return upToDate(1, time.Now())
		},
	}

	// Add one backup to each of three accounts that share the slot.
	slot := semaphore.NewWeighted(1)
	add := func(ctx context.Context, spaceID string) *backup {
		t.Helper()
		r := New(ctx, logrus.NewEntry(logrus.New()), store_kvtx_inmem.NewStore(), source, slot, testRetry)
		conf, err := r.Set(t.Context(), &account_settings.SpaceBackup{SpaceId: spaceID, StorageBackendId: "d"})
		if err != nil {
			t.Fatal(err)
		}
		b, err := r.lookup(t.Context(), conf.GetId())
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	closing, closeAccount := context.WithCancel(t.Context())
	first, closed, last := add(t.Context(), "first"), add(closing, "closed"), add(t.Context(), "last")

	// waitState waits for a backup to reach a state.
	waitState := func(b *backup, want func(*account_settings.SpaceBackupState) bool) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		if _, err := b.state.WaitValueWithValidator(ctx, func(s *account_settings.SpaceBackupState) (bool, error) {
			return want(s), nil
		}, nil); err != nil {
			t.Fatalf("state %v: %v", b.snapshot(), err)
		}
	}
	queued := func(s *account_settings.SpaceBackupState) bool { return s.GetCopying().GetQueued() }
	done := func(s *account_settings.SpaceBackupState) bool { return s.GetUpToDate() != nil }

	// Start the first pass, then queue one in each other account.
	first.request()
	if got := <-started; got != "first" {
		t.Fatalf("started %q, want first", got)
	}
	closed.request()
	waitState(closed, queued)
	last.request()
	waitState(last, queued)

	// Close the account next in line, then let the first pass end.
	closeAccount()
	release <- struct{}{}
	waitState(first, done)

	// Only the last pass follows.
	if got := <-started; got != "last" {
		t.Fatalf("started %q, want last", got)
	}
	if queued(last.snapshot()) {
		t.Fatal("the running pass still shows as queued")
	}
	release <- struct{}{}
	waitState(last, done)
	if len(started) != 0 {
		t.Fatalf("the closed account ran %q", <-started)
	}
}
