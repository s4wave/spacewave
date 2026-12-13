package s4wave_timeline_runner

import (
	"context"
	"net"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	world_types "github.com/s4wave/spacewave/db/world/types"
	"github.com/s4wave/spacewave/net/peer"
	s4wave_device "github.com/s4wave/spacewave/sdk/device"
	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
	s4wave_scene "github.com/s4wave/spacewave/sdk/scene"
	s4wave_timeline "github.com/s4wave/spacewave/sdk/timeline"
	s4wave_timeline_safety "github.com/s4wave/spacewave/sdk/timeline/safety"
	"gotest.tools/v3/assert"
)

// TestTimelineRunStateTransitions verifies all valid state transitions and
// confirms invalid transitions are refused.
func TestTimelineRunStateTransitions(t *testing.T) {
	// Start in STOPPED and exercise dry-run SIMULATING -> STOPPED.
	run := NewTimelineRun(&s4wave_timeline.Timeline{Name: "Show"})
	assert.Equal(t, run.State(), TimelineRunState_TIMELINE_RUN_STATE_STOPPED)
	assert.NilError(t, run.Simulate())
	assert.Equal(t, run.State(), TimelineRunState_TIMELINE_RUN_STATE_SIMULATING)
	snap, err := run.Advance(2_000_000_000)
	assert.NilError(t, err)
	assert.Equal(t, snap.TimelineNs, uint64(2_000_000_000))
	assert.Assert(t, errors.Is(run.Arm(), ErrInvalidTransition))
	assert.Assert(t, errors.Is(run.Start(), ErrInvalidTransition))
	assert.NilError(t, run.Stop())
	assert.Equal(t, run.State(), TimelineRunState_TIMELINE_RUN_STATE_STOPPED)

	// Refuse invalid transitions from STOPPED.
	assert.Assert(t, errors.Is(run.Start(), ErrInvalidTransition))
	assert.Assert(t, errors.Is(run.HoldAtGate("seg-1", "hold"), ErrInvalidTransition))
	assert.Assert(t, errors.Is(run.Go(""), ErrInvalidTransition))
	assert.Assert(t, errors.Is(run.Stop(), ErrInvalidTransition))
	assert.Assert(t, errors.Is(run.ResetEStop(), ErrInvalidTransition))
	_, err = run.Advance(100)
	assert.Assert(t, errors.Is(err, ErrInvalidTransition))

	// Exercise ARMED -> RUNNING -> HOLDING -> RUNNING -> STOPPED.
	assert.NilError(t, run.Arm())
	assert.Equal(t, run.State(), TimelineRunState_TIMELINE_RUN_STATE_ARMED)
	assert.Assert(t, errors.Is(run.Simulate(), ErrInvalidTransition))
	assert.Assert(t, errors.Is(run.HoldAtGate("seg-1", "hold"), ErrInvalidTransition))
	assert.Assert(t, errors.Is(run.Go(""), ErrInvalidTransition))
	assert.NilError(t, run.Start())
	assert.Equal(t, run.State(), TimelineRunState_TIMELINE_RUN_STATE_RUNNING)
	assert.Assert(t, errors.Is(run.Arm(), ErrInvalidTransition))
	assert.Assert(t, errors.Is(run.Simulate(), ErrInvalidTransition))
	assert.NilError(t, run.HoldAtGate("seg-manual", "Check rigging"))
	assert.Equal(t, run.State(), TimelineRunState_TIMELINE_RUN_STATE_HOLDING)
	assert.Assert(t, errors.Is(run.Arm(), ErrInvalidTransition))
	assert.Assert(t, errors.Is(run.Start(), ErrInvalidTransition))
	assert.Assert(t, run.Go("wrong-segment") != nil)
	assert.NilError(t, run.Go("seg-manual"))
	assert.Equal(t, run.State(), TimelineRunState_TIMELINE_RUN_STATE_RUNNING)
	assert.NilError(t, run.Stop())
	assert.Equal(t, run.State(), TimelineRunState_TIMELINE_RUN_STATE_STOPPED)
}

