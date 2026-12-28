package s4wave_timeline_dronefollower

import (
	"sync/atomic"
	"time"

	s4wave_posetrack "github.com/s4wave/spacewave/sdk/scene/posetrack"
	s4wave_timeline "github.com/s4wave/spacewave/sdk/timeline"
	s4wave_timeline_runner "github.com/s4wave/spacewave/sdk/timeline/runner"
	s4wave_timeline_safety "github.com/s4wave/spacewave/sdk/timeline/safety"
)

// Follower runs the drone-follower control loop: subscribing to track/clock
// (timeline-runner), track/pose (apriltag-detector or mocap localization), and
// track/signal (physical E-Stop), validating setpoints through a device-local
// SafetyInterlock with lock-free atomic.Pointer handoff, commanding a
// FlightController, and publishing live drone telemetry on track/pose.
type Follower struct {
	agentID         string
	track           *s4wave_timeline.Track
	frameKey        string
	interlock       *s4wave_timeline_safety.SafetyInterlock
	fc              FlightController
	telemetrySource *s4wave_posetrack.Source
	estimator       *s4wave_timeline_runner.ClockSyncEstimator
	tickInterval    time.Duration
	poseTimeout     time.Duration
	nowFunc         func() int64

	lastTimelineNs atomic.Uint64
	lastPoseNs     atomic.Int64
	lastCapturedNs atomic.Int64
	emergencySent  atomic.Bool
	clockConnected atomic.Bool
	lastObs        atomic.Pointer[obsPoseSample]
}
