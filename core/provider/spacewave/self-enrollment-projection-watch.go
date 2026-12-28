package provider_spacewave

// SelfEnrollmentProjectionWatch carries the backend wait channels used to keep
// the projection reactive.
type SelfEnrollmentProjectionWatch struct {
	// AccountCh fires when the account changes.
	AccountCh <-chan struct{}
	// RunCh fires when the self-enrollment run changes.
	RunCh <-chan struct{}
	// EntityKeyCh fires when the entity key changes.
	EntityKeyCh <-chan struct{}
}
