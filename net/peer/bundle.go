package peer

import (
	"crypto/rand"
	"crypto/sha256"
	"io"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/net/crypto"
)

// GeneratePQIdentity generates a fresh ML-DSA-65 signing key, an X-Wing KEM
// key pair, a self-signed PeerKeyBundle, and its compact SHA-256 multihash
// peer ID. When src is nil, crypto/rand.Reader is used.
func GeneratePQIdentity(src io.Reader) (crypto.PrivKey, crypto.KemPrivKey, *PeerKeyBundle, ID, error) {
	// Default to crypto/rand.Reader when no randomness source is provided.
	if src == nil {
		src = rand.Reader
	}

	// Generate the ML-DSA-65 signing key and X-Wing KEM key pair.
	sigPriv, _, err := crypto.GenerateMLDSA65Key(src)
	if err != nil {
		return nil, nil, nil, "", errors.Wrap(err, "generate ML-DSA-65 signing key")
	}
	kemPriv, kemPub, err := crypto.GenerateXWingKey(src)
	if err != nil {
		return nil, nil, nil, "", errors.Wrap(err, "generate X-Wing KEM key")
	}

	// Sign the PeerKeyBundle and derive its compact SHA-256 multihash peer ID.
	bundle, err := NewPeerKeyBundle(sigPriv, kemPub)
	if err != nil {
		return nil, nil, nil, "", err
	}
	id, err := IDFromBundle(bundle)
	if err != nil {
		return nil, nil, nil, "", err
	}
	return sigPriv, kemPriv, bundle, id, nil
}

const (
	// PeerKeyBundleVersion is the current PeerKeyBundle format version.
	PeerKeyBundleVersion uint32 = 1
	// peerKeyBundleSignDomain separates bundle self-signatures from all other signatures.
	peerKeyBundleSignDomain = "spacewave/peer key bundle v1\x00"
)

// NewPeerKeyBundle creates a self-signed PeerKeyBundle binding signingPriv's
// public key and an optional independent KEM encapsulation key.
func NewPeerKeyBundle(signingPriv crypto.PrivKey, kemPub crypto.KemPubKey) (*PeerKeyBundle, error) {
	// Convert the signing public key to its protobuf representation.
	if signingPriv == nil {
		return nil, crypto.ErrNilPrivateKey
	}
	sigPubProto, err := crypto.PublicKeyToProto(signingPriv.GetPublic())
	if err != nil {
		return nil, errors.Wrap(err, "marshal signing public key")
	}

	// Convert the optional KEM encapsulation key to its protobuf representation.
	var kemPubProto *crypto.EncapsulationKey
	if kemPub != nil {
		kemPubProto, err = crypto.EncapsulationKeyToProto(kemPub)
		if err != nil {
			return nil, errors.Wrap(err, "marshal kem encapsulation key")
		}
	}

	// Marshal the canonical unsigned bundle body before signing it.
	bundle := &PeerKeyBundle{
		Version:    PeerKeyBundleVersion,
		SigningKey: sigPubProto,
		KemKey:     kemPubProto,
	}
	unsigned, err := bundle.CanonicalUnsignedBytes()
	if err != nil {
		return nil, err
	}

	// Sign the domain-separated unsigned bundle body to bind the KEM key.
	signInput := make([]byte, 0, len(peerKeyBundleSignDomain)+len(unsigned))
	signInput = append(signInput, peerKeyBundleSignDomain...)
	signInput = append(signInput, unsigned...)
	sig, err := signingPriv.Sign(signInput)
	if err != nil {
		return nil, errors.Wrap(err, "sign peer key bundle")
	}
	bundle.BundleSignature = sig
	return bundle, nil
}

// CanonicalUnsignedBytes marshals the bundle fields covered by its self-signature
// and SHA-256 peer ID hash (version, signing_key, kem_key with empty signature).
func (b *PeerKeyBundle) CanonicalUnsignedBytes() ([]byte, error) {
	// Validate required bundle version and signing key fields.
	if b == nil {
		return nil, errors.New("peer key bundle is nil")
	}
	if b.GetVersion() != PeerKeyBundleVersion {
		return nil, errors.Errorf("unsupported peer key bundle version %d", b.GetVersion())
	}
	if b.GetSigningKey().SizeVT() == 0 {
		return nil, errors.New("peer key bundle missing signing_key")
	}

	// Marshal only the unsigned canonical fields.
	unsigned := &PeerKeyBundle{
		Version:    b.GetVersion(),
		SigningKey: b.GetSigningKey(),
		KemKey:     b.GetKemKey(),
	}
	return unsigned.MarshalVT()
}

// Verify authenticates the bundle's self-signature and decodes its signing and
// optional KEM public keys.
func (b *PeerKeyBundle) Verify() (crypto.PubKey, crypto.KemPubKey, error) {
	// Reconstruct the canonical unsigned bytes and require a signature.
	unsigned, err := b.CanonicalUnsignedBytes()
	if err != nil {
		return nil, nil, err
	}
	if len(b.GetBundleSignature()) == 0 {
		return nil, nil, errors.New("peer key bundle missing signature")
	}

	// Decode the signing public key from the bundle.
	sigPub, err := crypto.PublicKeyFromProto(b.GetSigningKey())
	if err != nil {
		return nil, nil, errors.Wrap(err, "decode bundle signing key")
	}

	// Verify the domain-separated self-signature over the unsigned bundle.
	signInput := make([]byte, 0, len(peerKeyBundleSignDomain)+len(unsigned))
	signInput = append(signInput, peerKeyBundleSignDomain...)
	signInput = append(signInput, unsigned...)
	ok, err := sigPub.Verify(signInput, b.GetBundleSignature())
	if err != nil {
		return nil, nil, errors.Wrap(err, "verify peer key bundle signature")
	}
	if !ok {
		return nil, nil, ErrSignatureInvalid
	}

	// Decode the optional KEM encapsulation key once the signature is trusted.
	var kemPub crypto.KemPubKey
	if b.GetKemKey().SizeVT() != 0 {
		kemPub, err = crypto.EncapsulationKeyFromProto(b.GetKemKey())
		if err != nil {
			return nil, nil, errors.Wrap(err, "decode bundle kem key")
		}
	}
	return sigPub, kemPub, nil
}

// IDFromBundle verifies bundle and returns its compact SHA-256 multihash peer ID.
func IDFromBundle(bundle *PeerKeyBundle) (ID, error) {
	// Verify the bundle signature before hashing its canonical unsigned bytes.
	if _, _, err := bundle.Verify(); err != nil {
		return "", err
	}
	return BundleHashID(bundle)
}

// BundleHashID returns the compact SHA-256 multihash peer ID bundle hashes
// to, without verifying its self-signature. A caller comparing the result
// with a claimed peer ID must still Verify the bundle before trusting its
// keys; hashing first refuses a mismatched bundle at the cost of one hash.
func BundleHashID(bundle *PeerKeyBundle) (ID, error) {
	unsigned, err := bundle.CanonicalUnsignedBytes()
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(unsigned)
	return ID(encodeMultihash(mhSHA256, sum[:])), nil
}

// MatchesBundle reports whether this peer ID matches the verified bundle.
func (id ID) MatchesBundle(bundle *PeerKeyBundle) bool {
	bid, err := IDFromBundle(bundle)
	if err != nil {
		return false
	}
	return bid == id
}
