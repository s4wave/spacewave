package s4wave_timeline_dronesim

import (
	"context"
	"fmt"
	"net"
	"path/filepath"
	"testing"
	"time"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/net/peer"
	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
	s4wave_scene "github.com/s4wave/spacewave/sdk/scene"
	s4wave_posetrack "github.com/s4wave/spacewave/sdk/scene/posetrack"
	s4wave_timeline "github.com/s4wave/spacewave/sdk/timeline"
	s4wave_timeline_runner "github.com/s4wave/spacewave/sdk/timeline/runner"
	s4wave_timeline_safety "github.com/s4wave/spacewave/sdk/timeline/safety"
	"gotest.tools/v3/assert"
)

// build20DroneTimeline constructs a valid 20-drone 4x5 formation Timeline with
// 3 m inter-drone spacing inside a 30m x 12m x 30m geofence.
func build20DroneTimeline(durationNs uint64) *s4wave_timeline.Timeline {
	// Configure generous workspace bounds and kinematic limits.
	bounds := &s4wave_timeline.SafetyBounds{
		MinPosition:          &s4wave_scene.Vec3{X: -15, Y: 0, Z: -15},
		MaxPosition:          &s4wave_scene.Vec3{X: 15, Y: 12, Z: 15},
		MaxLinearSpeedMps:    5.0,
		MaxAngularSpeedRadps: 2.0,
		MaxLinearAccelMps2:   6.0,
		HeartbeatTimeoutMs:   120,
	}

	// Create 20 parallel spatial tracks spaced 3 m apart on a 4x5 grid.
	tracks := make([]*s4wave_timeline.Track, 0, DefaultDroneCount)
	for i := range int(DefaultDroneCount) {
		id := fmt.Sprintf("drone-%02d", i+1)
		frameKey := fmt.Sprintf("spatial/drone-%02d", i+1)
		col := float64(i%5) - 2.0
		row := float64(i/5) - 1.5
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
		Name:         "20-Drone Formation",
		Timebase:     &s4wave_timeline.SmpteTimebase{FpsNum: 30, FpsDen: 1},
		SafetyBounds: bounds,
		Tracks:       tracks,
	}
}

// flightWait bounds waits for the swarm to reach a flight state before or
// after a safety check, not the check itself. Climbing back to Y=3.5 m takes
// about 0.78 s of simulated time at the 5 m/s bound, and the simulation
// advances one fixed 10 ms step per ticker tick, so dropped ticks under -race
// slow it against the wall clock. The 250 ms safe-land bounds stay exact.
const flightWait = 10 * time.Second

// waitUntil waits until cond returns true or deadline expires.
func waitUntil(t *testing.T, timeout time.Duration, cond func() bool, desc string) time.Duration {
	// Check condition on a short 5 ms ticker until timeout.
	t.Helper()
	start := time.Now()
	deadline := time.After(timeout)
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	for !cond() {
		select {
		case <-deadline:
			t.Fatalf("timed out after %v waiting for: %s", timeout, desc)
		case <-ticker.C:
		}
	}
	return time.Since(start)
}

