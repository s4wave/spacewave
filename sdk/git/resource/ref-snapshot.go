package resource_git

// RefSnapshot holds snapshot data for a single reference.
type RefSnapshot struct {
	// Name is the short reference name.
	Name string
	// CommitHash is the commit hash.
	CommitHash string
	// IsHead is true if this ref matches HEAD.
	IsHead bool
}
