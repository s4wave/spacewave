package provider_local

import (
	"context"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/provider"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/net/crypto"
)

// GetProviderCapabilities reports the hosted features supported by the local
// provider (none; all core features are local-first and provider-agnostic).
func (a *ProviderAccount) GetProviderCapabilities() *provider.ProviderCapabilities {
	return &provider.ProviderCapabilities{}
}

// PopulateSessionInfo returns the local account's volume peer ID as the
// signing peer ID for every session of this account.
func (a *ProviderAccount) PopulateSessionInfo(ctx context.Context) (string, string, error) {
	storagePeer, err := a.GetVolume().GetPeer(ctx, true)
	if err != nil {
		return "", "", errors.Wrap(err, "get storage peer")
	}
	return "", storagePeer.GetPeerID().String(), nil
}

// LeaveSpace relinquishes native participation in a local Space.
func (a *ProviderAccount) LeaveSpace(ctx context.Context, sessionKey crypto.PrivKey, soID, successorPeerID string) error {
	return a.LeaveSharedObject(ctx, sessionKey, soID, successorPeerID)
}

// RenameSharedObject updates the encoded Space metadata on the local account.
func (a *ProviderAccount) RenameSharedObject(ctx context.Context, soID, _ string, encodedMeta []byte) error {
	meta := &sobject.SharedObjectMeta{}
	if err := meta.UnmarshalVT(encodedMeta); err != nil {
		return errors.Wrap(err, "unmarshal shared object metadata")
	}
	return a.UpdateSharedObjectMeta(ctx, soID, meta)
}

// AccountSessionObjectStoreID returns the object store ID holding this
// account's session keys.
func (a *ProviderAccount) AccountSessionObjectStoreID() string {
	return SessionObjectStoreID(a.GetProviderID(), a.GetAccountID())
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
