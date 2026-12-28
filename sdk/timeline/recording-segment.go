package s4wave_timeline

// RecordingSegment is one contiguous run of present recorded samples with no
// intervening missing-data gap.
type RecordingSegment struct {
	// Points holds the ordered aligned samples belonging to this segment.
	Points []RecordingPoint
}
