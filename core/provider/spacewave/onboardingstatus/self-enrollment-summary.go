package onboardingstatus

// SelfEnrollmentSummary carries the self-enrollment gate facts used by the
// route-status projection.
type SelfEnrollmentSummary struct {
	// Present reports whether the account carries pending self-enrollment.
	Present bool
	// GenerationKey identifies the pending object set.
	GenerationKey string
	// Count is the number of pending shared objects.
	Count uint32
	// Loaded reports whether the summary was read.
	Loaded bool
}
