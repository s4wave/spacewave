package sobject

import (
	"bytes"
	"crypto/sha256"
	"strings"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/hash"
	"github.com/s4wave/spacewave/net/peer"
)

// SOReplayVersion is the replay rule version this build computes body states
// with.
const SOReplayVersion = 1

// soCheckpointHashDomain separates checkpoint hashes from other SHA-256 digests.
const soCheckpointHashDomain = "spacewave/sharedobject/checkpoint/v1"

// SOCheckpointSignatureContext is the signature context of every checkpoint.
// The signed body binds the object, so the context needs no per-checkpoint data.
var SOCheckpointSignatureContext = baseCryptoContext + "checkpoint_signature"

// HashSOCheckpointInner returns the identity of a checkpoint from its signed body.
func HashSOCheckpointInner(inner []byte) []byte {
	return domainHash(soCheckpointHashDomain, inner)
}

// Hash returns the identity of the checkpoint.
func (c *SOCheckpoint) Hash() []byte {
	return HashSOCheckpointInner(c.GetInner())
}

// BuildSOCheckpoint signs inner as a checkpoint by the owner of privKey.
// inner.StateData must already be encrypted with the key of inner.KeyEpoch.
func BuildSOCheckpoint(privKey crypto.PrivKey, inner *SOCheckpointInner) (*SOCheckpoint, error) {
	// Encode a well-formed body.
	if err := inner.Validate(); err != nil {
		return nil, err
	}
	innerData, err := inner.MarshalVT()
	if err != nil {
		return nil, errors.Wrap(err, "marshal checkpoint inner")
	}

	// Sign exactly the encoded body.
	checkpoint := &SOCheckpoint{Inner: innerData}
	if err := checkpoint.CoSign(privKey); err != nil {
		return nil, err
	}
	return checkpoint, nil
}

// CoSign adds a signature by the owner of privKey. The checkpoint's identity
// covers only its body, so the hash is unchanged. It refuses, leaving c as it
// was, a signature that would make c larger than Verify accepts.
func (c *SOCheckpoint) CoSign(privKey crypto.PrivKey) error {
	// Sign the body.
	sig, err := peer.NewSignature(SOCheckpointSignatureContext, privKey, hash.RecommendedHashType, c.GetInner(), true)
	if err != nil {
		return errors.Wrap(err, "sign checkpoint")
	}

	// Keep the signature only if the signed checkpoint still loads.
	c.Signatures = append(c.Signatures, sig)
	if c.SizeVT() > MaxCheckpointBytes {
		c.Signatures = c.Signatures[:len(c.Signatures)-1]
		return errors.Wrap(ErrMaxSizeExceeded, "signed checkpoint")
	}
	return nil
}

// BuildGenesisSOCheckpoint signs the height 0 checkpoint of a new shared
// object. stateDataEnc is the initial state encrypted with the key of epoch 0.
func BuildGenesisSOCheckpoint(
	privKey crypto.PrivKey,
	sharedObjectID string,
	configHash []byte,
	stateDataEnc []byte,
) (*SOCheckpoint, error) {
	return BuildSOCheckpoint(privKey, &SOCheckpointInner{
		SharedObjectId: sharedObjectID,
		ConfigHash:     configHash,
		StateData:      stateDataEnc,
		ReplayVersion:  SOReplayVersion,
	})
}

// BuildNextCheckpoint signs, as the owner of privKey, the checkpoint after the
// held one that covers every held operation under the current config.
// stateDataEnc is the state after those operations, encrypted with the key of
// the current key epoch.
func (s *SOState) BuildNextCheckpoint(sharedObjectID string, privKey crypto.PrivKey, stateDataEnc []byte) (*SOCheckpoint, error) {
	// Cover every held operation.
	set, err := s.OperationSet(sharedObjectID)
	if err != nil {
		return nil, err
	}
	return set.buildNextCheckpoint(s, privKey, stateDataEnc)
}

