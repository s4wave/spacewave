package s4wave_timeline

// RecordingSampleAt describes the recorded track evaluation at one scrubbed
// timeline clock offset, distinguishing a real recorded sample from an explicit
// missing-sample gap without fabricating interpolated values.
type RecordingSampleAt struct {
	// SourceKey identifies the recording source.
	SourceKey string
	// Label is the display label for the recording source.
	Label string
	// Channel is the optional control channel filter applied.
	Channel string
	// OffsetNs is the scrubbed timeline clock offset evaluated.
	OffsetNs int64
	// InGap is true when no real recorded sample covers OffsetNs.
	InGap bool
	// HasRecorded is true when Recorded holds a real recorded observation.
	HasRecorded bool
	// ExactMatch is true when a present sample fell exactly on OffsetNs.
	ExactMatch bool
	// SampleOffsetNs is the aligned timestamp of the real sample in Recorded.
	SampleOffsetNs int64
	// Recorded is the real recorded observation value when HasRecorded is true.
	Recorded float64
	// HasLastObserved is true when a prior real sample existed before a gap.
	HasLastObserved bool
	// LastObservedOffsetNs is the aligned timestamp of the last real sample before OffsetNs.
	LastObservedOffsetNs int64
	// LastRecorded is the value of the last real sample before OffsetNs.
	LastRecorded float64
	// HasSimulated is true when a simulated control clip covers OffsetNs.
	HasSimulated bool
	// Simulated is the simulated control track value at OffsetNs.
	Simulated float64
}
