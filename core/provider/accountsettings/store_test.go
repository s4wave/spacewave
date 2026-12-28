package accountsettings_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aperturerobotics/controllerbus/controller/resolver"
	"github.com/aperturerobotics/util/broadcast"
	"github.com/aperturerobotics/util/ccontainer"
	account_settings "github.com/s4wave/spacewave/core/account/settings"
	"github.com/s4wave/spacewave/core/provider"
	"github.com/s4wave/spacewave/core/provider/accountsettings"
	provider_local "github.com/s4wave/spacewave/core/provider/local"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/testbed"
)

// countingAccount wraps a real Account to count SharedObject mounts.
type countingAccount struct {
	// inner is the underlying provider account.
	inner accountsettings.Account
	// mounts records the number of MountSharedObject calls.
	mounts atomic.Int32
}

// GetAccountSettingsRef delegates to inner.
func (c *countingAccount) GetAccountSettingsRef(ctx context.Context) (*sobject.SharedObjectRef, error) {
	return c.inner.GetAccountSettingsRef(ctx)
}

// MountSharedObject increments mounts and delegates to inner.
func (c *countingAccount) MountSharedObject(
	ctx context.Context,
	ref *sobject.SharedObjectRef,
	released func(),
) (sobject.SharedObject, func(), error) {
	c.mounts.Add(1)
	return c.inner.MountSharedObject(ctx, ref, released)
}

// newTestLocalAccount creates a testbed with one local provider account.
func newTestLocalAccount(t *testing.T) (*provider_local.ProviderAccount, func()) {
	t.Helper()

	// Start an in-memory testbed and load the local provider on its volume.
	ctx := t.Context()
	tb, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	tb.StaticResolver.AddFactory(provider_local.NewFactory(tb.Bus))
	_, provCtrlRef, err := tb.Bus.AddDirective(ctx, resolver.NewLoadControllerWithConfig(&provider_local.Config{
		ProviderId: provider_local.ProviderID,
		PeerId:     tb.Volume.GetPeerID().String(),
		StorageId:  tb.StorageID,
	}), nil)
	if err != nil {
		tb.Release()
		t.Fatal(err)
	}
	provIface, provRef, err := provider.ExLookupProvider(ctx, tb.Bus, provider_local.ProviderID, false, nil)
	if err != nil {
		provCtrlRef.Release()
		tb.Release()
		t.Fatal(err)
	}

	// Create a fresh local account and open its ProviderAccount handle.
	localProv := provIface.(*provider_local.Provider)
	sessRef, err := localProv.CreateLocalAccountAndSession(ctx, "")
	if err != nil {
		provRef.Release()
		provCtrlRef.Release()
		tb.Release()
		t.Fatal(err)
	}
	accIface, accRel, err := localProv.AccessProviderAccount(ctx, sessRef.GetProviderResourceRef().GetProviderAccountId(), nil)
	if err != nil {
		provRef.Release()
		provCtrlRef.Release()
		tb.Release()
		t.Fatal(err)
	}
	acc := accIface.(*provider_local.ProviderAccount)
	return acc, func() {
		accRel()
		provRef.Release()
		provCtrlRef.Release()
		tb.Release()
	}
}

