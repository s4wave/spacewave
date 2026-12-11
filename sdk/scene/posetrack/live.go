package s4wave_posetrack

import (
	"context"
	"io"
	"sync"

	"github.com/pkg/errors"
)

// Live keeps the newest pose of each frame a consumer has read from a pose
// track, for concurrent readers such as a renderer and a lighting bridge.
type Live struct {
	// mtx guards poses.
	mtx sync.RWMutex
	// poses is the newest pose of each frame, by frame key.
	poses map[string]*Pose
}

// NewLive builds an empty Live.
func NewLive() *Live {
	return &Live{poses: make(map[string]*Pose)}
}

// Apply records each pose unless a pose of its frame with a later capture
// time is already held, and returns the poses it recorded. The caller leaves
// the poses immutable after the call.
func (l *Live) Apply(poses ...*Pose) []*Pose {
	// Hold the write lock across the whole batch.
	l.mtx.Lock()
	defer l.mtx.Unlock()

	// Keep each pose that is not older than the held pose of its frame.
	var applied []*Pose
	for _, pose := range poses {
		prev := l.poses[pose.GetFrameKey()]
		if prev != nil && pose.GetCapturedAt().AsTime().Before(prev.GetCapturedAt().AsTime()) {
			continue
		}
		l.poses[pose.GetFrameKey()] = pose
		applied = append(applied, pose)
	}
	return applied
}

// Pose returns the newest pose of the frame, or nil when none has arrived.
func (l *Live) Pose(frameKey string) *Pose {
	l.mtx.RLock()
	defer l.mtx.RUnlock()
	return l.poses[frameKey]
}

// Follow reads units from src and applies their poses until src ends or ctx
// is canceled. When onChange is set, it receives each unit's recorded poses
// after they are applied. Follow returns nil when src closes.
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

		// Decode and apply the unit's poses, then report the recorded ones.
		poses := new(Poses)
		if err := poses.UnmarshalVT(frame.GetData()); err != nil {
			return errors.Wrap(err, "decode poses")
		}
		applied := l.Apply(poses.GetPoses()...)
		if onChange != nil && len(applied) != 0 {
			onChange(applied)
		}
	}
}
