package provider_local

import (
	"context"
	"testing"
	"time"

	"github.com/pkg/errors"
	account_settings "github.com/s4wave/spacewave/core/account/settings"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/db/block"
)

// TestPlacedStoreKeepsQueueAcrossSettingsRestart restarts the account settings
// under a placed store that holds a write for upload. The store keeps the
// write's marker and the record of its completed backfill, so it does not report
// the write as uploaded, and it still follows a later change of the settings.
func TestPlacedStoreKeepsQueueAcrossSettingsRestart(t *testing.T) {
	// Bound the restarts.
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	// Hold writes for an hour, and queue one.
	p := setupPlacedStore(ctx, t)
	p.place(ctx, t, &account_settings.BlockStoreCache{SettleSeconds: 3600, SkipBackfill: true})
	bs := p.waitUpload(ctx, t, func(status UploadStatus) bool {
		return status.Policy.Settle == time.Hour && status.Pending == 0
	})
	if _, _, err := bs.PutBlock(ctx, []byte("held block"), &block.PutOpts{RefsKnown: true}); err != nil {
		t.Fatal(err)
	}
	ref, err := p.acc.GetAccountSettingsRef(ctx)
	if err != nil {
		t.Fatal(err)
	}

	// Restart the settings, then change them, so the store has read the new
	// mount once it shows the change.
	for i := range 3 {
		p.acc.restartSharedObject(ref.GetProviderResourceRef().GetId(), nil)
		p.place(ctx, t, &account_settings.BlockStoreCache{SettleSeconds: uint32(7200 + i), SkipBackfill: true}) //nolint:gosec // small.
		now := p.waitUpload(ctx, t, func(status UploadStatus) bool {
			if !status.Enabled || status.Pending != 1 || status.Target != p.backendID {
				t.Fatalf("restart %d changed the upload queue: %+v", i, status.Status)
			}
			return status.Policy.Settle == time.Duration(7200+i)*time.Second
		})
		if now != bs {
			t.Fatal("the settings restart remounted the store")
		}
		if uploaded, err := now.UploadedBefore(ctx, time.Now()); err != nil || uploaded {
			t.Fatalf("restart %d: the held write counts as uploaded: %v, %v", i, uploaded, err)
		}
	}
}

// TestSettingsWatchOutlivesFailedRemount fails a remount of the account
// settings. The placed store stays mounted with its upload queue, the watch of
// the account's sessions keeps running, since the transport ends with it, and
// both follow a change made once a later mount succeeds.
func TestSettingsWatchOutlivesFailedRemount(t *testing.T) {
	// Queue a write in a placed store.
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	p := setupPlacedStore(ctx, t)
	p.place(ctx, t, &account_settings.BlockStoreCache{SettleSeconds: 3600, SkipBackfill: true})
	bs := p.waitUpload(ctx, t, func(status UploadStatus) bool {
		return status.Policy.Settle == time.Hour && status.Pending == 0
	})
	if _, _, err := bs.PutBlock(ctx, []byte("held block"), &block.PutOpts{RefsKnown: true}); err != nil {
		t.Fatal(err)
	}

	// Watch the account's sessions as its transport does.
	changes, ended := make(chan struct{}, 64), make(chan error, 1)
	go func() {
		ended <- p.acc.watchAccountSessions(ctx, func() { changes <- struct{}{} })
	}()
	waitChange := func() {
		t.Helper()
		select {
		case <-changes:
		case err := <-ended:
			t.Fatalf("the session watch ended: %v", err)
		}
	}
	waitChange()

	// Put a failed run in place of the settings' mount.
	ref, err := p.acc.GetAccountSettingsRef(ctx)
	if err != nil {
		t.Fatal(err)
	}
	id := ref.GetProviderResourceRef().GetId()
	tkrRef, tkr, _ := p.acc.sobjects.AddKeyRef(id)
	defer tkrRef.Release()
	for i := range 3 {
		run, err := tkr.res.start(ctx)
		if err != nil {
			t.Fatal(err)
		}
		mountErr := errors.New("mount failed")
		run.publish(sobject.BuildSharedObjectHealthFromError(
			sobject.SharedObjectHealthLayer_SHARED_OBJECT_HEALTH_LAYER_SHARED_OBJECT, mountErr,
		), nil, mountErr)

		// Give both watchers time to meet the failure.
		select {
		case err := <-ended:
			t.Fatalf("the failed mount ended the session watch: %v", err)
		case <-time.After(100 * time.Millisecond):
		}

		// Mount again, change the settings, and see both follow.
		for len(changes) != 0 {
			<-changes
		}
		p.acc.restartSharedObject(id, nil)
		waitChange()
		p.place(ctx, t, &account_settings.BlockStoreCache{SettleSeconds: uint32(7200 + i), SkipBackfill: true}) //nolint:gosec // small.
		now := p.waitUpload(ctx, t, func(status UploadStatus) bool {
			if !status.Enabled || status.Pending != 1 || status.Target != p.backendID {
				t.Fatalf("failure %d changed the upload queue: %+v", i, status.Status)
			}
			return status.Policy.Settle == time.Duration(7200+i)*time.Second
		})
		if now != bs {
			t.Fatal("the failed settings mount remounted the store")
		}
	}
}

