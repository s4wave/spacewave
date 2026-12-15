package envelope

import (
	"encoding/hex"

	"github.com/aperturerobotics/util/scrub"
	"github.com/cloudflare/circl/group"
	"github.com/cloudflare/circl/secretsharing"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/net/util/blake3legacy"
	"golang.org/x/crypto/chacha20poly1305"
)

// UnlockEnvelope attempts to decrypt an Envelope using the provided private keys.
//
// Returns (payload, result, nil) on success.
// Returns (nil, result, nil) when not enough shares are available (result has progress).
// Returns (nil, nil, err) on invalid envelope or other errors.
func UnlockEnvelope(
	context string,
	env *Envelope,
	privKeys []crypto.PrivKey,
) ([]byte, *EnvelopeUnlockResult, error) {
	// Reject envelopes without grants or recipient keypairs.
	if len(env.GetGrants()) == 0 {
		return nil, nil, ErrNoGrants
	}
	if len(env.GetKeypairs()) == 0 {
		return nil, nil, ErrNoKeypairs
	}

	// Verify context hash, noting a hash only the legacy derivation matches.
	ctxMatch, legacy := contextHashMatches(env.GetContextHash(), context)
	if !ctxMatch {
		return nil, nil, ErrContextMismatch
	}

	// Match private keys to envelope keypairs.
	matched, err := matchPrivKeys(env, privKeys)
	if err != nil {
		return nil, nil, err
	}

	// Read the envelope threshold and identity for share recovery.
	threshold := env.GetThreshold()
	sharesNeeded := threshold + 1
	envelopeID := env.GetEnvelopeId()

	// Decrypt grants and collect shares, deduplicating by share ID.
	var collected []secretsharing.Share
	seen := make(map[string]struct{})
	var unlockedIndexes []uint32

	// Recover shares from every decryptable envelope grant.
	for gi, grant := range env.GetGrants() {
		kpIndexes := grant.GetKeypairIndexes()
		ciphertexts := grant.GetCiphertexts()
		if len(kpIndexes) != len(ciphertexts) {
			continue
		}

		// Try each matched keypair until one decrypts the grant.
		encCtx := buildGrantEncContext(envelopeID, context, gi)
		var innerData []byte
		for ci, kpIdx := range kpIndexes {
			priv, ok := matched[int(kpIdx)]
			if !ok {
				continue
			}
			dec, decLegacy, err := peer.OpenStoredWithPrivKey(priv, encCtx, ciphertexts[ci])
			if err != nil {
				continue
			}
			innerData = dec
			legacy = legacy || decLegacy
			break
		}
		if innerData == nil {
			continue
		}

		inner := &EnvelopeGrantInner{}
		if err := inner.UnmarshalVT(innerData); err != nil {
			scrub.Scrub(innerData)
			continue
		}
		scrub.Scrub(innerData)

		unlockedIndexes = append(unlockedIndexes, uint32(gi)) //nolint:gosec // gi bounded by grants slice length

		// Extract shares from the grant, deduplicating by ID.
		g := group.Ristretto255
		for _, s := range inner.GetShares() {
			idKey := hex.EncodeToString(s.GetId())
			if _, dup := seen[idKey]; dup {
				continue
			}

			id := g.NewScalar()
			if err := id.UnmarshalBinary(s.GetId()); err != nil {
				continue
			}
			val := g.NewScalar()
			if err := val.UnmarshalBinary(s.GetValue()); err != nil {
				continue
			}

			seen[idKey] = struct{}{}
			collected = append(collected, secretsharing.Share{ID: id, Value: val})
		}
	}

	// Record recovered share progress before deciding whether to decrypt.
	result := &EnvelopeUnlockResult{
		SharesAvailable:      uint32(len(collected)), //nolint:gosec // bounded by grant share count
		SharesNeeded:         sharesNeeded,
		UnlockedGrantIndexes: unlockedIndexes,
		Legacy:               legacy,
	}

	// Return the envelope progress while recovered shares remain below the threshold.
	if uint32(len(collected)) < sharesNeeded { //nolint:gosec // bounded by grant share count
		return nil, result, nil
	}

	// Recover the secret scalar via CIRCL Lagrange interpolation.
	recovered, err := secretsharing.Recover(uint(threshold), collected)
	if err != nil {
		return nil, nil, err
	}
	scalarBytes, err := recovered.MarshalBinary()
	if err != nil {
		return nil, nil, err
	}
	defer scrub.Scrub(scalarBytes)

	// Derive the encryption key and decrypt the payload.
	payload, payloadLegacy, err := openPayload(scalarBytes, envelopeID, context, env.GetCiphertext())
	if err != nil {
		return nil, nil, err
	}

	// Report successful envelope recovery with the decrypted payload.
	result.Success = true
	result.Legacy = result.Legacy || payloadLegacy
	return payload, result, nil
}

// openPayload decrypts the envelope ciphertext with the key derived from the
// recovered scalar. When that fails, it retries with the key GoScript v0.5.5
// browser builds derived (see blake3legacy), and reports whether that key
// opened it.
func openPayload(scalarBytes []byte, envelopeID, context string, ct []byte) ([]byte, bool, error) {
	// Open with the BLAKE3 key first.
	encKey := deriveEncKeyFromScalar(scalarBytes, envelopeID, context)
	payload, err := openWithKey(encKey, ct)
	scrub.Scrub(encKey[:])
	if err == nil {
		return payload, false, nil
	}

	// Retry with the legacy key.
	var legacyKey [32]byte
	defer scrub.Scrub(legacyKey[:])
	if !blake3legacy.DeriveKey(buildKeyDerivationContext(envelopeID, context), scalarBytes, legacyKey[:]) {
		return nil, false, ErrDecryptionFailed
	}
	payload, err = openWithKey(legacyKey, ct)
	if err != nil {
		return nil, false, err
	}
	return payload, true, nil
}

// openWithKey authenticates and decrypts ct, a nonce followed by an
// XChaCha20-Poly1305 ciphertext, with key.
func openWithKey(key [32]byte, ct []byte) ([]byte, error) {
	// Split the stored nonce from the sealed payload and open it.
	aead, err := chacha20poly1305.NewX(key[:])
	if err != nil {
		return nil, err
	}
	if len(ct) < aead.NonceSize() {
		return nil, ErrDecryptionFailed
	}
	nonce := ct[:aead.NonceSize()]
	payload, err := aead.Open(nil, nonce, ct[aead.NonceSize():], nil)
	if err != nil {
		return nil, ErrDecryptionFailed
	}
	return payload, nil
}
