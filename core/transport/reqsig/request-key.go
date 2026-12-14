package reqsig

import (
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/peer"
)

// RequestKey is the signing key a request proved for its peer ID. Only this
// package constructs one, from a key a header or a bundle tied to the peer ID,
// so KeyCache.Admit can never cache a key the peer ID does not commit to.
type RequestKey struct {
	// pid is the signer's peer ID.
	pid peer.ID
	// pub is the signing key pid commits to.
	pub crypto.PubKey
	// cacheable is set for a key that arrived with a peer ID embedding none.
	cacheable bool
}

// PeerID returns the signer's peer ID.
func (k *RequestKey) PeerID() peer.ID {
	return k.pid
}

// PubKey returns the signing key the peer ID commits to.
func (k *RequestKey) PubKey() crypto.PubKey {
	return k.pub
}

// embedsKey reports whether pid embeds its signing key, as a legacy Ed25519
// peer ID does. Such a peer never needs a cache entry.
func embedsKey(pid peer.ID) bool {
	_, err := pid.ExtractPublicKey()
	return !errors.Is(err, peer.ErrNoPublicKey)
}

// BundleRequestKey returns the key of bundle for pid, for a request that
// carried bundle in its body. The bundle must verify and hash to pid.
func BundleRequestKey(pid peer.ID, bundle *peer.PeerKeyBundle) (*RequestKey, error) {
	// Verify the self-signature, then bind the bundle to pid.
	pub, _, err := bundle.Verify()
	if err != nil {
		return nil, errors.Wrap(err, "verify peer key bundle")
	}
	if !pid.MatchesBundle(bundle) {
		return nil, ErrInvalidSignature
	}
	return &RequestKey{pid: pid, pub: pub, cacheable: true}, nil
}
