package sobject

import (
	"context"

	"github.com/pkg/errors"
	block_transform "github.com/s4wave/spacewave/db/block/transform"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/sirupsen/logrus"
)

// GroupedOperation is one operation of a group written in one state write.
type GroupedOperation struct {
	// Encode returns the operation's data, or none for an acknowledgment. It
	// is called once the group's earlier operations are signed and their
	// receipts published, so the data may name an earlier operation's hash.
	Encode func() ([]byte, error)
	// Receipt is published when the operation is signed, if set.
	Receipt *SignedOperationReceipt
	// LocalID names the operation in the author's queue once it is stored.
	LocalID string
	// Position is the operation's place in the author's chain once it is stored.
	Position *SOOperationPosition
	// Err is nil once the operation was written, and otherwise why it was not.
	// ErrStateWriteUnknown means it may have been, and every signed operation of
	// the group shares it.
	Err error
}

// Fail records why the operation was not written, or that its outcome is
// unknown, and clears the place it was signed for.
func (o *GroupedOperation) Fail(err error) {
	o.LocalID, o.Position, o.Err = "", nil, err
}

// GroupOperationQueuer is a SignedOperationQueuer that writes a group of
// operations, in order, with one state write. Each operation's result is as
// QueueOperationWithReceipt's, and a SettledOperationQueuer also writes nothing
// after QueueOperations returns.
type GroupOperationQueuer interface {
	SignedOperationQueuer
	// QueueOperations signs and writes ops and sets each one's result.
	QueueOperations(ctx context.Context, ops []*GroupedOperation)
}

// AddLocalOperations signs each operation as the owner of privKey, linked
// after the one before it, and writes the state once for all of them. An
// operation that cannot be signed is left out with its Err set, and the rest
// are written without it. The state write stores every signed operation or
// none, so they share its error. OperationGroup.tla models it.
//
// It takes the provider lock and clones and writes the state once per group,
// where AddLocalOperation does so once per operation. In a local Space it waits
// while a removed reader holds the current key.
func (s *SOHost) AddLocalOperations(
	ctx context.Context,
	le *logrus.Entry,
	sfs *block_transform.StepFactorySet,
	privKey crypto.PrivKey,
	ops []*GroupedOperation,
) {
	// Fail every operation left without a result.
	signed := make([]*GroupedOperation, 0, len(ops))
	err := func() error {
		// Serialize nonce selection and admission under the provider lock.
		peerID, err := peer.IDFromPrivateKey(privKey)
		if err != nil {
			return err
		}
		lk, err := s.lockToEncrypt(ctx)
		if err != nil {
			return err
		}
		defer lk.Release()

		// Sign each operation onto the next state.
		next := lk.GetSOState().Clone()
		handle := NewSOStateParticipantHandle(le, sfs, s.sharedObjectID, next, privKey, peerID).WithGrantKeyring(s.keyring)
		for _, op := range ops {
			if op.Err = s.signGrouped(next, handle, privKey, peerID, op); op.Err == nil {
				signed = append(signed, op)
			}
		}
		if len(signed) == 0 {
			return nil
		}

		// Place them in the same write when this peer is the sequencer.
		if _, err := next.sequenceOperations(s.verifier, privKey); err != nil {
			return err
		}
		return lk.WriteSOState(ctx, next)
	}()
	if err == nil {
		return
	}
	for _, op := range ops {
		if op.Err == nil {
			op.Fail(err)
		}
	}
}

// signGrouped signs op after the author's newest operation in next and adds it.
func (s *SOHost) signGrouped(next *SOState, handle *SOStateParticipantHandle, privKey crypto.PrivKey, peerID peer.ID, op *GroupedOperation) error {
	// Read the data, which may name the operation before it.
	data, err := op.Encode()
	if err != nil {
		return err
	}

	// Encode the data for the head of this peer's chain.
	set, err := s.verifier.OperationSet(next)
	if err != nil {
		return err
	}
	link := next.NextOperationLink(set, peerID.String())
	var enc []byte
	if len(data) != 0 {
		xfrm, err := handle.epochTransformer(link.KeyEpoch)
		if err != nil {
			return err
		}
		if enc, err = xfrm.EncodeBlock(data); err != nil {
			return err
		}
	}

	// Sign it, and publish its identity before adding it: an operation that
	// fails here must not be in the state the group writes.
	localID := NewSOOperationLocalID()
	signed, err := BuildSOOperation(s.sharedObjectID, privKey, enc, link, localID)
	if err != nil {
		return err
	}
	position := &SOOperationPosition{PeerId: peerID.String(), Nonce: link.Nonce, OpHash: signed.Hash()}
	if op.Receipt != nil && !op.Receipt.Publish(position) {
		return errors.New("cannot publish signed operation receipt")
	}
	if _, err := next.AddAcceptedOperation(s.sharedObjectID, signed); err != nil {
		return err
	}
	op.LocalID, op.Position = localID, position
	return nil
}