// TestTimelineRunWaitOperatorGateHoldAndRelease verifies that Advance clamps
// playhead at WAIT_OPERATOR segment boundaries, holds until GO, and resumes
// cleanly through subsequent gates.
func TestTimelineRunWaitOperatorGateHoldAndRelease(t *testing.T) {
	// Build a Timeline with one AUTO segment and two WAIT_OPERATOR gates.
	tl := &s4wave_timeline.Timeline{
		Name: "Gated Show",
		Segments: []*s4wave_timeline.Segment{
			{
				Id:         "seg-auto",
				Name:       "Auto Intro",
				StartNs:    0,
				DurationNs: 5_000_000_000,
				GateMode:   s4wave_timeline.SegmentGateMode_SEGMENT_GATE_MODE_AUTO,
			},
			{
				Id:         "seg-gate-1",
				Name:       "Lift Gate",
				StartNs:    5_000_000_000,
				DurationNs: 5_000_000_000,
				GateMode:   s4wave_timeline.SegmentGateMode_SEGMENT_GATE_MODE_WAIT_OPERATOR,
				GateLabel:  "Confirm lift clear",
			},
			{
				Id:         "seg-gate-2",
				Name:       "Finale Gate",
				StartNs:    10_000_000_000,
				DurationNs: 5_000_000_000,
				GateMode:   s4wave_timeline.SegmentGateMode_SEGMENT_GATE_MODE_WAIT_OPERATOR,
				GateLabel:  "Confirm finale",
			},
		},
	}

	// Arm and start, advance before the first gate, then cross the first gate.
	run := NewTimelineRun(tl)
	assert.NilError(t, run.Arm())
	assert.NilError(t, run.Start())
	snap, err := run.Advance(3_000_000_000)
	assert.NilError(t, err)
	assert.Equal(t, snap.State, TimelineRunState_TIMELINE_RUN_STATE_RUNNING)
	assert.Equal(t, snap.TimelineNs, uint64(3_000_000_000))

	// Advancing past 5s must clamp at 5s and enter HOLDING for seg-gate-1.
	snap, err = run.Advance(7_000_000_000)
	assert.NilError(t, err)
	assert.Equal(t, snap.State, TimelineRunState_TIMELINE_RUN_STATE_HOLDING)
	assert.Equal(t, snap.TimelineNs, uint64(5_000_000_000))
	assert.Equal(t, snap.HoldingSegmentID, "seg-gate-1")
	assert.Equal(t, snap.HoldingGateLabel, "Confirm lift clear")

	// Further Advance calls are refused while HOLDING until GO arrives.
	_, err = run.Advance(8_000_000_000)
	assert.Assert(t, errors.Is(err, ErrInvalidTransition))
	assert.NilError(t, run.Go("seg-gate-1"))
	assert.Equal(t, run.State(), TimelineRunState_TIMELINE_RUN_STATE_RUNNING)

	// Advance past the first gate and stop at the second gate at 10s.
	snap, err = run.Advance(12_000_000_000)
	assert.NilError(t, err)
	assert.Equal(t, snap.State, TimelineRunState_TIMELINE_RUN_STATE_HOLDING)
	assert.Equal(t, snap.TimelineNs, uint64(10_000_000_000))
	assert.Equal(t, snap.HoldingSegmentID, "seg-gate-2")
	assert.NilError(t, run.Go(""))
	snap, err = run.Advance(12_000_000_000)
	assert.NilError(t, err)
	assert.Equal(t, snap.State, TimelineRunState_TIMELINE_RUN_STATE_RUNNING)
	assert.Equal(t, snap.TimelineNs, uint64(12_000_000_000))
}

