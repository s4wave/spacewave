package s4wave_posetrack

import (
	"cmp"
	"math"

	"github.com/pkg/errors"
)

// PoseKey identifies one source's observation or estimate of a SpatialFrame.
type PoseKey struct {
	// FrameKey is the World object key of the SpatialFrame.
	FrameKey string
	// Source identifies the reporting source or estimator.
	Source string
}

// ComparePoseKey orders two PoseKeys by FrameKey and then Source.
func ComparePoseKey(a, b PoseKey) int {
	if c := cmp.Compare(a.FrameKey, b.FrameKey); c != 0 {
		return c
	}
	return cmp.Compare(a.Source, b.Source)
}

// ValidateConfidence verifies that an optional confidence value, when set, is
// a finite number in [0, 1]. A nil pointer represents the absence of
// confidence and is valid.
func ValidateConfidence(confidence *float64) error {
	if confidence == nil {
		return nil
	}
	v := *confidence
	if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 || v > 1 {
		return errors.Errorf("confidence %g must be finite in [0, 1]", v)
	}
	return nil
}

// primaryPose selects the default pose for a frame among multi-source entries:
// an unnamed legacy source wins first, otherwise the newest capture time wins
// with deterministic source tie-breaking.
func primaryPose(poses map[PoseKey]*Pose, frameKey string) *Pose {
	// Prefer the unnamed legacy source when present for backwards compatibility.
	if legacy, ok := poses[PoseKey{FrameKey: frameKey}]; ok {
		return legacy
	}

	// Otherwise choose the observation with the latest capture time.
	var best *Pose
	for key, pose := range poses {
		if key.FrameKey != frameKey {
			continue
		}
		if best == nil {
			best = pose
			continue
		}
		at, bestAt := pose.GetCapturedAt().AsTime(), best.GetCapturedAt().AsTime()
		if at.After(bestAt) || (at.Equal(bestAt) && key.Source < best.GetSource()) {
			best = pose
		}
	}
	return best
}
