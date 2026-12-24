package provider_local_test

import (
	"context"
	"errors"
	"io"
	"testing"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/controller/resolver"
	"github.com/aperturerobotics/util/ccontainer"
	account_settings "github.com/s4wave/spacewave/core/account/settings"
	"github.com/s4wave/spacewave/core/provider"
	provider_local "github.com/s4wave/spacewave/core/provider/local"
	"github.com/s4wave/spacewave/core/session"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/testbed"
)

// setupProviderAndSession creates a testbed with a local provider, account, and session.
// Optional trailing arguments set the standalone signaling URL and signing namespace.
func setupProviderAndSession(ctx context.Context, t *testing.T, signalingURL ...string) (
	*testbed.Testbed,
	*session.SessionRef,
	*provider_local.ProviderAccount,
	*provider_local.Session,
	func(),
) {
	t.Helper()
	conf := &provider_local.Config{}
	if len(signalingURL) != 0 {
		conf.SignalingUrl = signalingURL[0]
	}
	if len(signalingURL) > 1 {
		conf.SignalingEnvPrefix = signalingURL[1]
	}
	return setupConfiguredProvider(ctx, t, conf)
}

// setupConfiguredProvider creates a testbed with an account and session of a
// local provider that runs provCfg, whose provider, peer and storage IDs it sets.
func setupConfiguredProvider(ctx context.Context, t *testing.T, provCfg *provider_local.Config) (
	*testbed.Testbed,
	*session.SessionRef,
	*provider_local.ProviderAccount,
	*provider_local.Session,
	func(),
) {
	// Start the testbed.
	t.Helper()
	tb, err := testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}

	// Load the local provider on the testbed volume.
	providerID := "local"
	provCfg.ProviderId = providerID
	provCfg.PeerId = tb.Volume.GetPeerID().String()
	provCfg.StorageId = tb.StorageID
	tb.StaticResolver.AddFactory(provider_local.NewFactory(tb.Bus))
	_, provCtrlRef, err := tb.Bus.AddDirective(ctx, resolver.NewLoadControllerWithConfig(provCfg), nil)
	if err != nil {
		tb.Release()
		t.Fatal(err)
	}

	// Look up the running provider.
	prov, provRef, err := provider.ExLookupProvider(ctx, tb.Bus, providerID, false, nil)
	if err != nil {
		provCtrlRef.Release()
		tb.Release()
		t.Fatal(err)
	}

	// Create an account and its Session.
	localProv := prov.(*provider_local.Provider)
	sessRef, err := localProv.CreateLocalAccountAndSession(ctx, "")
	if err != nil {
		provRef.Release()
		provCtrlRef.Release()
		tb.Release()
		t.Fatal(err)
	}

	// Mount the account.
	accountID := sessRef.GetProviderResourceRef().GetProviderAccountId()
	accIface, accRel, err := localProv.AccessProviderAccount(ctx, accountID, nil)
	if err != nil {
		provRef.Release()
		provCtrlRef.Release()
		tb.Release()
		t.Fatal(err)
	}
	acc := accIface.(*provider_local.ProviderAccount)

	// Mount the Session.
	sess, sessRelease, err := acc.MountSession(ctx, sessRef, nil)
	if err != nil {
		accRel()
		provRef.Release()
		provCtrlRef.Release()
		tb.Release()
		t.Fatal(err)
	}
	localSess := sess.(*provider_local.Session)

	// Return a release of everything acquired.
	release := func() {
		// Release in reverse order of acquisition.
		sessRelease()
		accRel()
		provRef.Release()
		provCtrlRef.Release()
		tb.Release()
	}
	return tb, sessRef, acc, localSess, release
}

// setupPeerAccount creates a second account and Session on the provider of
// tb. Sessions of one provider reach each other over its native network.
func setupPeerAccount(ctx context.Context, t *testing.T, tb *testbed.Testbed) (*provider_local.ProviderAccount, *provider_local.Session) {
	// Look up the native provider that hosts both accounts.
	t.Helper()
	prov, provRef, err := provider.ExLookupProvider(ctx, tb.Bus, "local", false, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(provRef.Release)
	localProv := prov.(*provider_local.Provider)

	// Create and mount the account.
	sessRef, err := localProv.CreateLocalAccountAndSession(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	acc, releaseAcc, err := localProv.AccessProviderAccount(ctx, sessRef.GetProviderResourceRef().GetProviderAccountId(), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(releaseAcc)
	account := acc.(*provider_local.ProviderAccount)

	// Mount its Session.
	sess, releaseSess, err := account.MountSession(ctx, sessRef, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(releaseSess)
	return account, sess.(*provider_local.Session)
}

// mountAccountSettingsSO mounts the account settings SO via the bus.
func mountAccountSettingsSO(ctx context.Context, t *testing.T, b bus.Bus, accountID string) (sobject.SharedObject, func()) {
	// Look up the provider.
	t.Helper()
	prov, provRef, err := provider.ExLookupProvider(ctx, b, "local", false, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer provRef.Release()

	// Resolve the account's settings object.
	accIface, accRel, err := prov.(*provider_local.Provider).AccessProviderAccount(ctx, accountID, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer accRel()
	ref, err := accIface.(*provider_local.ProviderAccount).GetAccountSettingsRef(ctx)
	if err != nil {
		t.Fatal(err)
	}

	// Mount it through the bus.
	so, mountRef, err := sobject.ExMountSharedObject(ctx, b, ref, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	return so, func() { mountRef.Release() }
}

// waitPairedDevice waits until the account settings of so list peerID as a
// paired device.
func waitPairedDevice(ctx context.Context, t *testing.T, so sobject.SharedObject, peerID string) {
	// Watch the settings state.
	t.Helper()
	stateCtr, relStateCtr, err := so.AccessSharedObjectState(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer relStateCtr()

	// Stop at the first snapshot that lists the device.
	err = ccontainer.WatchChanges(
		ctx,
		nil,
		stateCtr,
		func(snap sobject.SharedObjectStateSnapshot) error {
			settings, err := account_settings.ReadSnapshot(ctx, snap)
			if err != nil {
				return err
			}
			for _, d := range settings.GetPairedDevices() {
				if d.GetPeerId() == peerID {
					return io.EOF
				}
			}
			return nil
		},
		nil,
	)
	if err != nil && !errors.Is(err, io.EOF) {
		t.Fatal(err)
	}
}
