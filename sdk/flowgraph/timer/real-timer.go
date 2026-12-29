package flowgraph_timer

import "time"

// realTimer adapts *time.Timer to the Timer interface.
type realTimer struct {
	// timer is the underlying standard library timer.
	timer *time.Timer
}

// C returns the underlying timer channel.
func (t *realTimer) C() <-chan time.Time {
	return t.timer.C
}

// Stop stops the underlying timer.
func (t *realTimer) Stop() bool {
	return t.timer.Stop()
}

// _ is a type assertion.
var _ Timer = (*realTimer)(nil)
