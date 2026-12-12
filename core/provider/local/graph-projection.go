package provider_local

import (
	"context"
	"time"

	account_settings "github.com/s4wave/spacewave/core/account/settings"
	provider_graph "github.com/s4wave/spacewave/core/provider/graph"
	"github.com/s4wave/spacewave/db/world"
)

// BuildGraphSnapshot reads the account's shared AccountSettings snapshot and
// builds a secret-free provider_graph.Snapshot matching spacewave-cloud's
// WORLD-GRAPH.md topology.
func (a *ProviderAccount) BuildGraphSnapshot(ctx context.Context) (*provider_graph.Snapshot, error) {
	settings, _, err := a.accountSettingsStore.Read(ctx)
	if err != nil {
		return nil, err
	}
	return BuildAccountGraphSnapshot(ProviderID, a.t.accountInfo.GetProviderAccountId(), settings), nil
}

// ProjectGraph writes the account's current provider_graph.Snapshot into ws in
// one transaction.
func (a *ProviderAccount) ProjectGraph(ctx context.Context, ws world.WorldState, now time.Time) error {
	snap, err := a.BuildGraphSnapshot(ctx)
	if err != nil {
		return err
	}
	return provider_graph.ProjectSnapshot(ctx, ws, snap, now)
}

// BuildAccountGraphSnapshot converts one local AccountSettings record into a
// secret-free provider_graph.Snapshot (zero credentials, zero private keys).
func BuildAccountGraphSnapshot(providerID, accountID string, settings *account_settings.AccountSettings) *provider_graph.Snapshot {
	// Index StorageBackend kinds and BlockStorePlacements by ID for O(1) lookup.
	if providerID == "" {
		providerID = ProviderID
	}
	backendKinds := make(map[string]string, len(settings.GetStorageBackends()))
	for _, b := range settings.GetStorageBackends() {
		kind := "local"
		switch {
		case b.GetS3().SizeVT() != 0:
			kind = "s3"
		case b.GetSql().SizeVT() != 0:
			kind = "sql"
		case b.GetFtps().SizeVT() != 0:
			kind = "ftps"
		case b.GetGdrive().SizeVT() != 0:
			kind = "gdrive"
		}
		backendKinds[b.GetId()] = kind
	}
	placementByStore := make(map[string]string, len(settings.GetBlockStorePlacements()))
	for _, pl := range settings.GetBlockStorePlacements() {
		placementByStore[pl.GetBlockStoreId()] = pl.GetStorageBackendId()
	}

	// Build the root Provider and Account entries.
	snap := &provider_graph.Snapshot{
		Provider: &provider_graph.Provider{
			ProviderId: providerID,
			Kind:       "local",
		},
		Accounts: []*provider_graph.Account{{
			AccountId:   accountID,
			DisplayName: settings.GetDisplayName(),
		}},
	}

	// Project active Sessions and public EntityKeypairs (never private key material).
	for _, sess := range settings.GetSessions() {
		if sess.GetRevoked() || sess.GetPeerId() == "" {
			continue
		}
		snap.Sessions = append(snap.Sessions, &provider_graph.Session{
			PeerId:    sess.GetPeerId(),
			AccountId: accountID,
		})
	}
	for _, kp := range settings.GetEntityKeypairs() {
		if kp.GetPeerId() == "" {
			continue
		}
		if snap.Accounts[0].PrimaryPeerId == "" {
			snap.Accounts[0].PrimaryPeerId = kp.GetPeerId()
		}
		snap.Keypairs = append(snap.Keypairs, &provider_graph.EntityKeypair{
			PeerId:    kp.GetPeerId(),
			AccountId: accountID,
			Label:     kp.GetAuthMethod(),
		})
	}

	// Project non-deleted catalog SharedObjects and their backing BlockStores.
	for _, item := range settings.GetCatalog() {
		ref := item.GetEntry().GetRef()
		soID := ref.GetProviderResourceRef().GetId()
		if item.GetDeleted() || soID == "" {
			continue
		}
		bsID := ref.GetBlockStoreId()
		if bsID == "" {
			bsID = soID
		}
		backendID := placementByStore[bsID]
		kind := "local"
		if k, ok := backendKinds[backendID]; ok {
			kind = k
		}
		snap.BlockStores = append(snap.BlockStores, &provider_graph.BlockStore{
			BlockStoreId:     bsID,
			OwnerAccountId:   accountID,
			BackendKind:      kind,
			StorageBackendId: backendID,
		})
		snap.SharedObjects = append(snap.SharedObjects, &provider_graph.SharedObject{
			ObjectId:         soID,
			OwnerAccountId:   accountID,
			BlockStoreId:     bsID,
			StorageBackendId: backendID,
		})
	}
	return snap
}
