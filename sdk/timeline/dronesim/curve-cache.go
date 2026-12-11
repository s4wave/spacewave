package s4wave_timeline_dronesim

import (
	"cmp"
	"slices"

	"github.com/pkg/errors"
	s4wave_timeline "github.com/s4wave/spacewave/sdk/timeline"
	s4wave_timeline_safety "github.com/s4wave/spacewave/sdk/timeline/safety"
)

// CachedKeyframe is a pre-decoded, value-type 3D motion keyframe stored in an
// agent's onboard curve cache for zero-allocation evaluation during flight.
type CachedKeyframe struct {
	// OffsetNs is the keyframe offset from its enclosing clip start in ns.
	OffsetNs uint64
	// Position is the decoded 3D position in meters.
	Position s4wave_timeline_safety.Vec3
	// Orientation is the normalized unit orientation quaternion.
	Orientation s4wave_timeline_safety.Quat
	// TangentIn is the incoming cubic Bezier tangent offset in meters.
	TangentIn s4wave_timeline_safety.Vec3
	// TangentOut is the outgoing cubic Bezier tangent offset in meters.
	TangentOut s4wave_timeline_safety.Vec3
	// Interpolation selects step, linear, or cubic Bezier interpolation.
	Interpolation s4wave_timeline.CurveInterpolation
}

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

// CompileOnboardCurveCache compiles a spatial Timeline Track into an immutable
// OnboardCurveCache ready for onboard agent storage before arming.
func CompileOnboardCurveCache(trk *s4wave_timeline.Track) (*OnboardCurveCache, error) {
	// Validate that the track is a non-empty, unmuted spatial track.
	if trk.SizeVT() == 0 {
		return nil, errors.New("curve cache requires a non-empty spatial track")
	}
	if trk.GetKind() != s4wave_timeline.TrackKind_TRACK_KIND_SPATIAL {
		return nil, errors.Errorf("track %q is not spatial", trk.GetId())
	}
	if trk.GetMuted() {
		return &OnboardCurveCache{
			trackID:     trk.GetId(),
			frameKey:    trk.GetTargetObjectKey(),
			loadedBytes: trk.SizeVT(),
		}, nil
	}

	// Flatten each spatial clip and its keyframes into contiguous value slices.
	clips := make([]CachedClip, 0, len(trk.GetClips()))
	totalKFs := 0
	for _, clip := range trk.GetClips() {
		sc := clip.GetSpatial()
		if sc.SizeVT() == 0 {
			continue
		}
		kfs := compileKeyframes(sc.GetCurve().GetKeyframes())
		if len(kfs) == 0 {
			continue
		}
		frameKey := sc.GetFrameKey()
		if frameKey == "" {
			frameKey = trk.GetTargetObjectKey()
		}
		clips = append(clips, CachedClip{
			ClipID:    clip.GetId(),
			FrameKey:  frameKey,
			StartNs:   clip.GetStartNs(),
			EndNs:     clip.GetStartNs() + clip.GetDurationNs(),
			Keyframes: kfs,
		})
		totalKFs += len(kfs)
	}

	// Sort clips chronologically by StartNs for fast lookup.
	slices.SortFunc(clips, func(a, b CachedClip) int {
		return cmp.Compare(a.StartNs, b.StartNs)
	})
	return &OnboardCurveCache{
		trackID:       trk.GetId(),
		frameKey:      trk.GetTargetObjectKey(),
		clips:         clips,
		keyframeCount: totalKFs,
		loadedBytes:   trk.SizeVT(),
	}, nil
}

// TrackID returns the authored Track ID compiled into this cache.
func (c *OnboardCurveCache) TrackID() string {
	return c.trackID
}

// FrameKey returns the default SpatialFrame key compiled into this cache.
func (c *OnboardCurveCache) FrameKey() string {
	return c.frameKey
}

// ClipCount returns the number of cached spatial clips.
func (c *OnboardCurveCache) ClipCount() int {
	return len(c.clips)
}

// KeyframeCount returns the total number of cached keyframes across all clips.
func (c *OnboardCurveCache) KeyframeCount() int {
	return c.keyframeCount
}

// LoadedBytes returns the one-time serialized protobuf size loaded into this
// onboard cache before flight.
func (c *OnboardCurveCache) LoadedBytes() int {
	return c.loadedBytes
}

