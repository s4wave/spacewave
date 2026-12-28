package passkeyconfirm

// DesktopResponse is the native desktop passkey confirmation result.
type DesktopResponse struct {
	// AccountID is the account the passkey confirmed.
	AccountID string
	// SessionPeerID is the peer ID of the session the passkey confirmed.
	SessionPeerID string
}
