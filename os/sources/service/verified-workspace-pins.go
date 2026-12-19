package os_sources_service

// VerifiedWorkspacePins summarizes all verified Space World provider inputs on
// a SPACEWAVE_OS workspace for both OSSourcesService and os/build/service.
type VerifiedWorkspacePins struct {
	// ReadInputKeys lists every parent Space World object key verified for read-only access.
	ReadInputKeys map[string]struct{}
	// PinsDigest is the deterministic SHA-256 hex digest across all verified provider pins.
	PinsDigest string
	// Sources maps "<slot>:<role>" labels to their verified Space World descriptors.
	Sources map[string]*VerifiedSpaceSource
}
