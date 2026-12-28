package s4wave_timeline_safety

// VerificationReport summarizes the outcome of static SafetyBounds verification.
type VerificationReport struct {
	// Passed is true when zero violations were found.
	Passed bool
	// SamplesChecked is the number of timeline timestamps evaluated.
	SamplesChecked int
	// TracksChecked is the number of active spatial tracks inspected.
	TracksChecked int
	// Violations lists the worst-case violations recorded per offending entity.
	Violations []Violation
}
