package s4wave_timeline_dronefollower

import (
	"sync"

	s4wave_timeline_safety "github.com/s4wave/spacewave/sdk/timeline/safety"
)

// SITLController is a deterministic in-process Software-In-The-Loop
// FlightController modeling a quadrotor's arming, closed-loop position/yaw
// tracking, and controlled vertical emergency landing.
type SITLController struct {
	maxSpeedMps float64
	nowFunc     func() int64

	mu              sync.Mutex
	state           TelemetryState
	floorAltM       float64
	descentSpeedMps float64
	hasTarget       bool
	targetPos       s4wave_timeline_safety.Vec3
	targetYaw       float64
	setpointCount   int
	emergencyCount  int
}
