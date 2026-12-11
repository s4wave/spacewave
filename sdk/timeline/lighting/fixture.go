package s4wave_timeline_lighting

import (
	"math"

	s4wave_timeline_safety "github.com/s4wave/spacewave/sdk/timeline/safety"
)

// Aim solves the pan and tilt in degrees that point a fixture at pos with
// orientation orient toward target. At pan 0 and tilt 0 the beam points along
// the fixture frame's -Z axis. It returns zero angles when target is at pos.
func Aim(pos s4wave_timeline_safety.Vec3, orient s4wave_timeline_safety.Quat, target s4wave_timeline_safety.Vec3) (panDeg, tiltDeg float64) {
	// Express the target direction in the fixture frame.
	d := orient.Conjugate().Rotate(target.Sub(pos))
	n := d.Norm()
	if n == 0 {
		return 0, 0
	}
	d = d.Scale(1 / n)

	// Pan about +Y from -Z, then tilt toward +Y.
	pan := math.Atan2(-d.X, -d.Z)
	tilt := math.Asin(max(-1, min(1, d.Y)))
	return pan * 180 / math.Pi, tilt * 180 / math.Pi
}

// BeamDirection returns the unit world direction of a fixture with
// orientation orient at panDeg and tiltDeg.
func BeamDirection(orient s4wave_timeline_safety.Quat, panDeg, tiltDeg float64) s4wave_timeline_safety.Vec3 {
	pan, tilt := panDeg*math.Pi/180, tiltDeg*math.Pi/180
	local := s4wave_timeline_safety.Vec3{
		X: -math.Sin(pan) * math.Cos(tilt),
		Y: math.Sin(tilt),
		Z: -math.Cos(pan) * math.Cos(tilt),
	}
	return orient.Rotate(local)
}

// RayDistance returns the distance from p to the ray from origin along the
// unit direction dir, measured to the origin when p is behind it.
func RayDistance(origin, dir, p s4wave_timeline_safety.Vec3) float64 {
	// Project p onto the ray, clamping behind-origin points to the origin.
	v := p.Sub(origin)
	t := max(0, v.X*dir.X+v.Y*dir.Y+v.Z*dir.Z)
	return origin.Add(dir.Scale(t)).Distance(p)
}
