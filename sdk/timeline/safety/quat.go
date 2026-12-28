package s4wave_timeline_safety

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