// TestTimelineRunEStopLatching verifies that ESTOP latches from every state,
// refuses all commands until explicitly reset, and resets cleanly to STOPPED.
func TestTimelineRunEStopLatching(t *testing.T) {
	// Latch ESTOP while RUNNING and verify every non-reset command is refused.
	run := NewTimelineRun(&s4wave_timeline.Timeline{Name: "Safety Test"})
	assert.NilError(t, run.Arm())
	assert.NilError(t, run.Start())
	run.EStop("watchdog heartbeat expired")
	snap := run.Snapshot()
	assert.Equal(t, snap.State, TimelineRunState_TIMELINE_RUN_STATE_ESTOP)
	assert.Assert(t, snap.EStopLatched)
	assert.Equal(t, snap.EStopReason, "watchdog heartbeat expired")

	// Confirm every state transition is blocked by the latched ESTOP.
	assert.Assert(t, errors.Is(run.Simulate(), ErrEStopLatched))
	assert.Assert(t, errors.Is(run.Arm(), ErrEStopLatched))
	assert.Assert(t, errors.Is(run.Start(), ErrEStopLatched))
	assert.Assert(t, errors.Is(run.HoldAtGate("seg-1", "x"), ErrEStopLatched))
	assert.Assert(t, errors.Is(run.Go(""), ErrEStopLatched))
	assert.Assert(t, errors.Is(run.Stop(), ErrEStopLatched))
	_, err := run.Advance(1_000)
	assert.Assert(t, errors.Is(err, ErrEStopLatched))

	// Explicit ResetEStop unlatches ESTOP and returns to STOPPED.
	assert.NilError(t, run.ResetEStop())
	snap = run.Snapshot()
	assert.Equal(t, snap.State, TimelineRunState_TIMELINE_RUN_STATE_STOPPED)
	assert.Assert(t, !snap.EStopLatched)
	assert.Equal(t, snap.EStopReason, "")
	assert.NilError(t, run.Arm())
}

// TestTimelineRunConcurrentRace exercises TimelineRun under concurrent
// goroutines to verify race-freedom under -race.
func TestTimelineRunConcurrentRace(t *testing.T) {
	// Launch concurrent readers and state mutators against one TimelineRun.
	run := NewTimelineRun(&s4wave_timeline.Timeline{
		Name: "Concurrent",
		Segments: []*s4wave_timeline.Segment{{
			Id:         "g1",
			StartNs:    50,
			DurationNs: 50,
			GateMode:   s4wave_timeline.SegmentGateMode_SEGMENT_GATE_MODE_WAIT_OPERATOR,
		}},
	})
	assert.NilError(t, run.Arm())
	assert.NilError(t, run.Start())
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func(idx int) {
			// Exercise snapshots, advances, gate releases, and an eventual ESTOP.
			defer wg.Done()
			for step := range 20 {
				_ = run.Snapshot()
				_, _ = run.Advance(uint64(step * 10))
				_ = run.Go("")
				if idx == 7 && step == 19 {
					run.EStop("concurrent estop")
				}
			}
		}(i)
	}
	wg.Wait()
	assert.Equal(t, run.State(), TimelineRunState_TIMELINE_RUN_STATE_ESTOP)
}