// TestStoreSharesSingleMountAndFencesCommits checks that concurrent Watch
// subscribers share one SharedObject mount and that Commit advances the
// sequence fence for ReadAtLeast.
func TestStoreSharesSingleMountAndFencesCommits(t *testing.T) {
	// Create a real local provider account wrapped with a mount counter.
	acc, cleanup := newTestLocalAccount(t)
	defer cleanup()
	counted := &countingAccount{inner: acc}
	store := accountsettings.NewStore(counted)

	// Start three concurrent Watch subscribers and wait for their first snapshot.
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	const subCount = 3
	firstCh := make(chan uint64, subCount)
	updatedCh := make(chan string, subCount)
	watchCtx, watchCancel := context.WithCancel(ctx)
	defer watchCancel()
	for range subCount {
		go func() {
			sentFirst := false
			_ = store.Watch(watchCtx, func(settings *account_settings.AccountSettings, seq uint64) error {
				if !sentFirst {
					sentFirst = true
					firstCh <- seq
				}
				if settings.GetDisplayName() == "Ada" {
					updatedCh <- settings.GetDisplayName()
				}
				return nil
			})
		}()
	}
	for range subCount {
		select {
		case <-firstCh:
		case <-ctx.Done():
			t.Fatal("timed out waiting for initial watch snapshots")
		}
	}

	// Confirm all three watchers shared a single SharedObject mount.
	if got := counted.mounts.Load(); got != 1 {
		t.Fatalf("expected 1 shared settings mount for %d watchers, got %d", subCount, got)
	}

	// Commit a display-name update and verify ReadAtLeast fences on its sequence.
	seq, err := store.Commit(ctx, &account_settings.AccountSettingsOp{
		Op: &account_settings.AccountSettingsOp_UpdateDisplayName{
			UpdateDisplayName: &account_settings.UpdateDisplayNameOp{DisplayName: "Ada"},
		},
	})
	if err != nil {
		t.Fatalf("Commit: %v", err)
	}
	settings, gotSeq, err := store.ReadAtLeast(ctx, seq)
	if err != nil {
		t.Fatalf("ReadAtLeast: %v", err)
	}
	if gotSeq < seq || settings.GetDisplayName() != "Ada" {
		t.Fatalf("unexpected ReadAtLeast result: seq=%d (want >=%d) name=%q", gotSeq, seq, settings.GetDisplayName())
	}

	// Confirm every active watcher received the committed display name.
	for range subCount {
		select {
		case <-updatedCh:
		case <-ctx.Done():
			t.Fatal("timed out waiting for watchers to receive committed update")
		}
	}
}

// endedWatchable simulates a SharedObject state watchable whose current mount
// ends with sobject.ErrMountEnded.
type endedWatchable struct {
	// bcast guards snap and ended and wakes waiting callers.
	bcast broadcast.Broadcast
	// snap is the current state snapshot, or nil after end.
	snap sobject.SharedObjectStateSnapshot
	// ended reports whether end has been called.
	ended bool
}

// GetValue returns snap.
func (w *endedWatchable) GetValue() sobject.SharedObjectStateSnapshot {
	var snap sobject.SharedObjectStateSnapshot
	w.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		snap = w.snap
	})
	return snap
}

// WaitValueWithValidator waits for valid(snap) or returns sobject.ErrMountEnded.
func (w *endedWatchable) WaitValueWithValidator(
	ctx context.Context,
	valid func(sobject.SharedObjectStateSnapshot) (bool, error),
	errCh <-chan error,
) (sobject.SharedObjectStateSnapshot, error) {
	for {
		var snap sobject.SharedObjectStateSnapshot
		var ended bool
		var wake <-chan struct{}
		w.bcast.HoldLock(func(_ func(), getWaitCh func() <-chan struct{}) {
			snap = w.snap
			ended = w.ended
			wake = getWaitCh()
		})
		if ended {
			return nil, sobject.ErrMountEnded
		}
		ok, err := valid(snap)
		if err != nil {
			return nil, err
		}
		if ok {
			return snap, nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case err, ok := <-errCh:
			if !ok {
				return nil, context.Canceled
			}
			if err != nil {
				return nil, err
			}
		case <-wake:
		}
	}
}

// WaitValue waits for a non-nil snapshot or returns sobject.ErrMountEnded.
func (w *endedWatchable) WaitValue(ctx context.Context, errCh <-chan error) (sobject.SharedObjectStateSnapshot, error) {
	return w.WaitValueWithValidator(ctx, func(snap sobject.SharedObjectStateSnapshot) (bool, error) {
		return snap != nil, nil
	}, errCh)
}

// WaitValueChange waits for a snapshot different from old or returns sobject.ErrMountEnded.
func (w *endedWatchable) WaitValueChange(
	ctx context.Context,
	old sobject.SharedObjectStateSnapshot,
	errCh <-chan error,
) (sobject.SharedObjectStateSnapshot, error) {
	return w.WaitValueWithValidator(ctx, func(snap sobject.SharedObjectStateSnapshot) (bool, error) {
		return snap != old, nil
	}, errCh)
}

