package provider_spacewave

import (
	"github.com/s4wave/spacewave/core/provider/spacewave/entitykeystore"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/peer"
)

// EntityKeyStore tracks unlocked entity private keys in memory.
type EntityKeyStore = entitykeystore.EntityKeyStore

// EntityKeyStoreRef is a retention ref for unlocked entity keys.
type EntityKeyStoreRef = entitykeystore.EntityKeyStoreRef

// DefaultEntityKeyStoreGrace is the default post-release key retention window.
const DefaultEntityKeyStoreGrace = entitykeystore.DefaultEntityKeyStoreGrace

// GetEntityKeyStore returns the account's entity key store, which the
// Provider keeps across ProviderAccount rebuilds.
func (a *ProviderAccount) GetEntityKeyStore() *EntityKeyStore {
	if a.entityKeyStore != nil {
		return a.entityKeyStore
	}
	if a.p == nil {
		return nil
	}
	return a.p.GetEntityKeyStore(a.accountID)
}

// UnlockEntityKey unlocks the account's entity key the same way sign-in
// does: the store holds it, the mounted account signs with it, and the
// self-rejoin sweep enrolls this session in the account's Spaces.
func (a *ProviderAccount) UnlockEntityKey(pid peer.ID, priv crypto.PrivKey) {
	if a.p == nil {
		a.GetEntityKeyStore().Unlock(pid, priv)
		return
	}
	a.p.unlockEntityKey(a.accountID, priv, pid)
}
