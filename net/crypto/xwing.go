package crypto

import (
	"crypto/ecdh"
	"crypto/mlkem"
	"crypto/rand"
	"crypto/sha3"
	"crypto/subtle"
	"io"

	"github.com/pkg/errors"
)

const (
	// XWingSeedSize is the 32-byte seed size for an X-Wing private key.
	XWingSeedSize = 32
	// XWingPublicKeySize is ML-KEM-768 encapsulation key (1184) + X25519 public key (32).
	XWingPublicKeySize = mlkem.EncapsulationKeySize768 + 32
	// XWingCiphertextSize is ML-KEM-768 ciphertext (1088) + X25519 ephemeral public key (32).
	XWingCiphertextSize = mlkem.CiphertextSize768 + 32
	// XWingSharedKeySize is the 32-byte combined shared secret size.
	XWingSharedKeySize = 32
)

// xwingLabel is the 6-byte domain-separation label from draft-connolly-cfrg-xwing-kem.
var xwingLabel = [6]byte{'\\', '.', '/', '/', '^', '\\'}

// XWingPrivateKey implements the X-Wing hybrid KEM (ML-KEM-768 + X25519)
// using Go stdlib crypto/mlkem, crypto/ecdh, and crypto/sha3.
type XWingPrivateKey struct {
	seed     [XWingSeedSize]byte
	mlkemDK  *mlkem.DecapsulationKey768
	x25519SK *ecdh.PrivateKey
	pub      *XWingPublicKey
}

// XWingPublicKey is the public encapsulation key for X-Wing (ML-KEM-768 + X25519).
type XWingPublicKey struct {
	mlkemEK  *mlkem.EncapsulationKey768
	x25519PK *ecdh.PublicKey
	raw      [XWingPublicKeySize]byte
}

// GenerateXWingKey generates an X-Wing key pair from a 32-byte seed read from src.
func GenerateXWingKey(src io.Reader) (KemPrivKey, KemPubKey, error) {
	// Read a fresh 32-byte seed and expand the X-Wing key pair.
	var seed [XWingSeedSize]byte
	if _, err := io.ReadFull(src, seed[:]); err != nil {
		return nil, nil, err
	}
	priv, err := UnmarshalXWingPrivateKey(seed[:])
	if err != nil {
		return nil, nil, err
	}
	return priv, priv.GetPublic(), nil
}

