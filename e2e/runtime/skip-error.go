package runtime

// SkipError records an adapter capability or environment limitation that
// should produce a SKIP row rather than a failed scenario.
type SkipError struct {
	// Control names the unsupported runtime control, if any.
	Control string
	// Reason explains why the scenario was skipped.
	Reason string
}

// Error returns the skip reason, prefixed by the unavailable control.
func (e *SkipError) Error() string {
	if e.Control == "" {
		return e.Reason
	}
	return e.Control + ": " + e.Reason
}
