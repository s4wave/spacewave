package s4wave_timeline

// RecordingPoint is one aligned recorded sample paired with the simulated
// track value evaluated at the same timeline clock offset.
type RecordingPoint struct {
	// OffsetNs is the aligned timestamp on the timeline clock, in nanoseconds.
	OffsetNs int64
	// Recorded is the raw recorded scalar value.
	Recorded float64
	// Simulated is the evaluated track value at OffsetNs when HasSimulated is
	// true.
	Simulated float64
	// HasSimulated reports whether the track produced a simulated value at
	// OffsetNs.
	HasSimulated bool
	// Diff is the absolute difference between Recorded and Simulated when
	// HasSimulated is true.
	Diff float64
}