// TestDroneSimNodeTypeAndCompile verifies the drone-sim Flowgraph node type
// ports (track/clock input, track/pose output) and Config compilation.
func TestDroneSimNodeTypeAndCompile(t *testing.T) {
	// Verify declared track/clock input port on drone-sim NodeType.
	var nt NodeType
	ports := nt.GetPorts()
	assert.Equal(t, len(ports), 2)
	assert.Equal(t, ports[0].GetName(), ClockPort)
	assert.Equal(t, ports[0].GetDirection(), s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_INPUT)
	assert.Equal(t, ports[0].GetTypeId(), s4wave_flowgraph.ClockTrackPortTypeID)

	// Verify declared track/pose output port on drone-sim NodeType.
	assert.Equal(t, ports[1].GetName(), PosesPort)
	assert.Equal(t, ports[1].GetDirection(), s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_OUTPUT)
	assert.Equal(t, ports[1].GetTypeId(), s4wave_flowgraph.PoseTrackPortTypeID)

	// Generate device peers and derive the upstream track/clock protocol ID.
	runnerPeer, err := peer.NewPeer(nil)
	assert.NilError(t, err)
	simPeer, err := peer.NewPeer(nil)
	assert.NilError(t, err)
	runnerProto, err := s4wave_flowgraph.NodePortProtocolID("flowgraph/show", "runner", s4wave_timeline_runner.ClockPort)
	assert.NilError(t, err)

	// Compile a placed drone-sim node wired to a timeline-runner track/clock output.
	placed := &s4wave_flowgraph.PlacedFlowgraphNode{
		EngineID:     "engine-1",
		FlowgraphKey: "flowgraph/show",
		NodeID:       "sim",
		DevicePeerID: simPeer.GetPeerID().String(),
		Node: &s4wave_flowgraph.FlowgraphNode{
			TypeId:    NodeTypeID,
			ObjectKey: "timeline/show-20",
			Ports:     ports,
			Parameters: map[string]string{
				ParamDroneCount:        "20",
				ParamTickIntervalMs:    "20",
				ParamWatchdogTimeoutMs: "120",
			},
		},
		Connections: []*s4wave_flowgraph.PlacedFlowgraphConnection{{
			ID:                 "conn-clock",
			RemoteDevicePeerID: runnerPeer.GetPeerID().String(),
			Connection: &s4wave_flowgraph.FlowgraphConnection{
				OutputNode: "runner",
				OutputPort: s4wave_timeline_runner.ClockPort,
				InputNode:  "sim",
				InputPort:  ClockPort,
			},
		}},
	}

	// Verify compiled Config carries clock input, poses output, and 20-drone defaults.
	configs, err := nt.Compile(t.Context(), placed)
	assert.NilError(t, err)
	conf, ok := configs["drone-sim"].(*Config)
	assert.Assert(t, ok)
	assert.Equal(t, conf.EffectiveDroneCount(), 20)
	assert.Equal(t, conf.GetClockInput().GetRemotePeerId(), runnerPeer.GetPeerID().String())
	assert.Equal(t, conf.GetClockInput().GetProtocolId(), string(runnerProto))
	assert.Equal(t, conf.WatchdogTimeout(), 120*time.Millisecond)
}

// TestDroneSim20DroneSwarmFliesValidTimelineAndReplays proves that a 20-drone
// swarm subscribes to track/clock, flies a valid Timeline, publishes live poses
// for all 20 drones, records trajectories, and replays cleanly.
func TestDroneSim20DroneSwarmFliesValidTimelineAndReplays(t *testing.T) {
	// Build a valid 20-drone Timeline and arm the runner with 1.5 m separation.
	tl := build20DroneTimeline(2_000_000_000)
	run := s4wave_timeline_runner.NewTimelineRunWithSafety(tl, s4wave_timeline_safety.VerifyOptions{
		MinSeparationM: 1.5,
	})
	assert.NilError(t, run.Arm())
	assert.NilError(t, run.Start())

	// Create the 20-drone Swarm with local bounds persistence and connect via track/clock.
	swarm, err := NewSwarm(SwarmConfig{
		Timeline:         tl,
		DroneCount:       20,
		TickInterval:     15 * time.Millisecond,
		WatchdogTimeout:  120 * time.Millisecond,
		BoundsPersistDir: filepath.Join(t.TempDir(), "bounds"),
	})
	assert.NilError(t, err)
	assert.Equal(t, len(swarm.Drones()), 20)

	// Wire timeline-runner ServeClockSyncStream to swarm RunClockSubscription over net.Pipe.
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	clientConn, serverConn := net.Pipe()
	defer clientConn.Close()
	defer serverConn.Close()
	go func() {
		_ = s4wave_timeline_runner.ServeClockSyncStream(ctx, serverConn, run, nil)
	}()
	go func() {
		_ = swarm.RunClockSubscription(ctx, clientConn, 15*time.Millisecond)
	}()

	// Advance timeline through takeoff, mid-flight, and final formation.
	for _, ts := range []uint64{0, 500_000_000, 1_000_000_000, 1_500_000_000, 2_000_000_000} {
		_, err := run.Advance(ts)
		assert.NilError(t, err)
		time.Sleep(35 * time.Millisecond)
	}
	waitUntil(t, flightWait, func() bool {
		// Confirm all 20 drones reached cruise altitude >= 3.5 m.
		for _, d := range swarm.Drones() {
			if d.Position().Y < 3.5 {
				return false
			}
		}
		return true
	}, "all 20 drones to reach target altitude")

	// Read a live keyframe from PoseSource and verify all 20 drones are published.
	readCtx, cancelRead := context.WithTimeout(t.Context(), time.Second)
	defer cancelRead()
	_, frame, err := swarm.PoseSource().ReadFrame(readCtx)
	assert.NilError(t, err)
	posesMsg := &s4wave_posetrack.Poses{}
	assert.NilError(t, posesMsg.UnmarshalVT(frame.GetData()))
	assert.Equal(t, len(posesMsg.GetPoses()), 20)

	// Verify trajectory recording captured all 20 drones.
	assert.Equal(t, swarm.Recorder().DroneCount(), 20)
	recorded := swarm.Recorder().Samples()
	assert.Assert(t, len(recorded) >= 20)

	// Replay the recorded trajectory into a fresh pose source.
	replaySrc := s4wave_posetrack.NewSource(s4wave_posetrack.KeyframeInterval)
	defer replaySrc.Close()
	replayed := swarm.Recorder().ReplayToPoseSource(replaySrc)
	assert.Equal(t, replayed, len(recorded))

	// Read back a replayed keyframe and confirm all 20 drone poses are present.
	_, replayFrame, err := replaySrc.ReadFrame(readCtx)
	assert.NilError(t, err)
	replayPoses := &s4wave_posetrack.Poses{}
	assert.NilError(t, replayPoses.UnmarshalVT(replayFrame.GetData()))
	assert.Equal(t, len(replayPoses.GetPoses()), 20)
}

