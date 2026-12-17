package provider_local_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/aperturerobotics/controllerbus/controller/resolver"
	"github.com/s4wave/spacewave/core/provider"
	provider_local "github.com/s4wave/spacewave/core/provider/local"
	"github.com/s4wave/spacewave/db/volume"
	"github.com/s4wave/spacewave/testbed"
)

// TestReopenRegisteredAccountRefusesMissingPeerKey verifies that opening an
// account through AccessProviderAccount refuses with volume.ErrPeerKeyMissing
// when no peer key is stored instead of generating a new identity, while
// CreateLocalAccountAndSession generates and persists the key for later opens.
func TestReopenRegisteredAccountRefusesMissingPeerKey(t *testing.T) {
	// Start a testbed with a local provider.
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	tb, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Release()
	tb.StaticResolver.AddFactory(provider_local.NewFactory(tb.Bus))
	_, provCtrlRef, err := tb.Bus.AddDirective(ctx, resolver.NewLoadControllerWithConfig(&provider_local.Config{
		ProviderId: "local",
		PeerId:     tb.Volume.GetPeerID().String(),
		StorageId:  tb.StorageID,
	}), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer provCtrlRef.Release()
	prov, provRef, err := provider.ExLookupProvider(ctx, tb.Bus, "local", false, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer provRef.Release()
	localProv := prov.(*provider_local.Provider)

	// Reopening an account whose store has no peer key must refuse promptly
	// without generating a key, including on a repeated attempt.
	for attempt := range 2 {
		openCtx, openCancel := context.WithTimeout(ctx, 5*time.Second)
		_, rel, err := localProv.AccessProviderAccount(openCtx, "missing-registered-account", nil)
		openCancel()
		if err == nil {
			rel()
			t.Fatalf("attempt %d: expected ErrPeerKeyMissing, got nil", attempt+1)
		}
		if !errors.Is(err, volume.ErrPeerKeyMissing) {
			t.Fatalf("attempt %d: expected ErrPeerKeyMissing, got %v", attempt+1, err)
		}
	}

	// Creating a new local account generates and persists its peer key, and
	// later opens through AccessProviderAccount succeed with the same peer ID.
	sessRef, err := localProv.CreateLocalAccountAndSession(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	accountID := sessRef.GetProviderResourceRef().GetProviderAccountId()
	acc1, rel1, err := localProv.AccessProviderAccount(ctx, accountID, nil)
	if err != nil {
		t.Fatalf("first AccessProviderAccount after create: %v", err)
	}
	peer1 := acc1.(*provider_local.ProviderAccount).GetVolume().GetPeerID()
	rel1()

	acc2, rel2, err := localProv.AccessProviderAccount(ctx, accountID, nil)
	if err != nil {
		t.Fatalf("second AccessProviderAccount after release: %v", err)
	}
	defer rel2()
	peer2 := acc2.(*provider_local.ProviderAccount).GetVolume().GetPeerID()
	if peer1 != peer2 {
		t.Fatalf("peer ID changed across reopen: %s != %s", peer1, peer2)
	}
}