// TestClockSyncOffsetAndMinRTTFilter verifies 4-timestamp RTT/offset math,
// negative/positive skew, minimum-RTT jitter filtering, and validation errors.
func TestClockSyncOffsetAndMinRTTFilter(t *testing.T) {
	// Server clock is +50ms ahead of client; 10ms one-way delay; 2ms server work.
	// T1=1000ms, T2=1060ms, T3=1062ms, T4=1022ms => RTT=20ms, Offset=+50ms.
	const ms = int64(time.Millisecond)
	sample, err := ComputeClockSyncSample(
		&ClockSyncRequest{Seq: 1, ClientSendNs: 1000 * ms},
		&ClockSyncResponse{Seq: 1, ClientSendNs: 1000 * ms, ServerRecvNs: 1060 * ms, ServerSendNs: 1062 * ms},
		1022*ms,
	)
	assert.NilError(t, err)
	assert.Equal(t, sample.RTTNs, 20*ms)
	assert.Equal(t, sample.OffsetNs, 50*ms)

	// Server clock is -30ms behind client; 5ms one-way delay; 1ms server work.
	// T1=500ms, T2=475ms, T3=476ms, T4=511ms => RTT=10ms, Offset=-30ms.
	negSample, err := ComputeClockSyncSample(
		&ClockSyncRequest{Seq: 2, ClientSendNs: 500 * ms},
		&ClockSyncResponse{Seq: 2, ClientSendNs: 500 * ms, ServerRecvNs: 475 * ms, ServerSendNs: 476 * ms},
		511*ms,
	)
	assert.NilError(t, err)
	assert.Equal(t, negSample.RTTNs, 10*ms)
	assert.Equal(t, negSample.OffsetNs, -30*ms)

	// Verify the windowed min-RTT estimator rejects high-RTT jitter spikes.
	est := NewClockSyncEstimator(4)
	est.Record(ClockSyncSample{Seq: 1, RTTNs: 80 * ms, OffsetNs: 120 * ms})
	est.Record(ClockSyncSample{Seq: 2, RTTNs: 12 * ms, OffsetNs: 50 * ms})
	est.Record(ClockSyncSample{Seq: 3, RTTNs: 60 * ms, OffsetNs: 95 * ms})
	offset, ok := est.OffsetNs()
	assert.Assert(t, ok)
	assert.Equal(t, offset, 50*ms)
	minRTT, ok := est.MinRTTNs()
	assert.Assert(t, ok)
	assert.Equal(t, minRTT, 12*ms)
	remote, ok := est.RemoteTimeNs(2000 * ms)
	assert.Assert(t, ok)
	assert.Equal(t, remote, 2050*ms)
	assert.Equal(t, est.SampleCount(), 3)

	// Reject mismatched seq and backward clocks.
	_, err = ComputeClockSyncSample(
		&ClockSyncRequest{Seq: 1, ClientSendNs: 100},
		&ClockSyncResponse{Seq: 2, ServerRecvNs: 110, ServerSendNs: 112},
		120,
	)
	assert.Assert(t, err != nil)
	_, err = ComputeClockSyncSample(
		&ClockSyncRequest{Seq: 1, ClientSendNs: 200},
		&ClockSyncResponse{Seq: 1, ServerRecvNs: 210, ServerSendNs: 212},
		150,
	)
	assert.Assert(t, err != nil)
}

