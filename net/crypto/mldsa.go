package crypto

import (
	"crypto/mldsa"
	"crypto/subtle"
	"io"

	"github.com/aperturerobotics/util/scrub"
	"github.com/pkg/errors"
)

// MLDSA65 is the ML-DSA-65 key type constant for use with GenerateKeyPair.
const MLDSA65 = int(KeyType_MLDSA65)

// MLDSA65PrivateKey is an ML-DSA-65 private signing key backed by Go stdlib crypto/mldsa.
type MLDSA65PrivateKey struct {
	k *mldsa.PrivateKey
}

// GenerateMLDSA65Key generates a new ML-DSA-65 private and public key pair from src.
func GenerateMLDSA65Key(src io.Reader) (PrivKey, PubKey, error) {
	// Read a fresh 32-byte seed and derive the ML-DSA-65 key pair.
	var seed [mldsa.PrivateKeySize]byte
	defer scrub.Scrub(seed[:])
	if _, err := io.ReadFull(src, seed[:]); err != nil {
		return nil, nil, err
	}
	priv, err := mldsa.NewPrivateKey(mldsa.MLDSA65(), seed[:])
	if err != nil {
		return nil, nil, err
	}
	return &MLDSA65PrivateKey{k: priv}, &MLDSA65PublicKey{k: priv.PublicKey()}, nil
}

// Type returns KeyType_MLDSA65.
func (k *MLDSA65PrivateKey) Type() KeyType {
	return KeyType_MLDSA65
}

// Raw returns the 32-byte ML-DSA-65 private key seed.
func (k *MLDSA65PrivateKey) Raw() ([]byte, error) {
	return k.k.Bytes(), nil
}

// Equals compares two ML-DSA-65 private keys in constant time.
func (k *MLDSA65PrivateKey) Equals(o Key) bool {
	other, ok := o.(*MLDSA65PrivateKey)
	if !ok {
		return basicEquals(k, o)
	}
	return subtle.ConstantTimeCompare(k.k.Bytes(), other.k.Bytes()) == 1
}

// GetPublic returns the paired ML-DSA-65 public key.
func (k *MLDSA65PrivateKey) GetPublic() PubKey {
	return &MLDSA65PublicKey{k: k.k.PublicKey()}
}

// Sign signs msg with ML-DSA-65.
func (k *MLDSA65PrivateKey) Sign(msg []byte) ([]byte, error) {
	return k.k.Sign(nil, msg, nil)
}

// GetStdKey returns the standard library *mldsa.PrivateKey.
func (k *MLDSA65PrivateKey) GetStdKey() *mldsa.PrivateKey {
	return k.k
}

// UnmarshalMLDSA65PrivateKey decodes an ML-DSA-65 private key from its 32-byte seed.
func UnmarshalMLDSA65PrivateKey(data []byte) (PrivKey, error) {
	sk, err := mldsa.NewPrivateKey(mldsa.MLDSA65(), data)
	if err != nil {
		return nil, errors.Wrap(err, "unmarshal mldsa65 private key")
	}
	return &MLDSA65PrivateKey{k: sk}, nil
}
