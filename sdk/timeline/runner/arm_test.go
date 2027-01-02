package s4wave_timeline_runner

import (
	"context"
	"testing"
	"time"

	s4wave_scene "github.com/s4wave/spacewave/sdk/scene"
	s4wave_timeline "github.com/s4wave/spacewave/sdk/timeline"
	s4wave_timeline_safety "github.com/s4wave/spacewave/sdk/timeline/safety"
	"gotest.tools/v3/assert"
)

// hoverTimeline returns the sample timeline with drone A hovering at height y.
func hoverTimeline(y float64) *s4wave_timeline.Timeline {
	tl := sampleServiceTimeline()
	tl.Tracks[0].Clips = []*s4wave_timeline.Clip{{
		Id:         "clip/hover",
		DurationNs: 1_000_000_000,
		Body: &s4wave_timeline.Clip_Spatial{Spatial: &s4wave_timeline.SpatialClip{
			FrameKey: "frame/drone-a",
			Curve: &s4wave_timeline.MotionCurve3D{Keyframes: []*s4wave_timeline.MotionKeyframe3D{{
				Transform: &s4wave_scene.Transform{Position: &s4wave_scene.Vec3{Y: y}, Orientation: &s4wave_scene.Quat{W: 1}, Scale: 1},
			}}},
		}},
	}}
	return tl
}

// armService acquires control of svc and arms its outputs.
func armService(t *testing.T, svc *RunService) *SendCommandResponse {
	// Take the control lease that arming requires.
	t.Helper()
	acq, err := svc.AcquireControl(t.Context(), &AcquireControlRequest{HolderId: "op/ana", HolderName: "Ana"})
	assert.NilError(t, err)

	// Arm every output.
	resp, err := svc.SendCommand(t.Context(), &SendCommandRequest{
		HolderId: "op/ana",
		LeaseId:  acq.GetSnapshot().GetLease().GetLeaseId(),
		Command:  RunCommandKind_RUN_COMMAND_KIND_ARM,
	})
	assert.NilError(t, err)
	return resp
}

// TestRunServiceSnapshotDuringArmVerification verifies that viewers read the run
// while its safety verification samples the timeline.
func TestRunServiceSnapshotDuringArmVerification(t *testing.T) {
	// Read a snapshot from inside the first verification sample.
	var svc *RunService
	read, blocked := false, false
	svc = NewRunService(hoverTimeline(2), WithSafetyOptions(s4wave_timeline_safety.VerifyOptions{
		HumanKeepOuts: []s4wave_timeline_safety.HumanKeepOut{{
			ID:      "stage-op",
			RadiusM: 1,
			PositionAt: func(uint64) (s4wave_timeline_safety.Vec3, bool) {
				if read {
					return s4wave_timeline_safety.Vec3{}, false
				}
				read = true
				done := make(chan struct{})
				go func() {
					defer close(done)
					svc.Snapshot()
				}()
				select {
				case <-done:
				case <-time.After(2 * time.Second):
					blocked = true
				}
				return s4wave_timeline_safety.Vec3{}, false
			},
		}},
	}))

	// Arm with the snapshot served meanwhile.
	resp := armService(t, svc)
	assert.Assert(t, resp.GetAccepted(), resp.GetRefusedReason())
	assert.Assert(t, read)
	assert.Assert(t, !blocked, "a snapshot waited for the whole verification")
}

// TestRunServiceArmRollsBackUnverifiedTimeline verifies that a timeline replaced
// after its verification does not arm, and that the armed outputs stop.
func TestRunServiceArmRollsBackUnverifiedTimeline(t *testing.T) {
	// Replace the timeline with one below the floor while the output arms.
	out := newFakeOutput()
	svc := NewRunService(hoverTimeline(2), WithOutput("track/drone-a", out))
	out.SetOnArm(func(context.Context) {
		assert.Assert(t, svc.Run().UpdateTimeline(hoverTimeline(-5)))
	})

	// Refuse the arm and stop the output that armed.
	resp := armService(t, svc)
	assert.Assert(t, !resp.GetAccepted())
	assert.Equal(t, svc.Snapshot().GetState(), TimelineRunState_TIMELINE_RUN_STATE_STOPPED)
	assert.Equal(t, len(out.StopCommands()), 1)
}
