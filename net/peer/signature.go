package peer

import (
	"bytes"
	"strconv"

	"github.com/aperturerobotics/util/scrub"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/hash"
)

// NewSignature constructs a signature.
//
// encContext strings must be hardcoded constants, and the recommended
// format is "[application] [commit timestamp] [purpose]", e.g.,
// "example.com 2019-12-25 16:18:03 session tokens v1".
func NewSignature(
	encContext string,
	privKey crypto.PrivKey,
	hashType hash.HashType,
	data []byte,
	inclPubKey bool,
) (*Signature, error) {
	// Hash the data before constructing the signature body.
	h, err := hash.Sum(hashType, data)
	if err != nil {
		return nil, err
	}
	return NewSignatureWithHashedData(
		encContext,
		privKey,
		hashType,
		h.GetHash(),
		inclPubKey,
	)
}

// NewSignatureWithHashedData builds a new signature with already-hashed data.
// Skips the hash step.
//
// encContext strings must be hardcoded constants, and the recommended
// format is "[application] [commit timestamp] [purpose]", e.g.,
// "example.com 2019-12-25 16:18:03 session tokens v1".
func NewSignatureWithHashedData(
	encContext string,
	privKey crypto.PrivKey,
	hashType hash.HashType,
	hashData []byte,
	inclPubKey bool,
) (*Signature, error) {
	// Validate the requested hash algorithm.
	if err := hashType.Validate(); err != nil {
		return nil, err
	}

	// Build the signed body from the context, hash type, and digest.
	signBody := bytes.Join([][]byte{
		[]byte(encContext),
		[]byte(strconv.Itoa(int(hashType))),
		hashData,
	}, []byte(" - SIGN - "))
	defer scrub.Scrub(signBody)

	// Sign the constructed body with the private key.
	sd, err := privKey.Sign(signBody)
	if err != nil {
		return nil, err
	}

	// Assemble the signature and optionally include the public key.
	s := &Signature{HashType: hashType, SigData: sd}
	if inclPubKey {
		pkey, err := crypto.MarshalPublicKey(privKey.GetPublic())
		if err != nil {
			return nil, err
		}
		s.PubKey = pkey
		if b, ok := privKey.(BundlePrivKey); ok {
			if bundle := b.GetKeyBundle(); bundle != nil {
				s.KeyBundle = bundle.CloneVT()
			}
		}
	}

	return s, nil
}

// Validate checks the signature object (but not the signature itself).
func (s *Signature) Validate() error {
	// Validate the hash type and signature bytes.
	if err := s.validateSigData(); err != nil {
		return err
	}

	// Validate the embedded public key when present.
	var parsedPub crypto.PubKey
	if len(s.GetPubKey()) != 0 {
		var err error
		parsedPub, err = s.ParsePubKey()
		if err != nil {
			return errors.Wrap(err, "pub_key")
		}
	}

	// Validate the embedded PeerKeyBundle when present and confirm it matches pub_key.
	if bundle := s.GetKeyBundle(); bundle.SizeVT() != 0 {
		bundlePub, _, err := bundle.Verify()
		if err != nil {
			return errors.Wrap(err, "key_bundle")
		}
		if parsedPub != nil && !bundlePub.Equals(parsedPub) {
			return errors.New("signature pub_key does not match key_bundle")
		}
	}
	return nil
}

// validateSigData checks the hash type and that the signature is not empty.
func (s *Signature) validateSigData() error {
	if err := s.GetHashType().Validate(); err != nil {
		return err
	}
	if len(s.GetSigData()) == 0 {
		return ErrSignatureInvalid
	}
	return nil
}

// VerifyWithPublic checks a signature with a public key, hashing the data.
// Returns ok and any error interpeting the signature.
//
// encContext must match the context used when creating the signature.
func (s *Signature) VerifyWithPublic(encContext string, pubKey crypto.PubKey, data []byte) (bool, error) {
	// Validate the signature metadata before hashing the data.
	ht := s.GetHashType()
	if ht == hash.HashType_HashType_UNKNOWN {
		return false, errors.New("hash type missing")
	}
	if len(s.GetSigData()) == 0 {
		return false, errors.New("signature empty")
	}
	if err := ht.Validate(); err != nil {
		return false, err
	}

	// Hash the data with the signature's declared algorithm.
	dataHash, err := hash.Sum(ht, data)
	if err != nil {
		return false, err
	}
	defer scrub.Scrub(dataHash.Hash)

	// Build the signed body from the context, hash type, and digest.
	signBody := bytes.Join([][]byte{
		[]byte(encContext),
		[]byte(strconv.Itoa(int(ht))),
		dataHash.Hash,
	}, []byte(" - SIGN - "))
	defer scrub.Scrub(signBody)

	return pubKey.Verify(signBody, s.GetSigData())
}

// Signer returns the public key the signature carries and the peer it
// identifies. It does not verify the signature.
func (s *Signature) Signer() (crypto.PubKey, ID, error) {
	// Require the public key the signature carries.
	pubKey, err := s.ParsePubKey()
	if err != nil {
		return nil, "", err
	}
	if pubKey == nil {
		return nil, "", ErrEmptyPeerID
	}

	// Derive the signing peer from the verified PeerKeyBundle when present,
	// falling back to the standalone public key for legacy signatures.
	if bundle := s.GetKeyBundle(); bundle.SizeVT() != 0 {
		bundlePub, _, err := bundle.Verify()
		if err != nil {
			return nil, "", errors.Wrap(err, "invalid key bundle in signature")
		}
		if !bundlePub.Equals(pubKey) {
			return nil, "", errors.New("signature public key does not match key bundle")
		}
		signer, err := BundleHashID(bundle)
		if err != nil {
			return nil, "", errors.Wrap(err, "invalid bundle peer ID in signature")
		}
		return pubKey, signer, nil
	}

	// Derive the legacy peer ID directly from the signing public key.
	signer, err := IDFromPublicKey(pubKey)
	if err != nil {
		return nil, "", errors.Wrap(err, "invalid peer ID in signature")
	}
	return pubKey, signer, nil
}

// Verify checks that the signature covers exactly data under encContext with
// the key it carries, and returns the signer. The caller decides whether that
// signer is trusted.
func (s *Signature) Verify(encContext string, data []byte) (ID, error) {
	// Identify the signer.
	pubKey, signer, err := s.Signer()
	if err != nil {
		return "", err
	}

	// Check the signature over data.
	valid, err := s.VerifyWithPublic(encContext, pubKey, data)
	if err != nil {
		return "", errors.Wrap(err, "failed to verify signature")
	}
	if !valid {
		return "", ErrSignatureInvalid
	}
	return signer, nil
}

// ParsePubKey parses the included public key.
// Returns nil, nil if the pub key field was not set.
func (s *Signature) ParsePubKey() (crypto.PubKey, error) {
	// Return no key when the signature omitted its public key.
	pubKey := s.GetPubKey()
	if len(pubKey) == 0 {
		return nil, nil
	}
	return crypto.UnmarshalPublicKey(pubKey)
}
