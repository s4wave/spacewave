package bldr_manifest_builder_controller

// ManifestBuilderLifecycleState describes builder controller lifecycle state.
type ManifestBuilderLifecycleState int32

const (
	// ManifestBuilderLifecycleStateQueued means the builder is waiting to run.
	ManifestBuilderLifecycleStateQueued ManifestBuilderLifecycleState = iota
	// ManifestBuilderLifecycleStateRunning means the builder is active.
	ManifestBuilderLifecycleStateRunning
	// ManifestBuilderLifecycleStateDone means the builder has a usable result.
	ManifestBuilderLifecycleStateDone
	// ManifestBuilderLifecycleStateError means the builder failed.
	ManifestBuilderLifecycleStateError
)

// ManifestBuilderLifecycleStatus describes one builder controller status event.
type ManifestBuilderLifecycleStatus struct {
	// State is the current builder lifecycle state.
	State ManifestBuilderLifecycleState
	// CacheHit reports whether the build reused a cached output.
	CacheHit bool
	// FullRebuild reports whether a full rebuild ran.
	FullRebuild bool
	// HotRebuild reports whether a hot incremental rebuild ran.
	HotRebuild bool
	// WatchedFileCount counts files currently watched.
	WatchedFileCount int
	// DependencyRebuildReason explains why a dependency triggered the rebuild.
	DependencyRebuildReason string
	// Summary is a concise status message.
	Summary string
	// Error holds the failure message if State is error.
	Error string
}

// ManifestBuilderLifecycleSink consumes builder controller status events.
type ManifestBuilderLifecycleSink interface {
	// SetManifestBuilderLifecycleStatus records one lifecycle status event.
	SetManifestBuilderLifecycleStatus(status ManifestBuilderLifecycleStatus)
}
