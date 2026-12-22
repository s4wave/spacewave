package provider_spacewave

import (
	"context"

	"github.com/pkg/errors"
	api "github.com/s4wave/spacewave/core/provider/spacewave/api"
)

// billingSnapshot is one billing account's state and usage.
type billingSnapshot struct {
	// state is the billing account's subscription state.
	state *api.BillingStateResponse
	// usage is the billing account's metered usage.
	usage *api.BillingUsageResponse
}

// InvalidateBillingSnapshot invalidates the cached snapshot of one billing
// account, or of every one when baID is empty.
func (a *ProviderAccount) InvalidateBillingSnapshot(baID string) {
	a.accountBcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		if baID == "" {
			a.billing.InvalidateAll()
		} else {
			a.billing.Invalidate(baID)
		}
		broadcast()
	})
}

// GetBillingSnapshot returns cached billing state and usage, fetching on cache miss.
func (a *ProviderAccount) GetBillingSnapshot(
	ctx context.Context,
	baID string,
) (*api.BillingStateResponse, *api.BillingUsageResponse, error) {
	// Fail at once without a signer, where a fetch would wait for one.
	if baID == "" {
		return nil, nil, errors.New("billing account id is required")
	}
	if _, err := a.GetSessionClient(); err != nil {
		return nil, nil, err
	}

	// Hand out copies of the shared snapshot.
	snap, err := a.billing.Get(ctx, baID)
	if err != nil {
		return nil, nil, err
	}
	return snap.state.CloneVT(), snap.usage.CloneVT(), nil
}

// fetchBillingSnapshot reads one billing account's state and usage from the cloud.
func (a *ProviderAccount) fetchBillingSnapshot(ctx context.Context, baID string) (*billingSnapshot, error) {
	// Read the state with the current signer.
	cli, err := a.GetSessionClient()
	if err != nil {
		return nil, err
	}
	data, err := cli.GetBillingState(ctx, baID)
	if err != nil {
		return nil, err
	}
	snap := &billingSnapshot{state: &api.BillingStateResponse{}, usage: &api.BillingUsageResponse{}}
	if err := snap.state.UnmarshalVT(data); err != nil {
		return nil, errors.Wrap(err, "unmarshal billing state")
	}

	// Read the usage.
	data, err = cli.GetBillingUsage(ctx, baID)
	if err != nil {
		return nil, err
	}
	if err := snap.usage.UnmarshalVT(data); err != nil {
		return nil, errors.Wrap(err, "unmarshal billing usage")
	}
	return snap, nil
}
