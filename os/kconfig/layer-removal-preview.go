package os_kconfig

// LayerRemovalPreview reports the before/after plans and which dependencies
// are dropped versus retained when removing one requested layer.
type LayerRemovalPreview struct {
	// RemovedLayer names the requested layer being previewed for removal.
	RemovedLayer string
	// Before holds the resolved plan before removing the layer.
	Before *ResolvedSkiffPlan
	// After holds the resolved plan after removing the layer.
	After *ResolvedSkiffPlan
	// RemainingSpecs holds the remaining requested LayerSpec slice.
	RemainingSpecs []LayerSpec
	// DroppedLayers lists effective layers removed because no remaining layer needs them.
	DroppedLayers []string
	// RetainedSharedDependencies lists dependencies of RemovedLayer still required by other layers.
	RetainedSharedDependencies []string
}
