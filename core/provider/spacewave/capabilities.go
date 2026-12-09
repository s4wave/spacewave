package provider_spacewave

import (
	"cmp"
	"context"
	"slices"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/provider"
	api "github.com/s4wave/spacewave/core/provider/spacewave/api"
	"github.com/s4wave/spacewave/net/crypto"
	s4wave_provider_spacewave "github.com/s4wave/spacewave/sdk/provider/spacewave"
)

// GetProviderCapabilities reports the hosted features supported by Spacewave Cloud.
func (a *ProviderAccount) GetProviderCapabilities() *provider.ProviderCapabilities {
	return &provider.ProviderCapabilities{
		HasHostedBilling:     true,
		HasOrganizations:     true,
		HasEmailAuth:         true,
		HasHostedRelay:       true,
		HasPublicReadHosting: true,
	}
}

// PopulateSessionInfo returns the verified Spacewave Cloud username for this
// account.
func (a *ProviderAccount) PopulateSessionInfo(ctx context.Context) (string, string, error) {
	state, err := a.GetAccountState(ctx)
	if err != nil {
		return "", "", errors.Wrap(err, "get account state")
	}
	return state.GetEntityId(), "", nil
}

// LeaveSpace relinquishes native participation in a cloud Space.
func (a *ProviderAccount) LeaveSpace(ctx context.Context, _ crypto.PrivKey, soID, successorPeerID string) error {
	return a.LeaveSharedObject(ctx, soID, successorPeerID)
}

// RenameSharedObject updates the Space display name on Spacewave Cloud.
func (a *ProviderAccount) RenameSharedObject(ctx context.Context, soID, displayName string, _ []byte) error {
	_, err := a.UpdateSharedObjectMetadata(ctx, soID, &api.SpaceMetadataResponse{DisplayName: displayName})
	return err
}

// ResolveJoinRequest grants or refuses the pending join request of peerID in
// the Space's cloud mailbox. A grant accepts the newest entry and rejects
// earlier ones; a refusal rejects them all.
func (a *ProviderAccount) ResolveJoinRequest(ctx context.Context, spaceID, peerID string, grant bool) error {
	// Collect the peer's pending mailbox entries.
	entries, err := a.GetPendingMailboxEntriesCached(ctx, spaceID)
	if err != nil {
		return err
	}
	entries = slices.DeleteFunc(slices.Clone(entries), func(entry *s4wave_provider_spacewave.MailboxEntryInfo) bool {
		return entry.GetPeerId() != peerID
	})
	if len(entries) == 0 {
		return errors.New("no pending join request from peer")
	}

	// Decide each entry, accepting only the newest on a grant.
	newest := slices.MaxFunc(entries, func(x, y *s4wave_provider_spacewave.MailboxEntryInfo) int {
		return cmp.Compare(x.GetId(), y.GetId())
	})
	for _, entry := range entries {
		accept := grant && entry == newest
		if err := a.ProcessMailboxEntry(ctx, spaceID, entry.GetId(), accept); err != nil {
			return err
		}
	}
	return nil
}

// AccountSessionObjectStoreID returns the object store ID holding this
// account's session keys.
func (a *ProviderAccount) AccountSessionObjectStoreID() string {
	return SessionObjectStoreID(a.accountID)
}

// _ verifies the provider capability contracts.
var (
	_ provider.CapabilitiesProvider        = (*ProviderAccount)(nil)
	_ provider.SessionInfoProvider         = (*ProviderAccount)(nil)
	_ provider.SpaceLeaveProvider          = (*ProviderAccount)(nil)
	_ provider.SpaceRenameProvider         = (*ProviderAccount)(nil)
	_ provider.JoinRequestResolver         = (*ProviderAccount)(nil)
	_ provider.AccountSessionStoreProvider = (*ProviderAccount)(nil)
	_ provider.DirectP2PPolicyProvider     = (*Session)(nil)
)
