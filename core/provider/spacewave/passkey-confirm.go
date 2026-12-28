package provider_spacewave

import (
	"context"
	"net/http"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/provider/spacewave/passkeyconfirm"
)

// ConfirmPasskeySignupRequest is the browser-owned passkey signup payload.
type ConfirmPasskeySignupRequest struct {
	// CredentialJSON is the WebAuthn credential creation response as JSON.
	CredentialJSON string
	// Username is the account username the passkey is for.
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
	// PrfSalt is the PRF salt the request used.
	PrfSalt string
	// AuthParams carries the Chromium auth params as JSON.
	AuthParams string
}

// postPasskeyConfirm posts a PasskeyConfirmRequest and returns the response body.
func postPasskeyConfirm(
	ctx context.Context,
	httpCli *http.Client,
	endpoint string,
	req *passkeyconfirm.Request,
) ([]byte, error) {
	// Post the confirmation.
	body, err := passkeyconfirm.MarshalRequest(req)
	if err != nil {
		return nil, errors.Wrap(err, "marshal passkey confirm request")
	}
	return postUnsigned(ctx, httpCli, endpoint, passkeyconfirm.Path, body, nil)
}

// ConfirmPasskeySignup posts the web passkey signup confirm request.
func ConfirmPasskeySignup(
	ctx context.Context,
	httpCli *http.Client,
	endpoint string,
	req *ConfirmPasskeySignupRequest,
) error {
	confirmReq := &passkeyconfirm.Request{
		CredentialJSON:   req.CredentialJSON,
		Username:         req.Username,
		WrappedEntityKey: req.WrappedEntityKey,
		EntityPeerID:     req.EntityPeerID,
		SessionPeerID:    req.SessionPeerID,
		PinWrapped:       req.PinWrapped,
		PrfCapable:       req.PrfCapable,
		PrfSalt:          req.PrfSalt,
		AuthParams:       req.AuthParams,
	}
	if _, err := postPasskeyConfirm(ctx, httpCli, endpoint, confirmReq); err != nil {
		return err
	}
	return nil
}

// ConfirmDesktopPasskey posts the native desktop passkey confirm request.
func ConfirmDesktopPasskey(
	ctx context.Context,
	httpCli *http.Client,
	endpoint string,
	req *ConfirmDesktopPasskeyRequest,
) (*ConfirmDesktopPasskeyResponse, error) {
	// Build the confirm request from the desktop payload.
	confirmReq := &passkeyconfirm.Request{
		CredentialJSON:   req.CredentialJSON,
		Username:         req.Username,
		WrappedEntityKey: req.WrappedEntityKey,
		EntityPeerID:     req.EntityPeerID,
		SessionPeerID:    req.SessionPeerID,
		PinWrapped:       req.PinWrapped,
		PrfCapable:       req.PrfCapable,
		PrfSalt:          req.PrfSalt,
		AuthParams:       req.AuthParams,
	}
	respBody, err := postPasskeyConfirm(ctx, httpCli, endpoint, confirmReq)
	if err != nil {
		return nil, err
	}
	parsed, err := passkeyconfirm.ParseDesktopResponse(respBody)
	if err != nil {
		return nil, errors.Wrap(err, "unmarshal desktop passkey confirm response")
	}
	return &ConfirmDesktopPasskeyResponse{
		AccountID:     parsed.AccountID,
		SessionPeerID: parsed.SessionPeerID,
	}, nil
}
