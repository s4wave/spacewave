package resource_debugdb

import "time"

// SuiteTimer helps run a suite for a target duration.
type SuiteTimer struct {
	// deadline is the time at which the suite should stop running.
	deadline time.Time
}

// NewSuiteTimer creates a timer for a suite's proportional share of the total duration.
func NewSuiteTimer(totalDuration time.Duration, suiteCount, suiteIndex int) *SuiteTimer {
	share := totalDuration / time.Duration(suiteCount)
	return &SuiteTimer{deadline: time.Now().Add(share)}
}

// Running returns true if the suite still has time remaining.
func (t *SuiteTimer) Running() bool {
	return time.Now().Before(t.deadline)
}
