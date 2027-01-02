package crypto

import (
	"crypto/rand"
	"crypto/subtle"
	"io"

	protobuf_go_lite "github.com/aperturerobotics/protobuf-go-lite"
	"github.com/aperturerobotics/util/scrub"
	"github.com/pkg/errors"
)

var (
	// ErrBadKemType is returned when a KEM key type is unsupported.
	ErrBadKemType = errors.New("invalid or unsupported kem type")
	// ErrNilKemKey is returned when a nil KEM key is provided.
	ErrNilKemKey = errors.New("kem key is nil")
)

// KemPubKey represents a public key encapsulation key.
type KemPubKey interface {
	// Type returns the protobuf KEM type.
	Type() KemType
	// Raw returns the raw encapsulation key bytes.
	Raw() ([]byte, error)
	// Equals reports whether two KEM public keys are equal.
	Equals(KemPubKey) bool
	// Encapsulate generates a fresh shared secret and its ciphertext for this key.
	Encapsulate() (sharedSecret, ciphertext []byte, err error)
}

// KemPrivKey represents a private key decapsulation key.
type KemPrivKey interface {
	// Type returns the protobuf KEM type.
	Type() KemType
	// Raw returns a copy of the raw decapsulation key bytes (seed or private
	// key). The caller may overwrite it.
	Raw() ([]byte, error)
	// Equals reports whether two KEM private keys are equal.
	Equals(KemPrivKey) bool
	// GetPublic returns the paired encapsulation key.
	GetPublic() KemPubKey
	// Decapsulate recovers the shared secret from ciphertext.
	Decapsulate(ciphertext []byte) (sharedSecret []byte, err error)
}

// KemPubKeyUnmarshaller decodes a KemPubKey from raw bytes.
type KemPubKeyUnmarshaller func(data []byte) (KemPubKey, error)

// KemPrivKeyUnmarshaller decodes a KemPrivKey from raw bytes.
type KemPrivKeyUnmarshaller func(data []byte) (KemPrivKey, error)

// KemPubKeyUnmarshallers maps KemType to its public key unmarshaller.
var KemPubKeyUnmarshallers = map[KemType]KemPubKeyUnmarshaller{
	KemType_KemType_XWing: UnmarshalXWingPublicKey,
}

// KemPrivKeyUnmarshallers maps KemType to its private key unmarshaller.
var KemPrivKeyUnmarshallers = map[KemType]KemPrivKeyUnmarshaller{
	KemType_KemType_XWing: UnmarshalXWingPrivateKey,
}

// GenerateKemKeyPair generates a KEM key pair using crypto/rand.
func GenerateKemKeyPair(typ KemType) (KemPrivKey, KemPubKey, error) {
	return GenerateKemKeyPairWithReader(typ, rand.Reader)
}

// GenerateKemKeyPairWithReader generates a KEM key pair from src.
func GenerateKemKeyPairWithReader(typ KemType, src io.Reader) (KemPrivKey, KemPubKey, error) {
	switch typ {
	case KemType_KemType_XWing:
		return GenerateXWingKey(src)
	default:
		return nil, nil, ErrBadKemType
	}
}

// EncapsulationKeyToProto converts a KemPubKey to its protobuf message.
func EncapsulationKeyToProto(k KemPubKey) (*EncapsulationKey, error) {
	if k == nil {
		return nil, ErrNilKemKey
	}
	data, err := k.Raw()
	if err != nil {
		return nil, err
	}
	return &EncapsulationKey{
		KemType: k.Type(),
		Data:    data,
	}, nil
}

// EncapsulationKeyFromProto decodes a KemPubKey from its protobuf message.
func EncapsulationKeyFromProto(pmes *EncapsulationKey) (KemPubKey, error) {
	if pmes == nil {
		return nil, ErrNilKemKey
	}
	um, ok := KemPubKeyUnmarshallers[pmes.GetKemType()]
	if !ok {
		return nil, ErrBadKemType
	}
	return um(pmes.GetData())
}

// MarshalEncapsulationKey marshals a KemPubKey to protobuf bytes.
func MarshalEncapsulationKey(k KemPubKey) ([]byte, error) {
	pmes, err := EncapsulationKeyToProto(k)
	if err != nil {
		return nil, err
	}
	return pmes.MarshalVT()
}

// UnmarshalEncapsulationKey decodes a KemPubKey from protobuf bytes.
func UnmarshalEncapsulationKey(data []byte) (KemPubKey, error) {
	pmes := new(EncapsulationKey)
	if err := pmes.UnmarshalVT(data); err != nil {
		return nil, err
	}
	return EncapsulationKeyFromProto(pmes)
}

// DecapsulationKeyToProto converts a KemPrivKey to its protobuf message.
func DecapsulationKeyToProto(k KemPrivKey) (*DecapsulationKey, error) {
	if k == nil {
		return nil, ErrNilKemKey
	}
	data, err := k.Raw()
	if err != nil {
		return nil, err
	}
	return &DecapsulationKey{
		KemType: k.Type(),
		Data:    data,
	}, nil
}

// DecapsulationKeyFromProto decodes a KemPrivKey from its protobuf message.
func DecapsulationKeyFromProto(pmes *DecapsulationKey) (KemPrivKey, error) {
	if pmes == nil {
		return nil, ErrNilKemKey
	}
	um, ok := KemPrivKeyUnmarshallers[pmes.GetKemType()]
	if !ok {
		return nil, ErrBadKemType
	}
	return um(pmes.GetData())
}

// MarshalDecapsulationKey marshals a KemPrivKey to protobuf bytes.
func MarshalDecapsulationKey(k KemPrivKey) ([]byte, error) {
	// Read the raw key, and scrub this copy once it is encoded.
	pmes, err := DecapsulationKeyToProto(k)
	if err != nil {
		return nil, err
	}
	defer scrub.Scrub(pmes.GetData())

	// Encode the key with its type.
	return pmes.MarshalVT()
}

// UnmarshalDecapsulationKey decodes a KemPrivKey from protobuf bytes.
func UnmarshalDecapsulationKey(data []byte) (KemPrivKey, error) {
	pmes := new(DecapsulationKey)
	if err := pmes.UnmarshalVT(data); err != nil {
		return nil, err
	}
	return DecapsulationKeyFromProto(pmes)
}

func basicKemPubEquals(k1, k2 KemPubKey) bool {
	// Require matching non-nil KEM types before comparing raw bytes.
	if k1 == nil || k2 == nil || k1.Type() != k2.Type() {
		return false
	}

	// Read both keys for a constant-time byte comparison.
	a, err := k1.Raw()
	if err != nil {
		return false
	}
	b, err := k2.Raw()
	if err != nil {
		return false
	}
	return subtle.ConstantTimeCompare(a, b) == 1
}

func basicKemPrivEquals(k1, k2 KemPrivKey) bool {
	// Require matching non-nil KEM types before comparing raw bytes.
	if k1 == nil || k2 == nil || k1.Type() != k2.Type() {
		return false
	}

	// Read both keys for a constant-time byte comparison.
	a, err := k1.Raw()
	if err != nil {
		return false
	}
	b, err := k2.Raw()
	if err != nil {
		return false
	}
	return subtle.ConstantTimeCompare(a, b) == 1
}

var (
	_ protobuf_go_lite.Message = (*EncapsulationKey)(nil)
	_ protobuf_go_lite.Message = (*DecapsulationKey)(nil)
)
