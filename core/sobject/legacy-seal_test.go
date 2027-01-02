package sobject

import (
	"crypto/aes"
	"crypto/ecdh"
	"crypto/ed25519"
	"testing"

	"github.com/klauspost/compress/s2"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/net/util/blake3legacy"
	"github.com/s4wave/spacewave/net/util/extra25519"
	"golang.org/x/crypto/chacha20poly1305"
)

// legacyDerive derives a key as GoScript v0.5.5 browser builds did.
func legacyDerive(t testing.TB, context string, parts ...[]byte) []byte {
	// Hash the joined material in one legacy call.
	t.Helper()
	var material []byte
	for _, part := range parts {
		material = append(material, part...)
	}
	out := make([]byte, 32)
	if !blake3legacy.DeriveKey(context, material, out) {
		t.Fatal("legacy derivation input too long")
	}
	return out
}

// sealLegacyEd25519 encrypts msgSrc to tPubKey as peer.EncryptToEd25519 does,
// but with every key derived as GoScript v0.5.5 browser builds derived it, so
// only the blake3legacy fallback opens the ciphertext. Only tests write it.
func sealLegacyEd25519(t testing.TB, tPubKey ed25519.PublicKey, context string, msgSrc []byte) []byte {
	// Derive the one-time message key from the message and recipient.
	t.Helper()
	msgSeed := legacyDerive(t, "bifrost/peer encrypt curve25519 "+context, msgSrc, tPubKey)
	msgPrivKey := ed25519.NewKeyFromSeed(msgSeed)
	msgPubKey := msgPrivKey.Public().(ed25519.PublicKey)
	msgPrivEcdh, err := ecdh.X25519().NewPrivateKey(extra25519.PrivateKeyToCurve25519(msgPrivKey)[:32])
	if err != nil {
		t.Fatal(err)
	}

	// Derive the nonce from the message key.
	nonceHash := legacyDerive(t, "bifrost/peer encrypt curve25519 nonce "+context, msgPubKey)
	nonce := nonceHash[:chacha20poly1305.NonceSizeX]
	xorHash := nonceHash[chacha20poly1305.NonceSizeX:]
	for i := range nonce {
		nonce[i] ^= xorHash[(i+2)%len(xorHash)]
	}

	// Encrypt the message key under the prefix key.
	prefixKey := legacyDerive(t, "bifrost/peer encrypt curve25519 prefix "+context, tPubKey, nonce[:4])
	prefix := make([]byte, 4+32)
	copy(prefix[:4], nonce[:4])
	copy(prefix[4:], msgPubKey)
	prefixCipher, err := aes.NewCipher(prefixKey)
	if err != nil {
		t.Fatal(err)
	}
	prefixCipher.Encrypt(prefix[4:], prefix[4:])

	// Agree the ECDH secret with the recipient.
	tPubCurve, ok := extra25519.PublicKeyToCurve25519(tPubKey)
	if !ok {
		t.Fatal("recipient key has no curve25519 point")
	}
	tPubEcdh, err := ecdh.X25519().NewPublicKey(tPubCurve[:])
	if err != nil {
		t.Fatal(err)
	}
	secret, err := msgPrivEcdh.ECDH(tPubEcdh)
	if err != nil {
		t.Fatal(err)
	}

	// Seal the compressed message, binding the message key.
	aead, err := chacha20poly1305.NewX(secret)
	if err != nil {
		t.Fatal(err)
	}
	return aead.Seal(prefix, nonce, s2.EncodeBetter(nil, msgSrc), msgPubKey) //nolint:staticcheck // Reproduces legacy S2-compressed sealed grants.
}

// legacyGrant issues inner to the holder of toPub, signed by signer, sealed
// as a GoScript v0.5.5 browser build sealed it.
func legacyGrant(t testing.TB, signer crypto.PrivKey, toPub crypto.PubKey, sharedObjectID string, inner *SOGrantInner) *SOGrant {
	// Seal through the grant path with the legacy derivation.
	t.Helper()
	toID, err := peer.IDFromPublicKey(toPub)
	if err != nil {
		t.Fatal(err)
	}
	std, err := crypto.PubKeyToStdKey(toPub)
	if err != nil {
		t.Fatal(err)
	}
	grant, err := encryptSOGrantWithSealer(signer, toID, sharedObjectID, inner, func(encCtx string, plaintext []byte) ([]byte, error) {
		return sealLegacyEd25519(t, std.(ed25519.PublicKey), encCtx, plaintext), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return grant
}
