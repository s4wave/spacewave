package s4wave_timeline_dronesim

import "sync"

// TrajectoryRecorder stores recorded swarm trajectory samples and replays them
// cleanly into a callback or pose track source.
type TrajectoryRecorder struct {
	mu      sync.RWMutex
	samples []TrajectorySample
}
