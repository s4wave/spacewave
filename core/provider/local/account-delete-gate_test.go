package provider_local

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/aperturerobotics/controllerbus/controller/resolver"
	storage_inmem "github.com/s4wave/spacewave/bldr/storage/inmem"
	"github.com/s4wave/spacewave/core/session"
	session_controller "github.com/s4wave/spacewave/core/session/controller"
	"github.com/s4wave/spacewave/testbed"
)

// TestTrackerRestartKeepsDeletedVolumeGone holds a reference to an account
// taken before its delete started, deletes its volume, and restarts its
// tracker: the restart must refuse to open the volume, which would recreate
// it, and a new access must be refused too. Once the delete finishes, a new
// access must rerun the tracker.
func TestTrackerRestartKeepsDeletedVolumeGone(t *testing.T) {
	// Open a local account and session over a storage the test can inspect.
	ctx := t.Context()
	st := storage_inmem.NewInmemStorage("default")
	tb, sessRef, account, _, release := setupProviderAndSessionOn(ctx, t, []testbed.Option{testbed.WithStorages(st)})
	t.Cleanup(release)
	p := account.t.p
	accountID := sessRef.GetProviderResourceRef().GetProviderAccountId()
	volumeID := StorageVolumeID(p.info.GetProviderId(), accountID)
	if !st.HasVolume(volumeID) {
		t.Fatal("account volume missing after the open")
	}

	// List the session and mark it DELETING while the reference is held.
	tb.StaticResolver.AddFactory(session_controller.NewFactory(tb.Bus))
	_, ctrlRef, err := tb.Bus.AddDirective(ctx, resolver.NewLoadControllerWithConfig(&session_controller.Config{VolumeId: tb.EngineVolumeID}), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(ctrlRef.Release)
	sessCtrl, lookupRef, err := session.ExLookupSessionController(ctx, tb.Bus, "", false, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(lookupRef.Release)
	if _, err := sessCtrl.RegisterSession(ctx, sessRef, nil); err != nil {
		t.Fatal(err)
	}
	if err := sessCtrl.SetSessionState(ctx, []*session.SessionRef{sessRef}, session.SessionListState_SESSION_LIST_STATE_DELETING); err != nil {
		t.Fatal(err)
	}

	// Delete the volume, as the account delete does, and restart the tracker.
	if err := st.DeleteVolume(ctx, volumeID); err != nil {
		t.Fatal(err)
	}
	tkrRef, tkr, _ := p.accountRc.AddKeyRef(accountID)
	defer tkrRef.Release()
	tkr.refusal.SetValue(nil)
	p.accountRc.RestartRoutine(accountID)

	// The restarted tracker refuses, and the volume stays gone.
	wctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	refusal, err := tkr.refusal.WaitValue(wctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !errors.Is(refusal, session.ErrAccountDeleting) {
		t.Fatalf("tracker refusal %v, want ErrAccountDeleting", refusal)
	}
	if st.HasVolume(volumeID) {
		t.Fatal("tracker restart recreated the deleted volume")
	}

	// A new access is refused before it takes a reference.
	if _, _, err := p.AccessProviderAccount(ctx, accountID, nil); !errors.Is(err, session.ErrAccountDeleting) {
		t.Fatalf("account access returned %v, want ErrAccountDeleting", err)
	}

	// Once the delete removes the entry, an access reruns the tracker even
	// though the old reference still holds its key. The local account's key
	// went with its volume, so the rerun refuses to open it for that reason.
	if err := sessCtrl.DeleteSession(ctx, sessRef); err != nil {
		t.Fatal(err)
	}
	actx, acancel := context.WithTimeout(ctx, 10*time.Second)
	defer acancel()
	_, accRelease, err := p.AccessProviderAccount(actx, accountID, nil)
	if err == nil {
		accRelease()
	}
	if errors.Is(err, session.ErrAccountDeleting) || actx.Err() != nil {
		t.Fatalf("account access after the delete returned %v, want the tracker to rerun", err)
	}
	t.Logf("account access after the delete: %v", err)
}
