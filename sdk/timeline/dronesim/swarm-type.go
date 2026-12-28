package s4wave_timeline_dronesim

import (
	"sync/atomic"
	"time"

	s4wave_posetrack "github.com/s4wave/spacewave/sdk/scene/posetrack"
	s4wave_timeline "github.com/s4wave/spacewave/sdk/timeline"
	s4wave_timeline_runner "github.com/s4wave/spacewave/sdk/timeline/runner"
)

// Swarm manages a fleet of simulated drones (default 20), each composed with
// its own device-local SafetyInterlock, subscribed to track/clock, publishing
// live poses on track/pose, and recording trajectories.
type Swarm struct {
	timeline     *s4wave_timeline.Timeline
	tracksByID   map[string]*s4wave_timeline.Track
	drones       []*Drone
	poseSource   *s4wave_posetrack.Source
	recorder     *TrajectoryRecorder
	estimator    *s4wave_timeline_runner.ClockSyncEstimator
	tickInterval time.Duration
	nowFunc      func() int64

	lastTimelineNs atomic.Uint64
	clockConnected atomic.Bool
}
