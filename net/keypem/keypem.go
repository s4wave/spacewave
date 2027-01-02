package keypem

import (
	"encoding/pem"

	"github.com/aperturerobotics/util/scrub"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/peer"
)

// PrivPemType is the expected header type on private keys.
const PrivPemType = "LIBP2P PRIVATE KEY"

// PubPemType is the expected header type on public keys.
const PubPemType = "LIBP2P PUBLIC KEY"

// KemPrivPemType is the PEM header type for a KEM decapsulation private key.
const KemPrivPemType = "SPACEWAVE KEM PRIVATE KEY"

// PeerKeyBundlePemType is the PEM header type for a self-signed PeerKeyBundle.
const PeerKeyBundlePemType = "SPACEWAVE PEER KEY BUNDLE"

// ParseKeyPem parses a private or public key in pem format.
// Derives the public key from the private key.
// Returns nil for the private key if not set.
// Returns nil, nil, nil if nothing found in the pem.
func ParseKeyPem(pemDat []byte) (crypto.PrivKey, crypto.PubKey, error) {
	// Decode the first PEM block and classify its key type.
	b, _ := pem.Decode(pemDat)
	if b == nil {
		return nil, nil, nil
	}

	switch b.Type {
	case PrivPemType:
		// Unmarshal a private key and derive its public counterpart.
		pkey, err := crypto.UnmarshalPrivateKey(b.Bytes)
		if err != nil {
			return nil, nil, err
		}
		return pkey, pkey.GetPublic(), nil
	case PubPemType:
		// Unmarshal a standalone public key.
		pkey, err := crypto.UnmarshalPublicKey(b.Bytes)
		if err != nil {
			return nil, nil, err
		}
		return nil, pkey, nil
	default:
		return nil, nil, errors.Wrap(ErrUnexpectedPemType, b.Type)
	}
}

// ParsePrivKeyPem parses a private key in pem format.
// If none is found returns nil.
func ParsePrivKeyPem(pemDat []byte) (crypto.PrivKey, error) {
	b, _ := pem.Decode(pemDat)
	if b == nil {
		return nil, nil
	}

	if b.Type != PrivPemType {
		return nil, errors.Wrap(ErrUnexpectedPemType, b.Type)
	}

	return crypto.UnmarshalPrivateKey(b.Bytes)
}

// MarshalPrivKeyPem marshals a private key to pem. When key carries a
// post-quantum PeerKeyBundle (peer.BundlePrivKey), the KEM key and bundle
// blocks are appended via MarshalIdentityPem while keeping the signing key
// block first for backward compatibility.
func MarshalPrivKeyPem(key crypto.PrivKey) ([]byte, error) {
	// Preserve PQ KEM key and PeerKeyBundle blocks when key is a wrapped identity.
	if bpk, ok := key.(peer.BundlePrivKey); ok {
		return MarshalIdentityPem(key, bpk.GetKemPrivKey(), bpk.GetKeyBundle())
	}
	return marshalSigningPrivKeyPem(key)
}

// marshalSigningPrivKeyPem encodes only the primary signing private key block.
func marshalSigningPrivKeyPem(key crypto.PrivKey) ([]byte, error) {
	// Marshal the key, and scrub this copy once the PEM holds it.
	dat, err := crypto.MarshalPrivateKey(key)
	if err != nil {
		return nil, err
	}
	defer scrub.Scrub(dat)

	// Encode the key as one PEM block.
	return pem.EncodeToMemory(&pem.Block{
		Type:  PrivPemType,
		Bytes: dat,
	}), nil
}

// ParsePubKeyPem parses a public key in pem format.
// Accepts either a private key or a public key.
// If none is found returns nil.
func ParsePubKeyPem(pemDat []byte) (crypto.PubKey, error) {
	_, pub, err := ParseKeyPem(pemDat)
	if err != nil {
		return nil, err
	}
	return pub, nil
}

// MarshalPubKeyPem marshals a public key to pem.
func MarshalPubKeyPem(key crypto.PubKey) ([]byte, error) {
	dat, err := crypto.MarshalPublicKey(key)
	if err != nil {
		return nil, err
	}

	return pem.EncodeToMemory(&pem.Block{
		Type:  PubPemType,
		Bytes: dat,
	}), nil
}

