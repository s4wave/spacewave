package s4wave_timeline_dronesim

// RadioBudgetStats tracks radio wire usage separated into one-time pre-flight
// curve cache loading and live per-frame clock vs trajectory bytes.
type RadioBudgetStats struct {
	// CacheLoadBytes is the one-time pre-arm curve cache bytes uploaded.
	CacheLoadBytes uint64
	// ClockFramesSent is the count of clock-only broadcast frames sent live.
	ClockFramesSent uint64
	// ClockBytesSent is the total clock broadcast wire bytes sent live.
	ClockBytesSent uint64
	// TrajectoryBytesSent is the total per-frame trajectory bytes sent live
	// (zero when operating in onboard curve cache clock-only broadcast mode).
	TrajectoryBytesSent uint64
}
