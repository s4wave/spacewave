package accountsettings

import (
	"context"

	"github.com/aperturerobotics/util/broadcast"
	"github.com/pkg/errors"
	account_settings "github.com/s4wave/spacewave/core/account/settings"
	"github.com/s4wave/spacewave/core/sobject"
)

// StoreProvider is an optional interface that ProviderAccount implementations
// satisfy to share one account-settings Store across callers.
type StoreProvider interface {
	// GetAccountSettingsStore returns the account's shared AccountSettings Store.
	GetAccountSettingsStore() *Store
}

// Provider is an optional interface that ProviderAccount implementations
// satisfy to expose their account-settings SharedObject reference.
type Provider interface {
	// GetAccountSettingsRef returns the bound account-settings SharedObjectRef.
	GetAccountSettingsRef(ctx context.Context) (*sobject.SharedObjectRef, error)
}

// Account supplies the account-settings reference and SharedObject mount
// operations for one provider account.
type Account interface {
	Provider
	// MountSharedObject mounts a SharedObject owned by the account.
	MountSharedObject(
		ctx context.Context,
		ref *sobject.SharedObjectRef,
		released func(),
	) (sobject.SharedObject, func(), error)
}

// Store maintains one shared AccountSettings SharedObject mount, decoded
// snapshot broadcast, and commit-sequence fence for one provider account.
type Store struct {
	// acc resolves and mounts the account's settings SharedObject.
	acc Account
	// bcast guards every mutable field below and wakes waiting readers.
	bcast broadcast.Broadcast
	// watchers counts active subscribers sharing the background watch loop.
	watchers int
	// watchCancel stops the active background watch loop when watchers hits zero.
	watchCancel context.CancelFunc
	// watchRunning reports whether a background watch loop is active.
	watchRunning bool
	// snapshot holds the latest decoded account settings from the watch loop.
	snapshot *account_settings.AccountSettings
	// hasSnapshot reports whether snapshot has been populated at least once.
	hasSnapshot bool
	// seq increments each time a new snapshot is published.
	seq uint64
	// watchErr holds the terminal error of the most recent watch loop, if any.
	watchErr error
}

// NewStore constructs a shared AccountSettings Store for acc.
func NewStore(acc Account) *Store {
	return &Store{acc: acc}
}

// Read returns the latest decoded AccountSettings snapshot and its sequence
// number. When no shared watch is active, Read mounts the settings object once.
func (s *Store) Read(ctx context.Context) (*account_settings.AccountSettings, uint64, error) {
	// Return the cached snapshot when a shared watch already populated it.
	var snap *account_settings.AccountSettings
	var seq uint64
	var ok bool
	s.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		if s.watchRunning && s.hasSnapshot && s.watchErr == nil {
			snap = s.snapshot.CloneVT()
			seq = s.seq
			ok = true
		}
	})
	if ok {
		return snap, seq, nil
	}

	// Fall back to a direct read through the account's settings SharedObject.
	return s.readDirect(ctx)
}

// ReadAtLeast waits until the shared settings watch observes at least minSeq,
// then returns a cloned snapshot and its sequence number.
func (s *Store) ReadAtLeast(
	ctx context.Context,
	minSeq uint64,
) (*account_settings.AccountSettings, uint64, error) {
	// Acquire a watch lease so the shared loop stays mounted while waiting.
	release := s.acquireWatch()
	defer release()

	// Wait on the broadcast until the sequence reaches minSeq or an error occurs.
	for {
		var snap *account_settings.AccountSettings
		var seq uint64
		var watchErr error
		var ready bool
		var waitCh <-chan struct{}
		s.bcast.HoldLock(func(_ func(), getWaitCh func() <-chan struct{}) {
			if s.watchErr != nil {
				watchErr = s.watchErr
				ready = true
				return
			}
			if s.hasSnapshot && s.seq >= minSeq {
				snap = s.snapshot.CloneVT()
				seq = s.seq
				ready = true
				return
			}
			waitCh = getWaitCh()
		})
		if ready {
			if watchErr != nil {
				return nil, 0, watchErr
			}
			return snap, seq, nil
		}
		select {
		case <-ctx.Done():
			return nil, 0, ctx.Err()
		case <-waitCh:
		}
	}
}

// Watch calls fn with the current decoded AccountSettings snapshot and again
// whenever the settings change, sharing one SharedObject mount across callers.
func (s *Store) Watch(
	ctx context.Context,
	fn func(*account_settings.AccountSettings, uint64) error,
) error {
	// Retain the shared watch loop for the lifetime of this subscriber.
	release := s.acquireWatch()
	defer release()

	// Deliver each new snapshot sequence to fn until ctx ends or fn fails.
	var lastSeq uint64
	var delivered bool
	for {
		var snap *account_settings.AccountSettings
		var seq uint64
		var watchErr error
		var ready bool
		var waitCh <-chan struct{}
		s.bcast.HoldLock(func(_ func(), getWaitCh func() <-chan struct{}) {
			if s.watchErr != nil {
				watchErr = s.watchErr
				ready = true
				return
			}
			if s.hasSnapshot && (!delivered || s.seq != lastSeq) {
				snap = s.snapshot.CloneVT()
				seq = s.seq
				ready = true
				return
			}
			waitCh = getWaitCh()
		})
		if ready {
			if watchErr != nil {
				return watchErr
			}
			if err := fn(snap, seq); err != nil {
				return err
			}
			lastSeq = seq
			delivered = true
			continue
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-waitCh:
		}
	}
}

