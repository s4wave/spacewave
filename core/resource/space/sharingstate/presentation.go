package sharingstate

// ParticipantPresentation contains account labels used by sharing rows.
type ParticipantPresentation struct {
	// SelfAccountID is the viewer's account ID.
	SelfAccountID string
	// SelfPeerID is the viewer's Session peer, which a Space may list beside
	// the storage peer that writes for the Session.
	SelfPeerID string
	// SelfEntityID is the viewer's entity label, shown for its own account.
	SelfEntityID string
	// AccountLabels maps account IDs to their entity labels.
	AccountLabels map[string]string
}
