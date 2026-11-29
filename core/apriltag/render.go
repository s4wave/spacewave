package apriltag

import "math"

// Pose places a tag's frame in the camera's frame, in Detection's convention.
type Pose struct {
	// Rotation is the tag's orientation in the camera frame, row major.
	Rotation [9]float64
	// Translation is the tag center in the camera frame.
	Translation [3]float64
}

// RenderTag draws a tag's cells, from Render, at pose into a grayscale picture
// of width by height bytes seen by cam, over the background value. Each pixel
// averages 2x2 samples, so the edges are antialiased.
func RenderTag(dst []byte, width, height int, cam Camera, cells []byte, tagSize float64, pose Pose, background byte) {
	// Cast each sample's ray into the tag frame and intersect the tag plane.
	r, t := pose.Rotation, pose.Translation
	cell := tagSize / (TagCells - 2)
	half := tagSize/2 + cell
	o := [3]float64{
		-(r[0]*t[0] + r[3]*t[1] + r[6]*t[2]),
		-(r[1]*t[0] + r[4]*t[1] + r[7]*t[2]),
		-(r[2]*t[0] + r[5]*t[1] + r[8]*t[2]),
	}
	sample := func(u, v float64) float64 {
		// Turn the camera ray into the tag frame.
		dx, dy := (u-cam.Cx)/cam.Fx, (v-cam.Cy)/cam.Fy
		d := [3]float64{r[0]*dx + r[3]*dy + r[6], r[1]*dx + r[4]*dy + r[7], r[2]*dx + r[5]*dy + r[8]}
		if d[2] == 0 {
			return float64(background)
		}

		// Find where the ray meets the tag plane in front of the camera.
		l := -o[2] / d[2]
		if l <= 0 {
			return float64(background)
		}

		// Look up the cell, measured from the white ring's corner.
		x, y := o[0]+l*d[0]+half, o[1]+l*d[1]+half
		cx, cy := int(math.Floor(x/cell)), int(math.Floor(y/cell))
		if x < 0 || y < 0 || cx >= TagCells || cy >= TagCells {
			return float64(background)
		}
		return float64(cells[cy*TagCells+cx])
	}

	// Pixel (u, v) covers [u, u+1) by [v, v+1).
	for v := range height {
		for u := range width {
			sum := 0.0
			for _, s := range [4][2]float64{{0.25, 0.25}, {0.75, 0.25}, {0.25, 0.75}, {0.75, 0.75}} {
				sum += sample(float64(u)+s[0], float64(v)+s[1])
			}
			dst[v*width+u] = byte(sum/4 + 0.5)
		}
	}
}
