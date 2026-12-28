package status

// BldrDevtoolManifestBuildRow describes one manifest build status row.
type BldrDevtoolManifestBuildRow struct {
	// ID uniquely identifies the manifest build row.
	ID string
	// BuildTargets lists the build targets requesting this manifest.
	BuildTargets string
	// ManifestID identifies the manifest being built.
	ManifestID string
	// PlatformID is the build platform identifier.
	PlatformID string
	// TargetPlatformIDs lists the resolved target platforms.
	TargetPlatformIDs string
	// BuildType selects the build profile (for example dev or release).
	BuildType string
	// RemoteID identifies the remote build host, if any.
	RemoteID string
	// State is the current manifest build state.
	State BldrDevtoolManifestState
	// CacheHit reports whether the build reused a cached output.
	CacheHit bool
	// FullRebuild reports whether the build performed a full rebuild.
	FullRebuild bool
	// HotRebuild reports whether the build performed an incremental hot rebuild.
	HotRebuild bool
	// WatchedFileCount counts files currently watched for rebuilds.
	WatchedFileCount int
	// DependencyRebuildReason explains why a dependency triggered the rebuild.
	DependencyRebuildReason string
	// Summary is a concise build status message.
	Summary string
	// Error holds the failure message when the build errored.
	Error string
}

func bldrDevtoolManifestBuildRowEqual(a, b BldrDevtoolManifestBuildRow) bool {
	return a.ID == b.ID &&
		a.BuildTargets == b.BuildTargets &&
		a.ManifestID == b.ManifestID &&
		a.PlatformID == b.PlatformID &&
		a.TargetPlatformIDs == b.TargetPlatformIDs &&
		a.BuildType == b.BuildType &&
		a.RemoteID == b.RemoteID &&
		a.State == b.State &&
		a.CacheHit == b.CacheHit &&
		a.FullRebuild == b.FullRebuild &&
		a.HotRebuild == b.HotRebuild &&
		a.WatchedFileCount == b.WatchedFileCount &&
		a.DependencyRebuildReason == b.DependencyRebuildReason &&
		a.Summary == b.Summary &&
		a.Error == b.Error
}
