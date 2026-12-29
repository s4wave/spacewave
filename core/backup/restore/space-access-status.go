package backup_restore

// SpaceAccessStatus reports whether the operator's Session can currently open
// one owning Space during preflight or restore.
type SpaceAccessStatus struct {
	// SpaceID is the owning Space ID inspected.
	SpaceID string
	// Available is true when the Session can open and read SpaceID.
	Available bool
	// Reason explains why Available is false when the Space is closed.
	Reason string
}