// TestDroneSimRefusesArmOnSeparationAndGeofenceViolation proves that the
// 20-drone swarm runner refuses to arm on both separation and geofence breaches.
func TestDroneSimRefusesArmOnSeparationAndGeofenceViolation(t *testing.T) {
	// Mutate drone-02 to cross directly into drone-01's path (separation violation).
	tlSep := build20DroneTimeline(2_000_000_000)
	tlSep.Tracks[1].Clips[0].GetSpatial().Curve.Keyframes[1].Transform.Position = tlSep.Tracks[0].Clips[0].GetSpatial().Curve.Keyframes[1].Transform.Position.CloneVT()
	runSep := s4wave_timeline_runner.NewTimelineRunWithSafety(tlSep, s4wave_timeline_safety.VerifyOptions{
		MinSeparationM: 1.5,
	})
	err := runSep.Arm()
	assert.Assert(t, errors.Is(err, s4wave_timeline_safety.ErrSafetyVerificationFailed))
	assert.Equal(t, runSep.State(), s4wave_timeline_runner.TimelineRunState_TIMELINE_RUN_STATE_STOPPED)
	assert.Assert(t, runSep.LastVerificationReport().HasKind(s4wave_timeline_safety.ViolationKindSeparation))

	// Mutate drone-20 to fly above the 12 m ceiling (geofence violation).
	tlGeo := build20DroneTimeline(2_000_000_000)
	tlGeo.Tracks[19].Clips[0].GetSpatial().Curve.Keyframes[1].Transform.Position.Y = 20.0
	runGeo := s4wave_timeline_runner.NewTimelineRunWithSafety(tlGeo, s4wave_timeline_safety.VerifyOptions{
		MinSeparationM: 1.5,
	})
	err = runGeo.Arm()
	assert.Assert(t, errors.Is(err, s4wave_timeline_safety.ErrSafetyVerificationFailed))
	assert.Equal(t, runGeo.State(), s4wave_timeline_runner.TimelineRunState_TIMELINE_RUN_STATE_STOPPED)
	assert.Assert(t, runGeo.LastVerificationReport().HasKind(s4wave_timeline_safety.ViolationKindGeofence))
}

