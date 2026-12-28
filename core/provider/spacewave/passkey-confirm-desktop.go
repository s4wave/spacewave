package provider_spacewave

// ConfirmDesktopPasskeyRequest is the native desktop passkey confirm payload.
type ConfirmDesktopPasskeyRequest struct {
	// Nonce is the one-time desktop confirmation nonce.
	Nonce string
	// Username is the account username the passkey confirms.
	Username string
	// CredentialJSON is the WebAuthn credential assertion as JSON.
	CredentialJSON string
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
