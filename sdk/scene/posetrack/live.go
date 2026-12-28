package s4wave_posetrack

import (
	"context"
	"io"
	"slices"
	"sync"

	"github.com/pkg/errors"
)

// Live keeps the newest observations per (frame, source) and separate
// estimates per (frame, source) read from a pose track, for concurrent readers
// such as a renderer and a lighting bridge.
type Live struct {
	// mtx guards poses and estimates.
	mtx sync.RWMutex
	// poses is the newest raw observation of each (frame, source).
	poses map[PoseKey]*Pose
	// estimates is the newest separate estimate of each (frame, source).
	estimates map[PoseKey]*PoseEstimate
}

// NewLive builds an empty Live.
func NewLive() *Live {
	return &Live{
		poses:     make(map[PoseKey]*Pose),
		estimates: make(map[PoseKey]*PoseEstimate),
	}
}

// Apply records each observation unless a reading for the same (frame, source)
// with a later capture time is already held, and returns the observations it
// recorded. The caller leaves the poses immutable after the call.
func (l *Live) Apply(poses ...*Pose) []*Pose {
	// Hold the write lock across the whole batch.
	l.mtx.Lock()
	defer l.mtx.Unlock()

	// Keep each observation that is not older than the held reading for its source.
	var applied []*Pose
	for _, pose := range poses {
		key := PoseKey{FrameKey: pose.GetFrameKey(), Source: pose.GetSource()}
		prev := l.poses[key]
		if prev != nil && pose.GetCapturedAt().AsTime().Before(prev.GetCapturedAt().AsTime()) {
			continue
		}
		l.poses[key] = pose
		applied = append(applied, pose)
	}
	return applied
}

// ApplyEstimates records each separate estimate unless a newer estimate for
// the same (frame, source) is already held, and returns the estimates it
// recorded. Estimates never overwrite raw observations.
func (l *Live) ApplyEstimates(estimates ...*PoseEstimate) []*PoseEstimate {
	// Hold the write lock across the whole batch.
	l.mtx.Lock()
	defer l.mtx.Unlock()

	// Keep each estimate that is not older than the held estimate for its source.
	var applied []*PoseEstimate
	for _, estimate := range estimates {
		key := PoseKey{FrameKey: estimate.GetFrameKey(), Source: estimate.GetSource()}
		prev := l.estimates[key]
		if prev != nil && estimate.GetCapturedAt().AsTime().Before(prev.GetCapturedAt().AsTime()) {
			continue
		}
		l.estimates[key] = estimate
		applied = append(applied, estimate)
	}
	return applied
}

// Pose returns the default newest observation of the frame, or nil when none
// has arrived.
func (l *Live) Pose(frameKey string) *Pose {
	l.mtx.RLock()
	defer l.mtx.RUnlock()
	return primaryPose(l.poses, frameKey)
}

// Observation returns the newest observation of frameKey from source, or nil
// when none has arrived.
func (l *Live) Observation(frameKey, source string) *Pose {
	l.mtx.RLock()
	defer l.mtx.RUnlock()
	return l.poses[PoseKey{FrameKey: frameKey, Source: source}]
}

// Observations returns all observations currently held for frameKey, ordered
// by source.
func (l *Live) Observations(frameKey string) []*Pose {
	// Snapshot matching observations under the read lock.
	l.mtx.RLock()
	out := make([]*Pose, 0, len(l.poses))
	for key, pose := range l.poses {
		if key.FrameKey == frameKey {
			out = append(out, pose)
		}
	}
	l.mtx.RUnlock()

	// Sort deterministically by source identifier.
	slices.SortFunc(out, func(a, b *Pose) int {
		return ComparePoseKey(
			PoseKey{FrameKey: a.GetFrameKey(), Source: a.GetSource()},
			PoseKey{FrameKey: b.GetFrameKey(), Source: b.GetSource()},
		)
	})
	return out
}

// Estimate returns the newest separate estimate of frameKey from source, or
// nil when none has arrived.
func (l *Live) Estimate(frameKey, source string) *PoseEstimate {
	l.mtx.RLock()
	defer l.mtx.RUnlock()
	return l.estimates[PoseKey{FrameKey: frameKey, Source: source}]
}

// Estimates returns all separate estimates currently held for frameKey,
// ordered by source.
func (l *Live) Estimates(frameKey string) []*PoseEstimate {
	// Snapshot matching estimates under the read lock.
	l.mtx.RLock()
	out := make([]*PoseEstimate, 0, len(l.estimates))
	for key, estimate := range l.estimates {
		if key.FrameKey == frameKey {
			out = append(out, estimate)
		}
	}
	l.mtx.RUnlock()

	// Sort deterministically by source identifier.
	slices.SortFunc(out, func(a, b *PoseEstimate) int {
		return ComparePoseKey(
			PoseKey{FrameKey: a.GetFrameKey(), Source: a.GetSource()},
			PoseKey{FrameKey: b.GetFrameKey(), Source: b.GetSource()},
		)
	})
	return out
}

// Follow reads units from src and applies their observations and separate
// estimates until src ends or ctx is canceled. When onChange is set, it
// receives each unit's recorded observations after they are applied. Follow
// returns nil when src closes.
func (l *Live) Follow(ctx context.Context, src *Source, onChange func([]*Pose)) error {
	for {
		// Read the next unit from the pose track source.
		_, frame, err := src.ReadFrame(ctx)
		if err != nil {
			if ctx.Err() == nil && errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}

		// Decode and apply observations and separate estimates, then notify.
		batch := new(Poses)
		if err := batch.UnmarshalVT(frame.GetData()); err != nil {
			return errors.Wrap(err, "decode poses")
		}
		applied := l.Apply(batch.GetPoses()...)
		l.ApplyEstimates(batch.GetEstimates()...)
		if onChange != nil && len(applied) != 0 {
			onChange(applied)
		}
	}
}
