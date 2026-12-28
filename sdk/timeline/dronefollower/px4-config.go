package s4wave_timeline_dronefollower

// PX4Config configures a PX4Controller's MAVLink system/component addressing.
type PX4Config struct {
	// Transport delivers encoded MAVLink v2 frames to PX4.
	Transport MAVLinkTransport
	// SystemID is the ground-station/companion MAVLink system ID (default 255).
	SystemID uint8
	// ComponentID is the companion MAVLink component ID (default 190).
	ComponentID uint8
	// TargetSystem is the PX4 vehicle MAVLink system ID (default 1).
	TargetSystem uint8
	// TargetComponent is the PX4 autopilot MAVLink component ID (default 1).
	TargetComponent uint8
	// NowFunc optionally overrides the local clock (nanoseconds).
	NowFunc func() int64
}
