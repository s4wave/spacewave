package flowgraph_timer

import "time"

// Timer delivers one notification after a requested wait duration.
type Timer interface {
	// C returns the channel on which the expiration time is delivered.
	C() <-chan time.Time
	// Stop cancels the timer if it has not yet fired and releases resources.
	Stop() bool
}

// Clock provides current time and timer creation so tests can drive schedules
// deterministically without wall-clock sleeps.
type Clock interface {
	// Now returns the current time.
	Now() time.Time
	// NewTimer returns a Timer that fires after duration d.
	NewTimer(d time.Duration) Timer
}

// RealClock implements Clock using the Go standard library time package.
type RealClock struct{}

// NewRealClock constructs a RealClock backed by wall-clock time.
func NewRealClock() RealClock {
	return RealClock{}
}

// Now returns the current UTC time.
func (RealClock) Now() time.Time {
	return time.Now().UTC()
}

// NewTimer constructs a Timer backed by time.NewTimer.
func (RealClock) NewTimer(d time.Duration) Timer {
	return &realTimer{timer: time.NewTimer(d)}
}

// _ is a type assertion.
var _ Clock = RealClock{}
