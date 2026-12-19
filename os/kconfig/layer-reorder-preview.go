package os_kconfig

// LayerReorderPreview reports the before/after plans and shadowing differences
// resulting from moving one requested layer to a new position.
type LayerReorderPreview struct {
	// Before holds the resolved plan before reordering.
	Before *ResolvedSkiffPlan
	// After holds the resolved plan after reordering.
	After *ResolvedSkiffPlan
	// ReorderedSpecs holds the resulting requested LayerSpec slice.
	ReorderedSpecs []LayerSpec
	// OrderChanged reports whether the effective layer merge order changed.
	OrderChanged bool
	// BuildrootShadowing lists Buildroot shadowing warnings after the reorder.
	BuildrootShadowing []*Diagnostic
	// LinuxShadowing lists Linux kernel shadowing warnings after the reorder.
	LinuxShadowing []*Diagnostic
}