// MarshalIdentityPem encodes a signing private key alongside an optional KEM
// private key and self-signed PeerKeyBundle into a multi-block PEM payload.
// The signing key is written first so legacy ParsePrivKeyPem readers remain
// compatible.
func MarshalIdentityPem(
	sigKey crypto.PrivKey,
	kemKey crypto.KemPrivKey,
	bundle *peer.PeerKeyBundle,
) ([]byte, error) {
	// Resolve optional PQ components from wrapped identities and verify binding.
	if bpk, ok := sigKey.(peer.BundlePrivKey); ok {
		if kemKey == nil {
			kemKey = bpk.GetKemPrivKey()
		}
		if bundle == nil {
			bundle = bpk.GetKeyBundle()
		}
	}
	if err := validateIdentityBinding(sigKey, kemKey, bundle); err != nil {
		return nil, err
	}

	// Encode the primary signing private key first.
	out, err := marshalSigningPrivKeyPem(sigKey)
	if err != nil {
		return nil, err
	}

	// Append the optional KEM decapsulation private key block.
	if kemKey != nil {
		kemData, err := crypto.MarshalDecapsulationKey(kemKey)
		if err != nil {
			return nil, errors.Wrap(err, "marshal kem private key")
		}
		defer scrub.Scrub(kemData)
		out = append(out, pem.EncodeToMemory(&pem.Block{
			Type:  KemPrivPemType,
			Bytes: kemData,
		})...)
	}

	// Append the optional self-signed PeerKeyBundle block.
	if bundle != nil {
		bundleData, err := bundle.MarshalVT()
		if err != nil {
			return nil, errors.Wrap(err, "marshal peer key bundle")
		}
		out = append(out, pem.EncodeToMemory(&pem.Block{
			Type:  PeerKeyBundlePemType,
			Bytes: bundleData,
		})...)
	}
	return out, nil
}

// ParseIdentityPem decodes a single-block legacy PEM or a multi-block PQ
// identity PEM into its signing key, optional KEM private key, and optional
// verified PeerKeyBundle.
func ParseIdentityPem(pemDat []byte) (crypto.PrivKey, crypto.KemPrivKey, *peer.PeerKeyBundle, error) {
	// Decode each PEM block in sequence.
	var (
		sigKey crypto.PrivKey
		kemKey crypto.KemPrivKey
		bundle *peer.PeerKeyBundle
	)
	rest := pemDat
	for len(rest) > 0 {
		var blk *pem.Block
		blk, rest = pem.Decode(rest)
		if blk == nil {
			break
		}
		switch blk.Type {
		case PrivPemType:
			k, err := crypto.UnmarshalPrivateKey(blk.Bytes)
			if err != nil {
				return nil, nil, nil, err
			}
			sigKey = k
		case KemPrivPemType:
			k, err := crypto.UnmarshalDecapsulationKey(blk.Bytes)
			if err != nil {
				return nil, nil, nil, errors.Wrap(err, "unmarshal kem private key")
			}
			kemKey = k
		case PeerKeyBundlePemType:
			b := &peer.PeerKeyBundle{}
			if err := b.UnmarshalVT(blk.Bytes); err != nil {
				return nil, nil, nil, errors.Wrap(err, "unmarshal peer key bundle")
			}
			if _, _, err := b.Verify(); err != nil {
				return nil, nil, nil, errors.Wrap(err, "verify peer key bundle")
			}
			bundle = b
		default:
			return nil, nil, nil, errors.Wrap(ErrUnexpectedPemType, blk.Type)
		}
	}

	// Require a signing key whenever PQ blocks are present and verify binding.
	if sigKey == nil && (kemKey != nil || bundle != nil) {
		return nil, nil, nil, errors.New("identity PEM is missing primary signing private key")
	}
	if err := validateIdentityBinding(sigKey, kemKey, bundle); err != nil {
		return nil, nil, nil, err
	}
	return sigKey, kemKey, bundle, nil
}

// ParseIdentityPrivKeyPem decodes an identity PEM into the private key its peer
// ID derives from: the signing key wrapped with its KEM key and PeerKeyBundle
// when the PEM carries one, or the signing key alone. It returns nil when the
// PEM holds no key.
func ParseIdentityPrivKeyPem(pemDat []byte) (crypto.PrivKey, error) {
	sigKey, kemKey, bundle, err := ParseIdentityPem(pemDat)
	if err != nil || sigKey == nil {
		return nil, err
	}
	return peer.WrapBundlePrivKey(sigKey, kemKey, bundle), nil
}

// validateIdentityBinding checks that bundle (when non-nil) verifies and binds
// both sigKey's public key and kemKey's public key.
func validateIdentityBinding(sigKey crypto.PrivKey, kemKey crypto.KemPrivKey, bundle *peer.PeerKeyBundle) error {
	// Nothing to cross-check when no PeerKeyBundle is attached.
	if bundle == nil {
		return nil
	}
	if sigKey == nil {
		return errors.New("signing key is required when PeerKeyBundle is present")
	}

	// Verify the bundle and check that its keys match sigKey and kemKey.
	bundleSigPub, bundleKemPub, err := bundle.Verify()
	if err != nil {
		return errors.Wrap(err, "verify peer key bundle")
	}
	if !bundleSigPub.Equals(sigKey.GetPublic()) {
		return errors.New("peer key bundle signing key does not match signing private key")
	}
	if kemKey != nil && (bundleKemPub == nil || !bundleKemPub.Equals(kemKey.GetPublic())) {
		return errors.New("peer key bundle KEM key does not match KEM private key")
	}
	return nil
}