// WaitValueEmpty waits for snap to be nil.
func (w *endedWatchable) WaitValueEmpty(ctx context.Context, errCh <-chan error) error {
	for {
		var empty bool
		var wake <-chan struct{}
		w.bcast.HoldLock(func(_ func(), getWaitCh func() <-chan struct{}) {
			empty = w.snap == nil || w.ended
			wake = getWaitCh()
		})
		if empty {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case err, ok := <-errCh:
			if !ok {
				return context.Canceled
			}
			if err != nil {
				return err
			}
		case <-wake:
		}
	}
}

// end clears snap and wakes waiters with sobject.ErrMountEnded.
func (w *endedWatchable) end() {
	w.bcast.HoldLock(func(wake func(), _ func() <-chan struct{}) {
		w.ended = true
		w.snap = nil
		wake()
	})
}

// settingsSnapshot implements only the snapshot methods ReadSnapshot uses.
type settingsSnapshot struct {
	sobject.SharedObjectStateSnapshot
	// data is the marshaled AccountSettings state.
	data []byte
}

// GetCheckpoint returns a checkpoint carrying data.
func (s *settingsSnapshot) GetCheckpoint(context.Context) (*sobject.SOCheckpointInner, error) {
	return &sobject.SOCheckpointInner{StateData: s.data}, nil
}

// GetOperationSet returns an empty operation set.
func (s *settingsSnapshot) GetOperationSet(context.Context) (*sobject.SOOperationSet, error) {
	return &sobject.SOOperationSet{}, nil
}

// GetConfig returns an empty config.
func (s *settingsSnapshot) GetConfig(context.Context) (*sobject.SharedObjectConfig, error) {
	return &sobject.SharedObjectConfig{}, nil
}

// restartingSO wraps one endedWatchable as a sobject.SharedObject.
type restartingSO struct {
	sobject.SharedObject
	// watch serves the mount's snapshots.
	watch *endedWatchable
}

// AccessSharedObjectState returns watch.
func (s *restartingSO) AccessSharedObjectState(context.Context, func()) (ccontainer.Watchable[sobject.SharedObjectStateSnapshot], func(), error) {
	return s.watch, func() {}, nil
}

// restartingAccount serves scripted mounts and health updates.
type restartingAccount struct {
	// ref is the settings SharedObjectRef.
	ref *sobject.SharedObjectRef
	// health signals remount retries.
	health *ccontainer.CContainer[*sobject.SharedObjectHealth]
	// mounts tracks calls to MountSharedObject.
	mounts atomic.Int32
	// firstSO ends after the initial snapshot.
	firstSO *restartingSO
	// nextSO serves the updated snapshot after a transient failure.
	nextSO *restartingSO
	// failReady notifies the test when the transient mount failure ran.
	failReady chan struct{}
}

// GetAccountSettingsRef returns ref.
func (a *restartingAccount) GetAccountSettingsRef(context.Context) (*sobject.SharedObjectRef, error) {
	return a.ref, nil
}

// AccessSharedObjectHealth returns the scripted health container.
func (a *restartingAccount) AccessSharedObjectHealth(
	context.Context,
	*sobject.SharedObjectRef,
	func(),
) (ccontainer.Watchable[*sobject.SharedObjectHealth], func(), error) {
	return a.health, func() {}, nil
}

// MountSharedObject returns firstSO, then fails once, then returns nextSO.
func (a *restartingAccount) MountSharedObject(
	context.Context,
	*sobject.SharedObjectRef,
	func(),
) (sobject.SharedObject, func(), error) {
	switch a.mounts.Add(1) {
	case 1:
		return a.firstSO, func() {}, nil
	case 2:
		close(a.failReady)
		return nil, nil, errors.New("transient remount failure")
	default:
		return a.nextSO, func() {}, nil
	}
}

