package spacewave_chat

import (
	"context"
	"strings"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/world"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/sirupsen/logrus"
)

// AuthenticatedOperation selects the verified transaction signer on replay.
func (o *AttachChatEnvelopeOp) AuthenticatedOperation() {}

// Validate requires a message of the channel and a valid envelope.
func (o *AttachChatEnvelopeOp) Validate() error {
	if o.GetObjectKey() == "" {
		return world.ErrEmptyObjectKey
	}
	if suffix, ok := strings.CutPrefix(o.GetMessageKey(), o.GetObjectKey()+"/message/"); !ok || suffix == "" {
		return errors.New("chat envelope attachment names no message of the channel")
	}
	if o.GetEnvelope().SizeVT() == 0 {
		return errors.New("chat envelope attachment requires an envelope")
	}
	return o.GetEnvelope().Validate()
}

// ApplyWorldOp attaches the envelope in replay order unless the message holds one.
func (o *AttachChatEnvelopeOp) ApplyWorldOp(ctx context.Context, _ *logrus.Entry, ws world.WorldState, _ peer.ID) (bool, error) {
	err := o.attach(ctx, ws)
	return err != nil && !world.IsOpRefusedError(err), err
}

// attach attaches the envelope in ws. An attachment that the operation or the
// World rules out is a refusal. Any other error, such as a failed read, waits.
func (o *AttachChatEnvelopeOp) attach(ctx context.Context, ws world.WorldState) error {
	// Validate the attachment before reading the message.
	if err := o.Validate(); err != nil {
		return world.NewOpRefusedError(err)
	}

	// An envelope the message already holds stands.
	message, err := world.LookupObjectBody[ChatMessage](ctx, ws, o.GetMessageKey())
	if err != nil {
		return refuseLookup(err)
	}
	if message.GetEnvelope().SizeVT() != 0 {
		return nil
	}

	// The envelope's ID must not identify a message stored under its
	// envelope key.
	envelopeKey, err := EnvelopeMessageKey(o.GetObjectKey(), o.GetEnvelope().GetId())
	if err != nil {
		return world.NewOpRefusedError(err)
	}
	object, found, err := ws.GetObject(ctx, envelopeKey)
	world.ReleaseObjectState(object)
	if err != nil {
		return err
	}
	if found {
		return world.NewOpRefusedError(errors.New("chat envelope ID names another message"))
	}

	// Attach the envelope, in its redacted form when the message is redacted,
	// and apply a redaction that identified the envelope before it was
	// attached.
	message.Envelope = o.GetEnvelope().CloneVT()
	if message.GetRedactedByKey() != "" {
		message.Envelope.Data, message.Envelope.RedactedData = message.Envelope.GetRedactedData(), nil
	}
	if err := applyPendingRedaction(ctx, ws, o.GetObjectKey(), envelopeKey, message); err != nil {
		return err
	}
	return writeObjectBody(ctx, ws, o.GetMessageKey(), message)
}

var _ world.AuthenticatedOperation = (*AttachChatEnvelopeOp)(nil)
