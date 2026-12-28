package s4wave_timeline_dronesim

import "sync/atomic"

// ClockBroadcastBus models a shared LAN/Wi-Fi/UWB broadcast medium carrying
// compact 32-byte clock-only frames to any number of onboard-cached agents
// while accounting for one-time cache load bytes and live radio bytes.
type ClockBroadcastBus struct {
	// cacheLoadBytes counts one-time pre-flight curve cache load bytes.
	cacheLoadBytes atomic.Uint64
	// clockFramesSent counts live clock broadcast frames transmitted.
	clockFramesSent atomic.Uint64
	// clockBytesSent counts live clock broadcast wire bytes transmitted.
	clockBytesSent atomic.Uint64
	// trajectoryBytesSent counts any per-frame trajectory bytes transmitted.
	trajectoryBytesSent atomic.Uint64
}
