package crypto

import (
	"crypto/ecdh"
	"crypto/mlkem"
	"crypto/rand"
	"crypto/subtle"

	"github.com/aperturerobotics/util/scrub"
	"github.com/pkg/errors"
)

// XWingPublicKey is the public encapsulation key for X-Wing (ML-KEM-768 + X25519).
type XWingPublicKey struct {
	mlkemEK  *mlkem.EncapsulationKey768
	x25519PK *ecdh.PublicKey
	raw      [XWingPublicKeySize]byte
}

// UnmarshalXWingPublicKey decodes a 1,216-byte X-Wing encapsulation key.
func UnmarshalXWingPublicKey(data []byte) (KemPubKey, error) {
	// Validate total length and parse both component public keys.
	if len(data) != XWingPublicKeySize {
		return nil, errors.Errorf("expected xwing public key size %d, got %d", XWingPublicKeySize, len(data))
	}
	mlkemEK, err := mlkem.NewEncapsulationKey768(data[:mlkem.EncapsulationKeySize768])
	if err != nil {
		return nil, errors.Wrap(err, "unmarshal xwing mlkem768 public key")
	}
	x25519PK, err := ecdh.X25519().NewPublicKey(data[mlkem.EncapsulationKeySize768:])
	if err != nil {
		return nil, errors.Wrap(err, "unmarshal xwing x25519 public key")
	}

	// Retain a copy of the raw public key bytes.
	pub := &XWingPublicKey{
		mlkemEK:  mlkemEK,
		x25519PK: x25519PK,
	}
	copy(pub.raw[:], data)
	return pub, nil
}

// Type returns KemType_KemType_XWing.
func (k *XWingPublicKey) Type() KemType {
	return KemType_KemType_XWing
}

// Raw returns a copy of the 1,216-byte X-Wing public key.
func (k *XWingPublicKey) Raw() ([]byte, error) {
	out := make([]byte, XWingPublicKeySize)
	copy(out, k.raw[:])
	return out, nil
}

// Equals compares two X-Wing public keys in constant time.
func (k *XWingPublicKey) Equals(o KemPubKey) bool {
	other, ok := o.(*XWingPublicKey)
	if !ok {
		return basicKemPubEquals(k, o)
	}
	return subtle.ConstantTimeCompare(k.raw[:], other.raw[:]) == 1
}

// Encapsulate generates a fresh 32-byte shared secret and 1,120-byte X-Wing ciphertext.
func (k *XWingPublicKey) Encapsulate() ([]byte, []byte, error) {
	// Encapsulate to both ML-KEM-768 and ephemeral X25519.
	mlkemSS, mlkemCT := k.mlkemEK.Encapsulate()
	defer scrub.Scrub(mlkemSS)
	ephSK, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return nil, nil, errors.Wrap(err, "xwing x25519 generate ephemeral key")
	}
	x25519SS, err := ephSK.ECDH(k.x25519PK)
	if err != nil {
		return nil, nil, errors.Wrap(err, "xwing x25519 ecdh")
	}
	defer scrub.Scrub(x25519SS)
	x25519CT := ephSK.PublicKey().Bytes()

	// Concatenate ciphertexts and derive the combined shared secret.
	ct := make([]byte, XWingCiphertextSize)
	copy(ct[:mlkem.CiphertextSize768], mlkemCT)
	copy(ct[mlkem.CiphertextSize768:], x25519CT)
	ss := xwingCombiner(mlkemSS, x25519SS, x25519CT, k.x25519PK.Bytes())
	return ss, ct, nil
}
