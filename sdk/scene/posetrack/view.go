package s4wave_posetrack

import (
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/track"
)

// View holds a viewer's newest pose of each frame a pose track serves, built
// from the relay's units in delivery order.
type View struct {
	// poses is the newest pose of each served frame, by frame key. Nil until
	// the first keyframe arrives.
	poses map[string]*Pose
}

// Apply decodes the relay's next unit and returns the poses it changed. A
// keyframe replaces the set of served frames; a unit before the first keyframe
// is dropped.
func (v *View) Apply(packet *track.Packet) ([]*Pose, error) {
	// A unit after the last keyframe moves only the frames it names.
	keyframe := packet.Frame.GetKeyframe()
	if !keyframe && v.poses == nil {
		return nil, nil
	}
	poses := new(Poses)
	if err := poses.UnmarshalVT(packet.Frame.GetData()); err != nil {
		return nil, errors.Wrap(err, "decode poses")
	}
	if keyframe {
		v.poses = make(map[string]*Pose, len(poses.GetPoses()))
	}
	for _, pose := range poses.GetPoses() {
		v.poses[pose.GetFrameKey()] = pose
	}
	return poses.GetPoses(), nil
}

// Pose returns the newest pose of the frame, or nil when the track does not
// serve it.
func (v *View) Pose(frameKey string) *Pose {
	return v.poses[frameKey]
}

// Len returns the number of frames the track serves.
func (v *View) Len() int {
	return len(v.poses)
}
