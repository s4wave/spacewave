package s4wave_timeline_safety

// VerificationError is returned when static SafetyBounds verification rejects
// a Timeline or arming transition.
type VerificationError struct {
	// Report holds the structured list of safety violations.
	Report *VerificationReport
}
