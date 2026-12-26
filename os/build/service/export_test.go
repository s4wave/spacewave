package os_build_service

// EndActiveRun makes this process stop working on a run, as the end of its
// build does.
func EndActiveRun(parentSpaceID, runID string) {
	defaultHostRecoveryGate.unregisterActiveRun(parentSpaceID, runID)
}
