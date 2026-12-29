package backup_restore

// WaitingSpaceFolder records a delegated folder whose owning Space was closed
// or inaccessible during restore, or an open Space folder listed in preflight.
type WaitingSpaceFolder struct {
	// Path is the home-relative destination path for the folder.
	Path string
	// SpaceID is the owning Space ID.
	SpaceID string
	// ObjectKey is the CrossSpaceRef object key inside SpaceID.
	ObjectKey string
	// Reason explains why the owning Space could not be restored yet.
	Reason string
}
