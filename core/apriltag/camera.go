package apriltag

// Camera holds a pinhole camera's intrinsics in pixels.
type Camera struct {
	// Fx is the horizontal focal length.
	Fx float64
	// Fy is the vertical focal length.
	Fy float64
	// Cx is the principal point's horizontal position.
	Cx float64
	// Cy is the principal point's vertical position.
	Cy float64
}
