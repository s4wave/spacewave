// Package s4wave_timeline_safety implements static SafetyBounds verification
// for spatial timelines and the device-local SafetyInterlock enforcing local
// bounds, lock-free atomic setpoint handoff, sub-second watchdog safe-land,
// and latched ESTOP recovery.
package s4wave_timeline_safety

import (
	"math"

	s4wave_scene "github.com/s4wave/spacewave/sdk/scene"
	s4wave_timeline "github.com/s4wave/spacewave/sdk/timeline"
)

// Vec3 is a value-type 3D vector in meters (+Y up, glTF convention).
type Vec3 struct {
	// X is the X coordinate in meters.
	X float64
	// Y is the Y (vertical altitude) coordinate in meters.
	Y float64
	// Z is the Z coordinate in meters.
	Z float64
}

// Quat is a value-type unit quaternion (X*i + Y*j + Z*k + W).
type Quat struct {
	// X is the i component.
	X float64
	// Y is the j component.
	Y float64
	// Z is the k component.
	Z float64
	// W is the real component.
	W float64
}

// IdentityQuat returns the identity orientation quaternion.
func IdentityQuat() Quat {
	return Quat{W: 1}
}

// PoseSample is an evaluated 3D pose from a spatial track or motion curve.
type PoseSample struct {
	// Position is the evaluated 3D position in meters.
	Position Vec3
	// Orientation is the evaluated unit orientation quaternion.
	Orientation Quat
	// ClipID is the enclosing clip ID when evaluated from a track.
	ClipID string
	// FrameKey is the SpatialFrame key carried by the spatial clip.
	FrameKey string
}

// Vec3FromProto converts a scene Vec3 protobuf message into a value Vec3.
func Vec3FromProto(v *s4wave_scene.Vec3) Vec3 {
	if v.SizeVT() == 0 {
		return Vec3{}
	}
	return Vec3{X: v.GetX(), Y: v.GetY(), Z: v.GetZ()}
}

// ToProto converts v into a scene Vec3 protobuf message.
func (v Vec3) ToProto() *s4wave_scene.Vec3 {
	return &s4wave_scene.Vec3{X: v.X, Y: v.Y, Z: v.Z}
}

// Sub returns v - o.
func (v Vec3) Sub(o Vec3) Vec3 {
	return Vec3{X: v.X - o.X, Y: v.Y - o.Y, Z: v.Z - o.Z}
}

// Add returns v + o.
func (v Vec3) Add(o Vec3) Vec3 {
	return Vec3{X: v.X + o.X, Y: v.Y + o.Y, Z: v.Z + o.Z}
}

// Scale returns s * v.
func (v Vec3) Scale(s float64) Vec3 {
	return Vec3{X: v.X * s, Y: v.Y * s, Z: v.Z * s}
}

// Norm returns the Euclidean length of v.
func (v Vec3) Norm() float64 {
	return math.Sqrt(v.X*v.X + v.Y*v.Y + v.Z*v.Z)
}

// Distance returns the Euclidean distance between v and o.
func (v Vec3) Distance(o Vec3) float64 {
	return v.Sub(o).Norm()
}

// QuatFromProto converts a scene Quat protobuf message into a normalized Quat,
// defaulting to the identity quaternion when unset or degenerate.
func QuatFromProto(q *s4wave_scene.Quat) Quat {
	if q.SizeVT() == 0 {
		return IdentityQuat()
	}
	return Quat{X: q.GetX(), Y: q.GetY(), Z: q.GetZ(), W: q.GetW()}.Normalize()
}

// ToProto converts q into a scene Quat protobuf message.
func (q Quat) ToProto() *s4wave_scene.Quat {
	return &s4wave_scene.Quat{X: q.X, Y: q.Y, Z: q.Z, W: q.W}
}

// Normalize returns the unit-length quaternion, defaulting to IdentityQuat when
// the norm is zero or non-finite.
func (q Quat) Normalize() Quat {
	n := math.Sqrt(q.X*q.X + q.Y*q.Y + q.Z*q.Z + q.W*q.W)
	if n == 0 || math.IsNaN(n) || math.IsInf(n, 0) {
		return IdentityQuat()
	}
	return Quat{X: q.X / n, Y: q.Y / n, Z: q.Z / n, W: q.W / n}
}

// SlerpQuat spherically interpolates between unit quaternions a and b at
// fraction u in [0, 1].
func SlerpQuat(a, b Quat, u float64) Quat {
	// Align hemispheres so interpolation takes the shortest arc.
	a = a.Normalize()
	b = b.Normalize()
	dot := a.X*b.X + a.Y*b.Y + a.Z*b.Z + a.W*b.W
	if dot < 0 {
		b = Quat{X: -b.X, Y: -b.Y, Z: -b.Z, W: -b.W}
		dot = -dot
	}

	// Fall back to normalized linear interpolation for nearly identical quats.
	if dot > 0.9995 {
		return Quat{
			X: a.X + u*(b.X-a.X),
			Y: a.Y + u*(b.Y-a.Y),
			Z: a.Z + u*(b.Z-a.Z),
			W: a.W + u*(b.W-a.W),
		}.Normalize()
	}

	// Compute spherical interpolation weights along the great circle.
	theta := math.Acos(math.Min(1, math.Max(-1, dot)))
	sinTheta := math.Sin(theta)
	wa := math.Sin((1-u)*theta) / sinTheta
	wb := math.Sin(u*theta) / sinTheta
	return Quat{
		X: wa*a.X + wb*b.X,
		Y: wa*a.Y + wb*b.Y,
		Z: wa*a.Z + wb*b.Z,
		W: wa*a.W + wb*b.W,
	}.Normalize()
}

