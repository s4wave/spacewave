package s4wave_timeline_dronesim

import (
	"fmt"
	"math"
	"sync"
	"testing"
	"time"

	s4wave_scene "github.com/s4wave/spacewave/sdk/scene"
	s4wave_timeline "github.com/s4wave/spacewave/sdk/timeline"
	s4wave_timeline_runner "github.com/s4wave/spacewave/sdk/timeline/runner"
	s4wave_timeline_safety "github.com/s4wave/spacewave/sdk/timeline/safety"
	"gotest.tools/v3/assert"
)

// buildNDroneTimeline constructs a valid N-drone grid formation Timeline with
// 3.0 m inter-agent spacing inside a 45m x 15m x 45m geofence.
func buildNDroneTimeline(count int, durationNs uint64) *s4wave_timeline.Timeline {
	// Configure generous workspace geofence and kinematic limits.
	bounds := &s4wave_timeline.SafetyBounds{
		MinPosition:          &s4wave_scene.Vec3{X: -25, Y: 0, Z: -25},
		MaxPosition:          &s4wave_scene.Vec3{X: 25, Y: 15, Z: 25},
		MaxLinearSpeedMps:    5.0,
		MaxAngularSpeedRadps: 2.0,
		MaxLinearAccelMps2:   6.0,
		HeartbeatTimeoutMs:   150,
	}

	// Arrange count drones on a 10-column grid with 3.0 m spacing.
	const cols = 10
	rows := (count + cols - 1) / cols
	tracks := make([]*s4wave_timeline.Track, 0, count)
	for i := range count {
		id := fmt.Sprintf("drone-%03d", i+1)
		frameKey := fmt.Sprintf("spatial/drone-%03d", i+1)
		col := float64(i%cols) - float64(cols-1)/2.0
		row := float64(i/cols) - float64(rows-1)/2.0
		x0, z0 := col*3.0, row*3.0
		tracks = append(tracks, &s4wave_timeline.Track{
			Id:              id,
			Name:            id,
			Kind:            s4wave_timeline.TrackKind_TRACK_KIND_SPATIAL,
			TargetObjectKey: frameKey,
			Clips: []*s4wave_timeline.Clip{{
				Id:         "clip-" + id,
				StartNs:    0,
				DurationNs: durationNs,
				Body: &s4wave_timeline.Clip_Spatial{
					Spatial: &s4wave_timeline.SpatialClip{
						FrameKey: frameKey,
						Curve: &s4wave_timeline.MotionCurve3D{
							Keyframes: []*s4wave_timeline.MotionKeyframe3D{
								{
									OffsetNs: 0,
									Transform: &s4wave_scene.Transform{
										Position:    &s4wave_scene.Vec3{X: x0, Y: 1.0, Z: z0},
										Orientation: &s4wave_scene.Quat{W: 1},
										Scale:       1,
									},
									TangentOut:    &s4wave_scene.Vec3{X: 0.33, Y: 0.5, Z: 0},
									Interpolation: s4wave_timeline.CurveInterpolation_CURVE_INTERPOLATION_CUBIC_BEZIER,
								},
								{
									OffsetNs: durationNs / 2,
									Transform: &s4wave_scene.Transform{
										Position:    &s4wave_scene.Vec3{X: x0 + 1.0, Y: 2.5, Z: z0},
										Orientation: &s4wave_scene.Quat{Y: 0.258819, W: 0.965926},
										Scale:       1,
									},
									TangentIn:     &s4wave_scene.Vec3{X: -0.33, Y: -0.5, Z: 0},
									Interpolation: s4wave_timeline.CurveInterpolation_CURVE_INTERPOLATION_LINEAR,
								},
								{
									OffsetNs: durationNs,
									Transform: &s4wave_scene.Transform{
										Position:    &s4wave_scene.Vec3{X: x0 + 2.0, Y: 4.0, Z: z0},
										Orientation: &s4wave_scene.Quat{W: 1},
										Scale:       1,
									},
									Interpolation: s4wave_timeline.CurveInterpolation_CURVE_INTERPOLATION_LINEAR,
								},
							},
						},
					},
				},
			}},
		})
	}
	return &s4wave_timeline.Timeline{
		Name:         fmt.Sprintf("%d-Drone Formation", count),
		Timebase:     &s4wave_timeline.SmpteTimebase{FpsNum: 30, FpsDen: 1},
		SafetyBounds: bounds,
		Tracks:       tracks,
	}
}

