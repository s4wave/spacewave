package s4wave_timeline_safety

import (
	"sync"
	"sync/atomic"
	"time"
)

// SafetyInterlock enforces device-local safety bounds, atomic setpoint handoff,
// sub-second watchdog safe-land fallback, and latched ESTOP recovery. Readers
// take no lock.
type SafetyInterlock struct {
	agentID          string
	watchdogTimeout  time.Duration
	safeLandAltM     float64
	safeLandSpeedMps float64
	persistPath      string
	nowFunc          func() int64

	// transitionMtx orders the writers of mode, estopLatched and activeSetpoint,
	// so a setpoint checked before an ESTOP cannot replace its safe-land
	// setpoint, and clearing one ESTOP cannot drop another.
	transitionMtx sync.Mutex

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