// AngularDistanceRad returns the shortest-arc angular separation in radians
// between unit quaternions a and b.
func AngularDistanceRad(a, b Quat) float64 {
	// Normalize both inputs and clamp their dot product to [0, 1].
	a = a.Normalize()
	b = b.Normalize()
	dot := math.Abs(a.X*b.X + a.Y*b.Y + a.Z*b.Z + a.W*b.W)
	if dot > 1 {
		dot = 1
	}
	return 2 * math.Acos(dot)
}

// EvaluateCurve evaluates a MotionCurve3D at offsetNs from the clip start.
// Returns false when curve has no keyframes.
func EvaluateCurve(curve *s4wave_timeline.MotionCurve3D, offsetNs uint64) (Vec3, Quat, bool) {
	// Return early when the curve has no keyframes or offset is outside ends.
	kfs := curve.GetKeyframes()
	if len(kfs) == 0 {
		return Vec3{}, IdentityQuat(), false
	}
	if len(kfs) == 1 || offsetNs <= kfs[0].GetOffsetNs() {
		return keyframePose(kfs[0]), keyframeQuat(kfs[0]), true
	}
	last := kfs[len(kfs)-1]
	if offsetNs >= last.GetOffsetNs() {
		return keyframePose(last), keyframeQuat(last), true
	}

	// Find the bracketing keyframe pair [k0, k1] containing offsetNs.
	idx := 0
	for idx+1 < len(kfs) && kfs[idx+1].GetOffsetNs() <= offsetNs {
		idx++
	}
	k0 := kfs[idx]
	if idx+1 >= len(kfs) {
		return keyframePose(k0), keyframeQuat(k0), true
	}
	k1 := kfs[idx+1]

	// Interpolate position and orientation according to k0's interpolation mode.
	dt := k1.GetOffsetNs() - k0.GetOffsetNs()
	if dt == 0 {
		return keyframePose(k1), keyframeQuat(k1), true
	}
	u := float64(offsetNs-k0.GetOffsetNs()) / float64(dt)
	p0, p1 := keyframePose(k0), keyframePose(k1)
	q0, q1 := keyframeQuat(k0), keyframeQuat(k1)
	switch k0.GetInterpolation() {
	case s4wave_timeline.CurveInterpolation_CURVE_INTERPOLATION_STEP:
		return p0, q0, true
	case s4wave_timeline.CurveInterpolation_CURVE_INTERPOLATION_CUBIC_BEZIER:
		c1 := p0.Add(Vec3FromProto(k0.GetTangentOut()))
		c2 := p1.Add(Vec3FromProto(k1.GetTangentIn()))
		return evalCubicBezier(p0, c1, c2, p1, u), SlerpQuat(q0, q1, u), true
	default:
		pos := p0.Add(p1.Sub(p0).Scale(u))
		return pos, SlerpQuat(q0, q1, u), true
	}
}

// EvaluateTrack evaluates a spatial Track at timeNs, returning the active
// PoseSample and true if an active clip covers timeNs.
func EvaluateTrack(trk *s4wave_timeline.Track, timeNs uint64) (PoseSample, bool) {
	// Skip non-spatial or muted tracks.
	if trk.SizeVT() == 0 || trk.GetMuted() || trk.GetKind() != s4wave_timeline.TrackKind_TRACK_KIND_SPATIAL {
		return PoseSample{}, false
	}

	// Find the clip covering timeNs and evaluate its 3D motion curve.
	for _, clip := range trk.GetClips() {
		start := clip.GetStartNs()
		end := start + clip.GetDurationNs()
		if timeNs < start || timeNs > end {
			continue
		}
		sc := clip.GetSpatial()
		if sc.SizeVT() == 0 {
			continue
		}
		pos, orient, ok := EvaluateCurve(sc.GetCurve(), timeNs-start)
		if !ok {
			continue
		}
		frameKey := sc.GetFrameKey()
		if frameKey == "" {
			frameKey = trk.GetTargetObjectKey()
		}
		return PoseSample{
			Position:    pos,
			Orientation: orient,
			ClipID:      clip.GetId(),
			FrameKey:    frameKey,
		}, true
	}
	return PoseSample{}, false
}

// keyframePose extracts the Vec3 position from a MotionKeyframe3D.
func keyframePose(kf *s4wave_timeline.MotionKeyframe3D) Vec3 {
	return Vec3FromProto(kf.GetTransform().GetPosition())
}

// keyframeQuat extracts the normalized Quat orientation from a MotionKeyframe3D.
func keyframeQuat(kf *s4wave_timeline.MotionKeyframe3D) Quat {
	return QuatFromProto(kf.GetTransform().GetOrientation())
}

// evalCubicBezier evaluates a cubic Bezier curve defined by control points
// p0, c1, c2, p1 at parameter u in [0, 1].
func evalCubicBezier(p0, c1, c2, p1 Vec3, u float64) Vec3 {
	// Compute Bernstein basis weights and blend the four control points.
	omu := 1 - u
	b0 := omu * omu * omu
	b1 := 3 * omu * omu * u
	b2 := 3 * omu * u * u
	b3 := u * u * u
	return Vec3{
		X: b0*p0.X + b1*c1.X + b2*c2.X + b3*p1.X,
		Y: b0*p0.Y + b1*c1.Y + b2*c2.Y + b3*p1.Y,
		Z: b0*p0.Z + b1*c1.Z + b2*c2.Z + b3*p1.Z,
	}
}
