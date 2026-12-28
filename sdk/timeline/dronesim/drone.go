package s4wave_timeline_dronesim

import (
	"sync"

	s4wave_timeline_safety "github.com/s4wave/spacewave/sdk/timeline/safety"
)

// Drone simulates one quadrotor agent composed with its own device-local
// SafetyInterlock.
type Drone struct {
	// ID uniquely identifies this drone in the swarm.
	ID string
	// FrameKey is the SpatialFrame World key published on track/pose.
	FrameKey string
	// TrackID is the bound spatial track ID on the Timeline.
	TrackID string
	// Interlock is the device-local SafetyInterlock guarding this drone.
	Interlock *s4wave_timeline_safety.SafetyInterlock

	// curveCache holds this drone's pre-compiled onboard Timeline curves.
	curveCache  *OnboardCurveCache
	mu          sync.Mutex
	position    s4wave_timeline_safety.Vec3
	orientation s4wave_timeline_safety.Quat
	speedMps    float64
}
