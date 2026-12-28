package crypto

import (
	"bytes"
	"crypto/mldsa"

	"github.com/pkg/errors"
)

// MLDSA65PublicKey is an ML-DSA-65 public verification key backed by Go stdlib crypto/mldsa.
type MLDSA65PublicKey struct {
	k *mldsa.PublicKey
}

// Type returns KeyType_MLDSA65.
func (k *MLDSA65PublicKey) Type() KeyType {
	return KeyType_MLDSA65
}

// Raw returns the 1,952-byte ML-DSA-65 public key encoding.
func (k *MLDSA65PublicKey) Raw() ([]byte, error) {
	return k.k.Bytes(), nil
}

// Equals compares two ML-DSA-65 public keys.
func (k *MLDSA65PublicKey) Equals(o Key) bool {
	other, ok := o.(*MLDSA65PublicKey)
	if !ok {
		return basicEquals(k, o)
	}
	return bytes.Equal(k.k.Bytes(), other.k.Bytes())
}

// Verify checks an ML-DSA-65 signature against data.
func (k *MLDSA65PublicKey) Verify(data, sig []byte) (bool, error) {
	return mldsa.Verify(k.k, data, sig, nil) == nil, nil
}

// GetStdKey returns the standard library *mldsa.PublicKey.
func (k *MLDSA65PublicKey) GetStdKey() *mldsa.PublicKey {
	return k.k
}

// UnmarshalMLDSA65PublicKey decodes an ML-DSA-65 public key from its raw bytes.
func UnmarshalMLDSA65PublicKey(data []byte) (PubKey, error) {
	pk, err := mldsa.NewPublicKey(mldsa.MLDSA65(), data)
	if err != nil {
		return nil, errors.Wrap(err, "unmarshal mldsa65 public key")
	}
	return &MLDSA65PublicKey{k: pk}, nil
}
