package s4wave_timeline_safety

// InterlockSnapshot captures a consistent point-in-time status of a
// SafetyInterlock.
type InterlockSnapshot struct {
	// AgentID is the guarded agent identifier.
	AgentID string
	// Mode is the current InterlockMode.
	Mode InterlockMode
	// EStopLatched reports whether ESTOP is currently latched.
	EStopLatched bool
	// EStopReason records the initial reason ESTOP was latched.
	EStopReason string
	// SafeToClear reports whether the agent is currently safe for ESTOP reset.
	SafeToClear bool
	// SafeLandEnteredNs is the local timestamp when safe-land was entered (0 if none).
	SafeLandEnteredNs int64
	// LastHeartbeatNs is the local timestamp of the most recent heartbeat.
	LastHeartbeatNs int64
	// ActiveSetpoint is the latest atomically published Setpoint, if any.
	ActiveSetpoint *Setpoint
	// CurrentPosition is the latest reported agent position.
	CurrentPosition Vec3
}