// Evaluate computes the agent's 3D PoseSample at timeNs from the onboard cache
// without touching any protobuf structures or allocating heap memory.
func (c *OnboardCurveCache) Evaluate(timeNs uint64) (s4wave_timeline_safety.PoseSample, bool) {
	// Return early when the cache is nil or holds no clips.
	if c == nil || len(c.clips) == 0 {
		return s4wave_timeline_safety.PoseSample{}, false
	}

	// Find the clip covering timeNs and evaluate its cached keyframes.
	for i := range c.clips {
		clip := &c.clips[i]
		if timeNs < clip.StartNs || timeNs > clip.EndNs {
			continue
		}
		pos, orient := evaluateCachedKeyframes(clip.Keyframes, timeNs-clip.StartNs)
		return s4wave_timeline_safety.PoseSample{
			Position:    pos,
			Orientation: orient,
			ClipID:      clip.ClipID,
			FrameKey:    clip.FrameKey,
		}, true
	}
	return s4wave_timeline_safety.PoseSample{}, false
}

// compileKeyframes decodes protobuf MotionKeyframe3D entries into sorted
// CachedKeyframe values.
func compileKeyframes(kfs []*s4wave_timeline.MotionKeyframe3D) []CachedKeyframe {
	// Decode each keyframe's transform, tangents, and interpolation mode.
	out := make([]CachedKeyframe, 0, len(kfs))
	for _, kf := range kfs {
		tf := kf.GetTransform()
		out = append(out, CachedKeyframe{
			OffsetNs:      kf.GetOffsetNs(),
			Position:      s4wave_timeline_safety.Vec3FromProto(tf.GetPosition()),
			Orientation:   s4wave_timeline_safety.QuatFromProto(tf.GetOrientation()),
			TangentIn:     s4wave_timeline_safety.Vec3FromProto(kf.GetTangentIn()),
			TangentOut:    s4wave_timeline_safety.Vec3FromProto(kf.GetTangentOut()),
			Interpolation: kf.GetInterpolation(),
		})
	}
	slices.SortFunc(out, func(a, b CachedKeyframe) int {
		return cmp.Compare(a.OffsetNs, b.OffsetNs)
	})
	return out
}

// evaluateCachedKeyframes evaluates sorted CachedKeyframes at offsetNs using
// binary search for O(log K) lookup.
func evaluateCachedKeyframes(kfs []CachedKeyframe, offsetNs uint64) (s4wave_timeline_safety.Vec3, s4wave_timeline_safety.Quat) {
	// Handle boundary offsets at or outside the first and last keyframes.
	n := len(kfs)
	if n == 1 || offsetNs <= kfs[0].OffsetNs {
		return kfs[0].Position, kfs[0].Orientation
	}
	last := kfs[n-1]
	if offsetNs >= last.OffsetNs {
		return last.Position, last.Orientation
	}

	// Binary search for the bracketing keyframe pair [k0, k1] containing offsetNs.
	lo, hi := 0, n-1
	for lo+1 < hi {
		mid := lo + (hi-lo)/2
		if kfs[mid].OffsetNs <= offsetNs {
			lo = mid
		} else {
			hi = mid
		}
	}
	k0, k1 := kfs[lo], kfs[hi]

	// Interpolate position and orientation according to k0's interpolation mode.
	dt := k1.OffsetNs - k0.OffsetNs
	if dt == 0 {
		return k1.Position, k1.Orientation
	}
	u := float64(offsetNs-k0.OffsetNs) / float64(dt)
	switch k0.Interpolation {
	case s4wave_timeline.CurveInterpolation_CURVE_INTERPOLATION_STEP:
		return k0.Position, k0.Orientation
	case s4wave_timeline.CurveInterpolation_CURVE_INTERPOLATION_CUBIC_BEZIER:
		c1 := k0.Position.Add(k0.TangentOut)
		c2 := k1.Position.Add(k1.TangentIn)
		return evalCachedCubicBezier(k0.Position, c1, c2, k1.Position, u),
			s4wave_timeline_safety.SlerpQuat(k0.Orientation, k1.Orientation, u)
	default:
		pos := k0.Position.Add(k1.Position.Sub(k0.Position).Scale(u))
		return pos, s4wave_timeline_safety.SlerpQuat(k0.Orientation, k1.Orientation, u)
	}
}

// evalCachedCubicBezier evaluates a 3D cubic Bezier curve at parameter u.
func evalCachedCubicBezier(p0, c1, c2, p1 s4wave_timeline_safety.Vec3, u float64) s4wave_timeline_safety.Vec3 {
	// Evaluate the cubic Bernstein basis polynomials at u.
	omu := 1 - u
	b0 := omu * omu * omu
	b1 := 3 * omu * omu * u
	b2 := 3 * omu * u * u
	b3 := u * u * u
	return s4wave_timeline_safety.Vec3{
		X: b0*p0.X + b1*c1.X + b2*c2.X + b3*p1.X,
		Y: b0*p0.Y + b1*c1.Y + b2*c2.Y + b3*p1.Y,
		Z: b0*p0.Z + b1*c1.Z + b2*c2.Z + b3*p1.Z,
	}
}
