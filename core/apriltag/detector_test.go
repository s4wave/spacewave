package apriltag

import (
	"math"
	"testing"
	"time"
)

// TestDetectRenderedTag renders tags at known poses into 640x360 pictures and
// checks that the detector finds each ID and its pose within 1 cm and 1 degree.
func TestDetectRenderedTag(t *testing.T) {
	ctx := t.Context()
	det, err := NewDetector(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer det.Close(ctx)

	// A 0.16 m tag seen by a 640x360 camera with a 65 degree field of view.
	const width, height, tagSize = 640, 360, 0.16
	cam := Camera{Fx: 500, Fy: 500, Cx: 320, Cy: 180}
	picture := make([]byte, width*height)

	// An empty picture has no tags.
	for i := range picture {
		picture[i] = 128
	}
	if found, err := det.Detect(ctx, picture, width, height, tagSize, cam); err != nil || len(found) != 0 {
		t.Fatalf("empty picture: %d tags, %v", len(found), err)
	}

	for _, c := range []struct {
		id         int
		yaw, pitch float64
		t          [3]float64
	}{
		{id: 0, t: [3]float64{0, 0, 0.8}},
		{id: 7, yaw: 25, pitch: -15, t: [3]float64{0.12, -0.05, 1.1}},
		{id: 586, yaw: -40, pitch: 10, t: [3]float64{-0.3, 0.08, 1.6}},
	} {
		// Render the tag at its pose over a clear picture.
		cells, err := det.Render(ctx, c.id)
		if err != nil {
			t.Fatal(err)
		}
		for i := range picture {
			picture[i] = 128
		}
		pose := Pose{Rotation: rotation(c.yaw, c.pitch), Translation: c.t}
		RenderTag(picture, width, height, cam, cells, tagSize, pose)

		// Detect it, and time the detection.
		start := time.Now()
		found, err := det.Detect(ctx, picture, width, height, tagSize, cam)
		elapsed := time.Since(start)
		if err != nil {
			t.Fatal(err)
		}
		if len(found) != 1 || found[0].ID != c.id || found[0].Hamming != 0 {
			t.Fatalf("tag %d: found %+v", c.id, found)
		}
		t.Logf("tag %d at %.2f m: detected in %v", c.id, c.t[2], elapsed)

		// Compare the pose with the rendered one.
		got := found[0]
		dist := math.Sqrt(sq(got.Translation[0]-c.t[0]) + sq(got.Translation[1]-c.t[1]) + sq(got.Translation[2]-c.t[2]))
		if dist > 0.01 {
			t.Fatalf("tag %d: translation %v is %.4f m from %v", c.id, got.Translation, dist, c.t)
		}
		if angle := rotationAngle(got.Rotation, pose.Rotation); angle > 1 {
			t.Fatalf("tag %d: rotation is %.3f degrees off", c.id, angle)
		}
	}
}

// rotation turns by pitch degrees about x, then yaw degrees about y.
func rotation(yaw, pitch float64) [9]float64 {
	a, b := yaw*math.Pi/180, pitch*math.Pi/180
	ry := [9]float64{math.Cos(a), 0, math.Sin(a), 0, 1, 0, -math.Sin(a), 0, math.Cos(a)}
	rx := [9]float64{1, 0, 0, 0, math.Cos(b), -math.Sin(b), 0, math.Sin(b), math.Cos(b)}
	var out [9]float64
	for i := range 3 {
		for j := range 3 {
			for k := range 3 {
				out[i*3+j] += ry[i*3+k] * rx[k*3+j]
			}
		}
	}
	return out
}

// rotationAngle returns the angle in degrees between two rotations.
func rotationAngle(a, b [9]float64) float64 {
	trace := 0.0
	for i := range 9 {
		trace += a[i] * b[i]
	}
	return math.Acos(math.Max(-1, math.Min(1, (trace-1)/2))) * 180 / math.Pi
}

// sq squares x.
func sq(x float64) float64 {
	return x * x
}
