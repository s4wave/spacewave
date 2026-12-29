// Package s4wave_posetrack carries live SpatialFrame poses on a track.
package s4wave_posetrack

import (
	"context"
	"io"
	"slices"
	"time"

	"github.com/aperturerobotics/util/broadcast"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/media/track"
)

// KeyframeInterval is how often a source opens a new group when no viewer asks.
const KeyframeInterval = time.Second

// emptyHeader is every pose group's header: the format is empty, since a
// keyframe names the frames it serves.
var emptyHeader = &track.GroupHeader{}

// Source keeps the newest observation per (frame, source) and the newest
// separate estimate per (frame, source), carrying both on a track. A writer
// such as a detector or estimator calls Publish or PublishEstimates without
// waiting on any viewer; the track's one reader takes the records that changed
// since its last read, so a slow track coalesces bursts per (frame, source).
type Source struct {
	// interval is the longest time between keyframes.
	interval time.Duration

	// bcast guards the fields below and wakes the reader on a change.
	bcast broadcast.Broadcast
	// poses is the newest raw observation of each (frame, source).
	poses map[PoseKey]*Pose
	// changed is the set of observation keys the reader has not sent.
	changed map[PoseKey]struct{}
	// estimates is the newest separate estimate of each (frame, source).
	estimates map[PoseKey]*PoseEstimate
	// changedEstimates is the set of estimate keys the reader has not sent.
	changedEstimates map[PoseKey]struct{}
	// keyframeAt is when the reader sent the last keyframe.
	keyframeAt time.Time
	// keyRequested records a viewer's request for a keyframe.
	keyRequested bool
	// closed ends the track.
	closed bool
}

// NewSource builds a source that opens a group at least once per interval.
func NewSource(interval time.Duration) *Source {
	return &Source{
		interval:         interval,
		poses:            make(map[PoseKey]*Pose),
		changed:          make(map[PoseKey]struct{}),
		estimates:        make(map[PoseKey]*PoseEstimate),
		changedEstimates: make(map[PoseKey]struct{}),
	}
}

// Publish records the newest observation of each (frame, source) pair.
// Observations from distinct sources for the same frame coexist without
// overwriting each other. The caller leaves the poses immutable after the call.
func (s *Source) Publish(poses ...*Pose) {
	s.bcast.HoldLock(func(wake func(), _ func() <-chan struct{}) {
		for _, pose := range poses {
			key := PoseKey{FrameKey: pose.GetFrameKey(), Source: pose.GetSource()}
			s.poses[key] = pose
			s.changed[key] = struct{}{}
		}
		wake()
	})
}

// PublishEstimates records separate derived or fused pose estimates, keyed by
// (frame, source). Estimates never overwrite raw observations in Source.
func (s *Source) PublishEstimates(estimates ...*PoseEstimate) {
	s.bcast.HoldLock(func(wake func(), _ func() <-chan struct{}) {
		for _, estimate := range estimates {
			key := PoseKey{FrameKey: estimate.GetFrameKey(), Source: estimate.GetSource()}
			s.estimates[key] = estimate
			s.changedEstimates[key] = struct{}{}
		}
		wake()
	})
}

// CanRequestKeyframe reports that a keyframe can be sent at any time.
func (s *Source) CanRequestKeyframe() bool {
	return true
}

// RequestKeyframe makes the next unit a keyframe.
func (s *Source) RequestKeyframe() {
	s.bcast.HoldLock(func(wake func(), _ func() <-chan struct{}) {
		s.keyRequested = true
		wake()
	})
}

// ReadFrame waits for an observation or estimate to change or a keyframe to
// come due, and returns the unit to send. It returns io.EOF after Close.
func (s *Source) ReadFrame(ctx context.Context) (*track.GroupHeader, *track.Frame, error) {
	for {
		// Take the unit that is due, or the time until the next keyframe.
		var poses []*Pose
		var estimates []*PoseEstimate
		var keyframe, closed, ready bool
		var wait <-chan struct{}
		var due time.Duration
		s.bcast.HoldLock(func(_ func(), getWaitCh func() <-chan struct{}) {
			now := time.Now()
			due = s.keyframeAt.Add(s.interval).Sub(now)
			switch {
			case s.closed:
				closed = true
			case len(s.poses) == 0 && len(s.estimates) == 0:
				// A track opens with its first observation or estimate.
				wait, due = getWaitCh(), -1
			case s.keyRequested || due <= 0:
				keyframe, ready = true, true
				poses = sortedPoses(s.poses, nil)
				estimates = sortedEstimates(s.estimates, nil)
				s.keyframeAt, s.keyRequested = now, false
				clear(s.changed)
				clear(s.changedEstimates)
			case len(s.changed) != 0 || len(s.changedEstimates) != 0:
				ready = true
				poses = sortedPoses(s.poses, s.changed)
				estimates = sortedEstimates(s.estimates, s.changedEstimates)
				clear(s.changed)
				clear(s.changedEstimates)
			default:
				wait = getWaitCh()
			}
		})
		if closed {
			return nil, nil, io.EOF
		}
		if ready {
			return encode(keyframe, poses, estimates)
		}

		// Wait for a change, the keyframe deadline or cancellation.
		if err := waitChange(ctx, wait, due); err != nil {
			return nil, nil, err
		}
	}
}

