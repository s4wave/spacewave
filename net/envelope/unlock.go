package envelope

import (
	"math"

	"github.com/aperturerobotics/util/scrub"
	"github.com/cloudflare/circl/group"
	"github.com/cloudflare/circl/secretsharing"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/keypem"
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
	return UnlockEnvelopeWithKem(context, env, privKeys, nil)
}

// UnlockEnvelopeWithKem unlocks an Envelope using KEM private keys (for
// X-Wing-sealed grants) and/or signing private keys (for Curve25519 grants).
// It returns what UnlockEnvelope returns.
func UnlockEnvelopeWithKem(
	context string,
	env *Envelope,
	privKeys []crypto.PrivKey,
	kemPrivKeys []crypto.KemPrivKey,
) ([]byte, *EnvelopeUnlockResult, error) {
	// Reject envelopes without grants, recipient keypairs, or a threshold that
	// some number of shares can meet.
	if len(env.GetGrants()) == 0 {
		return nil, nil, ErrNoGrants
	}
	if len(env.GetKeypairs()) == 0 {
		return nil, nil, ErrNoKeypairs
	}
	threshold := env.GetThreshold()
	if threshold == math.MaxUint32 {
		return nil, nil, ErrInvalidThreshold
	}

	// Verify context hash, noting a hash only the legacy derivation matches.
	ctxMatch, legacy := contextHashMatches(env.GetContextHash(), context)
	if !ctxMatch {
		return nil, nil, ErrContextMismatch
	}

	// Collect the shares of every grant the keys open, once per share ID.
	keys := &grantKeys{
		signing: matchPrivKeys(env, privKeys),
		kem:     matchKemPrivKeys(env, kemPrivKeys),
	}
	envelopeID := env.GetEnvelopeId()
	var collected []secretsharing.Share
	var unlockedIndexes []uint32
	seen := make(map[string]struct{})
	for gi, grant := range env.GetGrants() {
		inner, grantLegacy := keys.openGrant(grant, buildGrantEncContext(envelopeID, context, gi))
		if inner == nil {
			continue
		}
		collected = appendShares(collected, seen, inner)
		scrubShares(inner)
		unlockedIndexes = append(unlockedIndexes, uint32(gi)) //nolint:gosec // gi bounded by grants slice length
		legacy = legacy || grantLegacy
	}

	// Report progress while the recovered shares remain below the threshold.
	result := &EnvelopeUnlockResult{
		SharesAvailable:      uint32(len(collected)), //nolint:gosec // bounded by grant share count
		SharesNeeded:         threshold + 1,
		UnlockedGrantIndexes: unlockedIndexes,
		Legacy:               legacy,
	}
	if result.GetSharesAvailable() < result.GetSharesNeeded() {
		return nil, result, nil
	}

	// Recover the secret scalar via CIRCL Lagrange interpolation.
	recovered, err := secretsharing.Recover(uint(threshold), collected[:result.GetSharesNeeded()])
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

// grantKeys holds the private keys that match an envelope's recipients, each by
// its keypair index.
type grantKeys struct {
	// signing opens Curve25519 grants.
	signing map[uint32]crypto.PrivKey
	// kem opens X-Wing grants.
	kem map[uint32]crypto.KemPrivKey
}

// openGrant decrypts grant with the first matching key that opens it, and
// reports whether only the legacy derivation did. Returns nil if no key opens
// the grant.
func (k *grantKeys) openGrant(grant *EnvelopeGrant, encCtx string) (inner *EnvelopeGrantInner, legacy bool) {
	// Skip a grant whose ciphertexts do not pair with its recipients.
	kpIndexes := grant.GetKeypairIndexes()
	ciphertexts := grant.GetCiphertexts()
	if len(kpIndexes) != len(ciphertexts) {
		return nil, false
	}

	// Try each recipient key until one decrypts the grant.
	var data []byte
	for i, idx := range kpIndexes {
		var err error
		data, legacy, err = k.openCiphertext(idx, encCtx, ciphertexts[i])
		if err == nil && data != nil {
			break
		}
		data = nil
	}
	if data == nil {
		return nil, false
	}
	defer scrub.Scrub(data)

	// Decode the grant's shares.
	inner = &EnvelopeGrantInner{}
	if err := inner.UnmarshalVT(data); err != nil {
		scrubShares(inner)
		return nil, false
	}
	return inner, legacy
}

// openCiphertext decrypts ciphertext with the private key of the recipient at
// keypair index idx. Returns nil, false, nil if no private key matches it.
func (k *grantKeys) openCiphertext(idx uint32, encCtx string, ciphertext []byte) (data []byte, legacy bool, err error) {
	// Open a ciphertext sealed to the recipient's KEM key.
	if peer.IsSealedKem(ciphertext) {
		if kemPriv, ok := k.kem[idx]; ok {
			data, err = peer.OpenWithKey(kemPriv, encCtx, ciphertext)
			return data, false, err
		}
	}

	// Open a ciphertext encrypted to the recipient's signing key.
	if priv, ok := k.signing[idx]; ok {
		return peer.OpenStoredWithPrivKey(priv, encCtx, ciphertext)
	}
	return nil, false, nil
}

// appendShares appends the valid shares of inner to collected, skipping the
// share IDs in seen, and adds each appended ID to seen.
func appendShares(collected []secretsharing.Share, seen map[string]struct{}, inner *EnvelopeGrantInner) []secretsharing.Share {
	// Decode each new share's scalars.
	for _, s := range inner.GetShares() {
		if _, dup := seen[string(s.GetId())]; dup {
			continue
		}
		id := group.Ristretto255.NewScalar()
		if err := id.UnmarshalBinary(s.GetId()); err != nil {
			continue
		}
		val := group.Ristretto255.NewScalar()
		if err := val.UnmarshalBinary(s.GetValue()); err != nil {
			continue
		}
		seen[string(s.GetId())] = struct{}{}
		collected = append(collected, secretsharing.Share{ID: id, Value: val})
	}
	return collected
}

// matchPrivKeys returns the signing private key of each envelope recipient that
// has one in privKeys, by keypair index.
func matchPrivKeys(env *Envelope, privKeys []crypto.PrivKey) map[uint32]crypto.PrivKey {
	// Index the private keys by the public key encoding an envelope records.
	byPem := make(map[string]crypto.PrivKey, len(privKeys))
	for _, priv := range privKeys {
		pem, err := keypem.MarshalPubKeyPem(priv.GetPublic())
		if err != nil {
			continue
		}
		if _, ok := byPem[string(pem)]; !ok {
			byPem[string(pem)] = priv
		}
	}

	// Look up each recipient's public key.
	matched := make(map[uint32]crypto.PrivKey)
	for i, kp := range env.GetKeypairs() {
		if priv, ok := byPem[string(kp.GetPubKey())]; ok {
			matched[uint32(i)] = priv //nolint:gosec // bounded by the envelope's encoded size
		}
	}
	return matched
}

// matchKemPrivKeys returns the KEM private key of each envelope recipient that
// has one in kemPrivKeys and a validly signed bundle, by keypair index.
func matchKemPrivKeys(env *Envelope, kemPrivKeys []crypto.KemPrivKey) map[uint32]crypto.KemPrivKey {
	// Index the private keys by their raw public key.
	byPub := make(map[string]crypto.KemPrivKey, len(kemPrivKeys))
	for _, priv := range kemPrivKeys {
		if priv == nil {
			continue
		}
		raw, err := priv.GetPublic().Raw()
		if err != nil {
			continue
		}
		if _, ok := byPub[string(raw)]; !ok {
			byPub[string(raw)] = priv
		}
	}

	// Look up each recipient's KEM key, and verify only the bundles that match.
	matched := make(map[uint32]crypto.KemPrivKey)
	for i, kp := range env.GetKeypairs() {
		bundle := kp.GetKeyBundle()
		priv, ok := byPub[string(bundle.GetKemKey().GetData())]
		if !ok {
			continue
		}
		_, kemPub, err := bundle.Verify()
		if err != nil || kemPub == nil || !priv.GetPublic().Equals(kemPub) {
			continue
		}
		matched[uint32(i)] = priv //nolint:gosec // bounded by the envelope's encoded size
	}
	return matched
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
