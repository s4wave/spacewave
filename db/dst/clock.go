package dst

import (
	"sync"
	"time"
)

// DefaultEpoch is the fixed deterministic starting timestamp for VirtualClock.
var DefaultEpoch = time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC)

// VirtualClock provides a deterministic, thread-safe simulated clock for GC
// grace periods and lease expirations with zero dependence on wall-clock time.
type VirtualClock struct {
	mtx sync.Mutex
	now time.Time
}

// NewVirtualClock constructs a VirtualClock initialized to start (or
// DefaultEpoch when start is zero).
func NewVirtualClock(start time.Time) *VirtualClock {
	if start.IsZero() {
		start = DefaultEpoch
	}
	return &VirtualClock{now: start}
}

// Now returns the current simulated timestamp.
func (c *VirtualClock) Now() time.Time {
	c.mtx.Lock()
	defer c.mtx.Unlock()
	return c.now
}

// Advance moves the simulated clock forward by d and returns the new timestamp.
// Non-positive durations leave the clock unchanged.
func (c *VirtualClock) Advance(d time.Duration) time.Time {
	c.mtx.Lock()
	defer c.mtx.Unlock()
	if d > 0 {
		c.now = c.now.Add(d)
	}
	return c.now
}
