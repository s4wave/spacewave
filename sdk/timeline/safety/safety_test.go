package s4wave_timeline_safety

import (
	"context"
	"math"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pkg/errors"
	s4wave_scene "github.com/s4wave/spacewave/sdk/scene"
	s4wave_timeline "github.com/s4wave/spacewave/sdk/timeline"
	"gotest.tools/v3/assert"
)

// makeSpatialTrack builds a single-clip linear or Bezier spatial track for tests.
func makeSpatialTrack(id, frameKey string, durationNs uint64, kfs ...*s4wave_timeline.MotionKeyframe3D) *s4wave_timeline.Track {
	return &s4wave_timeline.Track{
		Id:              id,
		Name:            id,
		Kind:            s4wave_timeline.TrackKind_TRACK_KIND_SPATIAL,
		TargetObjectKey: frameKey,
		Clips: []*s4wave_timeline.Clip{
			{
				Id:         "clip-" + id,
				Name:       "Clip " + id,
				StartNs:    0,
				DurationNs: durationNs,
				Body: &s4wave_timeline.Clip_Spatial{
					Spatial: &s4wave_timeline.SpatialClip{
						FrameKey: frameKey,
						Curve:    &s4wave_timeline.MotionCurve3D{Keyframes: kfs},
					},
				},
			},
		},
	}
}

// makeKF builds a linear MotionKeyframe3D at offsetNs with position (x, y, z).
func makeKF(offsetNs uint64, x, y, z float64) *s4wave_timeline.MotionKeyframe3D {
	return &s4wave_timeline.MotionKeyframe3D{
		OffsetNs: offsetNs,
		Transform: &s4wave_scene.Transform{
			Position:    &s4wave_scene.Vec3{X: x, Y: y, Z: z},
			Orientation: &s4wave_scene.Quat{W: 1},
			Scale:       1,
		},
		Interpolation: s4wave_timeline.CurveInterpolation_CURVE_INTERPOLATION_LINEAR,
	}
}

// defaultTestBounds returns a 20m x 10m x 20m workspace with 5 m/s linear,
// 2 rad/s angular, and 4 m/s^2 acceleration limits.
func defaultTestBounds() *s4wave_timeline.SafetyBounds {
	return &s4wave_timeline.SafetyBounds{
		MinPosition:          &s4wave_scene.Vec3{X: -10, Y: 0, Z: -10},
		MaxPosition:          &s4wave_scene.Vec3{X: 10, Y: 10, Z: 10},
		MaxLinearSpeedMps:    5.0,
		MaxAngularSpeedRadps: 2.0,
		MaxLinearAccelMps2:   4.0,
		HeartbeatTimeoutMs:   150,
	}
}

// TestVerifyTimelineValid verifies that a well-separated two-agent timeline
// within geofence, human keep-out, and kinematic caps passes cleanly.
func TestVerifyTimelineValid(t *testing.T) {
	// Build two parallel tracks 4 m apart moving at 2 m/s inside the 20x10x20 box.
	tl := &s4wave_timeline.Timeline{
		Name:         "Valid Show",
		SafetyBounds: defaultTestBounds(),
		Tracks: []*s4wave_timeline.Track{
			makeSpatialTrack("drone-1", "spatial/drone-1", 2_000_000_000,
				makeKF(0, -2, 2, 0),
				makeKF(2_000_000_000, 2, 2, 0),
			),
			makeSpatialTrack("drone-2", "spatial/drone-2", 2_000_000_000,
				makeKF(0, -2, 2, 4),
				makeKF(2_000_000_000, 2, 2, 4),
			),
		},
	}

	// Verify with 1.5 m separation and a human keep-out 6 m away.
	report := VerifyTimeline(tl, VerifyOptions{
		MinSeparationM: 1.5,
		HumanKeepOuts: []HumanKeepOut{
			{ID: "stage-op", RadiusM: 2.0, Position: &s4wave_scene.Vec3{X: 0, Y: 1, Z: -6}},
		},
	})
	assert.Assert(t, report.Passed, "unexpected violations: %s", report.Summary())
	assert.NilError(t, report.Err())
	assert.Equal(t, report.TracksChecked, 2)
	assert.Assert(t, report.SamplesChecked > 0)
}

