package s4wave_scene

import "math"

// Compose returns the transform that maps child's frame into t's parent: the
// child's transform applied first, then t. A nil transform is the identity.
// The result is in t's parent, with scale t.Scale*child.Scale.
func (t *Transform) Compose(child *Transform) *Transform {
	if t == nil {
		return child.CloneVT()
	}
	if child == nil {
		return t.CloneVT()
	}
	return &Transform{
		Position:    t.Apply(child.GetPosition()),
		Orientation: t.rotation().Mul(child.rotation()),
		Scale:       t.GetScale() * child.GetScale(),
	}
}

// Inverse returns the transform that maps t's parent into t's frame. t must
// be valid, so its scale is above zero.
func (t *Transform) Inverse() *Transform {
	// The identity is its own inverse.
	if t == nil {
		return IdentityTransform()
	}

	// Undo the translation, then the rotation, then the scale.
	inv := t.rotation().Conjugate()
	s := 1 / t.GetScale()
	p := inv.Rotate(t.GetPosition())
	return &Transform{
		Position:    &Vec3{X: -s * p.GetX(), Y: -s * p.GetY(), Z: -s * p.GetZ()},
		Orientation: inv,
		Scale:       s,
	}
}

// Apply maps the point v from t's frame into its parent: scale, then rotate,
// then translate.
func (t *Transform) Apply(v *Vec3) *Vec3 {
	r := t.rotation().Rotate(v)
	s, p := t.GetScale(), t.GetPosition()
	return &Vec3{X: s*r.GetX() + p.GetX(), Y: s*r.GetY() + p.GetY(), Z: s*r.GetZ() + p.GetZ()}
}

// rotation returns the orientation, the identity when unset.
func (t *Transform) rotation() *Quat {
	if q := t.GetOrientation(); q.SizeVT() != 0 {
		return q
	}
	return &Quat{W: 1}
}

// Mul returns the rotation q then r applied, r first: the Hamilton product qr.
func (q *Quat) Mul(r *Quat) *Quat {
	ax, ay, az, aw := q.GetX(), q.GetY(), q.GetZ(), q.GetW()
	bx, by, bz, bw := r.GetX(), r.GetY(), r.GetZ(), r.GetW()
	return &Quat{
		X: aw*bx + ax*bw + ay*bz - az*by,
		Y: aw*by - ax*bz + ay*bw + az*bx,
		Z: aw*bz + ax*by - ay*bx + az*bw,
		W: aw*bw - ax*bx - ay*by - az*bz,
	}
}

// Conjugate returns the inverse rotation of the unit quaternion q.
func (q *Quat) Conjugate() *Quat {
	return &Quat{X: -q.GetX(), Y: -q.GetY(), Z: -q.GetZ(), W: q.GetW()}
}

// Rotate returns v rotated by the unit quaternion q.
func (q *Quat) Rotate(v *Vec3) *Vec3 {
	// v + 2w(u×v) + 2u×(u×v), with u the vector part of q.
	ux, uy, uz, w := q.GetX(), q.GetY(), q.GetZ(), q.GetW()
	vx, vy, vz := v.GetX(), v.GetY(), v.GetZ()
	cx, cy, cz := uy*vz-uz*vy, uz*vx-ux*vz, ux*vy-uy*vx
	ccx, ccy, ccz := uy*cz-uz*cy, uz*cx-ux*cz, ux*cy-uy*cx
	return &Vec3{X: vx + 2*(w*cx+ccx), Y: vy + 2*(w*cy+ccy), Z: vz + 2*(w*cz+ccz)}
}

// QuatFromMatrix returns the unit quaternion of the rotation matrix m, stored
// row by row. m must be orthonormal with determinant one.
func QuatFromMatrix(m [9]float64) *Quat {
	// Take the square root on the largest diagonal term, which keeps the
	// division well conditioned (Shepperd's method).
	var q Quat
	switch tr := m[0] + m[4] + m[8]; {
	case tr > 0:
		s := 2 * math.Sqrt(tr+1)
		q = Quat{W: s / 4, X: (m[7] - m[5]) / s, Y: (m[2] - m[6]) / s, Z: (m[3] - m[1]) / s}
	case m[0] > m[4] && m[0] > m[8]:
		s := 2 * math.Sqrt(1+m[0]-m[4]-m[8])
		q = Quat{W: (m[7] - m[5]) / s, X: s / 4, Y: (m[1] + m[3]) / s, Z: (m[2] + m[6]) / s}
	case m[4] > m[8]:
		s := 2 * math.Sqrt(1+m[4]-m[0]-m[8])
		q = Quat{W: (m[2] - m[6]) / s, X: (m[1] + m[3]) / s, Y: s / 4, Z: (m[5] + m[7]) / s}
	default:
		s := 2 * math.Sqrt(1+m[8]-m[0]-m[4])
		q = Quat{W: (m[3] - m[1]) / s, X: (m[2] + m[6]) / s, Y: (m[5] + m[7]) / s, Z: s / 4}
	}

	// Renormalize away the rounding of a nearly orthonormal input.
	n := math.Sqrt(q.X*q.X + q.Y*q.Y + q.Z*q.Z + q.W*q.W)
	return &Quat{X: q.X / n, Y: q.Y / n, Z: q.Z / n, W: q.W / n}
}
