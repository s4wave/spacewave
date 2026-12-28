package s4wave_timeline_safety

import (
	"sync/atomic"
	"time"
)

// SafetyInterlock enforces device-local safety bounds, lock-free atomic
// setpoint handoff, sub-second watchdog safe-land fallback, and latched ESTOP
// recovery.
type SafetyInterlock struct {
	agentID          string
	watchdogTimeout  time.Duration
	safeLandAltM     float64
	safeLandSpeedMps float64
	persistPath      string
	nowFunc          func() int64

	mode              atomic.Int32
	estopLatched      atomic.Bool
	safeToClear       atomic.Bool
	lastHeartbeatNs   atomic.Int64
	safeLandEnteredNs atomic.Int64
	seq               atomic.Uint64

	estopReason    atomic.Pointer[string]
	bounds         atomic.Pointer[LocalBounds]
	activeSetpoint atomic.Pointer[Setpoint]
	currentPos     atomic.Pointer[Vec3]
}