// TestAccountSettingsStoreFollowsRestartWithoutEmptyFlash restarts the account
// settings mount while accountSettingsStore watches it and verifies that
// neither Watch nor Read flashes empty settings and that later commits still
// arrive.
func TestAccountSettingsStoreFollowsRestartWithoutEmptyFlash(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	_, _, acc, _, release := setupProviderAndSessionInternal(ctx, t)
	defer release()

	// Populate a non-empty display name before starting the watch.
	store := acc.accountSettingsStore
	if _, err := store.Commit(ctx, &account_settings.AccountSettingsOp{
		Op: &account_settings.AccountSettingsOp_UpdateDisplayName{
			UpdateDisplayName: &account_settings.UpdateDisplayNameOp{DisplayName: "Initial"},
		},
	}); err != nil {
		t.Fatal(err)
	}

	watchCtx, watchCancel := context.WithCancel(ctx)
	defer watchCancel()
	seenCh := make(chan string, 16)
	errCh := make(chan error, 1)
	go func() {
		errCh <- store.Watch(watchCtx, func(settings *account_settings.AccountSettings, _ uint64) error {
			seenCh <- settings.GetDisplayName()
			return nil
		})
	}()

	waitName := func(want string) {
		t.Helper()
		for {
			select {
			case name := <-seenCh:
				if name == "" {
					t.Fatal("accountSettingsStore flashed empty settings across mount restart")
				}
				if name == want {
					return
				}
			case err := <-errCh:
				t.Fatalf("accountSettingsStore watch ended waiting for %q: %v", want, err)
			case <-ctx.Done():
				t.Fatalf("timed out waiting for %q: %v", want, ctx.Err())
			}
		}
	}
	waitName("Initial")

	ref, err := acc.GetAccountSettingsRef(ctx)
	if err != nil {
		t.Fatal(err)
	}
	id := ref.GetProviderResourceRef().GetId()
	for i := range 3 {
		acc.restartSharedObject(id, nil)
		readSettings, _, err := store.Read(ctx)
		if err != nil {
			t.Fatalf("restart %d Read error: %v", i, err)
		}
		if readSettings.GetDisplayName() == "" {
			t.Fatalf("restart %d Read returned empty settings", i)
		}
		nextName := "After-" + string(rune('A'+i))
		if _, err := store.Commit(ctx, &account_settings.AccountSettingsOp{
			Op: &account_settings.AccountSettingsOp_UpdateDisplayName{
				UpdateDisplayName: &account_settings.UpdateDisplayNameOp{DisplayName: nextName},
			},
		}); err != nil {
			t.Fatalf("restart %d Commit error: %v", i, err)
		}
		waitName(nextName)
	}
}
