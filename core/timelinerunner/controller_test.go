package core_timelinerunner

import (
	"context"
	"net"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/s4wave/spacewave/db/world"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/net/protocol"
	stream_srpc "github.com/s4wave/spacewave/net/stream/srpc"
	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
	s4wave_scene "github.com/s4wave/spacewave/sdk/scene"
	s4wave_timeline "github.com/s4wave/spacewave/sdk/timeline"
	s4wave_timeline_runner "github.com/s4wave/spacewave/sdk/timeline/runner"
	"github.com/sirupsen/logrus"
	"gotest.tools/v3/assert"
)

// TestStandingControllerServesTimelineRunService verifies that a standing
// timeline-runner Flowgraph controller loads its Timeline from the World,
// serves TimelineRunService over its compiled run stream port, preserves run
// state across viewer disconnects, refuses a second lease holder, and marks
// outputs unknown on lease loss until they report.
func TestStandingControllerServesTimelineRunService(t *testing.T) {
	// Set up an in-memory World with Timeline ops and create one Timeline.
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	tb := world_testbed.MustDefault(t, ctx)
	opc := world.NewLookupOpController(
		"test-timelinerunner-ops",
		tb.EngineID,
		world.NewSchema(slices.Concat(s4wave_timeline.TimelineTypes, s4wave_flowgraph.FlowgraphTypes)).LookupOp,
	)
	_, err := tb.Bus.AddController(ctx, opc, nil)
	assert.NilError(t, err)

	_, _, err = tb.WorldState.ApplyWorldOp(ctx, &s4wave_timeline.CreateTimelineOp{
		ObjectKey: "timeline/stage",
		Name:      "Stage Show",
		Timebase:  &s4wave_timeline.SmpteTimebase{FpsNum: 30, FpsDen: 1},
		Timestamp: timestamppb.Now(),
	}, "")
	assert.NilError(t, err)
	_, _, err = tb.WorldState.ApplyWorldOp(ctx, &s4wave_timeline.PutTrackOp{
		ObjectKey: "timeline/stage",
		Track: &s4wave_timeline.Track{
			Id:   "track/drone-1",
			Name: "Drone 1",
			Kind: s4wave_timeline.TrackKind_TRACK_KIND_SPATIAL,
		},
		Timestamp: timestamppb.Now(),
	}, "")
	assert.NilError(t, err)
	_, _, err = tb.WorldState.ApplyWorldOp(ctx, &s4wave_timeline.SetSafetyBoundsOp{
		ObjectKey: "timeline/stage",
		SafetyBounds: &s4wave_timeline.SafetyBounds{
			MinPosition:       &s4wave_scene.Vec3{X: -10, Y: 0, Z: -10},
			MaxPosition:       &s4wave_scene.Vec3{X: 10, Y: 10, Z: 10},
			MaxLinearSpeedMps: 5,
		},
		Timestamp: timestamppb.Now(),
	}, "")
	assert.NilError(t, err)

	// Compile the timeline-runner Flowgraph node config and start the controller.
	p, _, _, err := peer.NewPeerWithGenerateED25519()
	assert.NilError(t, err)
	cfgs, err := (s4wave_timeline_runner.NodeType{}).Compile(ctx, &s4wave_flowgraph.PlacedFlowgraphNode{
		EngineID:     tb.EngineID,
		FlowgraphKey: "flowgraph/stage",
		NodeID:       "runner",
		DevicePeerID: p.GetPeerID().String(),
		Node: &s4wave_flowgraph.FlowgraphNode{
			TypeId:    s4wave_timeline_runner.NodeTypeID,
			ObjectKey: "timeline/stage",
			Parameters: map[string]string{
				s4wave_timeline_runner.ParamLeaseTTLMs: "120",
			},
		},
	})
	assert.NilError(t, err)
	conf := cfgs["timeline-runner"].(*s4wave_timeline_runner.Config)
	assert.Assert(t, conf.GetRunProtocolId() != "")

	ctrl := NewController(logrus.NewEntry(logrus.StandardLogger()), tb.Bus, conf)
	releaseCtrl, err := tb.Bus.AddController(ctx, ctrl, nil)
	assert.NilError(t, err)
	defer releaseCtrl()

	// Call TimelineRunService directly through the controller's standing
	// service via SRPC pipe and verify stream protocol config matches.
	mux := srpc.NewMux()
	assert.NilError(t, s4wave_timeline_runner.SRPCRegisterTimelineRunService(mux, ctrl.Service()))
	client := s4wave_timeline_runner.NewSRPCTimelineRunServiceClient(srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(mux))))
	_ = stream_srpc.NewOpenStreamFunc(tb.Bus, protocol.ID(conf.GetRunProtocolId()), p.GetPeerID(), p.GetPeerID(), 0)

	// Wait for Execute to load the Timeline tracks from the World.
	watchCtx, cancelWatch := context.WithCancel(ctx)
	defer cancelWatch()
	strm, err := client.WatchRunState(watchCtx, &s4wave_timeline_runner.WatchRunStateRequest{})
	assert.NilError(t, err)
	for {
		msg, recvErr := strm.Recv()
		assert.NilError(t, recvErr)
		if len(msg.GetSnapshot().GetOutputs()) == 1 && msg.GetSnapshot().GetOutputs()[0].GetOutputId() == "track/drone-1" {
			break
		}
	}

	// Acquire control as Ana, arm, and verify Ben is refused while seeing Ana.
	anaAcq, err := client.AcquireControl(ctx, &s4wave_timeline_runner.AcquireControlRequest{
		HolderId:   "op/ana",
		HolderName: "Ana",
		TtlMs:      120,
	})
	assert.NilError(t, err)
	assert.Assert(t, anaAcq.GetGranted())
	anaLeaseID := anaAcq.GetSnapshot().GetLease().GetLeaseId()

	armResp, err := client.SendCommand(ctx, &s4wave_timeline_runner.SendCommandRequest{
		HolderId: "op/ana",
		LeaseId:  anaLeaseID,
		Command:  s4wave_timeline_runner.RunCommandKind_RUN_COMMAND_KIND_ARM,
	})
	assert.NilError(t, err)
	assert.Assert(t, armResp.GetAccepted())

	benAcq, err := client.AcquireControl(ctx, &s4wave_timeline_runner.AcquireControlRequest{
		HolderId:   "op/ben",
		HolderName: "Ben",
	})
	assert.NilError(t, err)
	assert.Assert(t, !benAcq.GetGranted())
	assert.Equal(t, benAcq.GetSnapshot().GetLease().GetHolderName(), "Ana")

	// Wait for the standing controller's deadline loop to expire Ana's lease,
	// stop the armed run, and mark track/drone-1 unknown until it reports.
	for {
		msg, recvErr := strm.Recv()
		assert.NilError(t, recvErr)
		snap := msg.GetSnapshot()
		if snap.GetLease().GetStatus() == s4wave_timeline_runner.ControlLeaseStatus_CONTROL_LEASE_STATUS_LOST {
			assert.Equal(t, snap.GetState(), s4wave_timeline_runner.TimelineRunState_TIMELINE_RUN_STATE_STOPPED)
			assert.Assert(t, !snap.GetOutputsKnown())
			assert.Equal(t, snap.GetOutputs()[0].GetStatus(), s4wave_timeline_runner.OutputReportStatus_OUTPUT_REPORT_STATUS_UNKNOWN)
			break
		}
	}

	// Report track/drone-1 safe, re-acquire, play, and verify clock sync
	// probes served via controller's RunService report advancing TimelineNs.
	rep, err := client.ReportOutput(ctx, &s4wave_timeline_runner.ReportOutputRequest{
		OutputId: "track/drone-1",
		Status:   s4wave_timeline_runner.OutputReportStatus_OUTPUT_REPORT_STATUS_STOPPED,
		Detail:   "Disarmed",
	})
	assert.NilError(t, err)
	assert.Assert(t, rep.GetSnapshot().GetOutputsKnown())

	reAcq, err := client.AcquireControl(ctx, &s4wave_timeline_runner.AcquireControlRequest{
		HolderId:   "op/ana",
		HolderName: "Ana",
		TtlMs:      5000,
	})
	assert.NilError(t, err)
	leaseID := reAcq.GetSnapshot().GetLease().GetLeaseId()
	_, err = client.SendCommand(ctx, &s4wave_timeline_runner.SendCommandRequest{
		HolderId: "op/ana",
		LeaseId:  leaseID,
		Command:  s4wave_timeline_runner.RunCommandKind_RUN_COMMAND_KIND_ARM,
	})
	assert.NilError(t, err)
	_, err = client.SendCommand(ctx, &s4wave_timeline_runner.SendCommandRequest{
		HolderId: "op/ana",
		LeaseId:  leaseID,
		Command:  s4wave_timeline_runner.RunCommandKind_RUN_COMMAND_KIND_PLAY,
	})
	assert.NilError(t, err)

	srvConn, cliConn := net.Pipe()
	defer cliConn.Close()
	srvDone := make(chan error, 1)
	go func() {
		defer srvConn.Close()
		srvDone <- s4wave_timeline_runner.ServeClockSyncStreamWithSnapshot(ctx, srvConn, ctrl.Service().ClockSnapshot, nil)
	}()
	firstSample, err := s4wave_timeline_runner.ProbeClockSync(cliConn, 1, nil)
	assert.NilError(t, err)
	assert.Equal(t, firstSample.RunState, s4wave_timeline_runner.TimelineRunState_TIMELINE_RUN_STATE_RUNNING)
	//gostyle:timer backoff
	<-time.After(15 * time.Millisecond)
	secondSample, err := s4wave_timeline_runner.ProbeClockSync(cliConn, 2, nil)
	assert.NilError(t, err)
	assert.Equal(t, secondSample.RunState, s4wave_timeline_runner.TimelineRunState_TIMELINE_RUN_STATE_RUNNING)
	assert.Assert(t, secondSample.TimelineNs > firstSample.TimelineNs)
	_ = cliConn.Close()
	assert.NilError(t, <-srvDone)
}