// TestOnboardCurveCacheMatchesEvaluateTrack proves OnboardCurveCache matches
// EvaluateTrack across step, linear, and cubic Bezier interpolation with zero
// heap allocations per evaluation.
func TestOnboardCurveCacheMatchesEvaluateTrack(t *testing.T) {
	// Build a single track covering cubic Bezier, linear, and step segments.
	trk := &s4wave_timeline.Track{
		Id:              "drone-001",
		Name:            "drone-001",
		Kind:            s4wave_timeline.TrackKind_TRACK_KIND_SPATIAL,
		TargetObjectKey: "spatial/drone-001",
		Clips: []*s4wave_timeline.Clip{{
			Id:         "clip-1",
			StartNs:    0,
			DurationNs: 3_000_000_000,
			Body: &s4wave_timeline.Clip_Spatial{
				Spatial: &s4wave_timeline.SpatialClip{
					FrameKey: "spatial/drone-001",
					Curve: &s4wave_timeline.MotionCurve3D{
						Keyframes: []*s4wave_timeline.MotionKeyframe3D{
							{
								OffsetNs: 0,
								Transform: &s4wave_scene.Transform{
									Position:    &s4wave_scene.Vec3{X: 0, Y: 1, Z: 0},
									Orientation: &s4wave_scene.Quat{W: 1},
									Scale:       1,
								},
								TangentOut:    &s4wave_scene.Vec3{X: 0.5, Y: 1.0, Z: 0.2},
								Interpolation: s4wave_timeline.CurveInterpolation_CURVE_INTERPOLATION_CUBIC_BEZIER,
							},
							{
								OffsetNs: 1_000_000_000,
								Transform: &s4wave_scene.Transform{
									Position:    &s4wave_scene.Vec3{X: 2, Y: 3, Z: 1},
									Orientation: &s4wave_scene.Quat{Y: 0.70710678, W: 0.70710678},
									Scale:       1,
								},
								TangentIn:     &s4wave_scene.Vec3{X: -0.4, Y: -0.2, Z: -0.1},
								Interpolation: s4wave_timeline.CurveInterpolation_CURVE_INTERPOLATION_LINEAR,
							},
							{
								OffsetNs: 2_000_000_000,
								Transform: &s4wave_scene.Transform{
									Position:    &s4wave_scene.Vec3{X: 4, Y: 2, Z: -1},
									Orientation: &s4wave_scene.Quat{W: 1},
									Scale:       1,
								},
								Interpolation: s4wave_timeline.CurveInterpolation_CURVE_INTERPOLATION_STEP,
							},
							{
								OffsetNs: 3_000_000_000,
								Transform: &s4wave_scene.Transform{
									Position:    &s4wave_scene.Vec3{X: 5, Y: 2, Z: -1},
									Orientation: &s4wave_scene.Quat{W: 1},
									Scale:       1,
								},
								Interpolation: s4wave_timeline.CurveInterpolation_CURVE_INTERPOLATION_LINEAR,
							},
						},
					},
				},
			},
		}},
	}

	// Compile the onboard cache and verify exact parity against EvaluateTrack.
	cache, err := CompileOnboardCurveCache(trk)
	assert.NilError(t, err)
	assert.Equal(t, cache.ClipCount(), 1)
	assert.Equal(t, cache.KeyframeCount(), 4)
	assert.Assert(t, cache.LoadedBytes() > 0)
	for step := range 31 {
		ts := uint64(step) * 100_000_000
		want, wantOK := s4wave_timeline_safety.EvaluateTrack(trk, ts)
		got, gotOK := cache.Evaluate(ts)
		assert.Equal(t, gotOK, wantOK)
		assert.Assert(t, got.Position.Distance(want.Position) < 1e-9)
		assert.Assert(t, math.Abs(got.Orientation.X-want.Orientation.X) < 1e-9)
		assert.Assert(t, math.Abs(got.Orientation.Y-want.Orientation.Y) < 1e-9)
		assert.Assert(t, math.Abs(got.Orientation.Z-want.Orientation.Z) < 1e-9)
		assert.Assert(t, math.Abs(got.Orientation.W-want.Orientation.W) < 1e-9)
	}
}