// Commit writes ops to the account-settings SharedObject in order, publishes
// the resulting snapshot on the shared broadcast, and returns its sequence.
func (s *Store) Commit(
	ctx context.Context,
	ops ...*account_settings.AccountSettingsOp,
) (uint64, error) {
	// Mount the settings SharedObject and release it when the commit returns.
	ref, err := s.acc.GetAccountSettingsRef(ctx)
	if err != nil {
		return 0, err
	}
	so, release, err := s.acc.MountSharedObject(ctx, ref, nil)
	if err != nil {
		return 0, err
	}
	defer release()

	// Apply each operation in order through the settings state processor.
	for _, op := range ops {
		data, err := op.MarshalVT()
		if err != nil {
			return 0, errors.Wrap(err, "marshal account settings op")
		}
		if _, err := sobject.WriteOperation(ctx, so, data, account_settings.ProcessAccountSettingsOps); err != nil {
			return 0, err
		}
	}

	// Read and publish the committed snapshot so callers observe it immediately.
	stateCtr, relState, err := so.AccessSharedObjectState(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer relState()
	snap, err := stateCtr.WaitValue(ctx, nil)
	if err != nil {
		return 0, err
	}
	settings, err := account_settings.ReadSnapshot(ctx, snap)
	if err != nil {
		return 0, err
	}
	return s.publishSnapshot(settings), nil
}

// publishSnapshot stores settings when it differs from the current snapshot
// and broadcasts the new sequence number to all watchers.
func (s *Store) publishSnapshot(settings *account_settings.AccountSettings) uint64 {
	var seq uint64
	s.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		// Skip broadcasting when the snapshot matches the previous one.
		if s.hasSnapshot && s.snapshot != nil && settings != nil && s.snapshot.EqualVT(settings) {
			seq = s.seq
			return
		}

		// Store the cloned snapshot, advance the sequence, and wake waiters.
		s.snapshot = settings.CloneVT()
		s.hasSnapshot = true
		s.watchErr = nil
		s.seq++
		seq = s.seq
		broadcast()
	})
	return seq
}

// readDirect mounts the settings SharedObject once and decodes its current state.
func (s *Store) readDirect(ctx context.Context) (*account_settings.AccountSettings, uint64, error) {
	// Resolve and mount the settings SharedObject for this one read.
	ref, err := s.acc.GetAccountSettingsRef(ctx)
	if err != nil {
		return nil, 0, err
	}
	so, release, err := s.acc.MountSharedObject(ctx, ref, nil)
	if err != nil {
		return nil, 0, err
	}
	defer release()

	// Access the SharedObject state container for this read.
	stateCtr, relState, err := so.AccessSharedObjectState(ctx, nil)
	if err != nil {
		return nil, 0, err
	}
	defer relState()

	// Wait for the current snapshot and decode it.
	snap, err := stateCtr.WaitValue(ctx, nil)
	if err != nil {
		return nil, 0, err
	}
	settings, err := account_settings.ReadSnapshot(ctx, snap)
	if err != nil {
		return nil, 0, err
	}

	// Publish the decoded snapshot into the cache and return a clone.
	seq := s.publishSnapshot(settings)
	return settings.CloneVT(), seq, nil
}

// acquireWatch increments the subscriber count, starting the shared watch loop
// when the first subscriber arrives, and returns its release function.
func (s *Store) acquireWatch() func() {
	// Increment the watcher count and launch the loop if none is running.
	s.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		s.watchers++
		if !s.watchRunning {
			watchCtx, cancel := context.WithCancel(context.Background())
			s.watchCancel = cancel
			s.watchRunning = true
			s.watchErr = nil
			go s.runWatchLoop(watchCtx)
		}
	})

	// Return a release function that stops the watch loop on the final leave.
	released := false
	return func() {
		s.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
			if released {
				return
			}
			released = true
			s.watchers--
			if s.watchers == 0 && s.watchCancel != nil {
				s.watchCancel()
				s.watchCancel = nil
				s.watchRunning = false
			}
		})
	}
}

// runWatchLoop mounts the account-settings SharedObject once and broadcasts
// each decoded snapshot until ctx ends or the mount fails.
func (s *Store) runWatchLoop(ctx context.Context) {
	// Stop the loop cleanly and publish any terminal error on exit.
	watchCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	err := s.watchOnce(watchCtx)
	if err == nil || ctx.Err() != nil {
		return
	}

	// Publish the terminal error unless the caller canceled the watch.
	s.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		// Ignore errors observed after the watch context was canceled.
		if ctx.Err() != nil {
			return
		}

		// Record the terminal error and wake waiting subscribers.
		s.watchErr = err
		s.watchRunning = false
		s.watchCancel = nil
		broadcast()
	})
}

// watchOnce mounts the settings SharedObject and forwards each state snapshot
// onto the Store broadcast until ctx ends or the state stream fails.
func (s *Store) watchOnce(ctx context.Context) error {
	// Resolve and mount the account-settings SharedObject.
	ref, err := s.acc.GetAccountSettingsRef(ctx)
	if err != nil {
		return err
	}
	soCtx, soCancel := context.WithCancel(ctx)
	defer soCancel()
	so, release, err := s.acc.MountSharedObject(soCtx, ref, soCancel)
	if err != nil {
		return err
	}
	defer release()

	// Access the SharedObject state container and stream decoded changes.
	stateCtr, relState, err := so.AccessSharedObjectState(soCtx, soCancel)
	if err != nil {
		return err
	}
	defer relState()
	var raw sobject.SharedObjectStateSnapshot
	for {
		raw, err = stateCtr.WaitValueChange(soCtx, raw, nil)
		if err != nil {
			return err
		}
		settings, err := account_settings.ReadSnapshot(soCtx, raw)
		if err != nil {
			return err
		}
		s.publishSnapshot(settings)
	}
}
