package gdrivetest

// Fault is an injected answer to one call.
type Fault struct {
	// Status answers the call with this error status and a Drive error body.
	Status int
	// Reason is the error reason the error body carries.
	Reason string
	// Message is the error message the error body carries.
	Message string
	// RetryAfter sets the Retry-After header of the error answer.
	RetryAfter string
	// Drop closes the connection instead of answering.
	Drop bool
	// DropAfter is how many bytes of the request body are read before a drop
	// that is not AfterCommit. A chunk keeps the bytes read, rounded down to
	// ChunkUnit, as Drive does.
	DropAfter int
	// AfterCommit serves the call in full before dropping, so its effect
	// stands and only the reply is lost.
	AfterCommit bool
	// Corrupt stores an upload's data with its last byte changed.
	Corrupt bool
	// Hook runs when the fault is taken, before the answer.
	Hook func()
}
