package s4wave_timeline_dronefollower

import s4wave_timeline_safety "github.com/s4wave/spacewave/sdk/timeline/safety"

// PositionYawSetpoint is a position and yaw target sent to a FlightController.
// Position uses Spacewave's canonical +Y-up coordinate frame; backend drivers
// (such as MAVLink Local NED or future ROS 2 adapters) convert into their
// native wire frame at the driver boundary.
type PositionYawSetpoint struct {
	// Position is the target 3D position in meters (+Y up).
	Position s4wave_timeline_safety.Vec3
	// YawRad is the target yaw angle in radians about +Y.
	YawRad float64
	// TimestampNs is the local command timestamp in nanoseconds.
	TimestampNs int64
}
