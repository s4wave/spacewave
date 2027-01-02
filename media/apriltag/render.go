package apriltag

import (
	"math"
	"slices"
)

// Pose places a tag's frame in the camera's frame, in Detection's convention.
type Pose struct {
	// Rotation is the tag's orientation in the camera frame, row major.
	Rotation [9]float64
	// Translation is the tag center in the camera frame.
	Translation [3]float64
}

// RenderTag draws a tag's cells, from Render, at pose into a grayscale picture
// of width by height bytes seen by cam. Pixels the tag does not cover keep
// their value, so several tags draw into one picture. Each pixel averages 2x2
// samples, blending the tag's edge into what lies under it. It draws nothing
// for a tag without a size or a pose or camera that is not finite.
func RenderTag(dst []byte, width, height int, cam Camera, cells []byte, tagSize float64, pose Pose) {
	// Draw nothing for a tag, pose or camera that places no square.
	values := append([]float64{tagSize, cam.Fx, cam.Fy, cam.Cx, cam.Cy}, pose.Rotation[:]...)
	values = append(values, pose.Translation[:]...)
	if tagSize <= 0 || slices.ContainsFunc(values, func(v float64) bool { return math.IsNaN(v) || math.IsInf(v, 0) }) {
		return
	}

	// Cast each sample's ray into the tag frame and intersect the tag plane.
	r, t := pose.Rotation, pose.Translation
	cell := tagSize / (TagCells - 2)
	half := tagSize/2 + cell
	o := [3]float64{
		-(r[0]*t[0] + r[3]*t[1] + r[6]*t[2]),
		-(r[1]*t[0] + r[4]*t[1] + r[7]*t[2]),
		-(r[2]*t[0] + r[5]*t[1] + r[8]*t[2]),
	}
	sample := func(u, v float64) (float64, bool) {
		// Turn the camera ray into the tag frame.
		dx, dy := (u-cam.Cx)/cam.Fx, (v-cam.Cy)/cam.Fy
		d := [3]float64{r[0]*dx + r[3]*dy + r[6], r[1]*dx + r[4]*dy + r[7], r[2]*dx + r[5]*dy + r[8]}
		if d[2] == 0 {
			return 0, false
		}

		// Find where the ray meets the tag plane in front of the camera.
		l := -o[2] / d[2]
		if l <= 0 {
			return 0, false
		}

		// Look up the cell, measured from the white ring's corner. A ray
		// nearly along the plane meets it past any integer, so the bounds are
		// checked before the conversion.
		x, y := (o[0]+l*d[0]+half)/cell, (o[1]+l*d[1]+half)/cell
		if !(x >= 0 && y >= 0 && x < TagCells && y < TagCells) {
			return 0, false
		}
		return float64(cells[int(y)*TagCells+int(x)]), true
	}

	// Pixel (u, v) covers [u, u+1) by [v, v+1). Only the tag's bounds are
	// sampled, and a partly covered pixel blends with its old value.
	u0, v0, u1, v1 := tagBounds(width, height, cam, pose, half)
	for v := v0; v < v1; v++ {
		for u := u0; u < u1; u++ {
			sum, old := 0.0, float64(dst[v*width+u])
			for _, s := range [4][2]float64{{0.25, 0.25}, {0.75, 0.25}, {0.25, 0.75}, {0.75, 0.75}} {
				value, hit := sample(float64(u)+s[0], float64(v)+s[1])
				if !hit {
					value = old
				}
				sum += value
			}
			dst[v*width+u] = byte(sum/4 + 0.5)
		}
	}
}

// tagBounds returns the pixel rectangle [u0, u1) by [v0, v1) that holds the
// projection of the tag square of half-width half at pose. A corner at or
// behind the camera plane bounds nothing, so the whole picture is returned.
func tagBounds(width, height int, cam Camera, pose Pose, half float64) (u0, v0, u1, v1 int) {
	// Project the four corners of the white ring.
	r, t := pose.Rotation, pose.Translation
	minU, minV, maxU, maxV := math.Inf(1), math.Inf(1), math.Inf(-1), math.Inf(-1)
	for _, c := range [4][2]float64{{-half, -half}, {half, -half}, {half, half}, {-half, half}} {
		x := r[0]*c[0] + r[1]*c[1] + t[0]
		y := r[3]*c[0] + r[4]*c[1] + t[1]
		z := r[6]*c[0] + r[7]*c[1] + t[2]
		if z <= 0 {
			return 0, 0, width, height
		}
		u, v := cam.Fx*x/z+cam.Cx, cam.Fy*y/z+cam.Cy
		minU, minV, maxU, maxV = math.Min(minU, u), math.Min(minV, v), math.Max(maxU, u), math.Max(maxV, v)
	}

	// Widen to whole pixels and clamp to the picture. A projection that
	// overflowed to NaN bounds nothing to draw.
	clamp := func(f float64, limit int) int {
		if math.IsNaN(f) {
			return 0
		}
		return int(math.Max(0, math.Min(float64(limit), f)))
	}
	return clamp(math.Floor(minU), width), clamp(math.Floor(minV), height), clamp(math.Ceil(maxU)+1, width), clamp(math.Ceil(maxV)+1, height)
}
