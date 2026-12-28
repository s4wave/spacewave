package passkeyconfirm

import api "github.com/s4wave/spacewave/core/provider/spacewave/api"

// Path is the cloud API path for passkey confirmation.
const Path = "/api/auth/passkey/confirm"

// Request is the passkey confirmation wire payload.
type Request struct {
	// CredentialJSON is the WebAuthn credential assertion as JSON.
	CredentialJSON string
	// Username is the account username the passkey signs in.
	Username string
	// WrappedEntityKey is the entity key wrapped for the session.
	WrappedEntityKey string
	// EntityPeerID is the peer ID of the entity key.
	EntityPeerID string
	// SessionPeerID is the peer ID of the session.
	SessionPeerID string
	// PinWrapped reports whether WrappedEntityKey is wrapped with the user's PIN.
	PinWrapped bool
	// PrfCapable reports whether the authenticator supports the PRF extension.
	PrfCapable bool
	// PrfSalt is the PRF salt the assertion was made with.
	PrfSalt string
	// AuthParams carries the Chromium auth params as JSON.
	AuthParams string
}

// BuildRequest builds the protobuf request for the passkey confirm endpoint.
func BuildRequest(req *Request) *api.PasskeyConfirmRequest {
	return &api.PasskeyConfirmRequest{
		CredentialJson:   req.CredentialJSON,
		Username:         req.Username,
		WrappedEntityKey: req.WrappedEntityKey,
		EntityPeerId:     req.EntityPeerID,
		SessionPeerId:    req.SessionPeerID,
		PinWrapped:       req.PinWrapped,
		PrfCapable:       req.PrfCapable,
		PrfSalt:          req.PrfSalt,
		AuthParams:       req.AuthParams,
	}
}

// MarshalRequest marshals the passkey confirm request body.
func MarshalRequest(req *Request) ([]byte, error) {
	return BuildRequest(req).MarshalVT()
}

// ParseDesktopResponse parses the native desktop passkey confirmation result.
func ParseDesktopResponse(body []byte) (*DesktopResponse, error) {
	resp := &api.PasskeyConfirmResponse{}
	if err := resp.UnmarshalVT(body); err != nil {
		return nil, err
	}
	return &DesktopResponse{
		AccountID:     resp.GetAccountId(),
		SessionPeerID: resp.GetSessionPeerId(),
	}, nil
}
