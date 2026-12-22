package transport_slot

import "github.com/pkg/errors"

var (
	// ErrSuperseded is returned to a caller whose transport another caller
	// replaced before it was ready.
	ErrSuperseded = errors.New("session transport request superseded by newer configuration")
	// ErrStopped is returned to a caller whose transport was stopped before it
	// was ready.
	ErrStopped = errors.New("session transport stopped before ready")
)

// Policy says when Ensure uses the transport that already runs.
type Policy uint8

const (
	// PolicyReplace always starts a new transport.
	PolicyReplace Policy = iota
	// PolicyMatch uses a transport with the same configuration.
	PolicyMatch
	// PolicyFollow uses any transport.
	PolicyFollow
)

// phase is a run's position in its lifecycle.
type phase uint8

const (
	// phaseStarting is starting, and may be between two attempts.
	phaseStarting phase = iota
	// phaseReady is ready for use.
	phaseReady
	// phaseReplaced is closing, or closed, to make way for another run.
	phaseReplaced
	// phaseStopped is closing, or closed, because it was stopped.
	phaseStopped
	// phaseExited failed to start, or ended on its own once ready.
	phaseExited
)
