package artifact

// Generation identifies one immutable published release artifact.
type Generation struct {
	// ID identifies the published artifact generation.
	ID string
	// ReleaseDir names the directory containing release output files.
	ReleaseDir string
	// PrerenderDir names the directory containing prerendered output files.
	PrerenderDir string
}
