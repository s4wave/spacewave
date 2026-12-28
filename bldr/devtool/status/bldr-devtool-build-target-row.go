package status

// BldrDevtoolBuildTargetRow describes one configured build target.
type BldrDevtoolBuildTargetRow struct {
	// ID uniquely identifies the build target row.
	ID string
	// ManifestIDs lists manifests included in this target.
	ManifestIDs []string
	// ConfiguredTargetIDs lists the configured target identifiers.
	ConfiguredTargetIDs []string
	// ExplicitPlatformIDs lists explicitly requested platform IDs.
	ExplicitPlatformIDs []string
	// ResolvedPlatformIDs lists resolved platform IDs after expansion.
	ResolvedPlatformIDs []string
	// BuildTypes lists build profiles enabled for this target.
	BuildTypes []string
	// Error holds any validation error for this target.
	Error string
}
