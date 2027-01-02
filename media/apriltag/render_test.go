package apriltag

import (
	"bytes"
	"math"
	"testing"
)

// TestRenderTagHostileGeometry draws tags whose pose, camera or size places
// them out of range of any pixel, and checks that each returns without a panic
// and that one without a finite geometry leaves the picture alone.
func TestRenderTagHostileGeometry(t *testing.T) {
	// Start from a tag that draws.
	const width, height = 64, 48
	cam := Camera{Fx: 50, Fy: 50, Cx: 32, Cy: 24}
	front := Pose{Rotation: rotation(0, 0), Translation: [3]float64{0, 0, 1}}
	cells := bytes.Repeat([]byte{255}, TagCells*TagCells)
	render := func(cam Camera, size float64, pose Pose) []byte {
		picture := make([]byte, width*height)
		RenderTag(picture, width, height, cam, cells, size, pose)
		return picture
	}
	blank := make([]byte, width*height)
	if bytes.Equal(render(cam, 0.16, front), blank) {
		t.Fatal("the tag in front of the camera drew nothing")
	}

	// A plane seen edge on meets some rays past any integer.
	edge := front
	edge.Rotation = [9]float64{1, 0, 0, 0, 1e-300, -1, 0, 1, 1e-300}
	edge.Translation = [3]float64{1e18, 1e18, 1e-9}
	render(cam, 0.16, edge)
	behind := front
	behind.Translation = [3]float64{1e300, -1e300, -1}
	render(cam, 0.16, behind)

	// A geometry without numbers draws nothing.
	nan, inf := math.NaN(), math.Inf(1)
	for name, c := range map[string]struct {
		cam  Camera
		size float64
		pose Pose
	}{
		"nan translation": {cam, 0.16, Pose{Rotation: front.Rotation, Translation: [3]float64{nan, 0, 1}}},
		"inf translation": {cam, 0.16, Pose{Rotation: front.Rotation, Translation: [3]float64{0, inf, 1}}},
		"nan depth":       {cam, 0.16, Pose{Rotation: front.Rotation, Translation: [3]float64{0, 0, nan}}},
		"nan rotation":    {cam, 0.16, Pose{Rotation: [9]float64{nan}, Translation: front.Translation}},
		"nan focal":       {Camera{Fx: nan, Fy: 50, Cx: 32, Cy: 24}, 0.16, front},
		"zero size":       {cam, 0, front},
		"negative size":   {cam, -1, front},
		"nan size":        {cam, nan, front},
	} {
		if !bytes.Equal(render(c.cam, c.size, c.pose), blank) {
			t.Errorf("%s: drew into the picture", name)
		}
	}
}
