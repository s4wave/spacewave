package envelope

import (
	"encoding/hex"
	"io"

	"github.com/aperturerobotics/util/scrub"
	"github.com/cloudflare/circl/group"
	"github.com/cloudflare/circl/secretsharing"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/zeebo/blake3"
	"golang.org/x/crypto/chacha20poly1305"
)

// BuildEnvelopeWithBundles creates a sealed Envelope whose grant shares are
// wrapped with hybrid post-quantum KEM encapsulation (X-Wing) to each
// verified PeerKeyBundle's KEM public key.
func BuildEnvelopeWithBundles(
	rnd io.Reader,
	context string,
	payload []byte,
	bundles []*peer.PeerKeyBundle,
	config *EnvelopeConfig,
) (*Envelope, error) {
	// Validate the payload, recipient bundles, and grant configuration.
	if len(payload) == 0 {
		return nil, ErrEmptyPayload
	}
	if len(bundles) == 0 {
		return nil, ErrNoKeypairs
	}
	if config == nil || len(config.GetGrantConfigs()) == 0 {
		return nil, ErrNoGrants
	}

	// Verify every recipient bundle and extract its KEM encapsulation key.
	kemKeys := make([]crypto.KemPubKey, len(bundles))
	for i, bundle := range bundles {
		_, kemPub, err := bundle.Verify()
		if err != nil {
			return nil, errors.Wrapf(err, "bundle[%d]: verify", i)
		}
		if kemPub == nil {
			return nil, errors.Errorf("bundle[%d]: missing kem key", i)
		}
		kemKeys[i] = kemPub
	}

	// Validate keypair indexes and compute total shares.
	threshold := config.GetThreshold()
	grants := config.GetGrantConfigs()
	var totalShares uint32
	for _, gc := range grants {
		sc := gc.GetShareCount()
		if sc == 0 {
			sc = 1
		}
		totalShares += sc
		for _, idx := range gc.GetKeypairIndexes() {
			if int(idx) >= len(bundles) {
				return nil, ErrInvalidKeypairIndex
			}
		}
	}
	if config.GetTotalShares() > 0 {
		totalShares = config.GetTotalShares()
	}
	if threshold > 0 && totalShares < threshold+1 {
		return nil, ErrInvalidThreshold
	}

	// Generate random Ristretto255 scalar as the master secret.
	g := group.Ristretto255
	secret := g.RandomNonZeroScalar(rnd)
	secretBytes, err := secret.MarshalBinary()
	if err != nil {
		return nil, err
	}
	defer scrub.Scrub(secretBytes)

	// Derive envelope ID from secret + context if not provided.
	envelopeID := config.GetEnvelopeId()
	if envelopeID == "" {
		h := blake3.New()
		_, _ = h.Write(secretBytes)
		_, _ = h.Write([]byte(context))
		var digest [32]byte
		_, _ = h.Digest().Read(digest[:])
		envelopeID = hex.EncodeToString(digest[:16])
	}

	// Derive encryption key and encrypt payload with XChaCha20-Poly1305.
	encKey := deriveEncKeyFromScalar(secretBytes, envelopeID, context)
	defer scrub.Scrub(encKey[:])
	aead, err := chacha20poly1305.NewX(encKey[:])
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err := io.ReadFull(rnd, nonce); err != nil {
		return nil, err
	}
	ciphertext := aead.Seal(nonce, nonce, payload, nil)

	// Split the master secret into Shamir shares and seal each grant with X-Wing.
	ss := secretsharing.New(rnd, uint(threshold), secret)
	shares := ss.Share(uint(totalShares))
	shareIdx := 0
	envGrants := make([]*EnvelopeGrant, len(grants))
	for gi, gc := range grants {
		sc := int(gc.GetShareCount())
		if sc == 0 {
			sc = 1
		}
		inner := &EnvelopeGrantInner{}
		for j := 0; j < sc && shareIdx < len(shares); j++ {
			sid, err := shares[shareIdx].ID.MarshalBinary()
			if err != nil {
				return nil, err
			}
			sval, err := shares[shareIdx].Value.MarshalBinary()
			if err != nil {
				return nil, err
			}
			inner.Shares = append(inner.Shares, &EnvelopeShare{Id: sid, Value: sval})
			shareIdx++
		}
		innerData, err := inner.MarshalVT()
		if err != nil {
			return nil, err
		}

		kpIndexes := gc.GetKeypairIndexes()
		ciphertexts := make([][]byte, len(kpIndexes))
		encCtx := buildGrantEncContext(envelopeID, context, gi)
		for ci, kpIdx := range kpIndexes {
			ct, err := peer.SealToKey(kemKeys[kpIdx], encCtx, innerData)
			if err != nil {
				scrub.Scrub(innerData)
				return nil, err
			}
			ciphertexts[ci] = ct
		}
		scrub.Scrub(innerData)
		envGrants[gi] = &EnvelopeGrant{
			KeypairIndexes: kpIndexes,
			Ciphertexts:    ciphertexts,
		}
	}

	// Store verified PeerKeyBundles deduplicated once in Envelope.Keypairs.
	envKeypairs := make([]*EnvelopeKeypair, len(bundles))
	for i, bundle := range bundles {
		envKeypairs[i] = &EnvelopeKeypair{KeyBundle: bundle.CloneVT()}
	}
	return &Envelope{
		EnvelopeId:  envelopeID,
		ContextHash: hashContext(context),
		Threshold:   threshold,
		Ciphertext:  ciphertext,
		Grants:      envGrants,
		Keypairs:    envKeypairs,
	}, nil
}

