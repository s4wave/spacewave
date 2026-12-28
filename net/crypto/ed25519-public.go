package crypto

import (
	"bytes"
	"crypto/ed25519"

	"github.com/pkg/errors"
)

// Ed25519PublicKey is an ed25519 public key.
type Ed25519PublicKey struct {
	k ed25519.PublicKey
}

// Type returns the key type (Ed25519).
func (k *Ed25519PublicKey) Type() KeyType {
	return KeyType_Ed25519
}

// Raw returns the raw public key bytes.
func (k *Ed25519PublicKey) Raw() ([]byte, error) {
	return k.k, nil
}

// Equals compares two ed25519 public keys.
func (k *Ed25519PublicKey) Equals(o Key) bool {
	edk, ok := o.(*Ed25519PublicKey)
	if !ok {
		return basicEquals(k, o)
	}
	return bytes.Equal(k.k, edk.k)
}

// Verify checks a signature against the input data.
func (k *Ed25519PublicKey) Verify(data []byte, sig []byte) (bool, error) {
	return ed25519.Verify(k.k, data, sig), nil
}

// GetStdKey returns the standard library ed25519.PublicKey.
func (k *Ed25519PublicKey) GetStdKey() ed25519.PublicKey {
	return k.k
}

// UnmarshalEd25519PublicKey returns a public key from input bytes.
func UnmarshalEd25519PublicKey(data []byte) (PubKey, error) {
	if len(data) != 32 {
		return nil, errors.New("expect ed25519 public key data size to be 32")
	}
	return &Ed25519PublicKey{k: ed25519.PublicKey(data)}, nil
}
