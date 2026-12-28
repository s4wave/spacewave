package s4wave_timeline_safety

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
