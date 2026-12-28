package sobject

import (
	"bytes"
	"crypto/sha256"
	"slices"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/hash"
	"github.com/s4wave/spacewave/net/peer"
)

// SOOperationProtocolVersion is the operation format this build writes and accepts.
const SOOperationProtocolVersion = 1

// MaxSOOperationParents bounds the causal parents referenced by one operation.
const MaxSOOperationParents = 256

// soOperationHashDomain separates operation hashes from other SHA-256 digests.
const soOperationHashDomain = "spacewave/sharedobject/operation/v1"

// SOOperationSignatureContext is the signature context of every operation.
// The signed body binds the object, so the context needs no per-operation data.
var SOOperationSignatureContext = baseCryptoContext + "participant_operation_signature"

// SOOperationLink places a new operation in its author's chain and in the
// operation DAG.
type SOOperationLink struct {
	// Nonce is the author sequence of the new operation.
	Nonce uint64
	// PrevOpHash is the hash of the author's previous operation, empty when Nonce is 1.
	PrevOpHash []byte
	// Parents are the other heads the author knows.
	Parents []*SOOperationPosition
	// ConfigHash is the config chain hash the operation is written under.
	ConfigHash []byte
	// KeyEpoch is the key epoch whose key encrypts the operation data.
	KeyEpoch uint64
}

// HashSOOperationInner returns the identity of an operation from its signed body.
func HashSOOperationInner(inner []byte) []byte {
	return domainHash(soOperationHashDomain, inner)
}

// Hash returns the identity of the operation.
func (op *SOOperation) Hash() []byte {
	return HashSOOperationInner(op.GetInner())
}

// BuildSOOperation signs a new operation by the author of privKey.
// opDataEnc should be opData encoded with the key of link.KeyEpoch.
func BuildSOOperation(
	sharedObjectID string,
	privKey crypto.PrivKey,
	opDataEnc []byte,
	link *SOOperationLink,
	opLocalID string,
) (*SOOperation, error) {
	// Identify the author from the signing key.
	peerID, err := peer.IDFromPrivateKey(privKey)
	if err != nil {
		return nil, errors.Wrap(err, "failed to get peer ID from private key")
	}

	// Bind the body to the object, the author chain, the DAG and the config.
	inner := &SOOperationInner{
		PeerId:          peerID.String(),
		LocalId:         opLocalID,
		Nonce:           link.Nonce,
		OpData:          opDataEnc,
		SharedObjectId:  sharedObjectID,
		ProtocolVersion: SOOperationProtocolVersion,
		PrevOpHash:      link.PrevOpHash,
		Parents:         sortedParents(link.Parents, link.PrevOpHash),
		ConfigHash:      link.ConfigHash,
		KeyEpoch:        link.KeyEpoch,
	}
	if err := inner.Validate(); err != nil {
		return nil, err
	}
	innerData, err := inner.MarshalVT()
	if err != nil {
		return nil, errors.Wrap(err, "failed to marshal operation inner data")
	}

	// Sign exactly the encoded body.
	sig, err := peer.NewSignature(SOOperationSignatureContext, privKey, hash.RecommendedHashType, innerData, true)
	if err != nil {
		return nil, errors.Wrap(err, "failed to sign operation")
	}
	op := &SOOperation{Inner: innerData, Signature: sig}
	if err := op.Validate(); err != nil {
		return nil, errors.Wrap(err, "invalid operation")
	}
	return op, nil
}

// sortedParents returns the parents with distinct hashes in hash order,
// without prev.
func sortedParents(parents []*SOOperationPosition, prev []byte) []*SOOperationPosition {
	out := make([]*SOOperationPosition, 0, len(parents))
	for _, parent := range parents {
		if !bytes.Equal(parent.GetOpHash(), prev) {
			out = append(out, parent)
		}
	}
	slices.SortFunc(out, compareOpHash)
	return slices.CompactFunc(out, func(a, b *SOOperationPosition) bool {
		return bytes.Equal(a.GetOpHash(), b.GetOpHash())
	})
}

// compareOpHash orders positions by operation hash.
func compareOpHash(a, b *SOOperationPosition) int {
	return bytes.Compare(a.GetOpHash(), b.GetOpHash())
}

// validateLinks checks the operation's chain, parent and config references.
func (i *SOOperationInner) validateLinks() error {
	// The body specifies this protocol and an object.
	if i.GetProtocolVersion() != SOOperationProtocolVersion {
		return errors.Errorf("unsupported operation protocol version %d", i.GetProtocolVersion())
	}
	if i.GetSharedObjectId() == "" {
		return errors.New("operation shared_object_id is empty")
	}

	// The author's first operation has no predecessor. Every later
	// operation references its predecessor.
	prev := i.GetPrevOpHash()
	if i.GetNonce() == 1 && len(prev) != 0 {
		return errors.New("first operation of an author must not name a previous operation")
	}
	if i.GetNonce() > 1 && len(prev) != sha256.Size {
		return errors.New("operation prev_op_hash must be a 32-byte hash")
	}

	// Parents are positions with distinct hashes in hash order and never
	// repeat prev.
	parents := i.GetParents()
	if len(parents) > MaxSOOperationParents {
		return errors.Wrap(ErrMaxCountExceeded, "operation parents")
	}
	for j, parent := range parents {
		if _, err := parsePeerIDField(parent.GetPeerId()); err != nil {
			return errors.Wrapf(err, "parents[%d]", j)
		}
		if parent.GetNonce() == 0 {
			return errors.Errorf("parents[%d]: nonce must be positive", j)
		}
		if len(parent.GetOpHash()) != sha256.Size {
			return errors.Errorf("parents[%d] must name a 32-byte hash", j)
		}
		if j > 0 && compareOpHash(parents[j-1], parent) >= 0 {
			return errors.New("operation parents must be strictly sorted by hash")
		}
		if bytes.Equal(parent.GetOpHash(), prev) {
			return errors.New("operation parents must not repeat prev_op_hash")
		}
	}

	// The operation references the config it was written under.
	if len(i.GetConfigHash()) != sha256.Size {
		return errors.New("operation config_hash must be a 32-byte hash")
	}
	return nil
}

// Verify authenticates the operation as written for sharedObjectID by the
// author the operation specifies, and returns its body. It does not check
// authorization.
func (op *SOOperation) Verify(sharedObjectID string) (*SOOperationInner, error) {
	// Decode the well-formed body.
	if err := op.Validate(); err != nil {
		return nil, err
	}
	inner, err := op.UnmarshalInner()
	if err != nil {
		return nil, err
	}

	// An operation signed for another object is not valid here.
	if inner.GetSharedObjectId() != sharedObjectID {
		return nil, errors.New("operation is bound to another shared object")
	}

	// The author signed exactly the encoded body.
	signer, err := op.GetSignature().Verify(SOOperationSignatureContext, op.GetInner())
	if err != nil {
		return nil, err
	}
	if signer.String() != inner.GetPeerId() {
		return nil, errors.New("signer peer ID does not match inner peer ID")
	}
	return inner, nil
}

// ValidateSignature authenticates the operation and checks that its author
// may write operations under participants.
func (op *SOOperation) ValidateSignature(sharedObjectID string, participants []*SOParticipantConfig) error {
	inner, err := op.Verify(sharedObjectID)
	if err != nil {
		return err
	}
	for _, p := range participants {
		if p.GetPeerId() == inner.GetPeerId() && CanWriteOps(p.GetRole()) {
			return nil
		}
	}
	return ErrNotParticipant
}