// UnlockEnvelopeWithKem unlocks an Envelope using KEM private keys (for
// X-Wing-sealed grants) and/or legacy signing private keys (for pre-migration
// Curve25519 grants).
func UnlockEnvelopeWithKem(
	context string,
	env *Envelope,
	privKeys []crypto.PrivKey,
	kemPrivKeys []crypto.KemPrivKey,
) ([]byte, *EnvelopeUnlockResult, error) {
	// Reject envelopes without grants, keypairs, or matching context.
	if len(env.GetGrants()) == 0 {
		return nil, nil, ErrNoGrants
	}
	if len(env.GetKeypairs()) == 0 {
		return nil, nil, ErrNoKeypairs
	}
	ctxMatch, legacy := contextHashMatches(env.GetContextHash(), context)
	if !ctxMatch {
		return nil, nil, ErrContextMismatch
	}

	// Match KEM private keys to envelope KeyBundles and legacy keys to PEMs.
	matchedKem := matchKemPrivKeys(env, kemPrivKeys)
	matchedLegacy, err := matchPrivKeys(env, privKeys)
	if err != nil {
		return nil, nil, err
	}

	// Decrypt grants and collect deduplicated Shamir shares.
	threshold := env.GetThreshold()
	sharesNeeded := threshold + 1
	envelopeID := env.GetEnvelopeId()
	var collected []secretsharing.Share
	seen := make(map[string]struct{})
	var unlockedIndexes []uint32

	// Decrypt each grant with the first matching KEM or legacy key.
	for gi, grant := range env.GetGrants() {
		kpIndexes := grant.GetKeypairIndexes()
		ciphertexts := grant.GetCiphertexts()
		if len(kpIndexes) != len(ciphertexts) {
			continue
		}
		encCtx := buildGrantEncContext(envelopeID, context, gi)
		var innerData []byte
		for ci, kpIdx := range kpIndexes {
			ct := ciphertexts[ci]
			if peer.IsSealedKem(ct) {
				kemPriv, ok := matchedKem[int(kpIdx)]
				if !ok {
					continue
				}
				dec, decErr := peer.OpenWithKey(kemPriv, encCtx, ct)
				if decErr != nil {
					continue
				}
				innerData = dec
				break
			}
			priv, ok := matchedLegacy[int(kpIdx)]
			if !ok {
				continue
			}
			dec, decLegacy, decErr := peer.OpenStoredWithPrivKey(priv, encCtx, ct)
			if decErr != nil {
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

		g := group.Ristretto255
		for _, s := range inner.GetShares() {
			idKey := hex.EncodeToString(s.GetId())
			if _, dup := seen[idKey]; dup {
				continue
			}
			idScalar := g.NewScalar()
			if err := idScalar.UnmarshalBinary(s.GetId()); err != nil {
				continue
			}
			valScalar := g.NewScalar()
			if err := valScalar.UnmarshalBinary(s.GetValue()); err != nil {
				continue
			}
			seen[idKey] = struct{}{}
			collected = append(collected, secretsharing.Share{ID: idScalar, Value: valScalar})
		}
	}

	// Report progress when fewer than threshold+1 shares were recovered.
	sharesAvailable := uint32(len(collected)) //nolint:gosec // bounded by collected share count
	result := &EnvelopeUnlockResult{
		SharesAvailable:      sharesAvailable,
		SharesNeeded:         sharesNeeded,
		UnlockedGrantIndexes: unlockedIndexes,
		Legacy:               legacy,
	}
	if sharesAvailable < sharesNeeded {
		return nil, result, nil
	}

	// Reconstruct the Ristretto255 master secret and decrypt the payload.
	recovered, err := secretsharing.Recover(uint(threshold), collected[:sharesNeeded])
	if err != nil {
		return nil, nil, err
	}
	secretBytes, err := recovered.MarshalBinary()
	if err != nil {
		return nil, nil, err
	}
	defer scrub.Scrub(secretBytes)

	// Derive the XChaCha20-Poly1305 key from the recovered scalar.
	encKey := deriveEncKeyFromScalar(secretBytes, envelopeID, context)
	defer scrub.Scrub(encKey[:])
	aead, err := chacha20poly1305.NewX(encKey[:])
	if err != nil {
		return nil, nil, err
	}

	// Open the envelope payload ciphertext and mark the unlock successful.
	ct := env.GetCiphertext()
	if len(ct) < aead.NonceSize()+aead.Overhead() {
		return nil, nil, ErrDecryptionFailed
	}
	plaintext, err := aead.Open(nil, ct[:aead.NonceSize()], ct[aead.NonceSize():], nil)
	if err != nil {
		return nil, nil, ErrDecryptionFailed
	}
	result.Success = true
	return plaintext, result, nil
}

// matchKemPrivKeys maps envelope keypair indexes to matching KEM private keys.
func matchKemPrivKeys(env *Envelope, kemPrivKeys []crypto.KemPrivKey) map[int]crypto.KemPrivKey {
	// Verify each keypair's bundle and match its KEM public key against kemPrivKeys.
	matched := make(map[int]crypto.KemPrivKey)
	for ki, ekp := range env.GetKeypairs() {
		bundle := ekp.GetKeyBundle()
		if bundle == nil {
			continue
		}
		_, kemPub, err := bundle.Verify()
		if err != nil || kemPub == nil {
			continue
		}
		for _, kp := range kemPrivKeys {
			if kp != nil && kp.GetPublic().Equals(kemPub) {
				matched[ki] = kp
				break
			}
		}
	}
	return matched
}
