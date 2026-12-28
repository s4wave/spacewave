package selfenrollmentprojection

// RunSnapshot is a snapshot of the visible self-enrollment run.
type RunSnapshot struct {
	// Running reports whether the run is active.
	Running bool
	// CurrentSharedObjectID is the object the run is enrolling.
	CurrentSharedObjectID string
	// CompletedIDs lists the objects the run already enrolled.
	CompletedIDs []string
	// Failures lists the objects the run failed to enroll.
	Failures []*RunFailure
}
