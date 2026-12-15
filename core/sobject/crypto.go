package sobject

import (
	"crypto/sha256"
	"encoding/binary"

	"github.com/aperturerobotics/util/scrub"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/hash"
	"github.com/s4wave/spacewave/net/peer"
)

// baseCryptoContext is the base string for the crypto context.
var baseCryptoContext = "sobject 2024-05-22T20:10:42.613604Z shared object crypto ctx v1."

// BuildSOGrantSignatureContext builds the context string for a signature on a SOGrant.
func BuildSOGrantSignatureContext(sharedObjectID string, signerPeerID, recipientPeerID string) string {
	return baseCryptoContext + "grant_signature " + sharedObjectID + " signer " + signerPeerID + " recipient " + recipientPeerID
}

// BuildSOGrantEncContext builds the context for encrypting a SOGrant's inner data.
func BuildSOGrantEncContext(sharedObjectID string, fromPeerID string, recipientPeerID string) string {
	return baseCryptoContext + "grant_enc_inner " + sharedObjectID + " signer " + fromPeerID + " recipient " + recipientPeerID
}

// domainHash returns the SHA-256 digest of domain, the big-endian length of
// inner, and inner, so a digest of one record kind never equals another's.
func domainHash(domain string, inner []byte) []byte {
	// Hash the length-framed body without copying it.
	digest := sha256.New()
	var length [8]byte
	binary.BigEndian.PutUint64(length[:], uint64(len(inner)))
	digest.Write([]byte(domain))
	digest.Write(length[:])
	digest.Write(inner)
	return digest.Sum(nil)
}

// EncryptSOGrant encrypts the inner data of a SOGrant to a legacy Ed25519 public key.
// The privKey is also used to sign the inner data.
func EncryptSOGrant(privKey crypto.PrivKey, toPubKey crypto.PubKey, sharedObjectID string, nextInner *SOGrantInner) (*SOGrant, error) {
	// Resolve the recipient peer ID before sealing with legacy Curve25519.
	toPeerID, err := peer.IDFromPublicKey(toPubKey)
	if err != nil {
		return nil, err
	}
	return encryptSOGrantWithSealer(privKey, toPeerID, sharedObjectID, nextInner, func(encCtx string, plaintext []byte) ([]byte, error) {
		return peer.EncryptToPubKey(toPubKey, encCtx, plaintext)
	})
}

// EncryptSOGrantWithKem encrypts the inner data of a SOGrant to an independent
// KEM encapsulation key (such as X-Wing) for recipientID and signs it with privKey.
func EncryptSOGrantWithKem(privKey crypto.PrivKey, recipientID peer.ID, recipientKem crypto.KemPubKey, sharedObjectID string, nextInner *SOGrantInner) (*SOGrant, error) {
	// Seal the grant inner data with hybrid PQ KEM encapsulation.
	return encryptSOGrantWithSealer(privKey, recipientID, sharedObjectID, nextInner, func(encCtx string, plaintext []byte) ([]byte, error) {
		return peer.SealToKey(recipientKem, encCtx, plaintext)
	})
}

// encryptSOGrantWithSealer serializes, seals, and signs a SOGrant using sealFn.
func encryptSOGrantWithSealer(
	privKey crypto.PrivKey,
	toPeerID peer.ID,
	sharedObjectID string,
	nextInner *SOGrantInner,
	sealFn func(encCtx string, plaintext []byte) ([]byte, error),
) (*SOGrant, error) {
	// Bind the grant to its signer and recipient.
	signerPeerID, err := peer.IDFromPrivateKey(privKey)
	if err != nil {
		return nil, err
	}
	signerPeerIDStr := signerPeerID.String()
	toPeerIDStr := toPeerID.String()

	// Serialize a valid grant before sealing its inner data.
	if err := nextInner.Validate(); err != nil {
		return nil, err
	}
	nextInnerData, err := nextInner.MarshalVT()
	if err != nil {
		return nil, err
	}
	defer scrub.Scrub(nextInnerData)
	if len(nextInnerData) == 0 {
		return nil, ErrEmptyInnerData
	}

	// Seal the inner data under the signer/recipient context.
	innerDataEnc, err := sealFn(
		BuildSOGrantEncContext(sharedObjectID, signerPeerIDStr, toPeerIDStr),
		nextInnerData,
	)
	if err != nil {
		return nil, err
	}

	// Sign the sealed grant ciphertext with the issuer's private key.
	sig, err := peer.NewSignature(
		BuildSOGrantSignatureContext(sharedObjectID, signerPeerIDStr, toPeerIDStr),
		privKey,
		hash.RecommendedHashType,
		innerDataEnc,
		true,
	)
	if err != nil {
		scrub.Scrub(innerDataEnc)
		return nil, err
	}

	return &SOGrant{
		PeerId:    toPeerIDStr,
		InnerData: innerDataEnc,
		Signature: sig,
	}, nil
}

