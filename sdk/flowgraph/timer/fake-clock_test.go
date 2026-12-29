package flowgraph_timer_test

import (
	"context"
	"slices"
	"time"

	"github.com/aperturerobotics/util/broadcast"
	flowgraph_timer "github.com/s4wave/spacewave/sdk/flowgraph/timer"
)

// fakeClock implements flowgraph_timer.Clock deterministically for tests.
type fakeClock struct {
	// bcast guards now and timers and wakes waiters when timers register.
	bcast broadcast.Broadcast
	// now is the current simulated UTC time.
	now time.Time
	// timers lists active pending timers.
	timers []*fakeTimer
}

// newFakeClock constructs a fakeClock initialized to start (UTC).
func newFakeClock(start time.Time) *fakeClock {
	return &fakeClock{now: start.UTC()}
}

// Now returns the current simulated UTC time.
func (c *fakeClock) Now() time.Time {
	var now time.Time
	c.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		now = c.now
	})
	return now
}

// NewTimer registers a timer that fires when the simulated clock reaches now+d.
func (c *fakeClock) NewTimer(d time.Duration) flowgraph_timer.Timer {
	tm := &fakeTimer{
		clock: c,
		ch:    make(chan time.Time, 1),
	}
	c.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		tm.deadline = c.now.Add(d)
		if d <= 0 {
			tm.stopped = true
			tm.ch <- c.now
		} else {
			c.timers = append(c.timers, tm)
		}
		broadcast()
	})
	return tm
}

// Advance moves the simulated clock forward by d and fires every timer whose
// deadline is at or before the new time.
func (c *fakeClock) Advance(d time.Duration) time.Time {
	var next time.Time
	c.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		c.now = c.now.Add(d)
		next = c.now
		c.fireDueLocked()
		broadcast()
	})
	return next
}

// WaitActiveTimers waits until at least n timers are registered on c.
func (c *fakeClock) WaitActiveTimers(ctx context.Context, n int) error {
	for {
		var count int
		var wait <-chan struct{}
		c.bcast.HoldLock(func(_ func(), getWait func() <-chan struct{}) {
			count = len(c.timers)
			wait = getWait()
		})
		if count >= n {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-wait:
		}
	}
}

// stopTimer removes tm from active timers and reports whether it had not fired.
func (c *fakeClock) stopTimer(tm *fakeTimer) bool {
	var wasActive bool
	c.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		if !tm.stopped {
			tm.stopped = true
			wasActive = true
			c.timers = slices.DeleteFunc(c.timers, func(cur *fakeTimer) bool {
				return cur == tm
			})
			broadcast()
		}
	})
	return wasActive
}

// fireDueLocked fires and removes every timer whose deadline <= c.now.
func (c *fakeClock) fireDueLocked() {
	c.timers = slices.DeleteFunc(c.timers, func(tm *fakeTimer) bool {
		if tm.stopped || tm.deadline.After(c.now) {
			return false
		}
		tm.stopped = true
		select {
		case tm.ch <- c.now:
		default:
		}
		return true
	})
}

// _ is a type assertion.
var _ flowgraph_timer.Clock = (*fakeClock)(nil)