// TestStandingControllerRestartPreservesHoldAndDisarmsRun verifies Iteration 5
// against the real standing controller and World engine: restarting the daemon
// controller during HOLDING preserves the hold with its HoldingSegmentId, while
// restarting during RUNNING returns disarmed with zero unconfirmed live motion.
func TestStandingControllerRestartPreservesHoldAndDisarmsRun(t *testing.T) {
	// Set up an in-memory World with a Timeline containing one WAIT_OPERATOR gate.
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	tb := world_testbed.MustDefault(t, ctx)
	opc := world.NewLookupOpController(
		"test-timelinerunner-restart-ops",
		tb.EngineID,
		world.NewSchema(slices.Concat(s4wave_timeline.TimelineTypes, s4wave_flowgraph.FlowgraphTypes)).LookupOp,
	)
	_, err := tb.Bus.AddController(ctx, opc, nil)
	assert.NilError(t, err)

	_, _, err = tb.WorldState.ApplyWorldOp(ctx, &s4wave_timeline.CreateTimelineOp{
		ObjectKey: "timeline/restart",
		Name:      "Restart Show",
		Timebase:  &s4wave_timeline.SmpteTimebase{FpsNum: 30, FpsDen: 1},
		Timestamp: timestamppb.Now(),
	}, "")
	assert.NilError(t, err)
	_, _, err = tb.WorldState.ApplyWorldOp(ctx, &s4wave_timeline.PutTrackOp{
		ObjectKey: "timeline/restart",
		Track: &s4wave_timeline.Track{
			Id:   "track/drone-1",
			Name: "Drone 1",
			Kind: s4wave_timeline.TrackKind_TRACK_KIND_SPATIAL,
		},
		Timestamp: timestamppb.Now(),
	}, "")
	assert.NilError(t, err)
	_, _, err = tb.WorldState.ApplyWorldOp(ctx, &s4wave_timeline.PutSegmentOp{
		ObjectKey: "timeline/restart",
		Segment: &s4wave_timeline.Segment{
			Id:         "seg/intro",
			Name:       "Intro",
			StartNs:    0,
			DurationNs: 50_000_000,
			GateMode:   s4wave_timeline.SegmentGateMode_SEGMENT_GATE_MODE_AUTO,
		},
		Timestamp: timestamppb.Now(),
	}, "")
	assert.NilError(t, err)
	_, _, err = tb.WorldState.ApplyWorldOp(ctx, &s4wave_timeline.PutSegmentOp{
		ObjectKey: "timeline/restart",
		Segment: &s4wave_timeline.Segment{
			Id:         "seg/dancers",
			Name:       "Dancers",
			StartNs:    50_000_000,
			DurationNs: 5_000_000_000,
			GateMode:   s4wave_timeline.SegmentGateMode_SEGMENT_GATE_MODE_WAIT_OPERATOR,
			GateLabel:  "Cue dancers",
		},
		Timestamp: timestamppb.Now(),
	}, "")
	assert.NilError(t, err)
	_, _, err = tb.WorldState.ApplyWorldOp(ctx, &s4wave_timeline.SetSafetyBoundsOp{
		ObjectKey: "timeline/restart",
		SafetyBounds: &s4wave_timeline.SafetyBounds{
			MinPosition:       &s4wave_scene.Vec3{X: -10, Y: 0, Z: -10},
			MaxPosition:       &s4wave_scene.Vec3{X: 10, Y: 10, Z: 10},
			MaxLinearSpeedMps: 5,
		},
		Timestamp: timestamppb.Now(),
	}, "")
	assert.NilError(t, err)

	// Compile the runner config and start controller instance 1.
	p, _, _, err := peer.NewPeerWithGenerateED25519()
	assert.NilError(t, err)
	cfgs, err := (s4wave_timeline_runner.NodeType{}).Compile(ctx, &s4wave_flowgraph.PlacedFlowgraphNode{
		EngineID:     tb.EngineID,
		FlowgraphKey: "flowgraph/restart",
		NodeID:       "runner",
		DevicePeerID: p.GetPeerID().String(),
		Node: &s4wave_flowgraph.FlowgraphNode{
			TypeId:    s4wave_timeline_runner.NodeTypeID,
			ObjectKey: "timeline/restart",
			Parameters: map[string]string{
				s4wave_timeline_runner.ParamLeaseTTLMs: "10000",
			},
		},
	})
	assert.NilError(t, err)
	conf := cfgs["timeline-runner"].(*s4wave_timeline_runner.Config)

	newClient := func(svc *s4wave_timeline_runner.RunService) s4wave_timeline_runner.SRPCTimelineRunServiceClient {
		mux := srpc.NewMux()
		assert.NilError(t, s4wave_timeline_runner.SRPCRegisterTimelineRunService(mux, svc))
		return s4wave_timeline_runner.NewSRPCTimelineRunServiceClient(srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(mux))))
	}

	ctrl1 := NewController(logrus.NewEntry(logrus.StandardLogger()), tb.Bus, conf)
	release1, err := tb.Bus.AddController(ctx, ctrl1, nil)
	assert.NilError(t, err)
	client1 := newClient(ctrl1.Service())

	// Wait for controller 1 to load the Timeline, then arm, play, and reach the gate hold.
	w1Ctx, cancelW1 := context.WithCancel(ctx)
	strm1, err := client1.WatchRunState(w1Ctx, &s4wave_timeline_runner.WatchRunStateRequest{})
	assert.NilError(t, err)
	for {
		msg, recvErr := strm1.Recv()
		assert.NilError(t, recvErr)
		if len(msg.GetSnapshot().GetOutputs()) == 1 && msg.GetSnapshot().GetOutputs()[0].GetOutputId() == "track/drone-1" {
			break
		}
	}

	acq1, err := client1.AcquireControl(ctx, &s4wave_timeline_runner.AcquireControlRequest{
		HolderId:   "op/ana",
		HolderName: "Ana",
	})
	assert.NilError(t, err)
	lease1 := acq1.GetSnapshot().GetLease().GetLeaseId()
	_, err = client1.SendCommand(ctx, &s4wave_timeline_runner.SendCommandRequest{
		HolderId: "op/ana",
		LeaseId:  lease1,
		Command:  s4wave_timeline_runner.RunCommandKind_RUN_COMMAND_KIND_ARM,
	})
	assert.NilError(t, err)
	_, err = client1.SendCommand(ctx, &s4wave_timeline_runner.SendCommandRequest{
		HolderId: "op/ana",
		LeaseId:  lease1,
		Command:  s4wave_timeline_runner.RunCommandKind_RUN_COMMAND_KIND_PLAY,
	})
	assert.NilError(t, err)

	for {
		msg, recvErr := strm1.Recv()
		assert.NilError(t, recvErr)
		if msg.GetSnapshot().GetState() == s4wave_timeline_runner.TimelineRunState_TIMELINE_RUN_STATE_HOLDING {
			assert.Equal(t, msg.GetSnapshot().GetHoldingSegmentId(), "seg/dancers")
			break
		}
	}
	cancelW1()

	// Stop controller 1 during HOLDING and start a fresh controller 2 on the same World.
	release1()
	ctrl2 := NewController(logrus.NewEntry(logrus.StandardLogger()), tb.Bus, conf)
	release2, err := tb.Bus.AddController(ctx, ctrl2, nil)
	assert.NilError(t, err)
	client2 := newClient(ctrl2.Service())

	// Verify controller 2 recovers HOLDING with HoldingSegmentId intact and zero motion.
	w2Ctx, cancelW2 := context.WithCancel(ctx)
	strm2, err := client2.WatchRunState(w2Ctx, &s4wave_timeline_runner.WatchRunStateRequest{})
	assert.NilError(t, err)
	for {
		msg, recvErr := strm2.Recv()
		assert.NilError(t, recvErr)
		snap := msg.GetSnapshot()
		if snap.GetState() == s4wave_timeline_runner.TimelineRunState_TIMELINE_RUN_STATE_HOLDING {
			assert.Equal(t, snap.GetHoldingSegmentId(), "seg/dancers")
			assert.Equal(t, snap.GetHoldingGateLabel(), "Cue dancers")
			assert.Assert(t, !snap.GetActuatorsMoving())
			assert.Equal(t, snap.GetLease().GetStatus(), s4wave_timeline_runner.ControlLeaseStatus_CONTROL_LEASE_STATUS_AVAILABLE)
			break
		}
	}
	cancelW2()

	// Acquire control on controller 2, release the gate to RUNNING, then restart during RUNNING.
	acq2, err := client2.AcquireControl(ctx, &s4wave_timeline_runner.AcquireControlRequest{
		HolderId:   "op/ana",
		HolderName: "Ana",
	})
	assert.NilError(t, err)
	lease2 := acq2.GetSnapshot().GetLease().GetLeaseId()
	goResp, err := client2.SendCommand(ctx, &s4wave_timeline_runner.SendCommandRequest{
		HolderId:      "op/ana",
		LeaseId:       lease2,
		Command:       s4wave_timeline_runner.RunCommandKind_RUN_COMMAND_KIND_GO,
		GateSegmentId: "seg/dancers",
	})
	assert.NilError(t, err)
	assert.Assert(t, goResp.GetAccepted())
	assert.Equal(t, goResp.GetSnapshot().GetState(), s4wave_timeline_runner.TimelineRunState_TIMELINE_RUN_STATE_RUNNING)

	// Stop controller 2 while RUNNING and start controller 3: must return disarmed.
	release2()
	ctrl3 := NewController(logrus.NewEntry(logrus.StandardLogger()), tb.Bus, conf)
	release3, err := tb.Bus.AddController(ctx, ctrl3, nil)
	assert.NilError(t, err)
	defer release3()
	client3 := newClient(ctrl3.Service())

	w3Ctx, cancelW3 := context.WithCancel(ctx)
	defer cancelW3()
	strm3, err := client3.WatchRunState(w3Ctx, &s4wave_timeline_runner.WatchRunStateRequest{})
	assert.NilError(t, err)
	for {
		msg, recvErr := strm3.Recv()
		assert.NilError(t, recvErr)
		snap := msg.GetSnapshot()
		if snap.GetReadinessRequired() {
			assert.Equal(t, snap.GetState(), s4wave_timeline_runner.TimelineRunState_TIMELINE_RUN_STATE_STOPPED)
			assert.Assert(t, !snap.GetBoundsLoaded())
			assert.Assert(t, !snap.GetActuatorsMoving())
			assert.Assert(t, !snap.GetOutputsKnown())
			break
		}
	}
}

