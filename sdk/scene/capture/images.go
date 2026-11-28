package s4wave_scene_capture

// Images names the container image of each capture Step, each built from its
// Dockerfile in this package.
type Images struct {
	// Frames is built from frames.Dockerfile.
	Frames string
	// Poses is built from poses.Dockerfile.
	Poses string
	// Train is built from train.Dockerfile.
	Train string
	// Convert is built from convert.Dockerfile.
	Convert string
}

// DefaultImages are the tags this package's Dockerfiles give their images.
var DefaultImages = Images{
	Frames:  "spacewave-scene-frames",
	Poses:   "spacewave-scene-poses",
	Train:   "spacewave-scene-train",
	Convert: "spacewave-scene-convert",
}
