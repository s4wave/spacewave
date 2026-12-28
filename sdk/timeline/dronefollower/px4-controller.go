package s4wave_timeline_dronefollower

import (
	"sync"
	"sync/atomic"
)

// PX4Controller implements FlightController using PX4 MAVLink v2 offboard
// messages (SET_POSITION_TARGET_LOCAL_NED and COMMAND_LONG).
type PX4Controller struct {
	transport  MAVLinkTransport
	sysID      uint8
	compID     uint8
	targetSys  uint8
	targetComp uint8
	bootNs     int64
	nowFunc    func() int64
	seq        atomic.Uint32

	mu    sync.Mutex
	state TelemetryState
}