// TestDroneSimSafeLandWithin250msOnEStopAndDisconnectAndRecovery proves that
// all 20 drones enter local safe-land within <=250 ms on both explicit E-Stop
// and simulated timeline-runner disconnect, refuse restart until explicitly
// cleared while safe, and resume cleanly after recovery.
func TestDroneSimSafeLandWithin250msOnEStopAndDisconnectAndRecovery(t *testing.T) {
	// Build a valid 20-drone Timeline and start the runner and swarm over track/clock.
	tl := build20DroneTimeline(2_000_000_000)
	run := s4wave_timeline_runner.NewTimelineRunWithSafety(tl, s4wave_timeline_safety.VerifyOptions{
		MinSeparationM: 1.5,
	})
	assert.NilError(t, run.Arm())
	assert.NilError(t, run.Start())
	_, err := run.Advance(2_000_000_000)
	assert.NilError(t, err)

	// Start the 20-drone swarm with 100 ms watchdog timeout and fast 10 m/s safe-land for test speed.
	swarm, err := NewSwarm(SwarmConfig{
		Timeline:         tl,
		DroneCount:       20,
		TickInterval:     10 * time.Millisecond,
		WatchdogTimeout:  100 * time.Millisecond,
		SafeLandSpeedMps: 10.0,
	})
	assert.NilError(t, err)

	// Connect swarm to timeline-runner over net.Pipe and fly all 20 drones to Y=4m.
	ctx1, cancel1 := context.WithCancel(t.Context())
	defer cancel1()
	client1, server1 := net.Pipe()
	defer client1.Close()
	defer server1.Close()
	go func() {
		_ = s4wave_timeline_runner.ServeClockSyncStream(ctx1, server1, run, nil)
	}()
	sub1Done := make(chan struct{})
	go func() {
		defer close(sub1Done)
		_ = swarm.RunClockSubscription(ctx1, client1, 10*time.Millisecond)
	}()
	waitUntil(t, flightWait, func() bool {
		// Wait for all 20 drones to climb above 3.5 m.
		for _, d := range swarm.Drones() {
			if d.Position().Y < 3.5 {
				return false
			}
		}
		return true
	}, "all 20 drones airborne")

	// Part A: Explicit E-Stop must put all 20 drones into safe-land within <=250 ms.
	run.EStop("explicit emergency stop")
	elapsedEStop := waitUntil(t, 250*time.Millisecond, func() bool {
		return swarm.AllInMode(s4wave_timeline_safety.InterlockModeSafeLand) && swarm.AllEStopLatched()
	}, "all 20 drones safe-land on explicit E-Stop")
	assert.Assert(t, elapsedEStop <= 250*time.Millisecond, "E-Stop safe-land took %v", elapsedEStop)

	// Refuse restart while latched in ESTOP and refuse ClearAllEStop while still airborne.
	assert.Assert(t, errors.Is(swarm.Drones()[0].Interlock.Arm(), s4wave_timeline_safety.ErrInterlockEStopLatched))
	if !swarm.AllSafeToClear() {
		assert.Assert(t, errors.Is(swarm.ClearAllEStop(), s4wave_timeline_safety.ErrInterlockNotSafeToClear))
	}

	// Wait for all 20 drones to land safely, then end the first subscription
	// before recovering. A live probe that still sees the runner in ESTOP
	// latches every drone again, and a probe that sees it RUNNING arms the
	// drones, whose watchdogs then trip in the reconnect gap. Closing client1
	// fails any probe still blocked on the pipe.
	waitUntil(t, flightWait, swarm.AllSafeToClear, "all 20 drones safely landed after E-Stop")
	cancel1()
	_ = client1.Close()
	<-sub1Done
	assert.NilError(t, run.ResetEStop())
	assert.NilError(t, swarm.ClearAllEStop())
	assert.Assert(t, !swarm.AllEStopLatched())

	// Re-arm the runner and advance so the next subscription resumes flight.
	assert.NilError(t, run.Arm())
	assert.NilError(t, run.Start())
	_, err = run.Advance(2_000_000_000)
	assert.NilError(t, err)

	// Part B: Reconnect, climb back to Y=4m, then simulate timeline-runner disconnect.
	ctx2, cancel2 := context.WithCancel(t.Context())
	defer cancel2()
	client2, server2 := net.Pipe()
	defer client2.Close()
	go func() {
		_ = s4wave_timeline_runner.ServeClockSyncStream(ctx2, server2, run, nil)
	}()
	go func() {
		_ = swarm.RunClockSubscription(ctx2, client2, 10*time.Millisecond)
	}()
	waitUntil(t, flightWait, func() bool {
		// Wait for all 20 drones to climb back above 3.5 m.
		for _, d := range swarm.Drones() {
			if d.Position().Y < 3.5 {
				return false
			}
		}
		return true
	}, "all 20 drones airborne before disconnect")

	// Simulate timeline-runner disconnect by closing server2 and verify safe-land <=250 ms.
	_ = server2.Close()
	elapsedDisconnect := waitUntil(t, 250*time.Millisecond, func() bool {
		return swarm.AllInMode(s4wave_timeline_safety.InterlockModeSafeLand) && swarm.AllEStopLatched()
	}, "all 20 drones safe-land on runner disconnect")
	assert.Assert(t, elapsedDisconnect <= 250*time.Millisecond, "disconnect safe-land took %v", elapsedDisconnect)

	// Verify latched refusal until landed, then clean clear and trajectory replay.
	assert.Assert(t, errors.Is(swarm.Drones()[19].Interlock.Arm(), s4wave_timeline_safety.ErrInterlockEStopLatched))
	waitUntil(t, flightWait, swarm.AllSafeToClear, "all 20 drones safely landed after disconnect")
	assert.NilError(t, swarm.ClearAllEStop())
	cancel2()
	var replayCount int
	assert.NilError(t, swarm.Recorder().Replay(func(_ TrajectorySample) error {
		replayCount++
		return nil
	}))
	assert.Assert(t, replayCount >= 40)
}