// buildNextCheckpoint signs the next checkpoint of state covering every held
// operation, with stateDataEnc encrypted under state's current key epoch.
func (s *SOOperationSet) buildNextCheckpoint(state *SOState, privKey crypto.PrivKey, stateDataEnc []byte) (*SOCheckpoint, error) {
	// Cover the full set, including operations replay has not placed.
	held := make([][]byte, 0, s.Len())
	for key := range s.ops {
		held = append(held, []byte(key))
	}

	// Sign through the same builder as a checkpoint of a stable prefix.
	return state.signStableCheckpoint(s.sharedObjectID, s, privKey, held, stateDataEnc, nil)
}

// UnmarshalInner decodes and checks the checkpoint body.
func (c *SOCheckpoint) UnmarshalInner() (*SOCheckpointInner, error) {
	inner := &SOCheckpointInner{}
	if err := inner.UnmarshalVT(c.GetInner()); err != nil {
		return nil, errors.Wrap(err, "unmarshal checkpoint inner")
	}
	if err := inner.Validate(); err != nil {
		return nil, errors.Wrap(err, "invalid checkpoint inner")
	}
	return inner, nil
}

// Validate checks the checkpoint body's structure.
func (i *SOCheckpointInner) Validate() error {
	// The body identifies an object, a config and a known replay rule.
	if i.GetSharedObjectId() == "" {
		return ErrEmptySharedObjectID
	}
	if len(i.GetConfigHash()) != sha256.Size {
		return errors.New("checkpoint config_hash must be a 32-byte hash")
	}
	if i.GetReplayVersion() != SOReplayVersion {
		return errors.Errorf("unsupported checkpoint replay version %d", i.GetReplayVersion())
	}
	if len(i.GetStateData()) > MaxCheckpointBytes {
		return ErrMaxSizeExceeded
	}

	// Genesis starts the chain. Every later checkpoint references its
	// predecessor.
	if i.GetHeight() == 0 {
		if len(i.GetPrevCheckpointHash()) != 0 || len(i.GetAuthors()) != 0 || i.GetSequence() != nil {
			return errors.New("genesis checkpoint must not name previous operations")
		}
		return nil
	}
	if len(i.GetPrevCheckpointHash()) != sha256.Size {
		return errors.New("checkpoint prev_checkpoint_hash must be a 32-byte hash")
	}
	if err := validateSequenceHead("checkpoint sequence", i.GetSequence()); err != nil {
		return err
	}
	if err := validateAuthorHeads("outcomes prev_authors", i.GetOutcomes().GetPrevAuthors().GetAuthors()); err != nil {
		return err
	}

	// Check carried entries even with CarriedOutcomesEnv off, so a checkpoint
	// is valid or not whatever the reader's switch says. A reader with the
	// switch off accepts a signer's entries and decides nothing from them,
	// and a signer with it off writes none.
	if err := validateCarried(i.GetHeight(), i.GetOutcomes().GetCarried()); err != nil {
		return err
	}
	return validateAuthorHeads("authors", i.GetAuthors())
}

// validatePosition checks that pos identifies a real operation.
func validatePosition(pos *SOOperationPosition) error {
	if _, err := parsePeerIDField(pos.GetPeerId()); err != nil {
		return err
	}
	if pos.GetNonce() == 0 || len(pos.GetOpHash()) != sha256.Size {
		return errors.New("position must name an operation")
	}
	return nil
}

// validateAuthorHeads checks that each author appears once, in peer ID order,
// at a real operation. field identifies the list in errors.
func validateAuthorHeads(field string, authors []*SOOperationPosition) error {
	for j, author := range authors {
		if err := validatePosition(author); err != nil {
			return errors.Wrapf(err, "%s[%d]", field, j)
		}
		if j > 0 && strings.Compare(authors[j-1].GetPeerId(), author.GetPeerId()) >= 0 {
			return errors.Errorf("%s must be strictly sorted by peer_id", field)
		}
	}
	return nil
}