// TestBifrostClockSyncStreamRoundtrip runs ServeClockSyncStream and
// ProbeClockSync over a full-duplex pipe with a known +25ms server skew and
// verifies offset recovery and embedded TimelineRun state under -race.
func TestBifrostClockSyncStreamRoundtrip(t *testing.T) {
	// Prepare a TimelineRun holding at a gate so probes observe HOLDING state.
	tl := &s4wave_timeline.Timeline{
		Name: "Live Sync",
		Segments: []*s4wave_timeline.Segment{{
			Id:         "seg-hold",
			StartNs:    1_000_000_000,
			DurationNs: 5_000_000_000,
			GateMode:   s4wave_timeline.SegmentGateMode_SEGMENT_GATE_MODE_WAIT_OPERATOR,
			GateLabel:  "Hold",
		}},
	}
	run := NewTimelineRun(tl)
	assert.NilError(t, run.Arm())
	assert.NilError(t, run.Start())
	_, err := run.Advance(2_000_000_000)
	assert.NilError(t, err)

	// Wire a full-duplex pipe with simulated +25ms server clock skew.
	const skewNs = int64(25 * time.Millisecond)
	var baseClock atomic.Int64
	baseClock.Store(int64(10 * time.Second))
	clientClock := func() int64 { return baseClock.Add(int64(time.Millisecond)) }
	serverClock := func() int64 { return baseClock.Add(int64(time.Millisecond)) + skewNs }
	serverConn, clientConn := net.Pipe()
	t.Cleanup(func() {
		_ = serverConn.Close()
		_ = clientConn.Close()
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	serveDone := make(chan error, 1)
	go func() {
		serveDone <- ServeClockSyncStream(ctx, serverConn, run, serverClock)
	}()

	// Probe the server multiple times and verify offset and run state.
	est := NewClockSyncEstimator(4)
	for seq := uint64(1); seq <= 3; seq++ {
		sample, probeErr := ProbeClockSync(clientConn, seq, clientClock)
		assert.NilError(t, probeErr)
		assert.Equal(t, sample.RunState, TimelineRunState_TIMELINE_RUN_STATE_HOLDING)
		assert.Equal(t, sample.HoldingSegmentID, "seg-hold")
		assert.Equal(t, sample.TimelineNs, uint64(1_000_000_000))
		assert.Equal(t, sample.OffsetNs, skewNs)
		est.Record(sample)
	}
	offset, ok := est.OffsetNs()
	assert.Assert(t, ok)
	assert.Equal(t, offset, skewNs)

	// Close the client side and confirm the server stream handler exits cleanly.
	assert.NilError(t, clientConn.Close())
	assert.NilError(t, <-serveDone)
}

// TestTimelineRunnerNodeTypeAndControls verifies that timeline-runner declares
// the track/* output ports, compiles a valid Config, acquires
// <flowgraph/controls> over its Timeline, and refuses a second controlling
// runner on the same Timeline.
func TestTimelineRunnerNodeTypeAndControls(t *testing.T) {
	// Verify NodeType declares clock, audio, control, signal, and spatial ports.
	nt := NodeType{}
	ports := nt.GetPorts()
	portTypes := make([]string, 0, len(ports))
	for _, p := range ports {
		portTypes = append(portTypes, p.GetTypeId())
	}
	for _, want := range []string{
		s4wave_flowgraph.ClockTrackPortTypeID,
		s4wave_flowgraph.AudioTrackPortTypeID,
		s4wave_flowgraph.ControlTrackPortTypeID,
		s4wave_flowgraph.SignalTrackPortTypeID,
		s4wave_flowgraph.PoseTrackPortTypeID,
	} {
		assert.Assert(t, slices.Contains(portTypes, want))
	}

	// Verify Compile produces a validated Config with a clock protocol ID.
	p, _, _, err := peer.NewPeerWithGenerateED25519()
	assert.NilError(t, err)
	placed := &s4wave_flowgraph.PlacedFlowgraphNode{
		EngineID:     "engine-1",
		FlowgraphKey: "flowgraph/show",
		NodeID:       "runner-1",
		DevicePeerID: p.GetPeerID().String(),
		Node: &s4wave_flowgraph.FlowgraphNode{
			TypeId:     NodeTypeID,
			ObjectKey:  "timeline/show-1",
			Parameters: map[string]string{ParamSyncIntervalMs: "100"},
		},
	}
	cfgs, err := nt.Compile(t.Context(), placed)
	assert.NilError(t, err)
	cfg, ok := cfgs["timeline-runner"].(*Config)
	assert.Assert(t, ok)
	assert.Equal(t, cfg.GetTimelineKey(), "timeline/show-1")
	assert.Equal(t, cfg.SyncInterval(), 100*time.Millisecond)
	assert.Assert(t, cfg.GetClockProtocolId() != "")

	// Refuse read-only binding because timeline-runner must hold controls.
	readOnly := *placed
	readOnly.Node = &s4wave_flowgraph.FlowgraphNode{TypeId: NodeTypeID, ObjectKey: "timeline/show-1", Reads: true}
	_, err = nt.Compile(t.Context(), &readOnly)
	assert.Assert(t, err != nil)

	// Start a World with Flowgraph + Timeline ops and verify <flowgraph/controls>
	// exclusivity across two Flowgraphs targeting the same Timeline.
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	tb := world_testbed.MustDefault(t, ctx)
	opc := world.NewLookupOpController(
		"test-timeline-controls",
		tb.EngineID,
		world.NewSchema(slices.Concat(s4wave_timeline.TimelineTypes, s4wave_flowgraph.FlowgraphTypes)).LookupOp,
	)
	_, err = tb.Bus.AddController(ctx, opc, nil)
	assert.NilError(t, err)
	ws := tb.WorldState
	_, _, err = ws.ApplyWorldOp(ctx, &s4wave_timeline.CreateTimelineOp{
		ObjectKey: "timeline/show-1",
		Name:      "Show 1",
		Timebase:  &s4wave_timeline.SmpteTimebase{FpsNum: 30, FpsDen: 1},
		Timestamp: timestamppb.Now(),
	}, "")
	assert.NilError(t, err)

	// Create the target Device object and two Flowgraphs.
	devObj, _, err := world.CreateWorldObject(ctx, ws, "device/stage-1", func(_ *block.Cursor) error { return nil })
	world.ReleaseObjectState(devObj)
	assert.NilError(t, err)
	assert.NilError(t, world_types.SetObjectType(ctx, ws, "device/stage-1", s4wave_device.DeviceTypeID))
	for _, gk := range []string{"flowgraph/g1", "flowgraph/g2"} {
		_, _, err = ws.ApplyWorldOp(ctx, &s4wave_flowgraph.CreateFlowgraphOp{ObjectKey: gk, Name: gk}, "")
		assert.NilError(t, err)
	}
	serveGraph := func(graphKey string) s4wave_flowgraph.SRPCFlowgraphResourceServiceClient {
		mux := srpc.NewMux()
		res := s4wave_flowgraph.NewFlowgraphResource(ws, tb.Engine, tb.Bus, "", graphKey, "", nil)
		assert.NilError(t, s4wave_flowgraph.SRPCRegisterFlowgraphResourceService(mux, res))
		return s4wave_flowgraph.NewSRPCFlowgraphResourceServiceClient(srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(mux))))
	}
	runnerNode := &s4wave_flowgraph.FlowgraphNode{
		TypeId:    NodeTypeID,
		ObjectKey: "timeline/show-1",
		Ports:     nt.GetPorts(),
	}
	devicePlacement := &s4wave_flowgraph.FlowgraphPlacements{
		Copies: []*s4wave_flowgraph.FlowgraphPlacement{{
			Kind:      s4wave_flowgraph.FlowgraphPlacementKind_FLOWGRAPH_PLACEMENT_KIND_DEVICE,
			ObjectKey: "device/stage-1",
		}},
	}
	g1 := serveGraph("flowgraph/g1")
	_, err = g1.UpdateFlowgraph(ctx, &s4wave_flowgraph.UpdateFlowgraphRequest{
		SetNodes:      map[string]*s4wave_flowgraph.FlowgraphNode{"runner": runnerNode},
		SetPlacements: map[string]*s4wave_flowgraph.FlowgraphPlacements{"runner": devicePlacement},
	})
	assert.NilError(t, err)
	assert.NilError(t, VerifyControl(ctx, ws, "flowgraph/g1", "runner", runnerNode))

	// A second timeline-runner placed in flowgraph/g2 on the same Timeline must
	// be refused because flowgraph/g1 already holds <flowgraph/controls>.
	g2 := serveGraph("flowgraph/g2")
	_, err = g2.UpdateFlowgraph(ctx, &s4wave_flowgraph.UpdateFlowgraphRequest{
		SetNodes:      map[string]*s4wave_flowgraph.FlowgraphNode{"runner": runnerNode},
		SetPlacements: map[string]*s4wave_flowgraph.FlowgraphPlacements{"runner": devicePlacement},
	})
	assert.Assert(t, err != nil)
	assert.Assert(t, VerifyControl(ctx, ws, "flowgraph/g2", "runner", runnerNode) != nil)
}

