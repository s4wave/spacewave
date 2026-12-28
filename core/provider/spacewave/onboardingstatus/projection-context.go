package onboardingstatus

// ProjectionContext carries session-scoped inputs for Onboarding Status, the
// Spacewave cloud session route-status projection served by WatchOnboardingStatus.
type ProjectionContext struct {
	// HasLinkedLocal reports whether the session links a local Space.
	HasLinkedLocal bool
	// LinkedLocalSessionIndex is the session index of the linked local Space.
	LinkedLocalSessionIndex uint32
	// LinkedLocalHasContent reports whether the linked local Space holds any object.
	LinkedLocalHasContent bool
	// HasLinkedCloud reports whether the session links a cloud account.
	HasLinkedCloud bool
	// LinkedCloudSessionIndex is the session index of the linked cloud account.
	LinkedCloudSessionIndex uint32
}
