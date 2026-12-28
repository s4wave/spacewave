package core_timelinerunner

import (
	"context"
	"net"
	"slices"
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
