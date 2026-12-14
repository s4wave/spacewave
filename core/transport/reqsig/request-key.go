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
	// cacheable is set only by BundleRequestKey, for an uploaded bundle.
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

// BundleRequestKey returns the cacheable key of bundle for pid, for an upload
// that carried bundle in its body. The bundle must hash to pid and verify.
// It is the only constructor of a cacheable RequestKey, so the cache fills
// only through the upload route and its rate limit.
func BundleRequestKey(pid peer.ID, bundle *peer.PeerKeyBundle) (*RequestKey, error) {
	pub, err := bundleKeyFor(pid, bundle)
	if err != nil {
		return nil, err
	}
	return &RequestKey{pid: pid, pub: pub, cacheable: true}, nil
}

// bundleKeyFor returns the signing key of bundle when bundle hashes to pid and
// its self-signature verifies. It hashes first, so a mismatched bundle costs
// one hash and a matching one a single signature verification.
func bundleKeyFor(pid peer.ID, bundle *peer.PeerKeyBundle) (crypto.PubKey, error) {
	// Bind the bundle to pid by its canonical hash.
	bid, err := peer.BundleHashID(bundle)
	if err != nil {
		return nil, errors.Wrap(err, "hash peer key bundle")
	}
	if bid != pid {
		return nil, ErrInvalidSignature
	}

	// Verify the self-signature over the bundle.
	pub, _, err := bundle.Verify()
	if err != nil {
		return nil, errors.Wrap(err, "verify peer key bundle")
	}
	return pub, nil
}
