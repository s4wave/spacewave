package provider_spacewave

import (
	"context"

	account_settings "github.com/s4wave/spacewave/core/account/settings"
	"github.com/s4wave/spacewave/core/provider/accountsettings"
	api "github.com/s4wave/spacewave/core/provider/spacewave/api"
	"github.com/s4wave/spacewave/core/sobject"
)

// GetAccountSettingsStore returns the account's shared AccountSettings Store.
func (a *ProviderAccount) GetAccountSettingsStore() *accountsettings.Store {
	return a.accountSettingsStore
}

// accountSettingsCreateTries bounds how often a create starts over because
// another device took back the ID the cloud had reserved.
const accountSettingsCreateTries = 3

// ensureAccountSettingsSharedObject ensures the account settings shared object
// exists in the cloud for this account. The devices of an account share one
// reserved ID, so several may create the object at once: the first to
// initialize it wins and the others use it.
func (a *ProviderAccount) ensureAccountSettingsSharedObject(
	ctx context.Context,
) (*sobject.SharedObjectRef, error) {
	// Fast-path: return an existing READY binding ref snapshot.
	if ref := a.getAccountSettingsBindingRefSnapshot(); ref != nil {
		return ref, nil
	}

	// Create at most once at a time in this process.
	release, err := a.accountSettingsCreate.Lock(ctx)
	if err != nil {
		return nil, err
	}
	defer release()

	// Get a ready cloud session client for the account.
	cli, _, _, err := a.getReadySessionClient(ctx)
	if err != nil {
		return nil, err
	}

	// Ensure the account settings binding exists in the cloud.
	binding, err := cli.EnsureAccountSObjectBinding(ctx, account_settings.BindingPurpose)
	if err != nil {
		return nil, err
	}
	for try := 1; ; try++ {
		// Use the object once an earlier create finished it.
		soID := binding.GetSoId()
		if binding.GetState() == api.AccountSObjectBindingState_ACCOUNT_SOBJECT_BINDING_STATE_READY {
			return a.buildSharedObjectRef(soID), nil
		}

		// Create it, unless another creator already did, and finalize the
		// binding.
		_, err := a.CreateSharedObject(ctx, soID, account_settings.NewSharedObjectMeta(), "", "")
		if err == nil || IsCloudErrorStatus(err, 409) {
			_, err = cli.FinalizeAccountSObjectBinding(ctx, account_settings.BindingPurpose, soID)
		}
		if err == nil {
			a.BumpLocalEpoch()
			return a.buildSharedObjectRef(soID), nil
		}

		// Another device whose create failed deletes the object, and the
		// binding with it. Start over only when that changed the reserved ID.
		if try == accountSettingsCreateTries || ctx.Err() != nil {
			return nil, err
		}
		next, nextErr := cli.EnsureAccountSObjectBinding(ctx, account_settings.BindingPurpose)
		if nextErr != nil || next.GetSoId() == soID {
			return nil, err
		}
		binding = next
	}
}

// GetAccountSettingsRef returns the bound cloud account settings SharedObjectRef.
func (a *ProviderAccount) GetAccountSettingsRef(
	ctx context.Context,
) (*sobject.SharedObjectRef, error) {
	return a.ensureAccountSettingsSharedObject(ctx)
}

func (a *ProviderAccount) getAccountSettingsBindingRefSnapshot() *sobject.SharedObjectRef {
	var ref *sobject.SharedObjectRef
	a.accountBcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		info := a.state.info
		if info == nil {
			return
		}
		for _, binding := range info.GetAccountSobjectBindings() {
			if binding.GetPurpose() != account_settings.BindingPurpose {
				continue
			}
			if binding.GetState() != api.AccountSObjectBindingState_ACCOUNT_SOBJECT_BINDING_STATE_READY {
				return
			}
			ref = a.buildSharedObjectRef(binding.GetSoId())
			return
		}
	})
	return ref
}
