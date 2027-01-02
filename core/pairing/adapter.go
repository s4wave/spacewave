package pairing

import (
	"context"

	"github.com/s4wave/spacewave/core/provider"
	"github.com/s4wave/spacewave/core/session"
	"github.com/s4wave/spacewave/core/transport"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/peer"
	stream_packet "github.com/s4wave/spacewave/net/stream/packet"
)

// AccountAdapter implements account enrollment through the responsible provider.
// Preparation may reserve local receiving keys but cannot grant account access.
type AccountAdapter interface {
	// OfferPairingAccount describes the local account offered to a pairing peer.
	OfferPairingAccount(context.Context, crypto.PrivKey) (*AccountOffer, error)
	// PreparePairingReceiver reserves receiving state for an offered account.
	PreparePairingReceiver(context.Context, *AccountOffer, peer.ID, peer.ID) (*Receiver, error)
	// EnrollPairingReceiver streams account enrollment checkpoints to the receiver.
	EnrollPairingReceiver(context.Context, *stream_packet.Session, *Enrollment, crypto.PrivKey, peer.ID, peer.ID) error
}

// AccountMerger moves this client's source account into the selected destination.
// Completion requires durable resource and Session transitions while retaining
// source recovery through any interrupted transfer.
type AccountMerger interface {
	// MergePairingAccount preserves the destination identity and its local storage key.
	MergePairingAccount(context.Context, session.Session, provider.ProviderAccount, *session.SessionRef) (func(context.Context) (*session.SessionRef, error), error)
}

// Receiver retains the approved receiving identity through durable attachment.
// Receive consumes provider checkpoints through a final Complete frame. Release
// drops preparation handles while preserving keys and any completed attachment.
type Receiver struct {
	// Transport returns the enrolled Session connection owner after Receive succeeds.
	Transport func(context.Context) (*transport.SessionTransport, error)
	// Identity describes the receiving peer identity proved during enrollment.
	Identity *Identity
	// Receive consumes provider enrollment checkpoints over the pairing stream.
	Receive func(context.Context, *stream_packet.Session) error
	// Release drops preparation handles without discarding completed state.
	Release func()
}

// Session supports one pairing operation within its mounted lifetime.
type Session interface {
	// GetPairingEngine returns the Session's pairing engine.
	GetPairingEngine() (*Engine, error)
	// GetPairingTransport acquires a transport for pairing over the given relay.
	GetPairingTransport(context.Context, Relay) (*transport.SessionTransport, error)
}

// SessionProviderID returns the configured provider selected by an offer.
// Empty identifies local offers from the first account-enrollment protocol.
func SessionProviderID(offer *AccountOffer) string {
	if id := offer.GetProviderId(); id != "" {
		return id
	}
	return "local"
}

// receivingSessionRef returns the Session attached by a successful receiver.
func receivingSessionRef(receiver *Receiver) *session.SessionRef {
	if receiver == nil {
		return nil
	}
	return receiver.Identity.GetSessionRef()
}
