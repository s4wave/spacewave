package s4wave_scene

import "github.com/aperturerobotics/cayley/quad"

// PredSpatialParent links a SpatialFrame to the frame its transform places
// it in.
var PredSpatialParent = quad.IRI("spatial/parent")

// PredSpatialFrame links a placed object to the SpatialFrame it is placed in.
var PredSpatialFrame = quad.IRI("spatial/frame")

// RootFrameKey returns the key of the root frame CreateSceneOp creates for
// the Scene at sceneKey.
func RootFrameKey(sceneKey string) string {
	return sceneKey + "/root"
}

// PredSpatialLive links a SpatialFrame that a pose track moves to the
// Flowgraph holding the node that serves the track, as its LivePose names.
var PredSpatialLive = quad.IRI("spatial/live")
