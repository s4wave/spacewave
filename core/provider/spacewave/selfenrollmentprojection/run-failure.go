package selfenrollmentprojection

// RunFailure describes a failed per-object enrollment.
type RunFailure struct {
	// SharedObjectID is the object the run failed to enroll.
	SharedObjectID string
	// Err is why the enrollment failed.
	Err error
}
