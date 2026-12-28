package s4wave_timeline_safety

import (
	"time"

	s4wave_timeline "github.com/s4wave/spacewave/sdk/timeline"
)

// InterlockConfig configures a device-local SafetyInterlock.
type InterlockConfig struct {
	// AgentID identifies the device or drone guarded by this interlock.
	AgentID string
	// Bounds sets the initial SafetyBounds persisted locally on the device.
	Bounds *s4wave_timeline.SafetyBounds
	// HumanKeepOuts sets optional local human keep-out zones.
	HumanKeepOuts []HumanKeepOut
	// HumanKeepOutRadiusM sets the default human keep-out radius in meters.
	HumanKeepOutRadiusM float64
	// WatchdogTimeout sets the maximum heartbeat gap before entering safe-land.
	// Zero uses Bounds.HeartbeatTimeoutMs (capped at 250 ms) or
	// DefaultWatchdogTimeout (150 ms).
	WatchdogTimeout time.Duration
	// SafeLandAltitudeM is the target ground altitude (+Y) for local safe-land.
	// When unset, defaults to Bounds.MinPosition.Y (or 0).
	SafeLandAltitudeM *float64
	// SafeLandSpeedMps is the vertical descent speed during safe-land.
	SafeLandSpeedMps float64
	// PersistPath optionally persists SafetyBounds locally on disk using
	// protobuf binary encoding so bounds survive disconnects and restarts.
	PersistPath string
	// NowFunc optionally overrides the wall clock (nanoseconds) for testing.
	NowFunc func() int64
}
