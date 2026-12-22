package provider_spacewave

import (
	"context"

	"github.com/pkg/errors"
	provider "github.com/s4wave/spacewave/core/provider"
	"github.com/s4wave/spacewave/core/provider/spacewave/accountstatus"
	"github.com/s4wave/spacewave/core/provider/spacewave/clouderror"
	s4wave_provider_spacewave "github.com/s4wave/spacewave/sdk/provider/spacewave"
)

// managedBAsKey is the one key of the managed billing account cache.
const managedBAsKey = "managed"

// InvalidateManagedBAsList invalidates the cached managed billing account list.
func (a *ProviderAccount) InvalidateManagedBAsList() {
	a.accountBcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		a.managedBAs.InvalidateAll()
		broadcast()
	})
}

// GetManagedBAsSnapshot returns cached managed BAs, fetching on cache miss.
func (a *ProviderAccount) GetManagedBAsSnapshot(
	ctx context.Context,
) ([]*s4wave_provider_spacewave.ManagedBillingAccount, error) {
	// Fail at once without a signer, where a fetch would wait for one.
	if _, err := a.GetSessionClient(); err != nil {
		return nil, err
	}

	// Hand out copies of the shared snapshot.
	resp, err := a.managedBAs.Get(ctx, managedBAsKey)
	if err != nil {
		a.handleManagedBAsFetchError(err)
		return nil, err
	}
	return resp.CloneVT().GetAccounts(), nil
}

// fetchManagedBAs reads the billing accounts this caller manages from the cloud.
func (a *ProviderAccount) fetchManagedBAs(ctx context.Context, _ string) (*s4wave_provider_spacewave.ListManagedBillingAccountsResponse, error) {
	// Read the list with the current signer.
	cli, err := a.GetSessionClient()
	if err != nil {
		return nil, err
	}
	data, err := cli.ListManagedBillingAccounts(ctx)
	if err != nil {
		return nil, err
	}

	// Decode it.
	resp := &s4wave_provider_spacewave.ListManagedBillingAccountsResponse{}
	if err := resp.UnmarshalVT(data); err != nil {
		return nil, errors.Wrap(err, "unmarshal managed BA list")
	}
	return resp, nil
}

func (a *ProviderAccount) handleManagedBAsFetchError(err error) {
	if !clouderror.IsUnauth(err) {
		return
	}
	var status provider.ProviderAccountStatus
	a.accountBcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		status = accountstatus.Unauthenticated(a.state.info)
	})
	a.SetAccountStatus(status)
}