// Close ends the track after the unit in progress.
func (s *Source) Close() error {
	s.bcast.HoldLock(func(wake func(), _ func() <-chan struct{}) {
		s.closed = true
		wake()
	})
	return nil
}

// waitChange waits for wait to close, for due to pass when it is not negative,
// or for ctx to end.
func waitChange(ctx context.Context, wait <-chan struct{}, due time.Duration) error {
	var timeout <-chan time.Time
	if due >= 0 {
		timer := time.NewTimer(due)
		defer timer.Stop()
		timeout = timer.C
	}
	select {
	case <-ctx.Done():
		return context.Cause(ctx)
	case <-wait:
	case <-timeout:
	}
	return nil
}

// sortedPoses returns the observations for keys, or every observation when
// keys is nil, ordered by (frame_key, source).
func sortedPoses(poses map[PoseKey]*Pose, keys map[PoseKey]struct{}) []*Pose {
	// Filter to the requested keys, or collect all when keys is nil.
	out := make([]*Pose, 0, len(poses))
	for key, pose := range poses {
		if _, ok := keys[key]; keys == nil || ok {
			out = append(out, pose)
		}
	}

	// Sort deterministically by frame key and source.
	slices.SortFunc(out, func(a, b *Pose) int {
		return ComparePoseKey(
			PoseKey{FrameKey: a.GetFrameKey(), Source: a.GetSource()},
			PoseKey{FrameKey: b.GetFrameKey(), Source: b.GetSource()},
		)
	})
	return out
}

// sortedEstimates returns the estimates for keys, or every estimate when keys
// is nil, ordered by (frame_key, source).
func sortedEstimates(estimates map[PoseKey]*PoseEstimate, keys map[PoseKey]struct{}) []*PoseEstimate {
	// Filter to the requested keys, or collect all when keys is nil.
	out := make([]*PoseEstimate, 0, len(estimates))
	for key, estimate := range estimates {
		if _, ok := keys[key]; keys == nil || ok {
			out = append(out, estimate)
		}
	}

	// Sort deterministically by frame key and source.
	slices.SortFunc(out, func(a, b *PoseEstimate) int {
		return ComparePoseKey(
			PoseKey{FrameKey: a.GetFrameKey(), Source: a.GetSource()},
			PoseKey{FrameKey: b.GetFrameKey(), Source: b.GetSource()},
		)
	})
	return out
}

// encode builds one track unit, stamped with its newest record's capture time.
func encode(keyframe bool, poses []*Pose, estimates []*PoseEstimate) (*track.GroupHeader, *track.Frame, error) {
	// Carry the observations and estimates as the unit's data.
	data, err := (&Poses{Poses: poses, Estimates: estimates}).MarshalVT()
	if err != nil {
		return nil, nil, errors.Wrap(err, "encode poses")
	}

	// Stamp the unit with the newest observation or estimate it carries.
	frame := &track.Frame{Keyframe: keyframe, Data: data}
	for _, pose := range poses {
		if at := pose.GetCapturedAt(); at.AsTime().After(frame.GetCapturedAt().AsTime()) {
			frame.CapturedAt = at
		}
	}
	for _, estimate := range estimates {
		if at := estimate.GetCapturedAt(); at.AsTime().After(frame.GetCapturedAt().AsTime()) {
			frame.CapturedAt = at
		}
	}

	// Only a keyframe opens a group.
	if keyframe {
		return emptyHeader, frame, nil
	}
	return nil, frame, nil
}

// _ is a type assertion.
var _ track.Source = (*Source)(nil)
