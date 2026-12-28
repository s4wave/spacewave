package s4wave_timeline_dronefollower

// DriverBuildOptions carries backend-agnostic inputs passed to a DriverFactory
// when constructing a FlightController for a drone-follower node.
type DriverBuildOptions struct {
	// FloorAltitudeM is the local safe-land floor altitude (+Y) in meters.
	FloorAltitudeM float64
	// NowFunc optionally overrides the local clock (nanoseconds).
	NowFunc func() int64
	// MAVLinkTransport optionally supplies the wire transport for DRIVER_KIND_MAVLINK.
	MAVLinkTransport MAVLinkTransport
}
