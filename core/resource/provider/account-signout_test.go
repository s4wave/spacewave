package resource_provider

import (
	"context"
	"crypto/rand"
	"testing"
	"time"

	"github.com/aperturerobotics/controllerbus/controller/resolver"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/s4wave/spacewave/bldr/resource"
	resource_client "github.com/s4wave/spacewave/bldr/resource/client"
	resource_server "github.com/s4wave/spacewave/bldr/resource/server"
	"github.com/s4wave/spacewave/core/provider"
	provider_spacewave "github.com/s4wave/spacewave/core/provider/spacewave"
	"github.com/s4wave/spacewave/core/session"
	session_controller "github.com/s4wave/spacewave/core/session/controller"
	bifrost_crypto "github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/peer"
	s4wave_provider "github.com/s4wave/spacewave/sdk/provider"
	"github.com/s4wave/spacewave/testbed"
	"github.com/sirupsen/logrus"
)

// TestAccessProviderAccountClosesOnSignOut verifies that an account Resource
// opened through AccessProviderAccount closes when its account signs out,
// releasing its EntityKeyStoreRef so the entity key store scrubs immediately
// while the client still holds the Resource reference.
func TestAccessProviderAccountClosesOnSignOut(t *testing.T) {
	// Start the Session controller, Spacewave provider, and Resource client stack.
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	t.Cleanup(cancel)
	const accountID = "test-signout-account"
	ctrl, swProv, provSvc, resClient := newTestAccountSignOutEnv(ctx, t)

	// Generate an entity key, unlock it, and register a signed-in Session.
	priv, _, err := bifrost_crypto.GenerateEd25519Key(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := peer.IDFromPrivateKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	bootstrap := swProv.RetainEntityKeyBootstrap(accountID, priv, pid)
	sessRef := &session.SessionRef{
		ProviderResourceRef: &provider.ProviderResourceRef{
			Id:                "session-1",
			ProviderId:        "spacewave",
			ProviderAccountId: accountID,
		},
	}
	if _, err := ctrl.RegisterSession(ctx, sessRef, nil); err != nil {
		bootstrap.Release()
		t.Fatal(err)
	}

	// Open an account Resource through AccessProviderAccount and keep it held.
	resp, err := provSvc.AccessProviderAccount(ctx, &s4wave_provider.AccessProviderAccountRequest{
		AccountId: accountID,
	})
	if err != nil {
		bootstrap.Release()
		t.Fatal(err)
	}
	accRef := resClient.CreateResourceReference(resp.GetResourceId())
	t.Cleanup(accRef.Release)
	bootstrap.Release()

	// Confirm the entity key store holds the unlocked key before sign-out.
	store := swProv.GetEntityKeyStore(accountID)
	if got := store.GetUnlockedCount(); got != 1 {
		t.Fatalf("unlocked key count before sign-out = %d, want 1", got)
	}

	// Sign the account out while the client still holds accRef.
	if err := ctrl.DeleteSession(ctx, sessRef); err != nil {
		t.Fatal(err)
	}

	// The account Resource must close and the store must scrub well before the 30s grace.
	scrubCtx, cancelScrub := context.WithTimeout(ctx, 2*time.Second)
	defer cancelScrub()
	for {
		count, ch := store.WatchUnlockedCount()
		if count == 0 {
			break
		}
		select {
		case <-ch:
		case <-scrubCtx.Done():
			t.Fatalf("entity key store still holds %d keys after sign-out while client holds account resource", count)
		}
	}
}

// TestAccessProviderAccountSignOutPreservesReloginBootstrapKey verifies that
// signing out while an account Resource is open releases that Resource's ref
// without scrubbing a concurrent re-login's bootstrap ref.
func TestAccessProviderAccountSignOutPreservesReloginBootstrapKey(t *testing.T) {
	// Start the Session controller, Spacewave provider, and Resource client stack.
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	t.Cleanup(cancel)
	const accountID = "test-relogin-account"
	ctrl, swProv, provSvc, resClient := newTestAccountSignOutEnv(ctx, t)

	// Unlock an entity key and register a signed-in Session.
	priv, _, err := bifrost_crypto.GenerateEd25519Key(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := peer.IDFromPrivateKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	bootstrap := swProv.RetainEntityKeyBootstrap(accountID, priv, pid)
	sessRef := &session.SessionRef{
		ProviderResourceRef: &provider.ProviderResourceRef{
			Id:                "session-1",
			ProviderId:        "spacewave",
			ProviderAccountId: accountID,
		},
	}
	if _, err := ctrl.RegisterSession(ctx, sessRef, nil); err != nil {
		bootstrap.Release()
		t.Fatal(err)
	}

	// Open an account Resource and keep it held across sign-out.
	resp, err := provSvc.AccessProviderAccount(ctx, &s4wave_provider.AccessProviderAccountRequest{
		AccountId: accountID,
	})
	if err != nil {
		bootstrap.Release()
		t.Fatal(err)
	}
	accRef := resClient.CreateResourceReference(resp.GetResourceId())
	t.Cleanup(accRef.Release)
	bootstrap.Release()

	// Take a re-login bootstrap ref, then sign the old session out.
	store := swProv.GetEntityKeyStore(accountID)
	relogin := swProv.RetainEntityKeyBootstrap(accountID, priv, pid)
	_, scrubbed := store.WatchUnlockedCount()
	if err := ctrl.DeleteSession(ctx, sessRef); err != nil {
		relogin.Release()
		t.Fatal(err)
	}

	// Wait for the server to close accRef while verifying the bootstrap key stays unlocked.
	revokeCtx, cancelRevoke := context.WithTimeout(ctx, 2*time.Second)
	defer cancelRevoke()
	select {
	case <-accRef.Done():
	case <-scrubbed:
		relogin.Release()
		t.Fatal("sign-out scrubbed a concurrent re-login bootstrap key")
	case <-revokeCtx.Done():
		relogin.Release()
		t.Fatal("account resource was not closed after sign-out")
	}
	if !accRef.ReleasedByServer() {
		relogin.Release()
		t.Fatalf("expected server-initiated release of account resource, got reason %v", accRef.ReleaseReason())
	}
	if got := store.GetUnlockedCount(); got != 1 {
		relogin.Release()
		t.Fatalf("unlocked key count while re-login ref is held = %d, want 1", got)
	}

	// The provider drops its signed-in hold from its own session-list watcher,
	// which may run after accRef closes, so the re-login ref is not always the
	// last one. Whichever ReleaseAndScrub is last scrubs at once, so the count
	// reaches 0 well inside the store's 30s grace.
	relogin.ReleaseAndScrub()
	scrubCtx, cancelScrub := context.WithTimeout(ctx, 2*time.Second)
	defer cancelScrub()
	for {
		got, changed := store.WatchUnlockedCount()
		if got == 0 {
			break
		}
		select {
		case <-changed:
		case <-scrubCtx.Done():
			t.Fatalf("unlocked key count after releasing re-login ref = %d, want 0", got)
		}
	}
}

// newTestAccountSignOutEnv starts an in-memory testbed with the Session
// controller, Spacewave provider, and a Resource client wired to ProviderResource.
func newTestAccountSignOutEnv(
	ctx context.Context,
	t *testing.T,
) (session.SessionController, *provider_spacewave.Provider, s4wave_provider.SRPCProviderResourceServiceClient, *resource_client.Client) {
	t.Helper()
	ctrl, swProv, rootClient, resClient := newTestSpacewaveResourceEnv(ctx, t, "")
	return ctrl, swProv, s4wave_provider.NewSRPCProviderResourceServiceClient(rootClient), resClient
}

// newTestSpacewaveResourceEnv starts a testbed-backed Session controller and
// Spacewave provider whose cloud is endpoint, and serves the provider's
// Resource services to the returned root client over a Resource client pipe.
func newTestSpacewaveResourceEnv(
	ctx context.Context,
	t *testing.T,
	endpoint string,
) (session.SessionController, *provider_spacewave.Provider, srpc.Client, *resource_client.Client) {
	// Start the in-memory testbed and register the Session and Spacewave factories.
	t.Helper()
	tb, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)
	tb.StaticResolver.AddFactory(session_controller.NewFactory(tb.Bus))
	tb.StaticResolver.AddFactory(provider_spacewave.NewFactory(tb.Bus))

	// Load the Session controller and Spacewave provider on the testbed bus.
	_, sessLoadRef, err := tb.Bus.AddDirective(ctx, resolver.NewLoadControllerWithConfig(&session_controller.Config{
		VolumeId: tb.Volume.GetID(),
	}), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(sessLoadRef.Release)
	_, provLoadRef, err := tb.Bus.AddDirective(ctx, resolver.NewLoadControllerWithConfig(&provider_spacewave.Config{
		ProviderId: "spacewave",
		Endpoint:   endpoint,
	}), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(provLoadRef.Release)

	// Look up the running Session controller and Spacewave provider.
	ctrl, ctrlRef, err := session.ExLookupSessionController(ctx, tb.Bus, "", false, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(ctrlRef.Release)
	provIface, provRef, err := provider.ExLookupProvider(ctx, tb.Bus, "spacewave", false, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(provRef.Release)
	swProv, ok := provIface.(*provider_spacewave.Provider)
	if !ok {
		t.Fatalf("unexpected provider type %T", provIface)
	}

	// Serve ProviderResource over an in-memory Resource server and client pipe.
	le := logrus.New().WithField("test", t.Name())
	provRes := NewProviderResource(le, tb.Bus, swProv)
	t.Cleanup(provRes.Release)
	mux := srpc.NewMux()
	if err := resource_server.NewResourceServer(provRes.GetMux(), "").Register(mux); err != nil {
		t.Fatal(err)
	}
	resClient, err := resource_client.NewClient(ctx, resource.NewSRPCResourceServiceClient(srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(mux)))))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(resClient.Release)

	// Open the root Resource, which carries the provider's services.
	rootRef := resClient.AccessRootResource()
	t.Cleanup(rootRef.Release)
	rootClient, err := rootRef.GetClient()
	if err != nil {
		t.Fatal(err)
	}
	return ctrl, swProv, rootClient, resClient
}
