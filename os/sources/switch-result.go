package os_sources

// SwitchResult holds the preserved prior draft, the active new draft, and the
// explicit list of settings that could not carry across providers.
type SwitchResult struct {
	// PreservedPrevious keeps an immutable clone of the previous provider draft.
	PreservedPrevious *DraftState
	// Active holds the newly selected provider draft.
	Active *DraftState
	// Uncarried lists every previous setting that could not carry over without
	// silent cross-distribution translation.
	Uncarried []UncarriedSetting
}
