// Package s4wave_posetrack carries live SpatialFrame poses on a track.
package s4wave_posetrack

import (
	"context"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/aperturerobotics/util/broadcast"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/track"
)

// KeyframeInterval is how often a source opens a new group when no viewer asks.
const KeyframeInterval = time.Second

// emptyHeader is every pose group's header: the format is empty, since a
// keyframe names the frames it serves.
var emptyHeader = &track.GroupHeader{}

// Source keeps the newest pose of each frame and carries them on a track. A
// writer such as a detector calls Publish without waiting on any viewer; the
// track's one reader takes the poses that changed since its last read, so a
// slow track coalesces a burst into the newest pose of each frame.
type Source struct {
	// interval is the longest time between keyframes.
	interval time.Duration

	// bcast guards the fields below and wakes the reader on a change.
	bcast broadcast.Broadcast
	// poses is the newest pose of each frame, by frame key.
	poses map[string]*Pose
	// changed is the set of frames whose pose the reader has not sent.
	changed map[string]struct{}
	// keyframeAt is when the reader sent the last keyframe.
	keyframeAt time.Time
	// keyRequested records a viewer's request for a keyframe.
	keyRequested bool
	// closed ends the track.
	closed bool
}

// NewSource builds a source that opens a group at least once per interval.
func NewSource(interval time.Duration) *Source {
	return &Source{interval: interval, poses: make(map[string]*Pose), changed: make(map[string]struct{})}
}

// Publish records the newest pose of each named frame. The caller leaves the
// poses immutable after the call.
func (s *Source) Publish(poses ...*Pose) {
	s.bcast.HoldLock(func(wake func(), _ func() <-chan struct{}) {
		for _, pose := range poses {
			s.poses[pose.GetFrameKey()] = pose
			s.changed[pose.GetFrameKey()] = struct{}{}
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

// ReadFrame waits for a pose to change or a keyframe to come due, and returns
// the unit to send. It returns io.EOF after Close.
func (s *Source) ReadFrame(ctx context.Context) (*track.GroupHeader, *track.Frame, error) {
	for {
		// Take the unit that is due, or the time until the next keyframe.
		var poses []*Pose
		var keyframe, closed bool
		var wait <-chan struct{}
		var due time.Duration
		s.bcast.HoldLock(func(_ func(), getWaitCh func() <-chan struct{}) {
			now := time.Now()
			due = s.keyframeAt.Add(s.interval).Sub(now)
			switch {
			case s.closed:
				closed = true
			case len(s.poses) == 0:
				// A track opens with its first pose.
				wait, due = getWaitCh(), -1
			case s.keyRequested || due <= 0:
				keyframe, poses = true, sortedPoses(s.poses, nil)
				s.keyframeAt, s.keyRequested = now, false
				clear(s.changed)
			case len(s.changed) != 0:
				poses = sortedPoses(s.poses, s.changed)
				clear(s.changed)
			default:
				wait = getWaitCh()
			}
		})
		if closed {
			return nil, nil, io.EOF
		}
		if poses != nil {
			return encode(keyframe, poses)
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

// sortedPoses returns the poses of the frames in keys, or of every frame when
// keys is nil, ordered by frame key.
func sortedPoses(poses map[string]*Pose, keys map[string]struct{}) []*Pose {
	out := make([]*Pose, 0, len(poses))
	for key, pose := range poses {
		if _, ok := keys[key]; keys == nil || ok {
			out = append(out, pose)
		}
	}
	slices.SortFunc(out, func(a, b *Pose) int {
		return strings.Compare(a.GetFrameKey(), b.GetFrameKey())
	})
	return out
}

// encode builds one track unit, stamped with its newest pose's capture time.
func encode(keyframe bool, poses []*Pose) (*track.GroupHeader, *track.Frame, error) {
	// Carry the poses as the unit's data.
	data, err := (&Poses{Poses: poses}).MarshalVT()
	if err != nil {
		return nil, nil, errors.Wrap(err, "encode poses")
	}

	// Stamp the unit with the newest observation it carries.
	frame := &track.Frame{Keyframe: keyframe, Data: data}
	for _, pose := range poses {
		if at := pose.GetCapturedAt(); at.AsTime().After(frame.GetCapturedAt().AsTime()) {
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