// marshalSettings encodes settings for settingsSnapshot.
func marshalSettings(t *testing.T, name string) []byte {
	t.Helper()
	data, err := (&account_settings.AccountSettings{DisplayName: name}).MarshalVT()
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// TestStoreFollowsEndedMountWithoutEmptyFlash verifies that Store.Watch keeps
// its previous snapshot across ErrMountEnded and a failed remount attempt,
// never flashes empty settings, and delivers the next mount's settings.
func TestStoreFollowsEndedMountWithoutEmptyFlash(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	first := &endedWatchable{snap: &settingsSnapshot{data: marshalSettings(t, "Before")}}
	second := &endedWatchable{snap: &settingsSnapshot{data: marshalSettings(t, "After")}}
	ref := sobject.NewSharedObjectRef("local", "acc-1", "settings-1", "blk-1")
	acc := &restartingAccount{
		ref:       ref,
		health:    ccontainer.NewCContainer(sobject.NewSharedObjectReadyHealth(sobject.SharedObjectHealthLayer_SHARED_OBJECT_HEALTH_LAYER_SHARED_OBJECT)),
		firstSO:   &restartingSO{watch: first},
		nextSO:    &restartingSO{watch: second},
		failReady: make(chan struct{}),
	}
	store := accountsettings.NewStore(acc)

	// Verify readDirect also retries past an already-ended mount.
	endedOnly := &endedWatchable{}
	endedOnly.end()
	readCalls := atomic.Int32{}
	readStore := accountsettings.NewStore(directRetryAccount{
		ref: ref,
		mount: func() (sobject.SharedObject, func(), error) {
			if readCalls.Add(1) == 1 {
				return &restartingSO{watch: endedOnly}, func() {}, nil
			}
			return &restartingSO{watch: second}, func() {}, nil
		},
	})
	gotDirect, _, err := readStore.Read(ctx)
	if err != nil || gotDirect.GetDisplayName() != "After" {
		t.Fatalf("readDirect retry = (%q, %v), want (After, nil)", gotDirect.GetDisplayName(), err)
	}

	watchCtx, watchCancel := context.WithCancel(ctx)
	defer watchCancel()
	names := make(chan string, 8)
	errCh := make(chan error, 1)
	go func() {
		errCh <- store.Watch(watchCtx, func(settings *account_settings.AccountSettings, _ uint64) error {
			names <- settings.GetDisplayName()
			return nil
		})
	}()

	select {
	case name := <-names:
		if name != "Before" {
			t.Fatalf("initial name = %q, want Before", name)
		}
	case err := <-errCh:
		t.Fatalf("watch ended early: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}

	// End the first mount; the store hits a transient failure and waits on health.
	first.end()
	select {
	case <-acc.failReady:
	case err := <-errCh:
		t.Fatalf("watch ended on transient remount failure: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	gotRead, _, err := store.Read(ctx)
	if err != nil || gotRead.GetDisplayName() != "Before" {
		t.Fatalf("Read during remount = (%q, %v), want (Before, nil)", gotRead.GetDisplayName(), err)
	}

	// Advance health so the store retries and observes the next mount.
	acc.health.SetValue(sobject.NewSharedObjectLoadingHealth(sobject.SharedObjectHealthLayer_SHARED_OBJECT_HEALTH_LAYER_SHARED_OBJECT))
	select {
	case name := <-names:
		if name == "" {
			t.Fatal("store flashed empty settings on mount end")
		}
		if name != "After" {
			t.Fatalf("next mount name = %q, want After", name)
		}
	case err := <-errCh:
		t.Fatalf("watch ended before next mount: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
}

// directRetryAccount scripts MountSharedObject for the readDirect retry test.
type directRetryAccount struct {
	// ref is the settings SharedObjectRef.
	ref *sobject.SharedObjectRef
	// mount returns the next SharedObject.
	mount func() (sobject.SharedObject, func(), error)
}

// GetAccountSettingsRef returns ref.
func (a directRetryAccount) GetAccountSettingsRef(context.Context) (*sobject.SharedObjectRef, error) {
	return a.ref, nil
}

// MountSharedObject delegates to mount.
func (a directRetryAccount) MountSharedObject(context.Context, *sobject.SharedObjectRef, func()) (sobject.SharedObject, func(), error) {
	return a.mount()
}

// healthErrAccount wraps restartingAccount to fail AccessSharedObjectHealth.
type healthErrAccount struct {
	// ref is the settings SharedObjectRef.
	ref *sobject.SharedObjectRef
	// mounts tracks calls to MountSharedObject.
	mounts atomic.Int32
	// firstSO ends after the initial snapshot.
	firstSO *restartingSO
	// mountErr is returned on the second MountSharedObject call.
	mountErr error
	// healthErr is returned by AccessSharedObjectHealth.
	healthErr error
}

// GetAccountSettingsRef returns ref.
func (a *healthErrAccount) GetAccountSettingsRef(context.Context) (*sobject.SharedObjectRef, error) {
	return a.ref, nil
}

// MountSharedObject returns firstSO, then fails with mountErr.
func (a *healthErrAccount) MountSharedObject(context.Context, *sobject.SharedObjectRef, func()) (sobject.SharedObject, func(), error) {
	if a.mounts.Add(1) == 1 {
		return a.firstSO, func() {}, nil
	}
	return nil, nil, a.mountErr
}

// AccessSharedObjectHealth returns healthErr.
func (a *healthErrAccount) AccessSharedObjectHealth(
	context.Context,
	*sobject.SharedObjectRef,
	func(),
) (ccontainer.Watchable[*sobject.SharedObjectHealth], func(), error) {
	return nil, nil, a.healthErr
}

// TestStoreDoesNotSpinWhenHealthUnavailable verifies that Store.Watch returns
// the remount error promptly instead of spinning when health cannot be watched.
func TestStoreDoesNotSpinWhenHealthUnavailable(t *testing.T) {
	ref := sobject.NewSharedObjectRef("local", "acc-1", "settings-1", "blk-1")
	mountErr := errors.New("remount failed")
	healthErr := errors.New("health unavailable")

	cases := []struct {
		name    string
		makeAcc func(*endedWatchable) (accountsettings.Account, *atomic.Int32)
	}{
		{
			name: "no health provider",
			makeAcc: func(first *endedWatchable) (accountsettings.Account, *atomic.Int32) {
				calls := &atomic.Int32{}
				return directRetryAccount{
					ref: ref,
					mount: func() (sobject.SharedObject, func(), error) {
						if calls.Add(1) == 1 {
							return &restartingSO{watch: first}, func() {}, nil
						}
						return nil, nil, mountErr
					},
				}, calls
			},
		},
		{
			name: "health access error",
			makeAcc: func(first *endedWatchable) (accountsettings.Account, *atomic.Int32) {
				acc := &healthErrAccount{
					ref:       ref,
					firstSO:   &restartingSO{watch: first},
					mountErr:  mountErr,
					healthErr: healthErr,
				}
				return acc, &acc.mounts
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()

			first := &endedWatchable{snap: &settingsSnapshot{data: marshalSettings(t, "Before")}}
			acc, calls := tc.makeAcc(first)
			store := accountsettings.NewStore(acc)

			started := make(chan struct{}, 1)
			errCh := make(chan error, 1)
			go func() {
				sent := false
				errCh <- store.Watch(ctx, func(settings *account_settings.AccountSettings, _ uint64) error {
					if settings.GetDisplayName() == "" {
						t.Error("store flashed empty settings")
					}
					if !sent {
						sent = true
						started <- struct{}{}
					}
					return nil
				})
			}()

			select {
			case <-started:
			case err := <-errCh:
				t.Fatalf("watch ended before initial snapshot: %v", err)
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}

			first.end()
			select {
			case err := <-errCh:
				if !errors.Is(err, mountErr) {
					t.Fatalf("watch error = %v, want %v", err, mountErr)
				}
			case <-ctx.Done():
				t.Fatal("watch spun or blocked instead of returning remount error")
			}
			if got := calls.Load(); got != 2 {
				t.Fatalf("MountSharedObject calls = %d, want 2", got)
			}
		})
	}
}

// recoveryRaceAccount transitions health to Ready before returning a failure on
// the first remount attempt, testing against lost wakeups on both the initial
// ref and after a ref change.
type recoveryRaceAccount struct {
	// ref is the current settings SharedObjectRef.
	ref atomic.Pointer[sobject.SharedObjectRef]
	// health holds the mount health container for the current ref.
	health *ccontainer.CContainer[*sobject.SharedObjectHealth]
	// mounts tracks calls to MountSharedObject.
	mounts atomic.Int32
	// firstSO ends after the initial snapshot.
	firstSO *restartingSO
	// nextSO serves the updated snapshot after recovery.
	nextSO *restartingSO
}

// GetAccountSettingsRef returns the current ref.
func (a *recoveryRaceAccount) GetAccountSettingsRef(context.Context) (*sobject.SharedObjectRef, error) {
	return a.ref.Load(), nil
}

// AccessSharedObjectHealth returns the scripted health container.
func (a *recoveryRaceAccount) AccessSharedObjectHealth(
	context.Context,
	*sobject.SharedObjectRef,
	func(),
) (ccontainer.Watchable[*sobject.SharedObjectHealth], func(), error) {
	return a.health, func() {}, nil
}

// MountSharedObject returns firstSO, then transitions health to Ready while
// returning a transient failure, then returns nextSO.
func (a *recoveryRaceAccount) MountSharedObject(
	context.Context,
	*sobject.SharedObjectRef,
	func(),
) (sobject.SharedObject, func(), error) {
	switch a.mounts.Add(1) {
	case 1:
		return a.firstSO, func() {}, nil
	case 2:
		a.health.SetValue(sobject.NewSharedObjectReadyHealth(sobject.SharedObjectHealthLayer_SHARED_OBJECT_HEALTH_LAYER_SHARED_OBJECT))
		return nil, nil, errors.New("transient remount failure")
	default:
		return a.nextSO, func() {}, nil
	}
}

// TestStoreDoesNotMissHealthReadyBeforeWait verifies that Store.Watch snapshots
// health before MountSharedObject so a recovery transitioning health to Ready
// during the failed remount attempt wakes WaitValueChange immediately.
func TestStoreDoesNotMissHealthReadyBeforeWait(t *testing.T) {
	for _, tc := range []struct {
		name      string
		switchRef bool
	}{
		{name: "first remount failure", switchRef: false},
		{name: "ref changed before remount failure", switchRef: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()

			ref1 := sobject.NewSharedObjectRef("local", "acc-1", "settings-1", "blk-1")
			ref2 := sobject.NewSharedObjectRef("local", "acc-1", "settings-2", "blk-2")
			first := &endedWatchable{snap: &settingsSnapshot{data: marshalSettings(t, "Before")}}
			second := &endedWatchable{snap: &settingsSnapshot{data: marshalSettings(t, "After")}}
			acc := &recoveryRaceAccount{
				health:  ccontainer.NewCContainer(sobject.NewSharedObjectLoadingHealth(sobject.SharedObjectHealthLayer_SHARED_OBJECT_HEALTH_LAYER_SHARED_OBJECT)),
				firstSO: &restartingSO{watch: first},
				nextSO:  &restartingSO{watch: second},
			}
			acc.ref.Store(ref1)
			store := accountsettings.NewStore(acc)

			watchCtx, watchCancel := context.WithCancel(ctx)
			defer watchCancel()
			names := make(chan string, 8)
			errCh := make(chan error, 1)
			go func() {
				errCh <- store.Watch(watchCtx, func(settings *account_settings.AccountSettings, _ uint64) error {
					names <- settings.GetDisplayName()
					return nil
				})
			}()

			select {
			case name := <-names:
				if name != "Before" {
					t.Fatalf("initial name = %q, want Before", name)
				}
			case err := <-errCh:
				t.Fatalf("watch ended early: %v", err)
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}

			if tc.switchRef {
				acc.ref.Store(ref2)
			}
			first.end()
			select {
			case name := <-names:
				if name == "" {
					t.Fatal("store flashed empty settings")
				}
				if name != "After" {
					t.Fatalf("next mount name = %q, want After", name)
				}
			case err := <-errCh:
				t.Fatalf("watch ended instead of retrying after recovery: %v", err)
			case <-ctx.Done():
				t.Fatal("lost wakeup deadlock waiting on health change")
			}
		})
	}
}