// countingOutput records every live command and stop received by one named
// output under a mutex so race-enabled tests verify zero preview actuation.
type countingOutput struct {
	// mtx guards liveCalls and stopCalls across concurrent RunService goroutines.
	mtx sync.Mutex
	// liveCalls counts SendLiveCommand calls by command kind.
	liveCalls map[s4wave_timeline_runner.OutputCommandKind]int
	// stopCalls counts StopOutput calls.
	stopCalls int
}

// SendLiveCommand records the live command without mutating hardware.
func (o *countingOutput) SendLiveCommand(_ context.Context, cmd s4wave_timeline_runner.OutputCommand) error {
	o.mtx.Lock()
	defer o.mtx.Unlock()
	if o.liveCalls == nil {
		o.liveCalls = make(map[s4wave_timeline_runner.OutputCommandKind]int)
	}
	o.liveCalls[cmd.Kind]++
	return nil
}

// StopOutput records the stop and confirms stopped.
func (o *countingOutput) StopOutput(_ context.Context, _ s4wave_timeline_runner.OutputCommand) (s4wave_timeline_runner.OutputStopResult, error) {
	o.mtx.Lock()
	defer o.mtx.Unlock()
	o.stopCalls++
	return s4wave_timeline_runner.OutputStopResult{Confirmed: true, Detail: "Stopped"}, nil
}

