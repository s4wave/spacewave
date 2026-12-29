package backup_flowgraph_test

import (
	"time"

	flowgraph_timer "github.com/s4wave/spacewave/sdk/flowgraph/timer"
)

// fakeTimer is a deterministic Timer driven by fakeClock.
type fakeTimer struct {
	// clock owns this timer.
	clock *fakeClock
	// deadline is the UTC instant at which ch fires.
	deadline time.Time
	// ch receives the fire timestamp once.
	ch chan time.Time
	// stopped records whether this timer has fired or been cancelled.
	stopped bool
}

// C returns the delivery channel for this timer.
func (t *fakeTimer) C() <-chan time.Time {
	return t.ch
}

// Stop cancels the timer if it has not yet fired.
func (t *fakeTimer) Stop() bool {
	return t.clock.stopTimer(t)
}

// _ is a type assertion.
var _ flowgraph_timer.Timer = (*fakeTimer)(nil)