// TestTimelineRunArmSafetyGate verifies that STOPPED -> ARMED is gated by
// static SafetyBounds verification and refuses to arm with a typed report on
// geofence, separation, keep-out, or kinematic violations.
func TestTimelineRunArmSafetyGate(t *testing.T) {
	// Build a helper for linear spatial tracks.
	makeTrack := func(id string, x0, y0, z0, x1, y1, z1 float64) *s4wave_timeline.Track {
		return &s4wave_timeline.Track{
			Id:   id,
			Name: id,
			Kind: s4wave_timeline.TrackKind_TRACK_KIND_SPATIAL,
			Clips: []*s4wave_timeline.Clip{{
				Id:         "clip-" + id,
				StartNs:    0,
				DurationNs: 2_000_000_000,
				Body: &s4wave_timeline.Clip_Spatial{
					Spatial: &s4wave_timeline.SpatialClip{
						FrameKey: "spatial/" + id,
						Curve: &s4wave_timeline.MotionCurve3D{
							Keyframes: []*s4wave_timeline.MotionKeyframe3D{
								{
									OffsetNs: 0,
									Transform: &s4wave_scene.Transform{
										Position:    &s4wave_scene.Vec3{X: x0, Y: y0, Z: z0},
										Orientation: &s4wave_scene.Quat{W: 1},
										Scale:       1,
									},
									Interpolation: s4wave_timeline.CurveInterpolation_CURVE_INTERPOLATION_LINEAR,
								},
								{
									OffsetNs: 2_000_000_000,
									Transform: &s4wave_scene.Transform{
										Position:    &s4wave_scene.Vec3{X: x1, Y: y1, Z: z1},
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
	}
	bounds := &s4wave_timeline.SafetyBounds{
		MinPosition:       &s4wave_scene.Vec3{X: -10, Y: 0, Z: -10},
		MaxPosition:       &s4wave_scene.Vec3{X: 10, Y: 10, Z: 10},
		MaxLinearSpeedMps: 5.0,
	}

	// Refuse to arm when a track leaves the 3D keep-in geofence.
	badGeo := &s4wave_timeline.Timeline{
		Name:         "Geofence Breach",
		SafetyBounds: bounds,
		Tracks:       []*s4wave_timeline.Track{makeTrack("d1", 0, 2, 0, 15, 2, 0)},
	}
	runGeo := NewTimelineRun(badGeo)
	err := runGeo.Arm()
	assert.Assert(t, errors.Is(err, s4wave_timeline_safety.ErrSafetyVerificationFailed))
	assert.Equal(t, runGeo.State(), TimelineRunState_TIMELINE_RUN_STATE_STOPPED)
	var verr *s4wave_timeline_safety.VerificationError
	assert.Assert(t, errors.As(err, &verr))
	assert.Assert(t, verr.Report.HasKind(s4wave_timeline_safety.ViolationKindGeofence))

	// Refuse to arm when two tracks violate minimum inter-agent separation.
	badSep := &s4wave_timeline.Timeline{
		Name:         "Separation Breach",
		SafetyBounds: bounds,
		Tracks: []*s4wave_timeline.Track{
			makeTrack("d1", -2, 2, 0, 2, 2, 0),
			makeTrack("d2", 0, 2, -2, 0, 2, 2),
		},
	}
	runSep := NewTimelineRunWithSafety(badSep, s4wave_timeline_safety.VerifyOptions{MinSeparationM: 1.5})
	err = runSep.Arm()
	assert.Assert(t, errors.Is(err, s4wave_timeline_safety.ErrSafetyVerificationFailed))
	assert.Equal(t, runSep.State(), TimelineRunState_TIMELINE_RUN_STATE_STOPPED)
	assert.Assert(t, runSep.LastVerificationReport().HasKind(s4wave_timeline_safety.ViolationKindSeparation))

	// Arm cleanly when all tracks stay within geofence, separation, and speed caps.
	good := &s4wave_timeline.Timeline{
		Name:         "Valid Show",
		SafetyBounds: bounds,
		Tracks: []*s4wave_timeline.Track{
			makeTrack("d1", -2, 2, 0, 2, 2, 0),
			makeTrack("d2", -2, 2, 4, 2, 2, 4),
		},
	}
	runGood := NewTimelineRunWithSafety(good, s4wave_timeline_safety.VerifyOptions{MinSeparationM: 1.5})
	assert.NilError(t, runGood.Arm())
	assert.Equal(t, runGood.State(), TimelineRunState_TIMELINE_RUN_STATE_ARMED)
	assert.Assert(t, runGood.LastVerificationReport().Passed)
}
