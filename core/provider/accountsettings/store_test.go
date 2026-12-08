package accountsettings_test

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aperturerobotics/controllerbus/controller/resolver"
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
