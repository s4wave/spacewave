package sobject

import (
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/peer"
)

// LocalGrantCheck reports how the local peer's grant in one key epoch opens.
type LocalGrantCheck struct {
	// Epoch is the key epoch number.
	Epoch uint64
	// Held is set when the epoch holds a grant for the local peer.
	Held bool
	// Kem is set when the grant is sealed with a post-quantum KEM.
	Kem bool
	// Legacy is set when the grant opens only through the blake3legacy
	// derivation of GoScript v0.5.5 browser builds.
	Legacy bool
	// Err is why a held grant did not open, or nil.
	Err error
}

// CheckLocalGrants opens the local peer's grant in each key epoch of state
// through keyring, oldest first, and reports how each opens. It changes no
// stored state and sends nothing: it only reads state and decrypts. keyring
// may be nil to decrypt without caching.
func CheckLocalGrants(
	keyring *SOGrantKeyring,
	sharedObjectID string,
	state *SOState,
	privKey crypto.PrivKey,
	localPeerID string,
) []LocalGrantCheck {
	// Open the local grant of each epoch.
	checks := make([]LocalGrantCheck, 0, len(state.GetKeyEpochs()))
	for _, epoch := range state.GetKeyEpochs() {
		check := LocalGrantCheck{Epoch: epoch.GetEpoch()}
		grant := epoch.FindGrant(localPeerID)
		if grant != nil {
			check.Held = true
			check.Kem = peer.IsSealedKem(grant.GetInnerData())
			if keyring != nil {
				_, check.Legacy, check.Err = keyring.OpenWithKem(grant, privKey, nil)
			} else {
				_, check.Legacy, check.Err = grant.OpenInnerData(privKey, nil, sharedObjectID)
			}
		}
		checks = append(checks, check)
	}
	return checks
}
