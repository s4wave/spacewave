package peer

import (
	"github.com/s4wave/spacewave/net/crypto"
)

// BundlePrivKey is an optional interface implemented by a crypto.PrivKey handle
// that carries a post-quantum PeerKeyBundle and optional KEM decapsulation key
// alongside its signing key.
//
// When a PrivKey implements BundlePrivKey with a non-nil KeyBundle, peer
// identity derivation (IDFromPrivateKey, MatchesPrivateKey), signatures
// (NewSignature), TLS certificates (p2ptls.NewIdentity), and grant decryption
// (SOGrant.DecryptInnerData) automatically use the bundle identity and KEM key.
type BundlePrivKey interface {
	crypto.PrivKey
	// GetKeyBundle returns a clone of the verified self-signed PeerKeyBundle.
	GetKeyBundle() *PeerKeyBundle
	// GetKemPrivKey returns the KEM decapsulation key, or nil if unavailable.
	GetKemPrivKey() crypto.KemPrivKey
}

// bundlePrivKey wraps a signing PrivKey with its verified PeerKeyBundle and
// KEM decapsulation key.
type bundlePrivKey struct {
	signing crypto.PrivKey
	kemPriv crypto.KemPrivKey
	bundle  *PeerKeyBundle
}

// WrapBundlePrivKey attaches kemPriv and bundle to signingPriv so callers
// holding only crypto.PrivKey consistently derive IDFromBundle(bundle), attach
// bundle to signatures and TLS certificates, and decrypt KEM-sealed grants.
// When bundle is nil, signingPriv is returned unchanged.
func WrapBundlePrivKey(signingPriv crypto.PrivKey, kemPriv crypto.KemPrivKey, bundle *PeerKeyBundle) crypto.PrivKey {
	if signingPriv == nil || bundle == nil {
		return signingPriv
	}
	return &bundlePrivKey{
		signing: signingPriv,
		kemPriv: kemPriv,
		bundle:  bundle.CloneVT(),
	}
}

// Equals reports whether b and k wrap the same signing key, bundle, and KEM key.
func (b *bundlePrivKey) Equals(k crypto.Key) bool {
	// Require both sides to carry matching bundle identities.
	other, ok := k.(BundlePrivKey)
	if !ok {
		return false
	}
	if !b.bundle.EqualVT(other.GetKeyBundle()) {
		return false
	}

	// Compare the underlying signing keys and optional KEM keys.
	otherSig := crypto.Key(other)
	for otherSig != nil {
		u, ok := otherSig.(crypto.PrivKeyUnwrapper)
		if !ok {
			break
		}
		otherSig = u.UnwrapPrivKey()
	}
	if !b.signing.Equals(otherSig) {
		return false
	}
	otherKem := other.GetKemPrivKey()
	if b.kemPriv == nil || otherKem == nil {
		return b.kemPriv == nil && otherKem == nil
	}
	return b.kemPriv.Equals(otherKem)
}

// Raw returns the raw bytes of the underlying signing private key.
func (b *bundlePrivKey) Raw() ([]byte, error) { return b.signing.Raw() }

// Type returns the key type of the underlying signing private key.
func (b *bundlePrivKey) Type() crypto.KeyType { return b.signing.Type() }

// Sign signs d using the underlying signing private key.
func (b *bundlePrivKey) Sign(d []byte) ([]byte, error) { return b.signing.Sign(d) }

// GetPublic returns the public key corresponding to the underlying signing key.
func (b *bundlePrivKey) GetPublic() crypto.PubKey { return b.signing.GetPublic() }

// UnwrapPrivKey returns the underlying signing private key.
func (b *bundlePrivKey) UnwrapPrivKey() crypto.PrivKey { return b.signing }

// GetKemPrivKey returns the attached KEM decapsulation private key, or nil.
func (b *bundlePrivKey) GetKemPrivKey() crypto.KemPrivKey { return b.kemPriv }

// GetKeyBundle returns a clone of the attached PeerKeyBundle, or nil.
func (b *bundlePrivKey) GetKeyBundle() *PeerKeyBundle {
	if b.bundle == nil {
		return nil
	}
	return b.bundle.CloneVT()
}

var _ BundlePrivKey = (*bundlePrivKey)(nil)