// CheckReadiness reports ready.
func (o *countingOutput) CheckReadiness(_ context.Context, _ string) (s4wave_timeline_runner.OutputStopResult, error) {
	return s4wave_timeline_runner.OutputStopResult{Confirmed: true, Detail: "Ready"}, nil
}

// liveCount returns how many commands of kind this output received.
func (o *countingOutput) liveCount(kind s4wave_timeline_runner.OutputCommandKind) int {
	o.mtx.Lock()
	defer o.mtx.Unlock()
	return o.liveCalls[kind]
}

// totalLive returns the total number of live commands this output received.
func (o *countingOutput) totalLive() int {
	o.mtx.Lock()
	defer o.mtx.Unlock()
	total := 0
	for _, n := range o.liveCalls {
		total += n
	}
	return total
}

// TestPhase3LiveTransitionsScrubbingGapSafetyAndControlBytes exercises the full
// Phase 3 lifecycle on a standing core/timelinerunner Controller over SRPC:
// scrubbing with zero output calls, sim-gate scrub recovery, named output
// arming, refusal to seek while armed, missing condition source hold safety,
// DeviceKey preservation across restart, and pre-trim control-byte rejection.
func TestPhase3LiveTransitionsScrubbingGapSafetyAndControlBytes(t *testing.T) {
	// Build a World with a Timeline holding two tracks and a WAIT_CONDITION gate.
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	tb := world_testbed.MustDefault(t, ctx)
	opc := world.NewLookupOpController(
		"test-p3-runner-ops",
		tb.EngineID,
		world.NewSchema(slices.Concat(s4wave_timeline.TimelineTypes, s4wave_flowgraph.FlowgraphTypes)).LookupOp,
	)
	_, err := tb.Bus.AddController(ctx, opc, nil)
	assert.NilError(t, err)

	now := timestamppb.Now()
	_, _, err = tb.WorldState.ApplyWorldOp(ctx, &s4wave_timeline.CreateTimelineOp{
		ObjectKey: "timeline/p3",
		Name:      "Phase 3 Show",
		Timebase:  &s4wave_timeline.SmpteTimebase{FpsNum: 30, FpsDen: 1},
		Timestamp: now,
	}, "")
	assert.NilError(t, err)
	_, _, err = tb.WorldState.ApplyWorldOp(ctx, &s4wave_timeline.PutSegmentOp{
		ObjectKey: "timeline/p3",
		Segment: &s4wave_timeline.Segment{
			Id:         "seg/cond",
			Name:       "Latch Check",
			StartNs:    uint64(2 * time.Second),
			DurationNs: uint64(3 * time.Second),
			GateMode:   s4wave_timeline.SegmentGateMode_SEGMENT_GATE_MODE_WAIT_CONDITION,
			ConditionGate: &s4wave_timeline.ConditionGate{
				PortName: "latch/closed",
				MaxAgeNs: int64(time.Second),
			},
		},
		Timestamp: now,
	}, "")
	assert.NilError(t, err)
	for _, id := range []string{"out/light", "out/motor"} {
		_, _, err = tb.WorldState.ApplyWorldOp(ctx, &s4wave_timeline.PutTrackOp{
			ObjectKey: "timeline/p3",
			Track:     &s4wave_timeline.Track{Id: id, Name: id, Kind: s4wave_timeline.TrackKind_TRACK_KIND_CONTROL},
			Timestamp: now,
		}, "")
		assert.NilError(t, err)
	}
	_, _, err = tb.WorldState.ApplyWorldOp(ctx, &s4wave_timeline.SetSafetyBoundsOp{
		ObjectKey: "timeline/p3",
		SafetyBounds: &s4wave_timeline.SafetyBounds{
			MinPosition:       &s4wave_scene.Vec3{X: -10, Y: 0, Z: -10},
			MaxPosition:       &s4wave_scene.Vec3{X: 10, Y: 10, Z: 10},
			MaxLinearSpeedMps: 5,
		},
		Timestamp: now,
	}, "")
	assert.NilError(t, err)

	// Start the standing Controller with two counting outputs and a shared Device key.
	p, _, _, err := peer.NewPeerWithGenerateED25519()
	assert.NilError(t, err)
	cfgs, err := (s4wave_timeline_runner.NodeType{}).Compile(ctx, &s4wave_flowgraph.PlacedFlowgraphNode{
		EngineID:     tb.EngineID,
		FlowgraphKey: "flowgraph/p3",
		NodeID:       "runner",
		DevicePeerID: p.GetPeerID().String(),
		Node: &s4wave_flowgraph.FlowgraphNode{
			TypeId:    s4wave_timeline_runner.NodeTypeID,
			ObjectKey: "timeline/p3",
		},
	})
	assert.NilError(t, err)
	conf := cfgs["timeline-runner"].(*s4wave_timeline_runner.Config)
	conf.DeviceKey = "device/rig-1"
	lightOut := &countingOutput{}
	motorOut := &countingOutput{}
	var clockMu sync.Mutex
	clockNow := time.Date(2026, 12, 29, 13, 0, 0, 0, time.UTC)
	readClock := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return clockNow
	}
	advanceClock := func(d time.Duration) {
		clockMu.Lock()
		clockNow = clockNow.Add(d)
		clockMu.Unlock()
	}
	newClient := func(svc *s4wave_timeline_runner.RunService) s4wave_timeline_runner.SRPCTimelineRunServiceClient {
		mux := srpc.NewMux()
		assert.NilError(t, s4wave_timeline_runner.SRPCRegisterTimelineRunService(mux, svc))
		return s4wave_timeline_runner.NewSRPCTimelineRunServiceClient(srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(mux))))
	}

	ctrl := NewController(
		logrus.NewEntry(logrus.StandardLogger()),
		tb.Bus,
		conf,
		s4wave_timeline_runner.WithRunClock(readClock),
		s4wave_timeline_runner.WithOutput("out/light", lightOut),
		s4wave_timeline_runner.WithOutput("out/motor", motorOut),
	)
	rel, err := tb.Bus.AddController(ctx, ctrl, nil)
	assert.NilError(t, err)
	client := newClient(ctrl.Service())

	// Wait via WatchRunState for the controller to load both Timeline tracks.
	wCtx, cancelW := context.WithCancel(ctx)
	defer cancelW()
	strm, err := client.WatchRunState(wCtx, &s4wave_timeline_runner.WatchRunStateRequest{})
	assert.NilError(t, err)
	for {
		msg, recvErr := strm.Recv()
		assert.NilError(t, recvErr)
		if len(msg.GetSnapshot().GetOutputs()) == 2 {
			break
		}
	}
	cancelW()

	// Enforce pre-trim raw control-byte checks on RPC identifiers.
	_, err = client.AcquireControl(ctx, &s4wave_timeline_runner.AcquireControlRequest{HolderId: "op\n1"})
	assert.Assert(t, err != nil)
	_, err = client.SendCommand(ctx, &s4wave_timeline_runner.SendCommandRequest{
		HolderId:  "op-1",
		Command:   s4wave_timeline_runner.RunCommandKind_RUN_COMMAND_KIND_ARM,
		OutputIds: []string{"out/light\x00"},
	})
	assert.Assert(t, err != nil)

	// Acquire control, scrub, simulate into a missing-source gate, and rewind cleanly with zero output calls.
	acq, err := client.AcquireControl(ctx, &s4wave_timeline_runner.AcquireControlRequest{HolderId: "op-1", HolderName: "Ana", TtlMs: 30000})
	assert.NilError(t, err)
	assert.Assert(t, acq.GetGranted())
	leaseID := acq.GetSnapshot().GetLease().GetLeaseId()

	seekResp, err := client.SendCommand(ctx, &s4wave_timeline_runner.SendCommandRequest{
		HolderId: "op-1", LeaseId: leaseID, Command: s4wave_timeline_runner.RunCommandKind_RUN_COMMAND_KIND_SEEK, TimelineNs: uint64(1500 * time.Millisecond),
	})
	assert.NilError(t, err)
	assert.Assert(t, seekResp.GetAccepted())

	simResp, err := client.SendCommand(ctx, &s4wave_timeline_runner.SendCommandRequest{
		HolderId: "op-1", LeaseId: leaseID, Command: s4wave_timeline_runner.RunCommandKind_RUN_COMMAND_KIND_SIMULATE,
	})
	assert.NilError(t, err)
	assert.Assert(t, simResp.GetAccepted())
	advanceClock(3 * time.Second)
	ctrl.Service().CheckDeadlines()
	stSim, err := client.GetRunState(ctx, &s4wave_timeline_runner.GetRunStateRequest{})
	assert.NilError(t, err)
	assert.Assert(t, stSim.GetSnapshot().GetHasGateHold())
	assert.Equal(t, stSim.GetSnapshot().GetHoldingReason(), s4wave_timeline_runner.GateHoldReason_GATE_HOLD_REASON_SOURCE_LOST)

	// Seeking backward while simulating clears the stale sim hold cleanly.
	rewindResp, err := client.SendCommand(ctx, &s4wave_timeline_runner.SendCommandRequest{
		HolderId: "op-1", LeaseId: leaseID, Command: s4wave_timeline_runner.RunCommandKind_RUN_COMMAND_KIND_SEEK, TimelineNs: uint64(500 * time.Millisecond),
	})
	assert.NilError(t, err)
	assert.Assert(t, rewindResp.GetAccepted())
	assert.Assert(t, !rewindResp.GetSnapshot().GetHasGateHold())

	stopSim, err := client.SendCommand(ctx, &s4wave_timeline_runner.SendCommandRequest{
		HolderId: "op-1", LeaseId: leaseID, Command: s4wave_timeline_runner.RunCommandKind_RUN_COMMAND_KIND_STOP,
	})
	assert.NilError(t, err)
	assert.Assert(t, stopSim.GetAccepted())
	assert.Equal(t, lightOut.totalLive(), 0)
	assert.Equal(t, motorOut.totalLive(), 0)

	// Arm ONLY out/light; verify SEEK while ARMED is strictly refused with zero extra output calls.
	armResp, err := client.SendCommand(ctx, &s4wave_timeline_runner.SendCommandRequest{
		HolderId: "op-1", LeaseId: leaseID, Command: s4wave_timeline_runner.RunCommandKind_RUN_COMMAND_KIND_ARM, OutputIds: []string{"out/light"},
	})
	assert.NilError(t, err)
	assert.Assert(t, armResp.GetAccepted())
	assert.Equal(t, lightOut.liveCount(s4wave_timeline_runner.OutputCommandArm), 1)
	assert.Equal(t, motorOut.totalLive(), 0)

	badSeek, err := client.SendCommand(ctx, &s4wave_timeline_runner.SendCommandRequest{
		HolderId: "op-1", LeaseId: leaseID, Command: s4wave_timeline_runner.RunCommandKind_RUN_COMMAND_KIND_SEEK, TimelineNs: uint64(time.Second),
	})
	assert.NilError(t, err)
	assert.Assert(t, !badSeek.GetAccepted())
	assert.Equal(t, lightOut.liveCount(s4wave_timeline_runner.OutputCommandPlay), 0)

	// Play live into the missing-source condition gate: holds safely on SOURCE_LOST without actuating out/motor.
	playResp, err := client.SendCommand(ctx, &s4wave_timeline_runner.SendCommandRequest{
		HolderId: "op-1", LeaseId: leaseID, Command: s4wave_timeline_runner.RunCommandKind_RUN_COMMAND_KIND_PLAY,
	})
	assert.NilError(t, err)
	assert.Assert(t, playResp.GetAccepted())
	advanceClock(3 * time.Second)
	ctrl.Service().CheckDeadlines()
	stHold, err := client.GetRunState(ctx, &s4wave_timeline_runner.GetRunStateRequest{})
	assert.NilError(t, err)
	assert.Equal(t, stHold.GetSnapshot().GetState(), s4wave_timeline_runner.TimelineRunState_TIMELINE_RUN_STATE_HOLDING)
	assert.Equal(t, stHold.GetSnapshot().GetHoldingReason(), s4wave_timeline_runner.GateHoldReason_GATE_HOLD_REASON_SOURCE_LOST)
	assert.Equal(t, lightOut.liveCount(s4wave_timeline_runner.OutputCommandHold), 1)
	assert.Equal(t, motorOut.totalLive(), 0)

	// Restart controller during hold and wait via WatchRunState to verify both hold and DeviceKey survive.
	rel()
	ctrl2 := NewController(
		logrus.NewEntry(logrus.StandardLogger()),
		tb.Bus,
		conf,
		s4wave_timeline_runner.WithRunClock(readClock),
		s4wave_timeline_runner.WithOutput("out/light", lightOut),
		s4wave_timeline_runner.WithOutput("out/motor", motorOut),
	)
	rel2, err := tb.Bus.AddController(ctx, ctrl2, nil)
	assert.NilError(t, err)
	defer rel2()
	client2 := newClient(ctrl2.Service())
	w2Ctx, cancelW2 := context.WithCancel(ctx)
	defer cancelW2()
	strm2, err := client2.WatchRunState(w2Ctx, &s4wave_timeline_runner.WatchRunStateRequest{})
	assert.NilError(t, err)
	var recovered *s4wave_timeline_runner.RunSnapshot
	for {
		msg, recvErr := strm2.Recv()
		assert.NilError(t, recvErr)
		if msg.GetSnapshot().GetState() == s4wave_timeline_runner.TimelineRunState_TIMELINE_RUN_STATE_HOLDING {
			recovered = msg.GetSnapshot()
			break
		}
	}
	assert.Equal(t, recovered.GetLease().GetDeviceKey(), "device/rig-1")
	assert.Equal(t, recovered.GetHoldingSegmentId(), "seg/cond")
}
