package provider_spacebackup

import "time"

// clock is the clock the automatic schedule reads and arms its timer on.
type clock interface {
	// Now returns the current time.
	Now() time.Time
	// NewTimer returns a channel that receives once d has passed, and a
	// function that stops it.
	NewTimer(d time.Duration) (<-chan time.Time, func())
}

// systemClock is the clock of the system's time.
type systemClock struct{}

// Now returns the system time.
func (systemClock) Now() time.Time {
	return time.Now()
}

// NewTimer starts a system timer.
func (systemClock) NewTimer(d time.Duration) (<-chan time.Time, func()) {
	t := time.NewTimer(d)
	return t.C, func() { t.Stop() }
}
