package provider_spacewave

// ConfirmDesktopPasskeyResponse is the native desktop passkey confirm response.
type ConfirmDesktopPasskeyResponse struct {
	// AccountID is the account the passkey confirmed.
	AccountID string
	// SessionPeerID is the peer ID of the session the passkey confirmed.
	SessionPeerID string
}
