package os_sources

// UncarriedSetting documents one setting from a previous provider draft that
// cannot be silently translated into the newly selected provider.
type UncarriedSetting struct {
	// Key is the previous provider's setting key.
	Key string
	// Value is the previous provider's value.
	Value string
	// Reason explains why this setting was not carried over.
	Reason string
}