// Verify authenticates every signature on the checkpoint as written for
// sharedObjectID and returns the body and the signers. It does not check that
// a signer holds authority or verify the commit. ValidateAuthority does.
func (c *SOCheckpoint) Verify(sharedObjectID string) (*SOCheckpointInner, []string, error) {
	// Decode the well-formed body bound to this object.
	if len(c.GetInner()) == 0 {
		return nil, nil, ErrEmptyInnerData
	}
	if len(c.GetSignatures()) == 0 && len(c.GetCommit()) == 0 {
		return nil, nil, errors.New("checkpoint has no signature or commit")
	}

	// No config is in hand here, so the encoded size bounds the signature
	// work. VerifyCommit bounds the commit by the voters of its config.
	if c.SizeVT() > MaxCheckpointBytes {
		return nil, nil, ErrMaxCountExceeded
	}
	inner, err := c.UnmarshalInner()
	if err != nil {
		return nil, nil, err
	}
	if inner.GetSharedObjectId() != sharedObjectID {
		return nil, nil, errors.New("checkpoint is bound to another shared object")
	}

	// Every signature covers exactly the encoded body, once per signer.
	signers := make([]string, 0, len(c.GetSignatures()))
	seen := make(map[string]struct{}, len(c.GetSignatures()))
	for i, sig := range c.GetSignatures() {
		signer, err := sig.Verify(SOCheckpointSignatureContext, c.GetInner())
		if err != nil {
			return nil, nil, errors.Wrapf(err, "signatures[%d]", i)
		}
		if _, ok := seen[signer.String()]; ok {
			return nil, nil, errors.Errorf("signatures[%d]: duplicate signer", i)
		}
		seen[signer.String()] = struct{}{}
		signers = append(signers, signer.String())
	}
	return inner, signers, nil
}

// ValidateAuthority authenticates the checkpoint and checks that cfg
// authorizes it. cfg vouches for its sealed checkpoint by hash. Otherwise,
// under group control, a commit of cfg's voters decided it under cfg, and
// under owner control an owner of cfg signed it.
func (c *SOCheckpoint) ValidateAuthority(sharedObjectID string, cfg *SharedObjectConfig) (*SOCheckpointInner, error) {
	// Each signer is a distinct participant of cfg, so cfg bounds the
	// signature work before any signature is checked.
	if len(c.GetSignatures()) > len(cfg.GetParticipants()) {
		return nil, errors.Wrap(ErrMaxCountExceeded, "checkpoint signatures")
	}

	// Authenticate the body and its signatures.
	inner, signers, err := c.Verify(sharedObjectID)
	if err != nil {
		return nil, err
	}
	if sealed := cfg.GetSealedCheckpoint(); sealed.GetHeight() == inner.GetHeight() && bytes.Equal(sealed.GetHash(), c.Hash()) {
		return inner, nil
	}

	// A group decides each checkpoint under its current config.
	if cfg.IsGroupControl() {
		if !bytes.Equal(inner.GetConfigHash(), cfg.GetConfigChainHash()) {
			return nil, errors.New("checkpoint was not decided under the held config")
		}
		err := VerifyCommit(sharedObjectID, cfg, inner.GetHeight(), c.Hash(), c.GetCommit())
		if err != nil {
			return nil, errors.Wrap(err, "checkpoint commit")
		}
		return inner, nil
	}

	// An owner signs under owner control.
	signed := make(map[string]struct{}, len(signers))
	for _, signer := range signers {
		signed[signer] = struct{}{}
	}
	for _, p := range cfg.GetParticipants() {
		if _, ok := signed[p.GetPeerId()]; ok && IsOwner(p.GetRole()) {
			return inner, nil
		}
	}
	return nil, errors.New("checkpoint is not signed by an owner")
}
