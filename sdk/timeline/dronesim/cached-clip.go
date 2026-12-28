package s4wave_timeline_dronesim

// CachedClip is one pre-decoded spatial clip inside an OnboardCurveCache.
type CachedClip struct {
	// ClipID is the authored clip identifier.
	ClipID string
	// FrameKey is the target SpatialFrame key for this clip.
	FrameKey string
	// StartNs is the clip start time on the Timeline in nanoseconds.
	StartNs uint64
	// EndNs is the inclusive clip end time (StartNs + DurationNs) in ns.
	EndNs uint64
	// Keyframes are the clip's motion keyframes sorted by OffsetNs.
	Keyframes []CachedKeyframe
}