// UnmarshalXWingPrivateKey expands a 32-byte X-Wing seed into ML-KEM-768 and X25519 keys.
func UnmarshalXWingPrivateKey(data []byte) (KemPrivKey, error) {
	// Validate the seed length before expanding it.
	if len(data) != XWingSeedSize {
		return nil, errors.Errorf("expected xwing seed size %d, got %d", XWingSeedSize, len(data))
	}

	// Expand the 32-byte seed with SHAKE256 into 64 bytes (ML-KEM-768 seed) + 32 bytes (X25519 key).
	expanded := sha3.SumSHAKE256(data, mlkem.SeedSize+32)
	mlkemDK, err := mlkem.NewDecapsulationKey768(expanded[:mlkem.SeedSize])
	if err != nil {
		return nil, errors.Wrap(err, "derive xwing mlkem768 key")
	}
	x25519SK, err := ecdh.X25519().NewPrivateKey(expanded[mlkem.SeedSize:])
	if err != nil {
		return nil, errors.Wrap(err, "derive xwing x25519 key")
	}

	// Pack the paired public key bytes (ML-KEM-768 || X25519).
	pub := &XWingPublicKey{
		mlkemEK:  mlkemDK.EncapsulationKey(),
		x25519PK: x25519SK.PublicKey(),
	}
	copy(pub.raw[:mlkem.EncapsulationKeySize768], pub.mlkemEK.Bytes())
	copy(pub.raw[mlkem.EncapsulationKeySize768:], pub.x25519PK.Bytes())

	// Assemble the private key holding a copy of its seed.
	priv := &XWingPrivateKey{
		mlkemDK:  mlkemDK,
		x25519SK: x25519SK,
		pub:      pub,
	}
	copy(priv.seed[:], data)
	return priv, nil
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
func (k *XWingPrivateKey) Type() KemType {
	return KemType_KemType_XWing
}

// Raw returns a copy of the 32-byte X-Wing seed.
func (k *XWingPrivateKey) Raw() ([]byte, error) {
	out := make([]byte, XWingSeedSize)
	copy(out, k.seed[:])
	return out, nil
}

// Equals compares two X-Wing private keys in constant time.
func (k *XWingPrivateKey) Equals(o KemPrivKey) bool {
	other, ok := o.(*XWingPrivateKey)
	if !ok {
		return basicKemPrivEquals(k, o)
	}
	return subtle.ConstantTimeCompare(k.seed[:], other.seed[:]) == 1
}

// GetPublic returns the paired X-Wing encapsulation key.
func (k *XWingPrivateKey) GetPublic() KemPubKey {
	return k.pub
}

// Decapsulate recovers the 32-byte X-Wing shared secret from a 1,120-byte ciphertext.
func (k *XWingPrivateKey) Decapsulate(ciphertext []byte) ([]byte, error) {
	// Validate and split the X-Wing ciphertext into ML-KEM-768 and X25519 parts.
	if len(ciphertext) != XWingCiphertextSize {
		return nil, errors.Errorf("expected xwing ciphertext size %d, got %d", XWingCiphertextSize, len(ciphertext))
	}
	mlkemCT := ciphertext[:mlkem.CiphertextSize768]
	x25519CT := ciphertext[mlkem.CiphertextSize768:]

	// Decapsulate both components and combine their shared secrets.
	mlkemSS, err := k.mlkemDK.Decapsulate(mlkemCT)
	if err != nil {
		return nil, errors.Wrap(err, "xwing mlkem768 decapsulate")
	}
	ephPK, err := ecdh.X25519().NewPublicKey(x25519CT)
	if err != nil {
		return nil, errors.Wrap(err, "xwing x25519 parse ephemeral public key")
	}
	x25519SS, err := k.x25519SK.ECDH(ephPK)
	if err != nil {
		return nil, errors.Wrap(err, "xwing x25519 ecdh")
	}
	return xwingCombiner(mlkemSS, x25519SS, x25519CT, k.pub.x25519PK.Bytes()), nil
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
	ephSK, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return nil, nil, errors.Wrap(err, "xwing x25519 generate ephemeral key")
	}
	x25519SS, err := ephSK.ECDH(k.x25519PK)
	if err != nil {
		return nil, nil, errors.Wrap(err, "xwing x25519 ecdh")
	}
	x25519CT := ephSK.PublicKey().Bytes()

	// Concatenate ciphertexts and derive the combined shared secret.
	ct := make([]byte, XWingCiphertextSize)
	copy(ct[:mlkem.CiphertextSize768], mlkemCT)
	copy(ct[mlkem.CiphertextSize768:], x25519CT)
	ss := xwingCombiner(mlkemSS, x25519SS, x25519CT, k.x25519PK.Bytes())
	return ss, ct, nil
}

// xwingCombiner computes SHA3-256(mlkemSS || x25519SS || x25519CT || x25519PK || xwingLabel).
func xwingCombiner(mlkemSS, x25519SS, x25519CT, x25519PK []byte) []byte {
	// Feed the hybrid shared secrets, X25519 transcript, and X-Wing label into SHA3-256.
	h := sha3.New256()
	_, _ = h.Write(mlkemSS)
	_, _ = h.Write(x25519SS)
	_, _ = h.Write(x25519CT)
	_, _ = h.Write(x25519PK)
	_, _ = h.Write(xwingLabel[:])
	return h.Sum(nil)
}
