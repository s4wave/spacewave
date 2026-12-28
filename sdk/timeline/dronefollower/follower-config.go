package s4wave_timeline_dronefollower

import (
	"time"

	s4wave_posetrack "github.com/s4wave/spacewave/sdk/scene/posetrack"
	s4wave_timeline "github.com/s4wave/spacewave/sdk/timeline"
)

// FollowerConfig configures a closed-loop drone-follower controller composing
// a device-local SafetyInterlock and a FlightController.
type FollowerConfig struct {
	// AgentID identifies the guarded drone agent (defaults to TrackID or "drone-1").
	AgentID string
	// TrackID selects the spatial Track ID on Timeline to follow. When empty,
	// the first unmuted spatial track on Timeline is selected.
	TrackID string
	// FrameKey is the SpatialFrame World key identifying the drone on track/pose.
	// When empty, defaults to the selected track's TargetObjectKey.
	FrameKey string
	// Timeline supplies the authored 3D motion curve and SafetyBounds.
	Timeline *s4wave_timeline.Timeline
	// Controller is the underlying FlightController (MAVLink/PX4, SITL, or a
	// custom backend such as a future ROS 2 adapter). When nil, an in-process
	// SITLController is constructed automatically.
	Controller FlightController
	// TickInterval is the flight control loop step period (default 20 ms).
	TickInterval time.Duration
	// WatchdogTimeout is the runner clock heartbeat timeout (capped at 250 ms).
	WatchdogTimeout time.Duration
	// PoseTimeout is the localization pose dropout timeout (capped at 250 ms).
	PoseTimeout time.Duration
	// SafeLandSpeedMps overrides the vertical safe-land descent speed in m/s.
	SafeLandSpeedMps float64
	// TelemetrySource optionally supplies the track/pose Source for live drone
	// telemetry output.
	TelemetrySource *s4wave_posetrack.Source
	// BoundsPersistPath optionally persists local SafetyBounds on disk.
	BoundsPersistPath string
	// NowFunc optionally overrides the local clock (nanoseconds) for tests.
	NowFunc func() int64
}
