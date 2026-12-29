package s4wave_posetrack

import (
	"slices"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/media/track"
)

// View holds a viewer's newest observations and separate estimates from a pose
// track, built from the relay's units in delivery order.
type View struct {
	// poses is the newest observation of each served (frame, source). Nil until
	// the first keyframe arrives.
	poses map[PoseKey]*Pose
	// estimates is the newest separate estimate of each served (frame, source).
	estimates map[PoseKey]*PoseEstimate
}

// Apply decodes the relay's next unit, updates both observations and
// estimates, and returns the observations it changed.
func (v *View) Apply(packet *track.Packet) ([]*Pose, error) {
	poses, _, err := v.ApplyUnit(packet)
	return poses, err
}

// ApplyUnit decodes the relay's next unit and returns both the raw
// observations and the separate estimates it carried. A keyframe replaces the
// served sets; a unit before the first keyframe is dropped.
func (v *View) ApplyUnit(packet *track.Packet) ([]*Pose, []*PoseEstimate, error) {
	// Drop delta units received before the opening keyframe.
	keyframe := packet.Frame.GetKeyframe()
	if !keyframe && v.poses == nil {
		return nil, nil, nil
	}

	// Decode the batch of observations and separate estimates.
	batch := new(Poses)
	if err := batch.UnmarshalVT(packet.Frame.GetData()); err != nil {
		return nil, nil, errors.Wrap(err, "decode poses")
	}

	// Replace served sets on a keyframe and merge incoming records by key.
	if keyframe {
		v.poses = make(map[PoseKey]*Pose, len(batch.GetPoses()))
		v.estimates = make(map[PoseKey]*PoseEstimate, len(batch.GetEstimates()))
	}
	for _, pose := range batch.GetPoses() {
		v.poses[PoseKey{FrameKey: pose.GetFrameKey(), Source: pose.GetSource()}] = pose
	}
	for _, estimate := range batch.GetEstimates() {
		v.estimates[PoseKey{FrameKey: estimate.GetFrameKey(), Source: estimate.GetSource()}] = estimate
	}
	return batch.GetPoses(), batch.GetEstimates(), nil
}

// Pose returns the default observation of the frame, or nil when the track
// does not serve it.
func (v *View) Pose(frameKey string) *Pose {
	return primaryPose(v.poses, frameKey)
}

// Observation returns the newest observation of frameKey from source, or nil
// when absent.
func (v *View) Observation(frameKey, source string) *Pose {
	return v.poses[PoseKey{FrameKey: frameKey, Source: source}]
}

// Observations returns all observations held for frameKey, ordered by source.
func (v *View) Observations(frameKey string) []*Pose {
	out := make([]*Pose, 0, len(v.poses))
	for key, pose := range v.poses {
		if key.FrameKey == frameKey {
			out = append(out, pose)
		}
	}
	slices.SortFunc(out, func(a, b *Pose) int {
		return ComparePoseKey(
			PoseKey{FrameKey: a.GetFrameKey(), Source: a.GetSource()},
			PoseKey{FrameKey: b.GetFrameKey(), Source: b.GetSource()},
		)
	})
	return out
}

// Estimate returns the newest separate estimate of frameKey from source, or
// nil when absent.
func (v *View) Estimate(frameKey, source string) *PoseEstimate {
	return v.estimates[PoseKey{FrameKey: frameKey, Source: source}]
}

// Estimates returns all separate estimates held for frameKey, ordered by
// source.
func (v *View) Estimates(frameKey string) []*PoseEstimate {
	out := make([]*PoseEstimate, 0, len(v.estimates))
	for key, estimate := range v.estimates {
		if key.FrameKey == frameKey {
			out = append(out, estimate)
		}
	}
	slices.SortFunc(out, func(a, b *PoseEstimate) int {
		return ComparePoseKey(
			PoseKey{FrameKey: a.GetFrameKey(), Source: a.GetSource()},
			PoseKey{FrameKey: b.GetFrameKey(), Source: b.GetSource()},
		)
	})
	return out
}

// Len returns the number of distinct frames the track serves across
// observations and estimates.
func (v *View) Len() int {
	frames := make(map[string]struct{}, len(v.poses)+len(v.estimates))
	for key := range v.poses {
		frames[key.FrameKey] = struct{}{}
	}
	for key := range v.estimates {
		frames[key.FrameKey] = struct{}{}
	}
	return len(frames)
}
