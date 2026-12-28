package selfenrollmentprojection

// Summary carries the cached post-login self-enrollment predicate.
type Summary struct {
	// Present reports whether the account carries pending self-enrollment.
	Present bool
	// SharedObjects lists the pending shared objects.
	SharedObjects []string
	// GenerationKey identifies the pending object set.
	GenerationKey string
	// Count is the number of pending shared objects.
	Count uint32
	// Loaded reports whether the summary was read.
	Loaded bool
}
