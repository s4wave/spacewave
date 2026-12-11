package crypto

import (
	stdcrypto "crypto"
	"crypto/ed25519"
	"crypto/mldsa"
)

// KeyPairFromStdKey wraps standard library private keys in bifrost crypto keys.
func KeyPairFromStdKey(priv stdcrypto.PrivateKey) (PrivKey, PubKey, error) {
	if priv == nil {
		return nil, nil, ErrNilPrivateKey
	}
	switch p := priv.(type) {
	case *ed25519.PrivateKey:
		pub, _ := p.Public().(ed25519.PublicKey)
		return &Ed25519PrivateKey{*p}, &Ed25519PublicKey{pub}, nil
	case ed25519.PrivateKey:
		pub, _ := p.Public().(ed25519.PublicKey)
		return &Ed25519PrivateKey{p}, &Ed25519PublicKey{pub}, nil
	case *mldsa.PrivateKey:
		return &MLDSA65PrivateKey{k: p}, &MLDSA65PublicKey{k: p.PublicKey()}, nil
	default:
		return nil, nil, ErrBadKeyType
	}
}

// PrivKeyUnwrapper exposes the underlying signing PrivKey from a wrapped
// identity handle (such as a post-quantum PeerKeyBundle private key wrapper).
type PrivKeyUnwrapper interface {
	// UnwrapPrivKey returns the underlying signing private key.
	UnwrapPrivKey() PrivKey
}

// PrivKeyToStdKey converts a bifrost private key to a standard library private key.
func PrivKeyToStdKey(priv PrivKey) (stdcrypto.PrivateKey, error) {
	for priv != nil {
		u, ok := priv.(PrivKeyUnwrapper)
		if !ok {
			break
		}
		priv = u.UnwrapPrivKey()
	}
	if priv == nil {
		return nil, ErrNilPrivateKey
	}
	switch p := priv.(type) {
	case *Ed25519PrivateKey:
		return &p.k, nil
	case *MLDSA65PrivateKey:
		return p.k, nil
	default:
		return nil, ErrBadKeyType
	}
}

// PubKeyToStdKey converts a bifrost public key to a standard library public key.
func PubKeyToStdKey(pub PubKey) (stdcrypto.PublicKey, error) {
	if pub == nil {
		return nil, ErrNilPublicKey
	}
	switch p := pub.(type) {
	case *Ed25519PublicKey:
		return p.k, nil
	case *MLDSA65PublicKey:
		return p.k, nil
	default:
		return nil, ErrBadKeyType
	}
}
