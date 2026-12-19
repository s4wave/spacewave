package os_build_showinfo

// PreviewNode summarizes the planned action, reasons, and dependencies for one package.
type PreviewNode struct {
	// Name is the package identifier from show-info.
	Name string
	// Type is the Buildroot package class such as target, host, or rootfs.
	Type string
	// Virtual reports whether the package is a Buildroot virtual package.
	Virtual bool
	// Version is the package version string.
	Version string
	// ReuseKey is the deterministic reuse key computed for this package.
	ReuseKey string
	// Action is either PreviewActionReuse or PreviewActionBuild.
	Action PreviewAction
	// Reasons lists deterministic sorted invalidation reasons when Action is build.
	Reasons []InvalidationReason
	// Cached holds the matched cached artifact when Action is reuse.
	Cached *CachedArtifact
	// DirectPredecessors lists the package's direct dependency names.
	DirectPredecessors []string
	// Invalidates lists downstream packages invalidated when this package changes.
	Invalidates []string
	// WhyNeeded lists shortest dependency paths from requested or top-level roots to this package.
	WhyNeeded [][]string
	// Downloads lists the source archives declared by this package.
	Downloads []DownloadRequirement
	// EstimatedDurationKnown is false unless measured duration evidence exists.
	EstimatedDurationKnown bool
	// EstimatedDurationSeconds is zero when EstimatedDurationKnown is false.
	EstimatedDurationSeconds int64
}
