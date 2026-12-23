package execution_controller

import (
	"context"
	"time"
)

// waitDeadline waits for a lease deadline by the wall clock. Tests that run
// under a fake clock replace it with waitTimer before any controller starts,
// because a kernel wait never lets fake time advance.
var waitDeadline = waitWallClock

// waitTimer blocks until the wall clock reaches deadline, and reports false if
// ctx ends first. Its timer stops while the system sleeps, so it may return late
// by the time slept.
func waitTimer(ctx context.Context, deadline time.Time) bool {
	// Return at once for a passed deadline or an ended context.
	if ctx.Err() != nil {
		return false
	}
	remaining := untilWallClock(deadline)
	if remaining <= 0 {
		return true
	}

	// Wait again for whatever remains when the wall clock stepped back.
	timer := time.NewTimer(remaining)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return false
		case <-timer.C:
		}
		if remaining = untilWallClock(deadline); remaining <= 0 {
			return true
		}
		timer.Reset(remaining)
	}
}

// untilWallClock returns the wall-clock time left until deadline. It drops the
// deadline's monotonic reading, which would exclude time the system slept.
func untilWallClock(deadline time.Time) time.Duration {
	return time.Until(deadline.Round(0))
}