// TestVerifyTimelineGeofenceAndBezierOvershoot verifies that both endpoint
// excursions and cubic Bezier mid-curve overshoots are caught by the verifier.
func TestVerifyTimelineGeofenceAndBezierOvershoot(t *testing.T) {
	// Build a cubic Bezier clip whose endpoints are inside [0, 10] in Y but
	// whose outgoing tangent bows above Y=10.
	kf0 := makeKF(0, 0, 8, 0)
	kf0.Interpolation = s4wave_timeline.CurveInterpolation_CURVE_INTERPOLATION_CUBIC_BEZIER
	kf0.TangentOut = &s4wave_scene.Vec3{Y: 8}
	kf1 := makeKF(2_000_000_000, 2, 8, 0)
	kf1.TangentIn = &s4wave_scene.Vec3{Y: 8}
	tl := &s4wave_timeline.Timeline{
		Name:         "Bezier Overshoot",
		SafetyBounds: defaultTestBounds(),
		Tracks: []*s4wave_timeline.Track{
			makeSpatialTrack("drone-1", "spatial/drone-1", 2_000_000_000, kf0, kf1),
		},
	}

	// Verify the overshoot triggers a typed geofence VerificationError.
	report := VerifyTimeline(tl, VerifyOptions{})
	assert.Assert(t, !report.Passed)
	assert.Assert(t, report.HasKind(ViolationKindGeofence))
	err := report.Err()
	assert.Assert(t, errors.Is(err, ErrSafetyVerificationFailed))
	var verr *VerificationError
	assert.Assert(t, errors.As(err, &verr))
	assert.Assert(t, len(verr.Report.Violations) > 0)
}

// TestVerifyTimelineDynamicHumanKeepOut verifies that a moving human trajectory
// intersecting an agent's path fails with ViolationKindHumanKeepOut.
func TestVerifyTimelineDynamicHumanKeepOut(t *testing.T) {
	// Place a drone hovering at (0, 2, 0) while a human walks across (0, 1.5, 0) at t=1s.
	tl := &s4wave_timeline.Timeline{
		Name:         "Human Crossing",
		SafetyBounds: defaultTestBounds(),
		Tracks: []*s4wave_timeline.Track{
			makeSpatialTrack("drone-1", "spatial/drone-1", 2_000_000_000,
				makeKF(0, 0, 2, 0),
				makeKF(2_000_000_000, 0, 2, 0),
			),
		},
	}
	humanCurve := &s4wave_timeline.MotionCurve3D{
		Keyframes: []*s4wave_timeline.MotionKeyframe3D{
			makeKF(0, -5, 1.5, 0),
			makeKF(2_000_000_000, 5, 1.5, 0),
		},
	}

	// Verify that the 2.0 m keep-out sphere is breached near t=1s.
	report := VerifyTimeline(tl, VerifyOptions{
		HumanKeepOuts: []HumanKeepOut{
			{ID: "performer-1", RadiusM: 2.0, Trajectory: humanCurve, StartNs: 0, DurationNs: 2_000_000_000},
		},
	})
	assert.Assert(t, !report.Passed)
	assert.Assert(t, report.HasKind(ViolationKindHumanKeepOut))
	assert.Equal(t, report.Violations[0].HumanID, "performer-1")
	assert.Assert(t, report.Violations[0].Measured < 1.0)
}

// TestVerifyTimelineSeparationAndKinematics verifies inter-agent separation,
// linear speed, angular speed, and linear acceleration checks.
func TestVerifyTimelineSeparationAndKinematics(t *testing.T) {
	// Build two crossing paths that collide at (0, 2, 0) at t=1s.
	tlSep := &s4wave_timeline.Timeline{
		Name:         "Crossing Swarm",
		SafetyBounds: defaultTestBounds(),
		Tracks: []*s4wave_timeline.Track{
			makeSpatialTrack("drone-a", "spatial/a", 2_000_000_000,
				makeKF(0, -2, 2, 0),
				makeKF(2_000_000_000, 2, 2, 0),
			),
			makeSpatialTrack("drone-b", "spatial/b", 2_000_000_000,
				makeKF(0, 0, 2, -2),
				makeKF(2_000_000_000, 0, 2, 2),
			),
		},
	}
	repSep := VerifyTimeline(tlSep, VerifyOptions{MinSeparationM: 1.5})
	assert.Assert(t, !repSep.Passed)
	assert.Assert(t, repSep.HasKind(ViolationKindSeparation))

	// Build a fast track (10 m/s > 5 m/s) with a sharp turn and fast spin.
	kf0 := makeKF(0, -5, 2, 0)
	kf1 := makeKF(500_000_000, 0, 2, 0)
	kf1.Transform.Orientation = &s4wave_scene.Quat{Y: math.Sin(math.Pi / 2), W: math.Cos(math.Pi / 2)}
	kf2 := makeKF(1_000_000_000, -5, 2, 0)
	tlKin := &s4wave_timeline.Timeline{
		Name:         "Fast Track",
		SafetyBounds: defaultTestBounds(),
		Tracks: []*s4wave_timeline.Track{
			makeSpatialTrack("drone-fast", "spatial/fast", 1_000_000_000, kf0, kf1, kf2),
		},
	}

	// Verify linear speed, angular speed, and linear acceleration violations.
	repKin := VerifyTimeline(tlKin, VerifyOptions{})
	assert.Assert(t, !repKin.Passed)
	assert.Assert(t, repKin.HasKind(ViolationKindLinearSpeed))
	assert.Assert(t, repKin.HasKind(ViolationKindAngularSpeed))
	assert.Assert(t, repKin.HasKind(ViolationKindLinearAccel))
}

