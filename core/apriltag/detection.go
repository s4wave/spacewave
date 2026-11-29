package apriltag

import (
	"encoding/binary"
	"math"
)

// Detection is one tag found in a picture. The pose maps the tag's frame, with
// x right, y down and z into the tag, to the camera's, with x right, y down and
// z forward.
type Detection struct {
	// ID is the tag's index in the tag36h11 family.
	ID int
	// Hamming is the number of bits corrected to decode the tag.
	Hamming int
	// DecisionMargin is the decoder's confidence; higher is better.
	DecisionMargin float64
	// Center is the tag center in pixels.
	Center [2]float64
	// Corners are the tag's corners in pixels, counter-clockwise from the
	// corner at tag coordinates (-1, 1).
	Corners [4][2]float64
	// Rotation is the tag's orientation in the camera frame, row major.
	Rotation [9]float64
	// Translation is the tag center in the camera frame, in the tag size's unit.
	Translation [3]float64
	// PoseError is the pose estimate's reprojection error.
	PoseError float64
}

// decodeDetection reads one record in at_detect's layout.
func decodeDetection(raw []byte) Detection {
	// Read the record's doubles by index.
	f := func(i int) float64 {
		return math.Float64frombits(binary.LittleEndian.Uint64(raw[i*8:]))
	}

	// Copy the identity, then the corners and pose.
	det := Detection{
		ID: int(f(0)), Hamming: int(f(1)), DecisionMargin: f(2), PoseError: f(3),
		Center: [2]float64{f(4), f(5)},
	}
	for j := range det.Corners {
		det.Corners[j] = [2]float64{f(6 + 2*j), f(7 + 2*j)}
	}
	for j := range det.Rotation {
		det.Rotation[j] = f(14 + j)
	}
	for j := range det.Translation {
		det.Translation[j] = f(23 + j)
	}
	return det
}
