package sobject_invite

import (
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/peer"
)

// ValidateJoinResponse validates a signed join response and returns the
// responder identity. The signature covers the claimed account ID, so a
// valid response's GetAccountId is the responder's own claim.
func ValidateJoinResponse(
	joinResp *sobject.SOJoinResponse,
) (peer.ID, crypto.PubKey, error) {
	// Require a response.
	if joinResp == nil {
		return "", nil, errors.New("join_response is required")
	}

	// Parse the responder's peer ID and public key, then verify the signature
	// and check that its signer (from PeerKeyBundle when present, else pubkey)
	// derives the responder peer ID.
	responderPeerID, err := peer.IDB58Decode(joinResp.GetResponderPeerId())
	if err != nil {
		return "", nil, errors.Wrap(err, "parse responder peer ID")
	}
	responderPubKey, err := crypto.UnmarshalPublicKey(joinResp.GetResponderPubkey())
	if err != nil {
		return "", nil, errors.Wrap(err, "parse responder public key")
	}

	// Require the signature's signer to match the claimed responder identity.
	sig := joinResp.GetSignature()
	if sig == nil {
		return "", nil, errors.New("join response signature is required")
	}
	sigPubKey, derivedPeerID, err := sig.Signer()
	if err != nil {
		return "", nil, errors.Wrap(err, "derive peer ID from join response signature")
	}
	if !sigPubKey.Equals(responderPubKey) {
		return "", nil, errors.New("join response signature public key does not match responder public key")
	}
	if derivedPeerID != responderPeerID {
		return "", nil, errors.New("responder public key does not match responder peer ID")
	}

	// Verify the signature over the signed fields, the claimed account included.
	signData, err := (&sobject.SOJoinResponse{
		InviteId:        joinResp.GetInviteId(),
		ResponderPeerId: joinResp.GetResponderPeerId(),
		ResponderPubkey: joinResp.GetResponderPubkey(),
		AccountId:       joinResp.GetAccountId(),
	}).MarshalVT()
	if err != nil {
		return "", nil, errors.Wrap(err, "marshal join response for verification")
	}
	valid, err := sig.VerifyWithPublic("sobject join response", responderPubKey, signData)
	if err != nil {
		return "", nil, errors.Wrap(err, "verify join response signature")
	}
	if !valid {
		return "", nil, errors.New("join response signature is invalid")
	}

	return responderPeerID, responderPubKey, nil
}
