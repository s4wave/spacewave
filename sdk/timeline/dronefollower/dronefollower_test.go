package s4wave_timeline_dronefollower

import (
	"context"
	"math"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/s4wave/spacewave/net/peer"
	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
	s4wave_scene "github.com/s4wave/spacewave/sdk/scene"
	s4wave_posetrack "github.com/s4wave/spacewave/sdk/scene/posetrack"
	s4wave_tagdetector "github.com/s4wave/spacewave/sdk/scene/tagdetector"
	s4wave_timeline "github.com/s4wave/spacewave/sdk/timeline"
	s4wave_timeline_runner "github.com/s4wave/spacewave/sdk/timeline/runner"
	s4wave_timeline_safety "github.com/s4wave/spacewave/sdk/timeline/safety"
	"gotest.tools/v3/assert"
)

// buildTestFlightTimeline constructs a safe 3D spatial Timeline for one drone
// climbing from (0, 0.5, 0) to (2.0, 2.5, -1.5) with a 90-degree yaw rotation.
func buildTestFlightTimeline(durationNs uint64) *s4wave_timeline.Timeline {
	// Configure generous local SafetyBounds with a 150 ms heartbeat timeout.
	bounds := &s4wave_timeline.SafetyBounds{
		MinPosition:          &s4wave_scene.Vec3{X: -10, Y: 0, Z: -10},
		MaxPosition:          &s4wave_scene.Vec3{X: 10, Y: 10, Z: 10},
		MaxLinearSpeedMps:    6.0,
		MaxLinearAccelMps2:   12.0,
		MaxAngularSpeedRadps: 6.0,
		HeartbeatTimeoutMs:   150,
	}

	// Author a smooth 3D linear motion curve for frame/drone-1.
	endQuat := QuatFromYaw(math.Pi / 2)
	track := &s4wave_timeline.Track{
		Id:              "drone-1",
		Name:            "Drone 1",
		Kind:            s4wave_timeline.TrackKind_TRACK_KIND_SPATIAL,
		TargetObjectKey: "frame/drone-1",
		Clips: []*s4wave_timeline.Clip{{
			Id:         "clip-flight-1",
			StartNs:    0,
			DurationNs: durationNs,
			Body: &s4wave_timeline.Clip_Spatial{
				Spatial: &s4wave_timeline.SpatialClip{
					FrameKey: "frame/drone-1",
					Curve: &s4wave_timeline.MotionCurve3D{
						Keyframes: []*s4wave_timeline.MotionKeyframe3D{
							{
								OffsetNs: 0,
								Transform: &s4wave_scene.Transform{
									Position:    &s4wave_scene.Vec3{X: 0, Y: 1.5, Z: 0},
									Orientation: &s4wave_scene.Quat{W: 1},
									Scale:       1,
								},
								Interpolation: s4wave_timeline.CurveInterpolation_CURVE_INTERPOLATION_LINEAR,
							},
							{
								OffsetNs: durationNs,
								Transform: &s4wave_scene.Transform{
									Position:    &s4wave_scene.Vec3{X: 2.0, Y: 2.5, Z: -1.5},
									Orientation: endQuat.ToProto(),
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
	return &s4wave_timeline.Timeline{
		Name:         "Single Drone Follower Show",
		Timebase:     &s4wave_timeline.SmpteTimebase{FpsNum: 30, FpsDen: 1},
		SafetyBounds: bounds,
		Tracks:       []*s4wave_timeline.Track{track},
	}
}

// mockAprilTagDetector observes a SITLController's true 3D pose and publishes
// live 6DoF poses onto a posetrack.Source until paused or canceled.
type mockAprilTagDetector struct {
	frameKey string
	sitl     *SITLController
	source   *s4wave_posetrack.Source
	paused   atomic.Bool
}

// newMockAprilTagDetector constructs a mock apriltag-detector observing sitl.
func newMockAprilTagDetector(frameKey string, sitl *SITLController) *mockAprilTagDetector {
	return &mockAprilTagDetector{
		frameKey: frameKey,
		sitl:     sitl,
		source:   s4wave_posetrack.NewSource(s4wave_posetrack.KeyframeInterval),
	}
}

// Run publishes observed 6DoF poses at interval until ctx is canceled.
func (m *mockAprilTagDetector) Run(ctx context.Context, interval time.Duration) {
	// Publish an initial observation immediately, then tick at interval.
	m.publishOnce()
	//gostyle:timer external
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if !m.paused.Load() {
				m.publishOnce()
			}
		}
	}
}

// publishOnce reads sitl telemetry and publishes one Pose on track/pose.
func (m *mockAprilTagDetector) publishOnce() {
	tel := m.sitl.Telemetry()
	m.source.Publish(&s4wave_posetrack.Pose{
		FrameKey: m.frameKey,
		Transform: &s4wave_scene.Transform{
			Position:    tel.Position.ToProto(),
			Orientation: QuatFromYaw(tel.YawRad).ToProto(),
			Scale:       1,
		},
		CapturedAt: timestamppb.New(time.Now()),
	})
}

// waitUntil polls cond every 5 ms until it returns true or timeout expires.
func waitUntil(t *testing.T, timeout time.Duration, cond func() bool, desc string) time.Duration {
	// Poll cond on a 5 ms ticker until timeout.
	t.Helper()
	start := time.Now()
	//gostyle:timer external
	deadline := time.After(timeout)
	//gostyle:timer external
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

// sitlHarness bundles a live timeline-runner, SITLController, mock
// apriltag-detector, E-Stop signal channel, and Follower for end-to-end tests.
type sitlHarness struct {
	run          *s4wave_timeline_runner.TimelineRun
	sitl         *SITLController
	detector     *mockAprilTagDetector
	follower     *Follower
	signalCh     chan SignalEvent
	clockServer  net.Conn
	clockClient  net.Conn
	cancel       context.CancelFunc
	runDone      chan error
	clockSrvDone chan error
}

// startSITLHarness wires timeline-runner, SITL, mock apriltag-detector, and
// Follower together over an in-process net.Pipe and starts all loops.
func startSITLHarness(t *testing.T, durationNs uint64) *sitlHarness {
	// Build Timeline, TimelineRun, SITLController, mock apriltag-detector, and Follower.
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	tl := buildTestFlightTimeline(durationNs)
	run := s4wave_timeline_runner.NewTimelineRunWithSafety(tl, s4wave_timeline_safety.VerifyOptions{
		MinSeparationM: 0.5,
	})

	// Start SITL on the ground and mock apriltag-detector publishing track/pose.
	sitl := NewSITLController(SITLConfig{
		InitialPosition: s4wave_timeline_safety.Vec3{X: 0, Y: 0, Z: 0},
		FloorAltitudeM:  0,
		MaxSpeedMps:     6.0,
	})
	detector := newMockAprilTagDetector("frame/drone-1", sitl)
	follower, err := NewFollower(FollowerConfig{
		AgentID:          "drone-1",
		TrackID:          "drone-1",
		FrameKey:         "frame/drone-1",
		Timeline:         tl,
		Controller:       sitl,
		TickInterval:     10 * time.Millisecond,
		WatchdogTimeout:  120 * time.Millisecond,
		PoseTimeout:      120 * time.Millisecond,
		SafeLandSpeedMps: 4.0,
	})
	assert.NilError(t, err)

	// Wire track/clock over net.Pipe and launch SITL, detector, clock server, and follower.
	clockServer, clockClient := net.Pipe()
	signalCh := make(chan SignalEvent, 8)
	clockSrvDone := make(chan error, 1)
	go func() {
		clockSrvDone <- s4wave_timeline_runner.ServeClockSyncStream(ctx, clockServer, run, nil)
	}()
	go func() {
		// Step SITL kinematics at 10 ms (100 Hz) while ctx is live.
		//gostyle:timer external
		ticker := time.NewTicker(10 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				sitl.Step(time.Now().UnixNano(), 0.01)
			}
		}
	}()
	go detector.Run(ctx, 15*time.Millisecond)
	runDone := make(chan error, 1)
	go func() {
		runDone <- follower.Run(ctx, clockClient, detector.source, signalCh, 15*time.Millisecond)
	}()

	h := &sitlHarness{
		run:          run,
		sitl:         sitl,
		detector:     detector,
		follower:     follower,
		signalCh:     signalCh,
		clockServer:  clockServer,
		clockClient:  clockClient,
		cancel:       cancel,
		runDone:      runDone,
		clockSrvDone: clockSrvDone,
	}
	t.Cleanup(func() {
		// Cancel all goroutines and close pipes cleanly.
		h.cancel()
		_ = h.clockClient.Close()
		_ = h.clockServer.Close()
		_ = h.detector.source.Close()
		_ = h.follower.TelemetrySource().Close()
		<-h.runDone
		<-h.clockSrvDone
	})
	return h
}

// TestDroneFollowerNodeTypeAndCompile verifies the drone-follower Flowgraph
// node type ports (track/clock, track/pose, track/signal inputs; track/pose
// telemetry output) and Config compilation.
func TestDroneFollowerNodeTypeAndCompile(t *testing.T) {
	// Verify clock input port declared by drone-follower NodeType.
	var nt NodeType
	ports := nt.GetPorts()
	assert.Equal(t, len(ports), 4)
	assert.Equal(t, ports[0].GetName(), ClockPort)
	assert.Equal(t, ports[0].GetDirection(), s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_INPUT)
	assert.Equal(t, ports[0].GetTypeId(), s4wave_flowgraph.ClockTrackPortTypeID)

	// Verify localization input port declared by drone-follower NodeType.
	assert.Equal(t, ports[1].GetName(), LocalizationPort)
	assert.Equal(t, ports[1].GetDirection(), s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_INPUT)
	assert.Equal(t, ports[1].GetTypeId(), s4wave_flowgraph.PoseTrackPortTypeID)

	// Verify signal input and telemetry output port contracts.
	assert.Equal(t, ports[2].GetName(), SignalPort)
	assert.Equal(t, ports[2].GetDirection(), s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_INPUT)
	assert.Equal(t, ports[2].GetTypeId(), s4wave_flowgraph.SignalTrackPortTypeID)
	assert.Equal(t, ports[3].GetName(), TelemetryPort)
	assert.Equal(t, ports[3].GetDirection(), s4wave_flowgraph.FlowgraphPortDirection_FLOWGRAPH_PORT_DIRECTION_OUTPUT)
	assert.Equal(t, ports[3].GetTypeId(), s4wave_flowgraph.PoseTrackPortTypeID)

	// Generate device peers for runner, apriltag-detector, estop button, and follower.
	runnerPeer, err := peer.NewPeer(nil)
	assert.NilError(t, err)
	detectorPeer, err := peer.NewPeer(nil)
	assert.NilError(t, err)
	estopPeer, err := peer.NewPeer(nil)
	assert.NilError(t, err)
	followerPeer, err := peer.NewPeer(nil)
	assert.NilError(t, err)

	// Compile a placed drone-follower node wired to all three upstream track sources.
	placed := &s4wave_flowgraph.PlacedFlowgraphNode{
		EngineID:     "engine-1",
		FlowgraphKey: "flowgraph/flight",
		NodeID:       "drone-1",
		DevicePeerID: followerPeer.GetPeerID().String(),
		Node: &s4wave_flowgraph.FlowgraphNode{
			TypeId:    NodeTypeID,
			ObjectKey: "timeline/show-1",
			Parameters: map[string]string{
				ParamTrackID:           "drone-1",
				ParamFrameKey:          "frame/drone-1",
				ParamDriver:            "mavlink",
				ParamTickIntervalMs:    "20",
				ParamWatchdogTimeoutMs: "999",
				ParamPoseTimeoutMs:     "500",
			},
		},
		Connections: []*s4wave_flowgraph.PlacedFlowgraphConnection{
			{
				ID:                 "conn-clock",
				RemoteDevicePeerID: runnerPeer.GetPeerID().String(),
				Connection: &s4wave_flowgraph.FlowgraphConnection{
					OutputNode: "runner",
					OutputPort: s4wave_timeline_runner.ClockPort,
					InputNode:  "drone-1",
					InputPort:  ClockPort,
				},
			},
			{
				ID:                 "conn-pose",
				RemoteDevicePeerID: detectorPeer.GetPeerID().String(),
				Connection: &s4wave_flowgraph.FlowgraphConnection{
					OutputNode: "detector",
					OutputPort: s4wave_tagdetector.PosesPort,
					InputNode:  "drone-1",
					InputPort:  LocalizationPort,
				},
			},
			{
				ID:                 "conn-signal",
				RemoteDevicePeerID: estopPeer.GetPeerID().String(),
				Connection: &s4wave_flowgraph.FlowgraphConnection{
					OutputNode: "estop-btn",
					OutputPort: "signal",
					InputNode:  "drone-1",
					InputPort:  SignalPort,
				},
			},
		},
	}
	configs, err := nt.Compile(t.Context(), placed)
	assert.NilError(t, err)
	conf, ok := configs["drone-follower"].(*Config)
	assert.Assert(t, ok)

	// Verify compiled identity, driver selection, and upstream track bindings.
	assert.Equal(t, conf.GetConfigID(), ConfigID)
	assert.Equal(t, conf.GetTrackId(), "drone-1")
	assert.Equal(t, conf.GetFrameKey(), "frame/drone-1")
	assert.Equal(t, conf.GetDriver(), DriverKind_DRIVER_KIND_MAVLINK)
	assert.Equal(t, conf.GetClockInput().GetRemotePeerId(), runnerPeer.GetPeerID().String())
	assert.Equal(t, conf.GetLocalizationInput().GetRemotePeerId(), detectorPeer.GetPeerID().String())
	assert.Equal(t, conf.GetSignalInput().GetRemotePeerId(), estopPeer.GetPeerID().String())

	// Verify watchdog and localization timeouts are clamped to 250 ms.
	assert.Equal(t, conf.WatchdogTimeout(), s4wave_timeline_safety.MaxWatchdogTimeout)
	assert.Equal(t, conf.PoseTimeout(), s4wave_timeline_safety.MaxWatchdogTimeout)
}

// TestDriverRegistry verifies built-in SITL and MAVLink driver construction
// and custom driver registration for future backends (such as ROS 2).
func TestDriverRegistry(t *testing.T) {
	// Build the built-in SITL driver from the default registry.
	reg := NewDefaultDriverRegistry()
	sitlFC, err := reg.Build(DriverKind_DRIVER_KIND_SITL, DriverBuildOptions{FloorAltitudeM: 0})
	assert.NilError(t, err)
	_, ok := sitlFC.(*SITLController)
	assert.Assert(t, ok)

	// Build the built-in MAVLink (PX4) driver from the default registry.
	var frames [][]byte
	mavFC, err := reg.Build(DriverKind_DRIVER_KIND_MAVLINK, DriverBuildOptions{
		MAVLinkTransport: &captureMAVLinkTransport{frames: &frames},
	})
	assert.NilError(t, err)
	_, ok = mavFC.(*PX4Controller)
	assert.Assert(t, ok)

	// Reject an unregistered driver kind, then register and build a custom backend.
	const customKind DriverKind = 99
	_, err = reg.Build(customKind, DriverBuildOptions{})
	assert.ErrorIs(t, err, ErrUnknownDriver)
	reg.Register(customKind, func(opts DriverBuildOptions) (FlightController, error) {
		return NewSITLController(SITLConfig{FloorAltitudeM: opts.FloorAltitudeM}), nil
	})
	customFC, err := reg.Build(customKind, DriverBuildOptions{})
	assert.NilError(t, err)
	assert.Assert(t, customFC != nil)
}

// TestMAVLinkFramingRoundtrip verifies PX4 MAVLink v2 offboard
// SET_POSITION_TARGET_LOCAL_NED and COMMAND_LONG framing, X.25 CRC-16
// verification, and PX4Controller command flow.
func TestMAVLinkFramingRoundtrip(t *testing.T) {
	// Encode a Spacewave +Y-up setpoint into a MAVLink v2 Local NED frame.
	want := PositionYawSetpoint{
		Position: s4wave_timeline_safety.Vec3{X: -1.5, Y: 3.25, Z: 2.0},
		YawRad:   -math.Pi / 4,
	}
	raw, err := EncodeSetPositionTargetLocalNED(7, 255, 190, 1, 1, 12345, want)
	assert.NilError(t, err)
	assert.Equal(t, raw[0], MAVLinkV2STX)
	assert.Equal(t, len(raw), MAVLinkV2HeaderLen+MAVLinkSetPositionTargetPayloadLen+MAVLinkV2CRCLen)

	// Decode and verify header fields, coordinates, and CRC rejection on corruption.
	frame, got, err := DecodeSetPositionTargetLocalNED(raw)
	assert.NilError(t, err)
	assert.Equal(t, frame.Seq, uint8(7))
	assert.Equal(t, frame.MsgID, MAVLinkMsgIDSetPositionTargetLocalNED)
	assert.Assert(t, math.Abs(got.Position.X-want.Position.X) < 1e-5)
	assert.Assert(t, math.Abs(got.Position.Y-want.Position.Y) < 1e-5)
	assert.Assert(t, math.Abs(got.Position.Z-want.Position.Z) < 1e-5)
	assert.Assert(t, math.Abs(got.YawRad-want.YawRad) < 1e-5)

	// Corrupt one payload byte and confirm CRC verification rejects the frame.
	corrupted := append([]byte(nil), raw...)
	corrupted[MAVLinkV2HeaderLen+5] ^= 0xFF
	_, _, err = DecodeSetPositionTargetLocalNED(corrupted)
	assert.Assert(t, err != nil)

	// Construct PX4Controller over a capturing transport and verify arm gating.
	var frames [][]byte
	transport := &captureMAVLinkTransport{frames: &frames}
	px4, err := NewPX4Controller(PX4Config{Transport: transport})
	assert.NilError(t, err)
	ctx := t.Context()
	assert.ErrorIs(t, px4.SendPositionYawSetpoint(ctx, want), ErrControllerNotArmed)

	// Run Arm, Setpoint, and EmergencyLand and confirm setpoint refusal during landing.
	assert.NilError(t, px4.Arm(ctx))
	assert.NilError(t, px4.SendPositionYawSetpoint(ctx, want))
	assert.NilError(t, px4.EmergencyLand(ctx, 0.0, 1.5))
	assert.ErrorIs(t, px4.SendPositionYawSetpoint(ctx, want), ErrControllerEmergencyLanding)

	// Verify the ARM and SET_POSITION_TARGET_LOCAL_NED MAVLink frames.
	assert.Equal(t, len(frames), 3)
	_, armCmd, err := DecodeCommandLong(frames[0])
	assert.NilError(t, err)
	assert.Equal(t, armCmd.Command, MAVCmdComponentArmDisarm)
	assert.Equal(t, armCmd.Params[0], float32(1))
	_, spGot, err := DecodeSetPositionTargetLocalNED(frames[1])
	assert.NilError(t, err)
	assert.Assert(t, spGot.Position.Distance(want.Position) < 1e-5)

	// Verify the MAV_CMD_NAV_LAND emergency land frame.
	_, landCmd, err := DecodeCommandLong(frames[2])
	assert.NilError(t, err)
	assert.Equal(t, landCmd.Command, MAVCmdNavLand)
}

// captureMAVLinkTransport records raw MAVLink v2 frames sent by PX4Controller.
type captureMAVLinkTransport struct {
	frames *[][]byte
}

// SendFrame appends a copy of frame to the capture slice.
func (c *captureMAVLinkTransport) SendFrame(_ context.Context, frame []byte) error {
	// Copy frame bytes into the capture slice.
	cp := make([]byte, len(frame))
	copy(cp, frame)
	*c.frames = append(*c.frames, cp)
	return nil
}

// TestClosedLoopSITLWithMockAprilTagDetector verifies closed-loop flight along
// an authored 3D Timeline curve using SITL and a mock apriltag-detector pose
// stream, and confirms live drone telemetry is published on track/pose.
func TestClosedLoopSITLWithMockAprilTagDetector(t *testing.T) {
	// Start the full SITL + mock apriltag-detector + timeline-runner harness.
	const durationNs uint64 = 1_000_000_000
	h := startSITLHarness(t, durationNs)

	// Arm and start the timeline-runner, then verify the drone takes off and climbs.
	assert.NilError(t, h.run.Arm())
	assert.NilError(t, h.run.Start())
	waitUntil(t, 2*time.Second, func() bool {
		return h.follower.Interlock().Mode() == s4wave_timeline_safety.InterlockModeActive &&
			h.sitl.Telemetry().Position.Y >= 1.3
	}, "SITL drone to arm and reach initial hover altitude")

	// Advance the timeline playhead in smooth steps to the end of the 3D curve.
	for _, ts := range []uint64{250_000_000, 500_000_000, 750_000_000, durationNs} {
		_, err := h.run.Advance(ts)
		assert.NilError(t, err)
		time.Sleep(40 * time.Millisecond)
	}
	wantEnd := s4wave_timeline_safety.Vec3{X: 2.0, Y: 2.5, Z: -1.5}
	waitUntil(t, 2*time.Second, func() bool {
		tel := h.sitl.Telemetry()
		obsPos, ok := h.follower.ObservedPosition()
		return ok &&
			tel.Position.Distance(wantEnd) < 0.15 &&
			obsPos.Distance(wantEnd) < 0.15 &&
			math.Abs(tel.YawRad-math.Pi/2) < 0.05
	}, "SITL drone and mock apriltag-detector to track 3D curve endpoint and yaw")

	// Confirm mock apriltag-detector observations and setpoint counter advanced.
	obsPos, ok := h.follower.ObservedPosition()
	assert.Assert(t, ok)
	assert.Assert(t, obsPos.Distance(wantEnd) < 0.15)
	assert.Assert(t, h.sitl.SetpointCount() > 0)

	// Read a live telemetry pose frame from TelemetrySource and verify frame key.
	readCtx, cancelRead := context.WithTimeout(t.Context(), time.Second)
	defer cancelRead()
	_, frame, err := h.follower.TelemetrySource().ReadFrame(readCtx)
	assert.NilError(t, err)
	poses := &s4wave_posetrack.Poses{}
	assert.NilError(t, poses.UnmarshalVT(frame.GetData()))
	assert.Equal(t, len(poses.GetPoses()), 1)
	assert.Equal(t, poses.GetPoses()[0].GetFrameKey(), "frame/drone-1")
}

// TestPhysicalEStopSignalTriggersSafeLandAndLatches verifies that a physical
// E-Stop signal on track/signal triggers safe-land within <=250 ms, latches
// ESTOP, refuses re-arm until explicitly cleared while safely landed, and
// allows re-arming once cleared on the ground.
func TestPhysicalEStopSignalTriggersSafeLandAndLatches(t *testing.T) {
	// Start the SITL harness and climb to hover altitude.
	h := startSITLHarness(t, 2_000_000_000)
	assert.NilError(t, h.run.Arm())
	assert.NilError(t, h.run.Start())
	waitUntil(t, 2*time.Second, func() bool {
		return h.sitl.Telemetry().Position.Y >= 1.2
	}, "SITL drone to reach airborne altitude before physical E-Stop")

	// Fire a physical E-Stop event on track/signal and verify <=250 ms safe-land entry.
	triggerStart := time.Now()
	h.signalCh <- SignalEvent{
		Kind:        SignalKindEStop,
		Active:      true,
		Reason:      "physical red E-Stop button pressed",
		TimestampNs: triggerStart.UnixNano(),
	}
	waitUntil(t, 250*time.Millisecond, func() bool {
		return h.follower.Interlock().Mode() == s4wave_timeline_safety.InterlockModeSafeLand &&
			h.follower.Interlock().EStopLatched() &&
			h.sitl.Telemetry().EmergencyLanding
	}, "physical E-Stop on track/signal to trigger safe-land within 250 ms")
	assert.Assert(t, time.Since(triggerStart) <= 250*time.Millisecond)

	// Refuse re-arm and ClearEStop while airborne, then wait for touchdown.
	assert.ErrorIs(t, h.follower.Arm(t.Context()), s4wave_timeline_safety.ErrInterlockEStopLatched)
	if h.sitl.Telemetry().Position.Y > 0.2 {
		assert.ErrorIs(t, h.follower.ClearEStop(), s4wave_timeline_safety.ErrInterlockNotSafeToClear)
	}
	waitUntil(t, 2*time.Second, func() bool {
		tel := h.sitl.Telemetry()
		return tel.Landed && !tel.Armed && h.follower.Interlock().Snapshot().SafeToClear
	}, "SITL drone to complete vertical safe-land touchdown")

	// Still refuse re-arm until ClearEStop is explicitly called while safely landed.
	assert.ErrorIs(t, h.follower.Arm(t.Context()), s4wave_timeline_safety.ErrInterlockEStopLatched)
	assert.NilError(t, h.follower.ClearEStop())
	assert.Assert(t, !h.follower.Interlock().EStopLatched())
	assert.NilError(t, h.follower.Arm(t.Context()))
}

// TestLocalizationDropoutTriggersSafeLandWithin250ms verifies that when the
// mock apriltag-detector stops publishing on track/pose, the drone-follower
// enters local safe-land within <=250 ms and latches ESTOP.
func TestLocalizationDropoutTriggersSafeLandWithin250ms(t *testing.T) {
	// Start the SITL harness and climb to hover altitude with live localization.
	h := startSITLHarness(t, 2_000_000_000)
	assert.NilError(t, h.run.Arm())
	assert.NilError(t, h.run.Start())
	waitUntil(t, 2*time.Second, func() bool {
		return h.sitl.Telemetry().Position.Y >= 1.2
	}, "SITL drone to reach hover altitude before localization dropout")

	// Pause the mock apriltag-detector so track/pose stops publishing fresh poses.
	dropStart := time.Now()
	h.detector.paused.Store(true)
	waitUntil(t, 250*time.Millisecond, func() bool {
		return h.follower.Interlock().Mode() == s4wave_timeline_safety.InterlockModeSafeLand &&
			h.follower.Interlock().EStopLatched() &&
			h.sitl.Telemetry().EmergencyLanding
	}, "localization dropout to trigger safe-land within 250 ms")
	assert.Assert(t, time.Since(dropStart) <= 250*time.Millisecond)

	// Confirm the drone descends vertically to safe touchdown on the floor.
	waitUntil(t, 2*time.Second, func() bool {
		tel := h.sitl.Telemetry()
		return tel.Landed && tel.Position.Y <= 0.05 && !tel.Armed
	}, "SITL drone to land safely after localization dropout")
}

// TestRunnerClockDisconnectTriggersSafeLandWithin250ms verifies that severing
// the timeline-runner track/clock stream triggers local safe-land within
// <=250 ms and latches ESTOP even while localization continues publishing.
func TestRunnerClockDisconnectTriggersSafeLandWithin250ms(t *testing.T) {
	// Start the SITL harness and climb to hover altitude.
	h := startSITLHarness(t, 2_000_000_000)
	assert.NilError(t, h.run.Arm())
	assert.NilError(t, h.run.Start())
	waitUntil(t, 2*time.Second, func() bool {
		return h.sitl.Telemetry().Position.Y >= 1.2
	}, "SITL drone to reach hover altitude before runner clock disconnect")

	// Sever the timeline-runner track/clock connection and verify <=250 ms safe-land.
	disconnectStart := time.Now()
	_ = h.clockServer.Close()
	_ = h.clockClient.Close()
	waitUntil(t, 250*time.Millisecond, func() bool {
		return h.follower.Interlock().Mode() == s4wave_timeline_safety.InterlockModeSafeLand &&
			h.follower.Interlock().EStopLatched() &&
			h.sitl.Telemetry().EmergencyLanding
	}, "runner clock disconnect to trigger safe-land within 250 ms")
	assert.Assert(t, time.Since(disconnectStart) <= 250*time.Millisecond)

	// Confirm the drone lands safely and refuses re-arm while ESTOP is latched.
	waitUntil(t, 2*time.Second, func() bool {
		tel := h.sitl.Telemetry()
		return tel.Landed && tel.Position.Y <= 0.05 && !tel.Armed
	}, "SITL drone to land safely after runner clock disconnect")
	assert.ErrorIs(t, h.follower.Arm(t.Context()), s4wave_timeline_safety.ErrInterlockEStopLatched)
}