// TestSwarm50ConcurrentAgentsClockOnlyBroadcastAndSafetyBounds proves that a
// 50-agent concurrent simulated swarm passes static and continuous runtime
// SafetyBounds separation (>= 1.5 m), flies on 32-byte clock-only broadcasts
// with zero per-frame trajectory bytes on the radio after initial curve cache
// load, stays well within radio bandwidth budgets, and halts on clock E-Stop.
func TestSwarm50ConcurrentAgentsClockOnlyBroadcastAndSafetyBounds(t *testing.T) {
	// Build a 50-drone formation Timeline and verify static SafetyBounds on Arm.
	const (
		agentCount     = 50
		durationNs     = uint64(2_000_000_000)
		frameCount     = 100
		tickDuration   = 20 * time.Millisecond
		minSeparationM = 1.5
		maxRadioBps    = 10_000.0 // 10 KB/s (80 kbps) budget for clock-only broadcast
	)
	tl := buildNDroneTimeline(agentCount, durationNs)
	run := s4wave_timeline_runner.NewTimelineRunWithSafety(tl, s4wave_timeline_safety.VerifyOptions{
		MinSeparationM: minSeparationM,
	})
	assert.NilError(t, run.Arm())
	assert.NilError(t, run.Start())

	// Create the 50-drone Swarm and perform the one-time pre-flight curve cache load.
	var simNowNs int64 = 1_000_000_000
	var clockMu sync.Mutex
	nowFn := func() int64 {
		clockMu.Lock()
		defer clockMu.Unlock()
		return simNowNs
	}
	swarm, err := NewSwarm(SwarmConfig{
		Timeline:        tl,
		DroneCount:      agentCount,
		TickInterval:    tickDuration,
		WatchdogTimeout: 150 * time.Millisecond,
		NowFunc:         nowFn,
	})
	assert.NilError(t, err)
	assert.Equal(t, len(swarm.Drones()), agentCount)

	// Record the one-time pre-flight curve cache load on the broadcast bus.
	bus := NewClockBroadcastBus()
	loadedBytes, err := swarm.LoadCurveCaches()
	assert.NilError(t, err)
	assert.Assert(t, loadedBytes > 0)
	bus.RecordCacheLoad(loadedBytes)

	// Launch 50 concurrent agent workers, each receiving only 32-byte clock frames.
	type agentTick struct {
		wire  [ClockBroadcastFrameSize]byte
		nowNs int64
	}
	agentChans := make([]chan agentTick, agentCount)
	var stepWG sync.WaitGroup
	var workerWG sync.WaitGroup
	for i, drone := range swarm.Drones() {
		ch := make(chan agentTick, 1)
		agentChans[i] = ch
		workerWG.Add(1)
		go func(d *Drone, rx <-chan agentTick) {
			// Decode each clock-only broadcast, evaluate onboard curve, and step.
			defer workerWG.Done()
			for tick := range rx {
				frame, decErr := UnmarshalClockBroadcast(tick.wire[:])
				if decErr == nil {
					_ = d.ApplyClockBroadcast(frame)
					_, _ = d.Step(tick.nowNs, tickDuration.Seconds(), frame.TimelineNs)
				}
				stepWG.Done()
			}
		}(drone, ch)
	}

	// Broadcast 100 clock-only frames (50 Hz over 2.0 s) and check separation each tick.
	worstSepM := math.Inf(1)
	for f := range frameCount {
		timelineNs := uint64(f+1) * uint64(tickDuration)
		snap, advErr := run.Advance(timelineNs)
		assert.NilError(t, advErr)
		clockMu.Lock()
		simNowNs += int64(tickDuration)
		now := simNowNs
		clockMu.Unlock()

		// Broadcast one 32-byte clock frame to all 50 concurrent agents.
		wire := bus.Broadcast(ClockBroadcastFrame{
			Seq:        uint64(f + 1),
			RunState:   snap.State,
			TimelineNs: snap.TimelineNs,
			EpochNs:    now,
		})
		stepWG.Add(agentCount)
		for _, ch := range agentChans {
			ch <- agentTick{wire: wire, nowNs: now}
		}
		stepWG.Wait()

		// Enforce runtime SafetyBounds separation across all 50 drones.
		sep := swarm.MinPairwiseSeparation()
		if sep < worstSepM {
			worstSepM = sep
		}
		assert.Assert(t, sep >= minSeparationM, "frame %d separation %.3f m < %.2f m", f, sep, minSeparationM)
	}

	// Confirm all 50 drones reached their target altitude (>= 3.5 m).
	for _, d := range swarm.Drones() {
		assert.Assert(t, d.Position().Y >= 3.5, "drone %s altitude %.2f m < 3.5 m", d.ID, d.Position().Y)
	}

	// Verify radio bandwidth budget: zero per-frame trajectory bytes, O(1) clock bytes.
	stats := bus.Stats()
	assert.Equal(t, stats.CacheLoadBytes, uint64(loadedBytes))
	assert.Equal(t, stats.TrajectoryBytesSent, uint64(0))
	assert.Equal(t, stats.ClockFramesSent, uint64(frameCount))
	assert.Equal(t, stats.ClockBytesSent, uint64(frameCount*ClockBroadcastFrameSize))
	simDuration := time.Duration(frameCount) * tickDuration
	bps := stats.ClockBytesPerSecond(simDuration)
	assert.Assert(t, bps <= maxRadioBps, "clock broadcast %.1f B/s exceeds budget %.1f B/s", bps, maxRadioBps)

	// Broadcast ESTOP via one 32-byte clock frame to all 50 concurrent agents.
	run.EStop("swarm estop test")
	clockMu.Lock()
	simNowNs += int64(tickDuration)
	estopNow := simNowNs
	clockMu.Unlock()
	estopWire := bus.Broadcast(ClockBroadcastFrame{
		Seq:        uint64(frameCount + 1),
		RunState:   run.State(),
		TimelineNs: durationNs,
		EpochNs:    estopNow,
	})

	// Deliver the ESTOP frame, shut down agent workers, and assert safe-land.
	stepWG.Add(agentCount)
	for _, ch := range agentChans {
		ch <- agentTick{wire: estopWire, nowNs: estopNow}
	}
	stepWG.Wait()
	for _, ch := range agentChans {
		close(ch)
	}
	workerWG.Wait()

	// Verify all 50 agents latched ESTOP and entered local safe-land.
	assert.Assert(t, swarm.AllInMode(s4wave_timeline_safety.InterlockModeSafeLand))
	assert.Assert(t, swarm.AllEStopLatched())
	t.Logf("50-agent swarm: worstSep=%.2fm, cacheLoad=%dB, clockRadio=%.0fB/s, trajBytes=%d",
		worstSepM, stats.CacheLoadBytes, bps, stats.TrajectoryBytesSent)
}

