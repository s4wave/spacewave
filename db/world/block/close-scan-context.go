package world_block

import "context"

// closeScanContext pairs a non-cancelable caller context with an engine's
// closing context so cancellation is visible synchronously when Close begins,
// without spawning an AfterFunc goroutine.
type closeScanContext struct {
	// Context carries the caller's values. Its Done channel must be nil.
	context.Context
	// closing is the engine's close context.
	closing context.Context
}

// Done returns the engine's closing channel.
func (c closeScanContext) Done() <-chan struct{} {
	return c.closing.Done()
}

// Err returns context.Canceled once the engine begins to close.
func (c closeScanContext) Err() error {
	if c.closing.Err() != nil {
		return context.Canceled
	}
	return nil
}

// _ is a type assertion
var _ context.Context = closeScanContext{}
