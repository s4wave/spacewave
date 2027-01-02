package envelope

import (
	"encoding/hex"
	"io"
	"math"

	"github.com/aperturerobotics/util/scrub"
	"github.com/cloudflare/circl/group"
	"github.com/cloudflare/circl/secretsharing"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/keypem"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/zeebo/blake3"
	"golang.org/x/crypto/chacha20poly1305"
)

// BuildEnvelope creates a new sealed Envelope from a plaintext payload.
//
// The payload is encrypted with XChaCha20-Poly1305 using a key derived from a
// Ristretto255 scalar. The scalar is split into Shamir shares and distributed
// across grants, each encrypted to the specified keypairs.
//
// Context must be the same string when calling UnlockEnvelope.
func BuildEnvelope(
	rnd io.Reader,
	context string,
	payload []byte,
	keypairs []crypto.PubKey,
	config *EnvelopeConfig,
) (*Envelope, error) {
	// Record each recipient's public key in the envelope.
	envKeypairs := make([]*EnvelopeKeypair, len(keypairs))
	for i, kp := range keypairs {
		raw, err := keypem.MarshalPubKeyPem(kp)
		if err != nil {
			return nil, err
		}
		envKeypairs[i] = &EnvelopeKeypair{PubKey: raw}
	}

	// Seal each grant to the signing keys of its recipients.
	return sealEnvelope(rnd, context, payload, envKeypairs, config, func(idx uint32, encCtx string, data []byte) ([]byte, error) {
		return peer.EncryptToPubKey(keypairs[idx], encCtx, data)
	})
}

// sealGrantFunc encrypts one grant's shares to the recipient at keypair index
// idx under encCtx.
type sealGrantFunc func(idx uint32, encCtx string, data []byte) ([]byte, error)

// sealEnvelope encrypts payload under a fresh master secret, splits the secret
// into the shares config grants, and seals each grant with sealGrant to its
// recipients among keypairs.
func sealEnvelope(
	rnd io.Reader,
	context string,
	payload []byte,
	keypairs []*EnvelopeKeypair,
	config *EnvelopeConfig,
	sealGrant sealGrantFunc,
) (*Envelope, error) {
	// Require a payload, recipients, and grants the recipients can unlock.
	if len(payload) == 0 {
		return nil, ErrEmptyPayload
	}
	if len(keypairs) == 0 {
		return nil, ErrNoKeypairs
	}
	shareCount, err := countShares(config, len(keypairs))
	if err != nil {
		return nil, err
	}

	// Generate random Ristretto255 scalar as the master secret.
	secret := group.Ristretto255.RandomNonZeroScalar(rnd)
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

	// Split secret into Shamir shares via CIRCL.
	// threshold=0: degree-0 polynomial, any single share suffices.
	// threshold=N: N+1 shares needed to recover.
	threshold := config.GetThreshold()
	shares := secretsharing.New(rnd, uint(threshold), secret).Share(uint(shareCount))

	// Give each grant the next shares and seal them to its recipients.
	grants := config.GetGrantConfigs()
	envGrants := make([]*EnvelopeGrant, len(grants))
	for gi, gc := range grants {
		n := min(grantShareCount(gc), uint64(len(shares)))
		grantShares := shares[:n]
		shares = shares[n:]
		envGrants[gi], err = buildGrant(grantShares, gc, buildGrantEncContext(envelopeID, context, gi), sealGrant)
		if err != nil {
			return nil, err
		}
	}
	return &Envelope{
		EnvelopeId:  envelopeID,
		ContextHash: hashContext(context),
		Threshold:   threshold,
		Ciphertext:  ciphertext,
		Grants:      envGrants,
		Keypairs:    keypairs,
	}, nil
}

// countShares returns the number of shares config hands out among
// keypairCount recipients. It refuses a grant to an unknown recipient and a
// threshold that every grant together could not meet.
func countShares(config *EnvelopeConfig, keypairCount int) (uint32, error) {
	// Sum the grants' shares in 64 bits, so that large counts cannot wrap.
	grants := config.GetGrantConfigs()
	if len(grants) == 0 {
		return 0, ErrNoGrants
	}
	var count uint64
	for _, gc := range grants {
		count += grantShareCount(gc)
		for _, idx := range gc.GetKeypairIndexes() {
			if uint64(idx) >= uint64(keypairCount) { //nolint:gosec // a length is never negative
				return 0, ErrInvalidKeypairIndex
			}
		}
	}

	// A configured total limits the shares but adds none beyond the grants.
	if total := config.GetTotalShares(); total != 0 {
		count = min(count, uint64(total))
	}
	if count <= uint64(config.GetThreshold()) || count > math.MaxUint32 {
		return 0, ErrInvalidThreshold
	}
	return uint32(count), nil
}

// grantShareCount returns the number of shares gc asks for, one by default.
func grantShareCount(gc *EnvelopeGrantConfig) uint64 {
	return max(uint64(gc.GetShareCount()), 1)
}

// buildGrant seals shares to each recipient of gc under encCtx.
func buildGrant(
	shares []secretsharing.Share,
	gc *EnvelopeGrantConfig,
	encCtx string,
	sealGrant sealGrantFunc,
) (*EnvelopeGrant, error) {
	// Encode the shares, and scrub the plaintext once the grant is sealed.
	inner := &EnvelopeGrantInner{Shares: make([]*EnvelopeShare, 0, len(shares))}
	defer scrubShares(inner)
	for _, share := range shares {
		id, err := share.ID.MarshalBinary()
		if err != nil {
			return nil, err
		}
		value, err := share.Value.MarshalBinary()
		if err != nil {
			return nil, err
		}
		inner.Shares = append(inner.Shares, &EnvelopeShare{Id: id, Value: value})
	}
	data, err := inner.MarshalVT()
	if err != nil {
		return nil, err
	}
	defer scrub.Scrub(data)

	// Seal the encoded shares to each recipient.
	kpIndexes := gc.GetKeypairIndexes()
	ciphertexts := make([][]byte, len(kpIndexes))
	for i, idx := range kpIndexes {
		ciphertexts[i], err = sealGrant(idx, encCtx, data)
		if err != nil {
			return nil, err
		}
	}
	return &EnvelopeGrant{KeypairIndexes: kpIndexes, Ciphertexts: ciphertexts}, nil
}

// scrubShares zeroes the plaintext share values in inner.
func scrubShares(inner *EnvelopeGrantInner) {
	for _, share := range inner.GetShares() {
		scrub.Scrub(share.GetValue())
	}
}
