package crypto

import (
	"crypto/ecdh"
	"crypto/mlkem"
	"crypto/sha3"
	"crypto/subtle"
	"io"

	"github.com/aperturerobotics/util/scrub"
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

// GenerateXWingKey generates an X-Wing key pair from a 32-byte seed read from src.
func GenerateXWingKey(src io.Reader) (KemPrivKey, KemPubKey, error) {
	// Read a fresh 32-byte seed and expand the X-Wing key pair.
	var seed [XWingSeedSize]byte
	defer scrub.Scrub(seed[:])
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
	defer scrub.Scrub(expanded)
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

	// Decapsulate the ML-KEM-768 component.
	mlkemSS, err := k.mlkemDK.Decapsulate(mlkemCT)
	if err != nil {
		return nil, errors.Wrap(err, "xwing mlkem768 decapsulate")
	}
	defer scrub.Scrub(mlkemSS)

	// Agree on the X25519 component and combine both shared secrets.
	ephPK, err := ecdh.X25519().NewPublicKey(x25519CT)
	if err != nil {
		return nil, errors.Wrap(err, "xwing x25519 parse ephemeral public key")
	}
	x25519SS, err := k.x25519SK.ECDH(ephPK)
	if err != nil {
		return nil, errors.Wrap(err, "xwing x25519 ecdh")
	}
	defer scrub.Scrub(x25519SS)
	return xwingCombiner(mlkemSS, x25519SS, x25519CT, k.pub.x25519PK.Bytes()), nil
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