// DecryptInnerData decrypts the inner data of a legacy Ed25519 SOGrant.
func (g *SOGrant) DecryptInnerData(privKey crypto.PrivKey, sharedObjectID string) (*SOGrantInner, error) {
	return g.DecryptInnerDataWithKem(privKey, nil, sharedObjectID)
}

// DecryptInnerDataWithKem decrypts a SOGrant, using kemPriv for hybrid PQ
// KEM-sealed grants and falling back to privKey for legacy Curve25519 grants.
func (g *SOGrant) DecryptInnerDataWithKem(privKey crypto.PrivKey, kemPriv crypto.KemPrivKey, sharedObjectID string) (*SOGrantInner, error) {
	inner, _, err := g.OpenInnerData(privKey, kemPriv, sharedObjectID)
	return inner, err
}

// OpenInnerData decrypts a SOGrant as DecryptInnerDataWithKem does and reports
// whether the grant opened only through the legacy derivation of GoScript
// v0.5.5 browser builds (see blake3legacy). It opens exactly the grants
// DecryptInnerDataWithKem opens: legacy only reports which derivation did. A
// KEM-sealed grant is never legacy.
func (g *SOGrant) OpenInnerData(privKey crypto.PrivKey, kemPriv crypto.KemPrivKey, sharedObjectID string) (*SOGrantInner, bool, error) {
	// Resolve the KEM private key from a wrapped PQ identity when not supplied.
	if kemPriv == nil {
		if b, ok := privKey.(peer.BundlePrivKey); ok {
			kemPriv = b.GetKemPrivKey()
		}
	}

	// Derive the decryption context bound to the grant's signer and recipient.
	_, signer, err := g.GetSignature().Signer()
	if err != nil {
		return nil, false, err
	}
	encCtx := BuildSOGrantEncContext(sharedObjectID, signer.String(), g.GetPeerId())

	// Dispatch by self-describing KEM header vs Curve25519 ciphertext, which
	// opens through the current derivation first and the legacy one second.
	var innerDataDec []byte
	var legacy bool
	if peer.IsSealedKem(g.GetInnerData()) {
		innerDataDec, err = peer.OpenWithKey(kemPriv, encCtx, g.GetInnerData())
	} else {
		innerDataDec, legacy, err = peer.OpenStoredWithPrivKey(privKey, encCtx, g.GetInnerData())
	}
	if err != nil {
		return nil, false, err
	}

	// Decode the plaintext, then scrub it.
	innerDataObj := &SOGrantInner{}
	err = innerDataObj.UnmarshalVT(innerDataDec)
	scrub.Scrub(innerDataDec)
	if err != nil {
		return nil, false, err
	}
	return innerDataObj, legacy, nil
}

// Verify authenticates the grant's signature and returns its signer. It does
// not check that the signer may issue the grant. ValidateSignature does.
func (g *SOGrant) Verify(sharedObjectID string) (string, error) {
	// Identify the signer.
	if len(g.GetInnerData()) == 0 {
		return "", ErrEmptyInnerData
	}
	sig := g.GetSignature()
	pubKey, signer, err := sig.Signer()
	if err != nil {
		return "", err
	}

	// The signature binds the signer and recipient to the encrypted key.
	encContext := BuildSOGrantSignatureContext(sharedObjectID, signer.String(), g.GetPeerId())
	valid, err := sig.VerifyWithPublic(encContext, pubKey, g.GetInnerData())
	if err != nil {
		return "", errors.Wrap(err, "failed to verify signature")
	}
	if !valid {
		return "", peer.ErrSignatureInvalid
	}
	return signer.String(), nil
}

// ValidateSignature authenticates the grant and checks that an owner of cfg,
// a voter under its group control, or the grant's reading recipient signed
// it. Under group control any voter hands the key to a member the group
// admitted.
func (g *SOGrant) ValidateSignature(sharedObjectID string, cfg *SharedObjectConfig) error {
	signer, err := g.Verify(sharedObjectID)
	if err != nil {
		return err
	}
	return g.validateSigner(signer, cfg)
}

// validateSigner checks that signer, which Verify authenticated, is an owner
// of cfg, a voter under its group control, or the grant's reading recipient.
func (g *SOGrant) validateSigner(signer string, cfg *SharedObjectConfig) error {
	for _, p := range cfg.GetParticipants() {
		if p.GetPeerId() != signer {
			continue
		}
		if IsOwner(p.GetRole()) || cfg.VotingWeight(signer) != 0 || (signer == g.GetPeerId() && CanReadState(p.GetRole())) {
			return nil
		}
	}
	return errors.New("grant is not signed by an owner, a voter or its recipient")
}
