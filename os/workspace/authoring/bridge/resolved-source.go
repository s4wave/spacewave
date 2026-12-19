package os_workspace_authoring_bridge

// ResolvedSource describes a verified, staged read-only source tree checked
// out exclusively from this Space's World.
type ResolvedSource struct {
	// ObjectKey is the verified Space World object key.
	ObjectKey string
	// Pin is the canonical verified commit SHA or UnixFS root ref string.
	Pin string
	// Kind is sourceKindGit or sourceKindUnixFS.
	Kind string
	// StageDir is the server-owned read-only directory containing the checkout.
	StageDir string
}
