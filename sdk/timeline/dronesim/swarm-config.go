package s4wave_timeline_dronesim

import (
	"time"

	s4wave_posetrack "github.com/s4wave/spacewave/sdk/scene/posetrack"
	s4wave_timeline "github.com/s4wave/spacewave/sdk/timeline"
)

// SwarmConfig configures a simulated multi-drone Swarm.
type SwarmConfig struct {
	// Timeline is the spatial Timeline supplying per-drone motion curves and
	// SafetyBounds.
	Timeline *s4wave_timeline.Timeline
	// DroneCount is the number of simulated drones. Zero defaults to
	// DefaultDroneCount (20).
	DroneCount int
	// TickInterval is the simulation control loop step period. Zero defaults
	// to 20 ms.
	TickInterval time.Duration
	// WatchdogTimeout is the per-drone SafetyInterlock watchdog timeout (<=250 ms).
	WatchdogTimeout time.Duration
	// SafeLandSpeedMps overrides the safe-land descent speed in m/s.
	SafeLandSpeedMps float64
	// PoseSource optionally supplies the posetrack.Source receiving live poses.
	PoseSource *s4wave_posetrack.Source
	// BoundsPersistDir optionally persists each drone's local SafetyBounds to
	// disk in this directory.
	BoundsPersistDir string
	// NowFunc optionally overrides the wall clock (nanoseconds) for testing.
	NowFunc func() int64
}
