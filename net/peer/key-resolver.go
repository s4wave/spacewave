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
// Safe for concurrent use with shared read locks on hot lookups.
type MemoryKeyResolver struct {
	// mtx guards bundles.
	mtx sync.RWMutex
	// bundles maps verified SHA-256 peer IDs to their decoded keys.
	bundles map[ID]*verifiedBundleEntry
}

// NewMemoryKeyResolver constructs an empty MemoryKeyResolver.
func NewMemoryKeyResolver() *MemoryKeyResolver {
	return &MemoryKeyResolver{bundles: make(map[ID]*verifiedBundleEntry)}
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
	entry := &verifiedBundleEntry{
		bundle: bundle.CloneVT(),
		sigPub: sigPub,
		kemPub: kemPub,
	}
	r.mtx.Lock()
	if r.bundles == nil {
		r.bundles = make(map[ID]*verifiedBundleEntry)
	}
	r.bundles[id] = entry
	r.mtx.Unlock()
	return id, nil
}

// lookupBundle returns the cached entry for id, or nil.
func (r *MemoryKeyResolver) lookupBundle(id ID) *verifiedBundleEntry {
	r.mtx.RLock()
	entry := r.bundles[id]
	r.mtx.RUnlock()
	return entry
}

// ResolveBundle returns a clone of the cached verified bundle for id.
func (r *MemoryKeyResolver) ResolveBundle(id ID) (*PeerKeyBundle, error) {
	if entry := r.lookupBundle(id); entry != nil {
		return entry.bundle.CloneVT(), nil
	}
	return nil, ErrNoPublicKey
}

// ResolveSigningKey returns the verified signing key for id, falling back to
// inline IDENTITY multihash extraction for legacy Ed25519 peer IDs.
func (r *MemoryKeyResolver) ResolveSigningKey(id ID) (crypto.PubKey, error) {
	if entry := r.lookupBundle(id); entry != nil {
		return entry.sigPub, nil
	}
	return id.ExtractPublicKey()
}

// ResolveKEMKey returns the verified KEM encapsulation key for id.
func (r *MemoryKeyResolver) ResolveKEMKey(id ID) (crypto.KemPubKey, error) {
	if entry := r.lookupBundle(id); entry != nil {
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

// ResolveBundledKey returns the verified signing key of id. bundle is the key
// bundle that travelled with id, and must hash to id. An empty bundle selects
// the key that id itself embeds, or ErrNoPublicKey when it embeds none.
func ResolveBundledKey(id ID, bundle *PeerKeyBundle) (crypto.PubKey, error) {
	// Read a legacy peer's key from its ID.
	if bundle.SizeVT() == 0 {
		return id.ExtractPublicKey()
	}

	// Hash the bundle before its costlier signature check.
	bundleID, err := BundleHashID(bundle)
	if err != nil {
		return nil, err
	}
	if bundleID != id {
		return nil, errors.New("key bundle does not match the peer ID")
	}
	pub, _, err := bundle.Verify()
	return pub, err
}

// ResolveSignatureSignerKey resolves the signing public key for signerID,
// preferring an embedded public key on sig (verified against signerID for
// hash-based PQ peer IDs) before falling back to ResolveSigningKey.
func ResolveSignatureSignerKey(sig *Signature, signerID ID, resolver KeyResolver) (crypto.PubKey, error) {
	// Prefer a verified public key (and optional PQ PeerKeyBundle) embedded on
	// the signature itself.
	if sig != nil && (len(sig.GetPubKey()) != 0 || sig.GetKeyBundle().SizeVT() != 0) {
		sigPub, derivedID, err := sig.Signer()
		if err != nil {
			return nil, err
		}
		if derivedID != signerID {
			return nil, ErrSignatureInvalid
		}
		return sigPub, nil
	}

	// Fall back to the resolver or legacy inline IDENTITY multihash.
	return ResolveSigningKey(resolver, signerID)
}

var _ KeyResolver = (*MemoryKeyResolver)(nil)
