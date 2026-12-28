package s4wave_timeline_dronefollower

// DriverRegistry maps DriverKind values to FlightController factories.
type DriverRegistry struct {
	factories map[DriverKind]DriverFactory
}
