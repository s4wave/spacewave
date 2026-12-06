package peer

import (
	"sync"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/net/crypto"
)

// ErrNoKemKey is returned when a peer has no registered KEM encapsulation key.
var ErrNoKemKey = errors.New("peer has no kem encapsulation key")

// KeyResolver resolves verified public signing and KEM keys for a peer ID.
type KeyResolver interface {
	// ResolveBundle returns the verified PeerKeyBundle for id if known.
	ResolveBundle(id ID) (*PeerKeyBundle, error)
	// ResolveSigningKey returns the signing public key for id.
	ResolveSigningKey(id ID) (crypto.PubKey, error)
	// ResolveKEMKey returns the KEM encapsulation key for id.
	ResolveKEMKey(id ID) (crypto.KemPubKey, error)
}

type verifiedBundleEntry struct {
	bundle *PeerKeyBundle
	sigPub crypto.PubKey
	kemPub crypto.KemPubKey
}

// MemoryKeyResolver caches verified PeerKeyBundles by their SHA-256 peer.ID
// and falls back to inline IDENTITY multihashes for legacy Ed25519 peer IDs.
// Safe for concurrent use without lock contention on hot reads.
type MemoryKeyResolver struct {
	bundles sync.Map // map[ID]*verifiedBundleEntry
}

// NewMemoryKeyResolver constructs an empty MemoryKeyResolver.
func NewMemoryKeyResolver() *MemoryKeyResolver {
	return &MemoryKeyResolver{}
}

// RegisterBundle verifies bundle once, caches it under its SHA-256 peer.ID,
// and returns that peer.ID.
func (r *MemoryKeyResolver) RegisterBundle(bundle *PeerKeyBundle) (ID, error) {
	// Verify the bundle once and compute its compact SHA-256 peer ID.
	sigPub, kemPub, err := bundle.Verify()
	if err != nil {
		return "", err
	}
	id, err := IDFromBundle(bundle)
	if err != nil {
		return "", err
	}

	// Cache a defensive clone alongside the decoded signing and KEM keys.
	r.bundles.Store(id, &verifiedBundleEntry{
		bundle: bundle.CloneVT(),
		sigPub: sigPub,
		kemPub: kemPub,
	})
	return id, nil
}

// ResolveBundle returns a clone of the cached verified bundle for id.
func (r *MemoryKeyResolver) ResolveBundle(id ID) (*PeerKeyBundle, error) {
	if v, ok := r.bundles.Load(id); ok {
		return v.(*verifiedBundleEntry).bundle.CloneVT(), nil
	}
	return nil, ErrNoPublicKey
}

// ResolveSigningKey returns the verified signing key for id, falling back to
// inline IDENTITY multihash extraction for legacy Ed25519 peer IDs.
func (r *MemoryKeyResolver) ResolveSigningKey(id ID) (crypto.PubKey, error) {
	if v, ok := r.bundles.Load(id); ok {
		return v.(*verifiedBundleEntry).sigPub, nil
	}
	return id.ExtractPublicKey()
}

// ResolveKEMKey returns the verified KEM encapsulation key for id.
func (r *MemoryKeyResolver) ResolveKEMKey(id ID) (crypto.KemPubKey, error) {
	if v, ok := r.bundles.Load(id); ok {
		entry := v.(*verifiedBundleEntry)
		if entry.kemPub == nil {
			return nil, ErrNoKemKey
		}
		return entry.kemPub, nil
	}
	return nil, ErrNoKemKey
}

// ResolveSigningKey resolves the signing public key for id through resolver
// when non-nil, falling back to legacy inline IDENTITY multihash extraction.
func ResolveSigningKey(resolver KeyResolver, id ID) (crypto.PubKey, error) {
	if resolver != nil {
		return resolver.ResolveSigningKey(id)
	}
	return id.ExtractPublicKey()
}

// ResolveSignatureSignerKey resolves the signing public key for signerID,
// preferring an embedded public key on sig (verified against signerID for
// hash-based PQ peer IDs) before falling back to ResolveSigningKey.
func ResolveSignatureSignerKey(sig *Signature, signerID ID, resolver KeyResolver) (crypto.PubKey, error) {
	// Prefer a verified public key embedded on the signature itself.
	if sig != nil {
		sigPub, err := sig.ParsePubKey()
		if err != nil {
			return nil, err
		}
		if sigPub != nil {
			if !signerID.MatchesPublicKey(sigPub) {
				return nil, ErrSignatureInvalid
			}
			return sigPub, nil
		}
	}

	// Fall back to the resolver or legacy inline IDENTITY multihash.
	return ResolveSigningKey(resolver, signerID)
}

var _ KeyResolver = (*MemoryKeyResolver)(nil)
