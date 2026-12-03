package peer

import (
	"crypto/rand"

	"github.com/aperturerobotics/util/scrub"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/zeebo/blake3"
	"golang.org/x/crypto/chacha20poly1305"
)

const (
	// sealedKemMagic identifies a version-1 X-Wing + XChaCha20-Poly1305 ciphertext.
	// Wire layout: [4-byte magic "SWK\x01"][1120-byte X-Wing ciphertext][24-byte nonce][AEAD ciphertext+tag].
	sealedKemMagic     = "SWK\x01"
	sealedKemMagicLen  = 4
	sealedKemHeaderLen = sealedKemMagicLen + crypto.XWingCiphertextSize + chacha20poly1305.NonceSizeX
)

// IsSealedKem reports whether ciphertext begins with the versioned KEM header.
func IsSealedKem(ciphertext []byte) bool {
	return len(ciphertext) >= sealedKemHeaderLen+chacha20poly1305.Overhead &&
		string(ciphertext[:sealedKemMagicLen]) == sealedKemMagic
}

// SealToKey encrypts plaintext to an independent KEM encapsulation key (e.g. X-Wing)
// bound to context using BLAKE3 key derivation and XChaCha20-Poly1305.
func SealToKey(encKey crypto.KemPubKey, context string, plaintext []byte) ([]byte, error) {
	// Validate the recipient KEM encapsulation key.
	if encKey == nil {
		return nil, crypto.ErrNilKemKey
	}
	if encKey.Type() != crypto.KemType_KemType_XWing {
		return nil, crypto.ErrBadKemType
	}

	// Encapsulate a fresh hybrid shared secret to the recipient key.
	ss, kemCT, err := encKey.Encapsulate()
	if err != nil {
		return nil, errors.Wrap(err, "kem encapsulate")
	}
	defer scrub.Scrub(ss)

	// Derive the context-bound XChaCha20-Poly1305 key.
	aeadKey := deriveSealedKemKey(context, ss, kemCT)
	defer scrub.Scrub(aeadKey[:])
	aead, err := chacha20poly1305.NewX(aeadKey[:])
	if err != nil {
		return nil, err
	}

	// Write the versioned magic header, KEM ciphertext, and fresh random nonce.
	out := make([]byte, sealedKemHeaderLen, sealedKemHeaderLen+len(plaintext)+chacha20poly1305.Overhead)
	copy(out[:sealedKemMagicLen], sealedKemMagic)
	copy(out[sealedKemMagicLen:sealedKemMagicLen+crypto.XWingCiphertextSize], kemCT)
	nonce := out[sealedKemMagicLen+crypto.XWingCiphertextSize : sealedKemHeaderLen]
	if _, err := rand.Read(nonce); err != nil {
		return nil, errors.Wrap(err, "generate seal nonce")
	}

	// Authenticate the magic header + KEM ciphertext as AAD and seal plaintext.
	aad := out[:sealedKemMagicLen+crypto.XWingCiphertextSize]
	return aead.Seal(out, nonce, plaintext, aad), nil
}

// OpenWithKey decrypts a ciphertext produced by SealToKey under the same context.
func OpenWithKey(decKey crypto.KemPrivKey, context string, ciphertext []byte) ([]byte, error) {
	// Validate the decapsulation key, wire framing, and magic header.
	if decKey == nil {
		return nil, crypto.ErrNilKemKey
	}
	if len(ciphertext) < sealedKemHeaderLen+chacha20poly1305.Overhead {
		return nil, errors.New("sealed kem ciphertext too short")
	}
	if string(ciphertext[:sealedKemMagicLen]) != sealedKemMagic {
		return nil, errors.New("invalid sealed kem header")
	}
	if decKey.Type() != crypto.KemType_KemType_XWing {
		return nil, crypto.ErrBadKemType
	}

	// Slice the framed KEM ciphertext, nonce, AEAD body, and AAD prefix.
	kemCT := ciphertext[sealedKemMagicLen : sealedKemMagicLen+crypto.XWingCiphertextSize]
	nonce := ciphertext[sealedKemMagicLen+crypto.XWingCiphertextSize : sealedKemHeaderLen]
	body := ciphertext[sealedKemHeaderLen:]
	aad := ciphertext[:sealedKemMagicLen+crypto.XWingCiphertextSize]

	// Decapsulate the hybrid shared secret.
	ss, err := decKey.Decapsulate(kemCT)
	if err != nil {
		return nil, errors.Wrap(err, "kem decapsulate")
	}
	defer scrub.Scrub(ss)

	// Derive the context-bound AEAD key and decrypt + authenticate the payload.
	aeadKey := deriveSealedKemKey(context, ss, kemCT)
	defer scrub.Scrub(aeadKey[:])
	aead, err := chacha20poly1305.NewX(aeadKey[:])
	if err != nil {
		return nil, err
	}
	plaintext, err := aead.Open(nil, nonce, body, aad)
	if err != nil {
		return nil, errors.Wrap(err, "open sealed kem ciphertext")
	}
	return plaintext, nil
}

// deriveSealedKemKey binds the KEM shared secret and ciphertext to context.
func deriveSealedKemKey(context string, sharedSecret, kemCT []byte) [chacha20poly1305.KeySize]byte {
	// Hash the domain-separated context, shared secret, and KEM ciphertext with BLAKE3.
	h := blake3.NewDeriveKey("spacewave/peer seal kem v1 " + context)
	_, _ = h.Write(sharedSecret)
	_, _ = h.Write(kemCT)
	var key [chacha20poly1305.KeySize]byte
	_, _ = h.Digest().Read(key[:])
	return key
}
