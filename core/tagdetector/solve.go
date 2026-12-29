package core_tagdetector

import (
	timestamp "github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/s4wave/spacewave/media/apriltag"
	s4wave_scene "github.com/s4wave/spacewave/sdk/scene"
	posetrack "github.com/s4wave/spacewave/sdk/scene/posetrack"
)

// solve returns the poses of the layout's frames in one picture, from
// detections at tag size one. The camera's place in each tree comes from the
// anchor in view with the lowest pose error; a tree with no anchor in view
// gets no poses.
func (l *layout) solve(detections []apriltag.Detection, capturedAt *timestamp.Timestamp) []*posetrack.Pose {
	// Place the camera in each root from its best anchor.
	type view struct {
		// camera maps the camera's frame into the root.
		camera *s4wave_scene.Transform
		// poseError is the anchor detection's pose error.
		poseError float64
	}
	views := make(map[string]view)
	for _, d := range detections {
		a, ok := l.anchors[d.ID]
		if !ok {
			continue
		}
		if v, seen := views[a.root]; seen && v.poseError <= d.PoseError {
			continue
		}
		views[a.root] = view{camera: a.toRoot.Compose(tagPose(d, a.size).Inverse()), poseError: d.PoseError}
	}

	// Move each camera frame to the camera, in its parent.
	var poses []*posetrack.Pose
	for _, f := range l.cameras {
		if v, ok := views[f.root]; ok {
			poses = append(poses, &posetrack.Pose{FrameKey: f.frameKey, Transform: f.fromRoot.Compose(v.camera), CapturedAt: capturedAt})
		}
	}

	// Move each tag in view to where the camera sees it, in its parent.
	for _, d := range detections {
		m, ok := l.tags[d.ID]
		if !ok {
			continue
		}
		if v, ok := views[m.root]; ok {
			toParent := m.fromRoot.Compose(v.camera).Compose(tagPose(d, m.size))
			poses = append(poses, &posetrack.Pose{FrameKey: m.frameKey, Transform: toParent, CapturedAt: capturedAt})
		}
	}
	return poses
}

// tagPose returns the transform from a tag's frame into the camera's frame,
// for a detection at tag size one of a tag of size. The detector's frames
// point y down with the camera looking along +z and the tag's z into its
// face; a SpatialFrame points y up with the camera looking along -z and a
// tag's z out of its face. Both turn by F = diag(1, -1, -1), so the rotation
// is F R F and the translation F t, and the translation scales with size.
func tagPose(d apriltag.Detection, size float64) *s4wave_scene.Transform {
	// Turn both frames of the rotation, then the translation's frame.
	f := [3]float64{1, -1, -1}
	var r [9]float64
	for i := range 3 {
		for j := range 3 {
			r[3*i+j] = f[i] * f[j] * d.Rotation[3*i+j]
		}
	}
	t := d.Translation
	return &s4wave_scene.Transform{
		Position:    &s4wave_scene.Vec3{X: size * t[0], Y: -size * t[1], Z: -size * t[2]},
		Orientation: s4wave_scene.QuatFromMatrix(r),
		Scale:       1,
	}
}
