package provider_spacewave

import (
	"context"
	"testing"
	"time"

	"github.com/aperturerobotics/util/broadcast"
	"github.com/aperturerobotics/util/ccontainer"
	account_settings "github.com/s4wave/spacewave/core/account/settings"
	"github.com/s4wave/spacewave/core/provider"
	"github.com/s4wave/spacewave/core/provider/accountsettings"
	api "github.com/s4wave/spacewave/core/provider/spacewave/api"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/sirupsen/logrus"
)

// placementEndedWatchable simulates a settings state watchable that ends with
// sobject.ErrMountEnded.
type placementEndedWatchable struct {
	// bcast guards snap and ended and wakes waiters.
	bcast broadcast.Broadcast
	// snap is the current state snapshot, or nil once ended.
	snap sobject.SharedObjectStateSnapshot
	// ended reports whether end ran.
	ended bool
}

// GetValue returns snap.
func (w *placementEndedWatchable) GetValue() sobject.SharedObjectStateSnapshot {
	var snap sobject.SharedObjectStateSnapshot
	w.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		snap = w.snap
	})
	return snap
}

// WaitValueWithValidator waits for valid(snap) or returns sobject.ErrMountEnded.
func (w *placementEndedWatchable) WaitValueWithValidator(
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
func (w *placementEndedWatchable) WaitValue(ctx context.Context, errCh <-chan error) (sobject.SharedObjectStateSnapshot, error) {
	return w.WaitValueWithValidator(ctx, func(snap sobject.SharedObjectStateSnapshot) (bool, error) {
		return snap != nil, nil
	}, errCh)
}

// WaitValueChange waits for a snapshot other than old or returns sobject.ErrMountEnded.
func (w *placementEndedWatchable) WaitValueChange(
	ctx context.Context,
	old sobject.SharedObjectStateSnapshot,
	errCh <-chan error,
) (sobject.SharedObjectStateSnapshot, error) {
	return w.WaitValueWithValidator(ctx, func(snap sobject.SharedObjectStateSnapshot) (bool, error) {
		return snap != old, nil
	}, errCh)
}

// WaitValueEmpty waits for snap to be nil.
func (w *placementEndedWatchable) WaitValueEmpty(ctx context.Context, errCh <-chan error) error {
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

// end clears snap and terminates waits with sobject.ErrMountEnded.
func (w *placementEndedWatchable) end() {
	w.bcast.HoldLock(func(wake func(), _ func() <-chan struct{}) {
		w.ended = true
		w.snap = nil
		wake()
	})
}

// placementSnapshot exposes marshaled AccountSettings to ReadSnapshot.
type placementSnapshot struct {
	sobject.SharedObjectStateSnapshot
	// data is the marshaled AccountSettings state.
	data []byte
}

// GetCheckpoint returns a checkpoint carrying data.
func (s *placementSnapshot) GetCheckpoint(context.Context) (*sobject.SOCheckpointInner, error) {
	return &sobject.SOCheckpointInner{StateData: s.data}, nil
}

// GetOperationSet returns an empty operation set.
func (s *placementSnapshot) GetOperationSet(context.Context) (*sobject.SOOperationSet, error) {
	return &sobject.SOOperationSet{}, nil
}

// GetConfig returns an empty config.
func (s *placementSnapshot) GetConfig(context.Context) (*sobject.SharedObjectConfig, error) {
	return &sobject.SharedObjectConfig{}, nil
}

// placementSO wraps a placementEndedWatchable as a sobject.SharedObject.
type placementSO struct {
	sobject.SharedObject
	// watch serves the mount's snapshots.
	watch *placementEndedWatchable
}

// AccessSharedObjectState returns watch.
func (s *placementSO) AccessSharedObjectState(context.Context, func()) (ccontainer.Watchable[sobject.SharedObjectStateSnapshot], func(), error) {
	return s.watch, func() {}, nil
}

// placementAccount serves a sequence of mounts to accountsettings.Store.
type placementAccount struct {
	// ref is the settings SharedObjectRef.
	ref *sobject.SharedObjectRef
	// mounts is the ordered list of mounts to serve.
	mounts []*placementSO
}

// GetAccountSettingsRef returns ref.
func (a *placementAccount) GetAccountSettingsRef(context.Context) (*sobject.SharedObjectRef, error) {
	return a.ref, nil
}

// MountSharedObject returns the first mount that has not ended, or the last one.
// A watch and a direct read that mount at the same time share that mount.
func (a *placementAccount) MountSharedObject(context.Context, *sobject.SharedObjectRef, func()) (sobject.SharedObject, func(), error) {
	for _, so := range a.mounts {
		if so.watch.GetValue() != nil {
			return so, func() {}, nil
		}
	}
	return a.mounts[len(a.mounts)-1], func() {}, nil
}

func marshalPlacementSettings(t *testing.T, bstoreID, backendID string) []byte {
	t.Helper()
	settings := &account_settings.AccountSettings{
		StorageBackends: []*account_settings.StorageBackend{{Id: backendID}},
		BlockStorePlacements: []*account_settings.BlockStorePlacement{{
			BlockStoreId:     bstoreID,
			StorageBackendId: backendID,
		}},
	}
	data, err := settings.MarshalVT()
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// TestPlacementFollowsEndedSettingsMount checks that resolvePlacement keeps the
// store's placement and watchPlacementChange stays open when an ended mount is
// replaced with the same placement, then fires when a later mount changes it.
func TestPlacementFollowsEndedSettingsMount(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	const bstoreID = "bstore-1"
	first := &placementEndedWatchable{snap: &placementSnapshot{data: marshalPlacementSettings(t, bstoreID, "backend-a")}}
	second := &placementEndedWatchable{snap: &placementSnapshot{data: marshalPlacementSettings(t, bstoreID, "backend-a")}}
	third := &placementEndedWatchable{snap: &placementSnapshot{data: marshalPlacementSettings(t, bstoreID, "backend-b")}}
	ref := sobject.NewSharedObjectRef("spacewave", "acc-1", "settings-1", "settings-blk")
	acc := &ProviderAccount{
		p:         &Provider{info: &provider.ProviderInfo{ProviderId: "spacewave"}},
		accountID: "acc-1",
		le:        logrus.NewEntry(logrus.New()),
		accountSettingsStore: accountsettings.NewStore(&placementAccount{
			ref:    ref,
			mounts: []*placementSO{{watch: first}, {watch: second}, {watch: third}},
		}),
	}
	acc.state.info = &api.AccountStateResponse{
		AccountSobjectBindings: []*api.AccountSObjectBinding{{
			Purpose: account_settings.BindingPurpose,
			SoId:    "settings-1",
			State:   api.AccountSObjectBindingState_ACCOUNT_SOBJECT_BINDING_STATE_READY,
		}},
	}
	tkr := &bstoreTracker{a: acc, id: bstoreID}

	// Starting the watch returns the initial placement.
	changed := tkr.watchPlacementChange(ctx, "backend-a")
	placement, backend := tkr.resolvePlacement(ctx)
	if placement == nil || backend == nil || backend.GetId() != "backend-a" {
		t.Fatalf("initial resolvePlacement = (%v, %v), want backend-a", placement, backend)
	}

	// Ending the first mount for an identical second mount does not trigger a
	// remount or drop placement.
	first.end()
	select {
	case <-changed:
		t.Fatal("watchPlacementChange closed across ended mount with unchanged placement")
	case <-time.After(100 * time.Millisecond):
	}
	placement, backend = tkr.resolvePlacement(ctx)
	if placement == nil || backend == nil || backend.GetId() != "backend-a" {
		t.Fatalf("resolvePlacement after restart = (%v, %v), want backend-a", placement, backend)
	}

	// A later mount that changes the placement closes changed.
	second.end()
	select {
	case <-changed:
	case <-ctx.Done():
		t.Fatal("watchPlacementChange did not fire after placement changed on new mount")
	}
}