// TestSafetyInterlockAtomicHandoffAndLocalPersistence verifies lock-free
// concurrent setpoint handoff, local bounds enforcement, and disk persistence.
func TestSafetyInterlockAtomicHandoffAndLocalPersistence(t *testing.T) {
	// Persist bounds to a temp file and verify a fresh interlock reloads them.
	persistPath := filepath.Join(t.TempDir(), "local-bounds.pb")
	bounds := defaultTestBounds()
	si, err := NewSafetyInterlock(InterlockConfig{
		AgentID:     "drone-01",
		Bounds:      bounds,
		PersistPath: persistPath,
	})
	assert.NilError(t, err)

	// Reload bounds into a second interlock with nil Bounds to verify persistence.
	reloaded, err := NewSafetyInterlock(InterlockConfig{
		AgentID:     "drone-01",
		PersistPath: persistPath,
	})
	assert.NilError(t, err)
	assert.Assert(t, reloaded.LocalBounds().Bounds.EqualVT(bounds))

	// Arm and reject out-of-bounds setpoints while accepting valid ones.
	assert.NilError(t, si.Arm())
	err = si.SubmitSetpoint(Setpoint{TimelineNs: 100_000_000, Position: Vec3{X: 25, Y: 2, Z: 0}, Orientation: IdentityQuat()})
	assert.Assert(t, errors.Is(err, ErrInterlockSetpointRejected))

	// Start a lock-free reader goroutine to exercise concurrent atomic handoff.
	var wg sync.WaitGroup
	var reads atomic.Int64
	stopCh := make(chan struct{})
	wg.Add(1)
	go func() {
		// Read active setpoints lock-free until producer finishes.
		defer wg.Done()
		for {
			select {
			case <-stopCh:
				return
			default:
				if sp := si.ActiveSetpoint(); sp != nil {
					reads.Add(1)
				}
			}
		}
	}()

	// Submit 200 valid setpoints concurrently and verify reader observed them.
	for i := range 200 {
		pos := Vec3{X: float64(i) * 0.01, Y: 2.0, Z: 0}
		assert.NilError(t, si.SubmitSetpoint(Setpoint{
			TimelineNs:  uint64(i+1) * 20_000_000,
			Position:    pos,
			Orientation: IdentityQuat(),
		}))
	}

	// Let the reader observe the published setpoint before stopping it, since
	// the producer can finish before the reader is first scheduled.
	readDeadline := time.Now().Add(5 * time.Second)
	for reads.Load() == 0 && time.Now().Before(readDeadline) {
		runtime.Gosched()
	}
	close(stopCh)
	wg.Wait()
	assert.Assert(t, reads.Load() > 0)
	assert.Assert(t, si.ActiveSetpoint() != nil)
}

