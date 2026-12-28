package s4wave_timeline_dronesim

// OnboardCurveCache holds one agent's pre-compiled Timeline spatial clips in
// contiguous value slices so live flight evaluates poses locally from compact
// clock-only broadcasts with zero per-frame trajectory bytes on the radio and
// zero heap allocations per evaluation.
type OnboardCurveCache struct {
	// trackID is the authored spatial Track ID.
	trackID string
	// frameKey is the default target SpatialFrame key.
	frameKey string
	// clips are the pre-decoded spatial clips sorted by StartNs.
	clips []CachedClip
	// keyframeCount is the total number of cached keyframes across all clips.
	keyframeCount int
	// loadedBytes is the serialized protobuf size loaded once at pre-arm time.
	loadedBytes int
}