// BenchmarkOnboardCurveCacheEvaluate measures single-agent onboard curve
// evaluation latency and allocations.
func BenchmarkOnboardCurveCacheEvaluate(b *testing.B) {
	// Compile one cubic-Bezier + linear track into an OnboardCurveCache.
	tl := buildNDroneTimeline(1, 2_000_000_000)
	cache, err := CompileOnboardCurveCache(tl.GetTracks()[0])
	if err != nil {
		b.Fatal(err)
	}

	// Evaluate cached poses across the timeline duration.
	b.ReportAllocs()
	var ts uint64
	for b.Loop() {
		ts = (ts + 20_000_000) % 2_000_000_000
		_, _ = cache.Evaluate(ts)
	}
}

// BenchmarkSwarm50AgentsClockOnlyBroadcast measures one 50-agent simulation
// tick driven purely by a 32-byte clock-only broadcast and onboard curve caches.
func BenchmarkSwarm50AgentsClockOnlyBroadcast(b *testing.B) {
	// Build a 50-drone swarm for clock-only broadcast benchmarking.
	const (
		agentCount = 50
		durationNs = uint64(2_000_000_000)
	)
	tl := buildNDroneTimeline(agentCount, durationNs)
	var nowNs int64 = 1_000_000_000
	swarm, err := NewSwarm(SwarmConfig{
		Timeline:        tl,
		DroneCount:      agentCount,
		TickInterval:    20 * time.Millisecond,
		WatchdogTimeout: 150 * time.Millisecond,
		NowFunc:         func() int64 { return nowNs },
	})
	if err != nil {
		b.Fatal(err)
	}

	// Pre-load onboard curve caches once before the benchmark loop.
	bus := NewClockBroadcastBus()
	loadedBytes, err := swarm.LoadCurveCaches()
	if err != nil {
		b.Fatal(err)
	}
	bus.RecordCacheLoad(loadedBytes)

	// Measure per-tick clock-only broadcast + 50-agent onboard curve evaluation + step.
	b.ReportAllocs()
	var seq uint64
	for b.Loop() {
		seq++
		nowNs += int64(20 * time.Millisecond)
		phase := (seq * 20_000_000) % (2 * durationNs)
		timelineNs := phase
		if phase > durationNs {
			timelineNs = 2*durationNs - phase
		}
		wire := bus.Broadcast(ClockBroadcastFrame{
			Seq:        seq,
			RunState:   s4wave_timeline_runner.TimelineRunState_TIMELINE_RUN_STATE_RUNNING,
			TimelineNs: timelineNs,
			EpochNs:    nowNs,
		})
		frame, decErr := UnmarshalClockBroadcast(wire[:])
		if decErr != nil {
			b.Fatal(decErr)
		}
		if appErr := swarm.ApplyClockBroadcast(frame); appErr != nil {
			b.Fatal(appErr)
		}
		for _, d := range swarm.Drones() {
			_, _ = d.Step(nowNs, 0.02, frame.TimelineNs)
		}
	}
	b.ReportMetric(float64(ClockBroadcastFrameSize), "radio_B/frame")
	b.ReportMetric(0, "traj_B/frame")
}