// TestSafetyInterlockWatchdogAndLatchedEStop verifies <=250 ms safe-land entry
// on both explicit E-Stop and watchdog disconnect, and latched recovery gating.
func TestSafetyInterlockWatchdogAndLatchedEStop(t *testing.T) {
	// Arm a drone at 4 m altitude with a 100 ms watchdog timeout.
	si, err := NewSafetyInterlock(InterlockConfig{
		AgentID:         "drone-02",
		Bounds:          defaultTestBounds(),
		WatchdogTimeout: 100 * time.Millisecond,
	})
	assert.NilError(t, err)
	assert.NilError(t, si.Arm())
	si.UpdateTelemetry(Vec3{X: 1, Y: 4, Z: 2}, 0.5)
	assert.NilError(t, si.SubmitSetpoint(Setpoint{TimelineNs: 100_000_000, Position: Vec3{X: 1, Y: 4, Z: 2}, Orientation: IdentityQuat()}))

	// Start background watchdog and wait for safe-land within <=250 ms.
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go si.RunWatchdog(ctx, 10*time.Millisecond)
	disconnectAt := time.Now()
	deadline := time.After(250 * time.Millisecond)
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	for si.Mode() != InterlockModeSafeLand {
		select {
		case <-deadline:
			t.Fatalf("watchdog did not enter safe-land within 250ms; mode=%s", si.Mode())
		case <-ticker.C:
		}
	}

	// Confirm elapsed reaction time, latched ESTOP, and safe-land setpoint.
	elapsed := time.Since(disconnectAt)
	assert.Assert(t, elapsed <= 250*time.Millisecond, "safe-land took %v > 250ms", elapsed)
	assert.Assert(t, si.EStopLatched())
	assert.Assert(t, si.ActiveSetpoint().SafeLand)
	assert.Equal(t, si.ActiveSetpoint().Position.Y, 0.0)

	// Refuse restart and refuse ClearEStop while still airborne.
	assert.Assert(t, errors.Is(si.Arm(), ErrInterlockEStopLatched))
	assert.Assert(t, errors.Is(si.SubmitSetpoint(Setpoint{Position: Vec3{Y: 2}}), ErrInterlockEStopLatched))
	assert.Assert(t, errors.Is(si.ClearEStop(), ErrInterlockNotSafeToClear))

	// Simulate landing safely on the floor, then clear ESTOP and re-arm cleanly.
	si.UpdateTelemetry(Vec3{X: 1, Y: 0, Z: 2}, 0)
	assert.NilError(t, si.ClearEStop())
	assert.Assert(t, !si.EStopLatched())
	assert.Equal(t, si.Mode(), InterlockModeIdle)
	assert.NilError(t, si.Arm())

	// Verify explicit E-Stop enters safe-land immediately (<=250 ms) and latches.
	si.UpdateTelemetry(Vec3{X: 1, Y: 3, Z: 2}, 1.0)
	estopAt := time.Now()
	si.EStop("operator red button")
	assert.Equal(t, si.Mode(), InterlockModeSafeLand)
	assert.Assert(t, time.Since(estopAt) <= 250*time.Millisecond)
	assert.Assert(t, si.EStopLatched())
	assert.Assert(t, errors.Is(si.ClearEStop(), ErrInterlockNotSafeToClear))
}

// TestEvaluateTrackLiveFollow verifies that a clip with a follow frame blends
// onto the frame's live position over its blend window, lands on it at the
// clip end, and holds on it after the clip ends.
func TestEvaluateTrackLiveFollow(t *testing.T) {
	// Author a 1 s clip from the origin to (2, 0, 0) that blends onto the
	// performer over its last 400 ms.
	trk := makeSpatialTrack("cue", "frame/cue", 1e9, makeKF(0, 0, 0, 0), makeKF(1e9, 2, 0, 0))
	sc := trk.GetClips()[0].GetSpatial()
	sc.FollowFrameKey = "frame/performer"
	sc.FollowBlendNs = 4e8
	performer := Vec3{X: 2, Y: 0, Z: 4}
	live := func(frameKey string) (Vec3, bool) {
		return performer, frameKey == "frame/performer"
	}

	// Evaluate the authored curve before the blend window and without live poses.
	s, ok := EvaluateTrackLive(trk, 5e8, live)
	assert.Assert(t, ok)
	assert.Assert(t, s.Position.Distance(Vec3{X: 1}) < 1e-9)
	s, _ = EvaluateTrackLive(trk, 8e8, nil)
	assert.Assert(t, s.Position.Distance(Vec3{X: 1.6}) < 1e-9)

	// Blend halfway inside the window and land on the performer at the end.
	s, _ = EvaluateTrackLive(trk, 8e8, live)
	assert.Assert(t, s.Position.Distance(Vec3{X: 1.8, Z: 2}) < 1e-9, "blend %v", s.Position)
	s, _ = EvaluateTrackLive(trk, 1e9, live)
	assert.Assert(t, s.Position.Distance(performer) < 1e-9)

	// Hold on the moving performer after the clip ends, and only with live poses.
	performer = Vec3{X: -1, Y: 1, Z: 3}
	s, ok = EvaluateTrackLive(trk, 5e9, live)
	assert.Assert(t, ok)
	assert.Equal(t, s.ClipID, "clip-cue")
	assert.Assert(t, s.Position.Distance(performer) < 1e-9)
	_, ok = EvaluateTrackLive(trk, 5e9, nil)
	assert.Assert(t, !ok)
}
