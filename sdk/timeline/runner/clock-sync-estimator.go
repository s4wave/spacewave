package s4wave_timeline_runner

import "sync"

// ClockSyncEstimator maintains a sliding window of RTT samples and selects the
// offset from the minimum-RTT sample to reject asymmetric queueing jitter.
type ClockSyncEstimator struct {
	mu      sync.Mutex
	maxSize int
	samples []ClockSyncSample
	best    ClockSyncSample
	hasBest bool
}
