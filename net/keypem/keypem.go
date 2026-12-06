package keypem

import (
	"encoding/pem"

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
// If none is found returns nil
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

// MarshalPrivKeyPem marshals a private key to pem.
func MarshalPrivKeyPem(key crypto.PrivKey) ([]byte, error) {
	dat, err := crypto.MarshalPrivateKey(key)
	if err != nil {
		return nil, err
	}

	return pem.EncodeToMemory(&pem.Block{
		Type:  PrivPemType,
		Bytes: dat,
	}), nil
}

// ParsePubKeyPem parses a public key in pem format.
// Accepts either a private key or a public key.
// If none is found returns nil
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
	// Encode the primary signing private key first.
	out, err := MarshalPrivKeyPem(sigKey)
	if err != nil {
		return nil, err
	}

	// Append the optional KEM decapsulation private key block.
	if kemKey != nil {
		kemData, err := crypto.MarshalDecapsulationKey(kemKey)
		if err != nil {
			return nil, errors.Wrap(err, "marshal kem private key")
		}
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
	return sigKey, kemKey, bundle, nil
}
