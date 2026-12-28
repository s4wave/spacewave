package s4wave_timeline_runner

// OutputStopResult reports whether an Output confirmed a Stop or Readiness
// probe cleanly.
type OutputStopResult struct {
	// Confirmed is true when the output explicitly confirmed safe stop or readiness.
	Confirmed bool
	// Detail optionally describes the output status message.
	Detail string
}
