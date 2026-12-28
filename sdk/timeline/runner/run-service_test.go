package s4wave_timeline_runner

import (
	"context"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/aperturerobotics/starpc/srpc"
	s4wave_scene "github.com/s4wave/spacewave/sdk/scene"
	s4wave_timeline "github.com/s4wave/spacewave/sdk/timeline"
	"gotest.tools/v3/assert"
)

// fakeRunClock provides a concurrency-safe deterministic clock for testing
// lease expiry and playhead progression without sleeping.
type fakeRunClock struct {
	// mu guards now.
	mu sync.Mutex
	// now is the current synthetic time.
	now time.Time
}

// Now returns the current synthetic time.
func (c *fakeRunClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

// Advance moves the synthetic clock forward by d.
func (c *fakeRunClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// sampleServiceTimeline returns a valid Timeline with two tracks, safety
// bounds, and one WAIT_OPERATOR gate.
func sampleServiceTimeline() *s4wave_timeline.Timeline {
	return &s4wave_timeline.Timeline{
		Name: "Live Show",
		Timebase: &s4wave_timeline.SmpteTimebase{
			FpsNum: 30,
			FpsDen: 1,
		},
		SafetyBounds: &s4wave_timeline.SafetyBounds{
			MinPosition:       &s4wave_scene.Vec3{X: -10, Y: 0, Z: -10},
			MaxPosition:       &s4wave_scene.Vec3{X: 10, Y: 10, Z: 10},
			MaxLinearSpeedMps: 5,
		},
		Segments: []*s4wave_timeline.Segment{
			{
				Id:         "seg/intro",
				Name:       "Intro",
				StartNs:    0,
				DurationNs: 4_000_000_000,
				GateMode:   s4wave_timeline.SegmentGateMode_SEGMENT_GATE_MODE_AUTO,
			},
			{
				Id:         "seg/dancers",
				Name:       "Dancers",
				StartNs:    4_000_000_000,
				DurationNs: 6_000_000_000,
				GateMode:   s4wave_timeline.SegmentGateMode_SEGMENT_GATE_MODE_WAIT_OPERATOR,
				GateLabel:  "Cue dancers",
			},
		},
		Tracks: []*s4wave_timeline.Track{
			{
				Id:   "track/drone-a",
				Name: "Drone A",
				Kind: s4wave_timeline.TrackKind_TRACK_KIND_SPATIAL,
			},
			{
				Id:   "track/lights",
				Name: "Lights",
				Kind: s4wave_timeline.TrackKind_TRACK_KIND_CONTROL,
			},
		},
	}
}

// serveRunServiceClient wraps svc in an in-memory SRPC client pipe.
func serveRunServiceClient(t *testing.T, svc *RunService) SRPCTimelineRunServiceClient {
	t.Helper()
	mux := srpc.NewMux()
	assert.NilError(t, SRPCRegisterTimelineRunService(mux, svc))
	return NewSRPCTimelineRunServiceClient(srpc.NewClient(srpc.NewServerPipe(srpc.NewServer(mux))))
}

// TestRunServiceOwnsRunAcrossViewerDisconnects verifies that the standing
// service preserves run state and lease ownership when a viewer disconnects
// and pushes the exact state to a newly connected watcher.
func TestRunServiceOwnsRunAcrossViewerDisconnects(t *testing.T) {
	// Start the standing service and connect viewer 1 over SRPC.
	clk := &fakeRunClock{now: time.Unix(1_700_000_000, 0)}
	svc := NewRunService(
		sampleServiceTimeline(),
		WithRunClock(clk.Now),
		WithLeaseTTL(10*time.Second),
	)
	client := serveRunServiceClient(t, svc)

	// Viewer 1 watches, acquires control, arms, and starts live playback.
	v1Ctx, cancelV1 := context.WithCancel(t.Context())
	v1Stream, err := client.WatchRunState(v1Ctx, &WatchRunStateRequest{})
	assert.NilError(t, err)
	initMsg, err := v1Stream.Recv()
	assert.NilError(t, err)
	assert.Equal(t, initMsg.GetSnapshot().GetState(), TimelineRunState_TIMELINE_RUN_STATE_STOPPED)

	acq, err := client.AcquireControl(t.Context(), &AcquireControlRequest{
		HolderId:   "op/ana",
		HolderName: "Ana",
	})
	assert.NilError(t, err)
	assert.Assert(t, acq.GetGranted())
	leaseID := acq.GetSnapshot().GetLease().GetLeaseId()

	armResp, err := client.SendCommand(t.Context(), &SendCommandRequest{
		HolderId: "op/ana",
		LeaseId:  leaseID,
		Command:  RunCommandKind_RUN_COMMAND_KIND_ARM,
	})
	assert.NilError(t, err)
	assert.Assert(t, armResp.GetAccepted())

	playResp, err := client.SendCommand(t.Context(), &SendCommandRequest{
		HolderId: "op/ana",
		LeaseId:  leaseID,
		Command:  RunCommandKind_RUN_COMMAND_KIND_PLAY,
	})
	assert.NilError(t, err)
	assert.Assert(t, playResp.GetAccepted())
	assert.Equal(t, playResp.GetSnapshot().GetState(), TimelineRunState_TIMELINE_RUN_STATE_RUNNING)

	// Disconnect viewer 1 and advance the service clock by 2 seconds.
	cancelV1()
	clk.Advance(2 * time.Second)

	// Viewer 2 connects and observes the same live run owned by the service.
	v2Ctx, cancelV2 := context.WithCancel(t.Context())
	defer cancelV2()
	v2Stream, err := client.WatchRunState(v2Ctx, &WatchRunStateRequest{})
	assert.NilError(t, err)
	v2Msg, err := v2Stream.Recv()
	assert.NilError(t, err)
	snap := v2Msg.GetSnapshot()
	assert.Equal(t, snap.GetState(), TimelineRunState_TIMELINE_RUN_STATE_RUNNING)
	assert.Assert(t, snap.GetActuatorsMoving())
	assert.Equal(t, snap.GetTimelineNs(), uint64(2_000_000_000))
	assert.Equal(t, snap.GetLease().GetHolderName(), "Ana")
}

// TestRunServiceControlLeaseRefusesSecondHolder verifies that a second operator
// sees the active lease holder and is refused both control acquisition and
// command execution while the lease is active.
func TestRunServiceControlLeaseRefusesSecondHolder(t *testing.T) {
	// Start the service and grant control to Ana.
	clk := &fakeRunClock{now: time.Unix(1_700_000_000, 0)}
	svc := NewRunService(
		sampleServiceTimeline(),
		WithRunClock(clk.Now),
		WithLeaseTTL(10*time.Second),
	)
	client := serveRunServiceClient(t, svc)

	anaAcq, err := client.AcquireControl(t.Context(), &AcquireControlRequest{
		HolderId:   "op/ana",
		HolderName: "Ana",
	})
	assert.NilError(t, err)
	assert.Assert(t, anaAcq.GetGranted())
	anaLease := anaAcq.GetSnapshot().GetLease()
	assert.Equal(t, anaLease.GetStatus(), ControlLeaseStatus_CONTROL_LEASE_STATUS_HELD)
	assert.Equal(t, anaLease.GetHolderName(), "Ana")

	// Ben requests control, sees Ana as the holder, and is refused.
	benAcq, err := client.AcquireControl(t.Context(), &AcquireControlRequest{
		HolderId:   "op/ben",
		HolderName: "Ben",
	})
	assert.NilError(t, err)
	assert.Assert(t, !benAcq.GetGranted())
	assert.Equal(t, benAcq.GetRefusedReason(), "control is held by Ana")
	assert.Equal(t, benAcq.GetSnapshot().GetLease().GetHolderId(), "op/ana")
	assert.Equal(t, benAcq.GetSnapshot().GetLease().GetHolderName(), "Ana")

	// Ben cannot issue commands while Ana holds the lease.
	benCmd, err := client.SendCommand(t.Context(), &SendCommandRequest{
		HolderId: "op/ben",
		Command:  RunCommandKind_RUN_COMMAND_KIND_ARM,
	})
	assert.NilError(t, err)
	assert.Assert(t, !benCmd.GetAccepted())
	assert.Equal(t, benCmd.GetRefusedReason(), "control is held by Ana")
	assert.Equal(t, benCmd.GetSnapshot().GetState(), TimelineRunState_TIMELINE_RUN_STATE_STOPPED)

	// Ana renews her lease cleanly, then releases once stopped so Ben can take it.
	clk.Advance(5 * time.Second)
	renew, err := client.AcquireControl(t.Context(), &AcquireControlRequest{
		HolderId:   "op/ana",
		HolderName: "Ana",
	})
	assert.NilError(t, err)
	assert.Assert(t, renew.GetGranted())
	assert.Equal(t, renew.GetSnapshot().GetLease().GetLeaseId(), anaLease.GetLeaseId())

	rel, err := client.ReleaseControl(t.Context(), &ReleaseControlRequest{
		HolderId: "op/ana",
		LeaseId:  anaLease.GetLeaseId(),
	})
	assert.NilError(t, err)
	assert.Assert(t, rel.GetReleased())
	assert.Equal(t, rel.GetSnapshot().GetLease().GetStatus(), ControlLeaseStatus_CONTROL_LEASE_STATUS_AVAILABLE)

	benTake, err := client.AcquireControl(t.Context(), &AcquireControlRequest{
		HolderId:   "op/ben",
		HolderName: "Ben",
	})
	assert.NilError(t, err)
	assert.Assert(t, benTake.GetGranted())
	assert.Equal(t, benTake.GetSnapshot().GetLease().GetHolderName(), "Ben")
}

// TestRunServiceLostLeaseStopsCommandsAndMarksOutputsUnknown verifies that
// losing the control lease stops live motion and commands, marks every tracked
// output unknown, refuses live arming until every output reports, and resumes
// once outputs confirm.
func TestRunServiceLostLeaseStopsCommandsAndMarksOutputsUnknown(t *testing.T) {
	// Acquire control as Ana and start live playback.
	clk := &fakeRunClock{now: time.Unix(1_700_000_000, 0)}
	svc := NewRunService(
		sampleServiceTimeline(),
		WithRunClock(clk.Now),
		WithLeaseTTL(5*time.Second),
	)
	client := serveRunServiceClient(t, svc)

	acq, err := client.AcquireControl(t.Context(), &AcquireControlRequest{
		HolderId:   "op/ana",
		HolderName: "Ana",
	})
	assert.NilError(t, err)
	leaseID := acq.GetSnapshot().GetLease().GetLeaseId()

	_, err = client.SendCommand(t.Context(), &SendCommandRequest{
		HolderId: "op/ana",
		LeaseId:  leaseID,
		Command:  RunCommandKind_RUN_COMMAND_KIND_ARM,
	})
	assert.NilError(t, err)
	playResp, err := client.SendCommand(t.Context(), &SendCommandRequest{
		HolderId: "op/ana",
		LeaseId:  leaseID,
		Command:  RunCommandKind_RUN_COMMAND_KIND_PLAY,
	})
	assert.NilError(t, err)
	assert.Assert(t, playResp.GetAccepted())
	assert.Assert(t, playResp.GetSnapshot().GetActuatorsMoving())

	// Expire the lease without renewal; commands stop and outputs turn unknown.
	clk.Advance(6 * time.Second)
	holdAfterLoss, err := client.SendCommand(t.Context(), &SendCommandRequest{
		HolderId: "op/ana",
		LeaseId:  leaseID,
		Command:  RunCommandKind_RUN_COMMAND_KIND_HOLD,
	})
	assert.NilError(t, err)
	assert.Assert(t, !holdAfterLoss.GetAccepted())

	lostSnap := holdAfterLoss.GetSnapshot()
	assert.Equal(t, lostSnap.GetState(), TimelineRunState_TIMELINE_RUN_STATE_STOPPED)
	assert.Assert(t, !lostSnap.GetActuatorsMoving())
	assert.Equal(t, lostSnap.GetLease().GetStatus(), ControlLeaseStatus_CONTROL_LEASE_STATUS_LOST)
	assert.Equal(t, lostSnap.GetLease().GetHolderId(), "")
	assert.Equal(t, lostSnap.GetLease().GetLastHolderName(), "Ana")
	assert.Assert(t, !lostSnap.GetOutputsKnown())
	assert.Equal(t, len(lostSnap.GetOutputs()), 2)
	for _, out := range lostSnap.GetOutputs() {
		assert.Equal(t, out.GetStatus(), OutputReportStatus_OUTPUT_REPORT_STATUS_UNKNOWN)
	}

	// Re-acquiring a fresh lease alone cannot arm while outputs are unknown.
	reAcq, err := client.AcquireControl(t.Context(), &AcquireControlRequest{
		HolderId:   "op/ben",
		HolderName: "Ben",
	})
	assert.NilError(t, err)
	assert.Assert(t, reAcq.GetGranted())
	benLeaseID := reAcq.GetSnapshot().GetLease().GetLeaseId()
	assert.Assert(t, !reAcq.GetSnapshot().GetOutputsKnown())

	armBlocked, err := client.SendCommand(t.Context(), &SendCommandRequest{
		HolderId: "op/ben",
		LeaseId:  benLeaseID,
		Command:  RunCommandKind_RUN_COMMAND_KIND_ARM,
	})
	assert.NilError(t, err)
	assert.Assert(t, !armBlocked.GetAccepted())
	assert.Equal(t, armBlocked.GetSnapshot().GetState(), TimelineRunState_TIMELINE_RUN_STATE_STOPPED)

	// Reporting only the first output keeps OutputsKnown false until all report.
	rep1, err := client.ReportOutput(t.Context(), &ReportOutputRequest{
		OutputId: "track/drone-a",
		Status:   OutputReportStatus_OUTPUT_REPORT_STATUS_STOPPED,
		Detail:   "Landed safely",
	})
	assert.NilError(t, err)
	assert.Assert(t, !rep1.GetSnapshot().GetOutputsKnown())

	// Reporting the remaining output clears unknown status and allows arming.
	rep2, err := client.ReportOutput(t.Context(), &ReportOutputRequest{
		OutputId: "track/lights",
		Status:   OutputReportStatus_OUTPUT_REPORT_STATUS_STOPPED,
		Detail:   "Blackout confirmed",
	})
	assert.NilError(t, err)
	assert.Assert(t, rep2.GetSnapshot().GetOutputsKnown())

	armOK, err := client.SendCommand(t.Context(), &SendCommandRequest{
		HolderId: "op/ben",
		LeaseId:  benLeaseID,
		Command:  RunCommandKind_RUN_COMMAND_KIND_ARM,
	})
	assert.NilError(t, err)
	assert.Assert(t, armOK.GetAccepted())
	assert.Equal(t, armOK.GetSnapshot().GetState(), TimelineRunState_TIMELINE_RUN_STATE_ARMED)
}

// TestRunServiceProactiveLeaseExpiryAndEStop verifies that RunDeadlines pushes
// a lost-lease update to active watchers without polling, and that E-stop from
// a non-holder latches immediately during a live run.
func TestRunServiceProactiveLeaseExpiryAndEStop(t *testing.T) {
	// Start the service with a real short TTL and deadline loop.
	svc := NewRunService(sampleServiceTimeline(), WithLeaseTTL(60*time.Millisecond))
	runCtx, cancelRun := context.WithCancel(t.Context())
	defer cancelRun()
	done := make(chan error, 1)
	go func() { done <- svc.RunDeadlines(runCtx) }()

	client := serveRunServiceClient(t, svc)
	watchCtx, cancelWatch := context.WithCancel(t.Context())
	defer cancelWatch()
	strm, err := client.WatchRunState(watchCtx, &WatchRunStateRequest{})
	assert.NilError(t, err)
	_, err = strm.Recv()
	assert.NilError(t, err)

	// Acquire control, arm, and verify non-holder E-stop latches immediately.
	acq, err := client.AcquireControl(t.Context(), &AcquireControlRequest{
		HolderId:   "op/ana",
		HolderName: "Ana",
		TtlMs:      200,
	})
	assert.NilError(t, err)
	leaseID := acq.GetSnapshot().GetLease().GetLeaseId()
	armResp, err := client.SendCommand(t.Context(), &SendCommandRequest{
		HolderId: "op/ana",
		LeaseId:  leaseID,
		Command:  RunCommandKind_RUN_COMMAND_KIND_ARM,
	})
	assert.NilError(t, err)
	assert.Assert(t, armResp.GetAccepted())

	estopResp, err := client.SendCommand(t.Context(), &SendCommandRequest{
		HolderId: "op/safety-button",
		Command:  RunCommandKind_RUN_COMMAND_KIND_ESTOP,
		Reason:   "Hardware button",
	})
	assert.NilError(t, err)
	assert.Assert(t, estopResp.GetAccepted())
	assert.Equal(t, estopResp.GetSnapshot().GetState(), TimelineRunState_TIMELINE_RUN_STATE_ESTOP)
	assert.Assert(t, estopResp.GetSnapshot().GetEstopLatched())

	// Wait for the watcher to receive the proactive lost-lease snapshot while
	// ESTOP remains latched and outputs become unknown.
	for {
		msg, recvErr := strm.Recv()
		assert.NilError(t, recvErr)
		snap := msg.GetSnapshot()
		if snap.GetLease().GetStatus() == ControlLeaseStatus_CONTROL_LEASE_STATUS_LOST {
			assert.Equal(t, snap.GetState(), TimelineRunState_TIMELINE_RUN_STATE_ESTOP)
			assert.Assert(t, snap.GetEstopLatched())
			assert.Assert(t, !snap.GetOutputsKnown())
			break
		}
	}

	cancelRun()
	assert.Assert(t, <-done != nil)
}

// TestRunServiceReportOutputUnknownHaltsLiveRun verifies that reporting an
// output as UNKNOWN during a live phase halts actuation immediately and blocks
// re-arming until that output reports confirmed or stopped.
func TestRunServiceReportOutputUnknownHaltsLiveRun(t *testing.T) {
	// Acquire control, arm, and start live playback.
	clk := &fakeRunClock{now: time.Unix(1_700_000_000, 0)}
	svc := NewRunService(
		sampleServiceTimeline(),
		WithRunClock(clk.Now),
		WithLeaseTTL(15*time.Second),
	)
	client := serveRunServiceClient(t, svc)

	acq, err := client.AcquireControl(t.Context(), &AcquireControlRequest{
		HolderId:   "op/ana",
		HolderName: "Ana",
	})
	assert.NilError(t, err)
	leaseID := acq.GetSnapshot().GetLease().GetLeaseId()

	_, err = client.SendCommand(t.Context(), &SendCommandRequest{
		HolderId: "op/ana",
		LeaseId:  leaseID,
		Command:  RunCommandKind_RUN_COMMAND_KIND_ARM,
	})
	assert.NilError(t, err)
	playResp, err := client.SendCommand(t.Context(), &SendCommandRequest{
		HolderId: "op/ana",
		LeaseId:  leaseID,
		Command:  RunCommandKind_RUN_COMMAND_KIND_PLAY,
	})
	assert.NilError(t, err)
	assert.Assert(t, playResp.GetSnapshot().GetActuatorsMoving())

	// Reporting an output UNKNOWN during RUNNING halts motion immediately.
	rep, err := client.ReportOutput(t.Context(), &ReportOutputRequest{
		OutputId: "track/drone-a",
		Status:   OutputReportStatus_OUTPUT_REPORT_STATUS_UNKNOWN,
		Detail:   "Telemetry lost",
	})
	assert.NilError(t, err)
	snap := rep.GetSnapshot()
	assert.Equal(t, snap.GetState(), TimelineRunState_TIMELINE_RUN_STATE_STOPPED)
	assert.Assert(t, !snap.GetActuatorsMoving())
	assert.Assert(t, !snap.GetPlayheadRunning())
	assert.Assert(t, !snap.GetOutputsKnown())

	// Arming stays refused until the unknown output reports safe.
	armRefused, err := client.SendCommand(t.Context(), &SendCommandRequest{
		HolderId: "op/ana",
		LeaseId:  leaseID,
		Command:  RunCommandKind_RUN_COMMAND_KIND_ARM,
	})
	assert.NilError(t, err)
	assert.Assert(t, !armRefused.GetAccepted())

	confirmed, err := client.ReportOutput(t.Context(), &ReportOutputRequest{
		OutputId: "track/drone-a",
		Status:   OutputReportStatus_OUTPUT_REPORT_STATUS_STOPPED,
		Detail:   "Safe on deck",
	})
	assert.NilError(t, err)
	assert.Assert(t, confirmed.GetSnapshot().GetOutputsKnown())

	armOK, err := client.SendCommand(t.Context(), &SendCommandRequest{
		HolderId: "op/ana",
		LeaseId:  leaseID,
		Command:  RunCommandKind_RUN_COMMAND_KIND_ARM,
	})
	assert.NilError(t, err)
	assert.Assert(t, armOK.GetAccepted())
}

// TestRunServiceClockSyncReflectsAdvancingLivePlayhead verifies that serving
// track/clock probes from RunService.ClockSnapshot reports live advancing
// TimelineNs, WAIT_OPERATOR gate holds, and lease-expiry stops.
func TestRunServiceClockSyncReflectsAdvancingLivePlayhead(t *testing.T) {
	// Start the service and wire ServeClockSyncStreamWithSnapshot over net.Pipe.
	clk := &fakeRunClock{now: time.Unix(1_700_000_000, 0)}
	svc := NewRunService(
		sampleServiceTimeline(),
		WithRunClock(clk.Now),
		WithLeaseTTL(10*time.Second),
	)
	client := serveRunServiceClient(t, svc)

	srvConn, cliConn := net.Pipe()
	defer cliConn.Close()
	srvCtx, cancelSrv := context.WithCancel(t.Context())
	defer cancelSrv()
	srvDone := make(chan error, 1)
	go func() {
		defer srvConn.Close()
		srvDone <- ServeClockSyncStreamWithSnapshot(srvCtx, srvConn, svc.ClockSnapshot, nil)
	}()

	// Acquire control, arm, start playback, and probe clock at t=+1.5s.
	acq, err := client.AcquireControl(t.Context(), &AcquireControlRequest{
		HolderId:   "op/ana",
		HolderName: "Ana",
	})
	assert.NilError(t, err)
	leaseID := acq.GetSnapshot().GetLease().GetLeaseId()
	_, err = client.SendCommand(t.Context(), &SendCommandRequest{
		HolderId: "op/ana",
		LeaseId:  leaseID,
		Command:  RunCommandKind_RUN_COMMAND_KIND_ARM,
	})
	assert.NilError(t, err)
	_, err = client.SendCommand(t.Context(), &SendCommandRequest{
		HolderId: "op/ana",
		LeaseId:  leaseID,
		Command:  RunCommandKind_RUN_COMMAND_KIND_PLAY,
	})
	assert.NilError(t, err)

	clk.Advance(1500 * time.Millisecond)
	s1, err := ProbeClockSync(cliConn, 1, nil)
	assert.NilError(t, err)
	assert.Equal(t, s1.RunState, TimelineRunState_TIMELINE_RUN_STATE_RUNNING)
	assert.Equal(t, s1.TimelineNs, uint64(1_500_000_000))

	// Advance past the 4s WAIT_OPERATOR gate and verify HOLDING with segment ID.
	clk.Advance(3 * time.Second)
	s2, err := ProbeClockSync(cliConn, 2, nil)
	assert.NilError(t, err)
	assert.Equal(t, s2.RunState, TimelineRunState_TIMELINE_RUN_STATE_HOLDING)
	assert.Equal(t, s2.TimelineNs, uint64(4_000_000_000))
	assert.Equal(t, s2.HoldingSegmentID, "seg/dancers")

	// Advance past the 10s lease TTL and verify clock sync reports STOPPED.
	clk.Advance(6 * time.Second)
	s3, err := ProbeClockSync(cliConn, 3, nil)
	assert.NilError(t, err)
	assert.Equal(t, s3.RunState, TimelineRunState_TIMELINE_RUN_STATE_STOPPED)
	assert.Equal(t, s3.TimelineNs, uint64(0))

	_ = cliConn.Close()
	assert.NilError(t, <-srvDone)
}

// TestRunServiceReplayAndSimulationNeverReachOutputs verifies Iteration 3:
// scrubbing, looping, editing, simulation, and replay send zero calls to fake
// outputs, while an armed run sends live commands only to the named outputs.
func TestRunServiceReplayAndSimulationNeverReachOutputs(t *testing.T) {
	// Register three fake outputs: two authored tracks and one unnamed extra output.
	clk := &fakeRunClock{now: time.Unix(1_700_000_000, 0)}
	tl := sampleServiceTimeline()
	droneOut := newFakeOutput()
	lightsOut := newFakeOutput()
	pyroOut := newFakeOutput()
	svc := NewRunService(
		tl,
		WithRunClock(clk.Now),
		WithLeaseTTL(30*time.Second),
		WithOutput("track/drone-a", droneOut),
		WithOutput("track/lights", lightsOut),
		WithOutput("track/pyro", pyroOut),
	)
	client := serveRunServiceClient(t, svc)

	// Acquire control so Ana can scrub, loop, edit, simulate, and replay.
	acq, err := client.AcquireControl(t.Context(), &AcquireControlRequest{
		HolderId:   "op/ana",
		HolderName: "Ana",
	})
	assert.NilError(t, err)
	leaseID := acq.GetSnapshot().GetLease().GetLeaseId()

	// Scrub while stopped and edit the Timeline; verify zero output calls.
	seekResp, err := client.SendCommand(t.Context(), &SendCommandRequest{
		HolderId:   "op/ana",
		LeaseId:    leaseID,
		Command:    RunCommandKind_RUN_COMMAND_KIND_SEEK,
		TimelineNs: 2_000_000_000,
	})
	assert.NilError(t, err)
	assert.Assert(t, seekResp.GetAccepted())
	edited := tl.CloneVT()
	edited.Name = "Live Show Edited"
	svc.UpdateTimeline(edited)
	assert.Equal(t, droneOut.TotalCalls(), 0)
	assert.Equal(t, lightsOut.TotalCalls(), 0)
	assert.Equal(t, pyroOut.TotalCalls(), 0)

	// Configure a preview loop, simulate across wrap-arounds, scrub, and stop.
	loopResp, err := client.SendCommand(t.Context(), &SendCommandRequest{
		HolderId:    "op/ana",
		LeaseId:     leaseID,
		Command:     RunCommandKind_RUN_COMMAND_KIND_SET_LOOP,
		LoopEnabled: true,
		LoopStartNs: 1_000_000_000,
		LoopEndNs:   3_000_000_000,
	})
	assert.NilError(t, err)
	assert.Assert(t, loopResp.GetAccepted())

	simResp, err := client.SendCommand(t.Context(), &SendCommandRequest{
		HolderId: "op/ana",
		LeaseId:  leaseID,
		Command:  RunCommandKind_RUN_COMMAND_KIND_SIMULATE,
	})
	assert.NilError(t, err)
	assert.Assert(t, simResp.GetAccepted())
	assert.Equal(t, simResp.GetSnapshot().GetTimelineNs(), uint64(1_000_000_000))

	// Advance past two loop cycles and edit during simulation; outputs stay untouched.
	clk.Advance(4500 * time.Millisecond)
	assert.Assert(t, svc.CheckDeadlines())
	loopSnap := svc.Snapshot()
	assert.Equal(t, loopSnap.GetState(), TimelineRunState_TIMELINE_RUN_STATE_SIMULATING)
	assert.Equal(t, loopSnap.GetTimelineNs(), uint64(1_500_000_000))
	edited.Name = "Live Show Edited During Sim"
	svc.UpdateTimeline(edited)
	assert.Equal(t, droneOut.TotalCalls(), 0)
	assert.Equal(t, lightsOut.TotalCalls(), 0)
	assert.Equal(t, pyroOut.TotalCalls(), 0)

	// Enter recording replay, loop past the gate offset, scrub, and stop replay.
	replayResp, err := client.SendCommand(t.Context(), &SendCommandRequest{
		HolderId:    "op/ana",
		LeaseId:     leaseID,
		Command:     RunCommandKind_RUN_COMMAND_KIND_REPLAY,
		TimelineNs:  3_500_000_000,
		LoopEnabled: true,
		LoopStartNs: 3_000_000_000,
		LoopEndNs:   6_000_000_000,
	})
	assert.NilError(t, err)
	assert.Assert(t, replayResp.GetAccepted())
	assert.Assert(t, replayResp.GetSnapshot().GetReplayMode())
	assert.Assert(t, !replayResp.GetSnapshot().GetActuatorsMoving())

	clk.Advance(3 * time.Second)
	assert.Assert(t, svc.CheckDeadlines())
	assert.Equal(t, svc.Snapshot().GetTimelineNs(), uint64(3_500_000_000))
	_, err = client.SendCommand(t.Context(), &SendCommandRequest{
		HolderId:   "op/ana",
		LeaseId:    leaseID,
		Command:    RunCommandKind_RUN_COMMAND_KIND_SEEK,
		TimelineNs: 5_000_000_000,
	})
	assert.NilError(t, err)
	stopReplay, err := client.SendCommand(t.Context(), &SendCommandRequest{
		HolderId: "op/ana",
		LeaseId:  leaseID,
		Command:  RunCommandKind_RUN_COMMAND_KIND_STOP,
	})
	assert.NilError(t, err)
	assert.Assert(t, stopReplay.GetAccepted())
	assert.Equal(t, droneOut.TotalCalls(), 0)
	assert.Equal(t, lightsOut.TotalCalls(), 0)
	assert.Equal(t, pyroOut.TotalCalls(), 0)

	// Arm ONLY track/drone-a, play, hold, go, and stop: lights and pyro get zero calls.
	armResp, err := client.SendCommand(t.Context(), &SendCommandRequest{
		HolderId:  "op/ana",
		LeaseId:   leaseID,
		Command:   RunCommandKind_RUN_COMMAND_KIND_ARM,
		OutputIds: []string{"track/drone-a"},
	})
	assert.NilError(t, err)
	assert.Assert(t, armResp.GetAccepted())
	assert.DeepEqual(t, armResp.GetSnapshot().GetArmedOutputIds(), []string{"track/drone-a"})

	_, err = client.SendCommand(t.Context(), &SendCommandRequest{
		HolderId: "op/ana",
		LeaseId:  leaseID,
		Command:  RunCommandKind_RUN_COMMAND_KIND_PLAY,
	})
	assert.NilError(t, err)
	_, err = client.SendCommand(t.Context(), &SendCommandRequest{
		HolderId:  "op/ana",
		LeaseId:   leaseID,
		Command:   RunCommandKind_RUN_COMMAND_KIND_HOLD,
		GateLabel: "Check stage",
	})
	assert.NilError(t, err)
	_, err = client.SendCommand(t.Context(), &SendCommandRequest{
		HolderId: "op/ana",
		LeaseId:  leaseID,
		Command:  RunCommandKind_RUN_COMMAND_KIND_GO,
	})
	assert.NilError(t, err)
	_, err = client.SendCommand(t.Context(), &SendCommandRequest{
		HolderId: "op/ana",
		LeaseId:  leaseID,
		Command:  RunCommandKind_RUN_COMMAND_KIND_STOP,
	})
	assert.NilError(t, err)

	// Confirm only the named output received Arm/Play/Hold/Play/Stop commands.
	assert.DeepEqual(t, droneOut.LiveKinds(), []OutputCommandKind{
		OutputCommandArm,
		OutputCommandPlay,
		OutputCommandHold,
		OutputCommandPlay,
	})
	assert.Equal(t, len(droneOut.StopCommands()), 1)
	assert.Equal(t, lightsOut.TotalCalls(), 0)
	assert.Equal(t, pyroOut.TotalCalls(), 0)
}

// TestRunServiceStopWithSilentOutputRequiresReadinessCheckBeforeRearm verifies
// Iteration 4: when one fake output confirms stop and one stays silent, the run
// shows one stopped and one unknown, and rearming is refused until readiness is
// checked again and succeeds.
func TestRunServiceStopWithSilentOutputRequiresReadinessCheckBeforeRearm(t *testing.T) {
	// Configure Drone A to confirm stops and Lights to stay silent on stop.
	clk := &fakeRunClock{now: time.Unix(1_700_000_000, 0)}
	droneOut := newFakeOutput()
	lightsOut := newFakeOutput()
	lightsOut.SetConfirmStop(false, "")
	lightsOut.SetReady(false, "")

	svc := NewRunService(
		sampleServiceTimeline(),
		WithRunClock(clk.Now),
		WithLeaseTTL(30*time.Second),
		WithOutput("track/drone-a", droneOut),
		WithOutput("track/lights", lightsOut),
	)
	client := serveRunServiceClient(t, svc)

	// Acquire control, arm both outputs, play live, and issue Stop.
	acq, err := client.AcquireControl(t.Context(), &AcquireControlRequest{
		HolderId:   "op/ana",
		HolderName: "Ana",
	})
	assert.NilError(t, err)
	leaseID := acq.GetSnapshot().GetLease().GetLeaseId()

	armResp, err := client.SendCommand(t.Context(), &SendCommandRequest{
		HolderId: "op/ana",
		LeaseId:  leaseID,
		Command:  RunCommandKind_RUN_COMMAND_KIND_ARM,
	})
	assert.NilError(t, err)
	assert.Assert(t, armResp.GetAccepted())

	_, err = client.SendCommand(t.Context(), &SendCommandRequest{
		HolderId: "op/ana",
		LeaseId:  leaseID,
		Command:  RunCommandKind_RUN_COMMAND_KIND_PLAY,
	})
	assert.NilError(t, err)

	stopResp, err := client.SendCommand(t.Context(), &SendCommandRequest{
		HolderId: "op/ana",
		LeaseId:  leaseID,
		Command:  RunCommandKind_RUN_COMMAND_KIND_STOP,
	})
	assert.NilError(t, err)
	assert.Assert(t, stopResp.GetAccepted())

	// Verify the run shows Drone A stopped, Lights unknown, and readiness required.
	snap := stopResp.GetSnapshot()
	assert.Equal(t, snap.GetState(), TimelineRunState_TIMELINE_RUN_STATE_STOPPED)
	assert.Assert(t, !snap.GetActuatorsMoving())
	assert.Assert(t, !snap.GetOutputsKnown())
	assert.Assert(t, snap.GetReadinessRequired())
	byID := make(map[string]OutputReportStatus, len(snap.GetOutputs()))
	for _, out := range snap.GetOutputs() {
		byID[out.GetOutputId()] = out.GetStatus()
	}
	assert.Equal(t, byID["track/drone-a"], OutputReportStatus_OUTPUT_REPORT_STATUS_STOPPED)
	assert.Equal(t, byID["track/lights"], OutputReportStatus_OUTPUT_REPORT_STATUS_UNKNOWN)

	// Rearming is refused and sends zero new Arm calls while Lights stays silent.
	droneCallsBefore := droneOut.LiveAndStopCalls()
	lightsCallsBefore := lightsOut.LiveAndStopCalls()
	rearmRefused, err := client.SendCommand(t.Context(), &SendCommandRequest{
		HolderId: "op/ana",
		LeaseId:  leaseID,
		Command:  RunCommandKind_RUN_COMMAND_KIND_ARM,
	})
	assert.NilError(t, err)
	assert.Assert(t, !rearmRefused.GetAccepted())
	assert.Equal(t, droneOut.LiveAndStopCalls(), droneCallsBefore)
	assert.Equal(t, lightsOut.LiveAndStopCalls(), lightsCallsBefore)

	// Checking readiness while Lights is still silent keeps rearming refused.
	checkFail, err := client.CheckReadiness(t.Context(), &CheckReadinessRequest{
		HolderId: "op/ana",
		LeaseId:  leaseID,
	})
	assert.NilError(t, err)
	assert.Assert(t, !checkFail.GetReady())
	assert.Assert(t, checkFail.GetSnapshot().GetReadinessRequired())

	// Even after Lights recovers in hardware, rearming stays refused until checked.
	lightsOut.SetReady(true, "Lights ready")
	lightsOut.SetConfirmStop(true, "Lights stopped")
	stillRefused, err := client.SendCommand(t.Context(), &SendCommandRequest{
		HolderId: "op/ana",
		LeaseId:  leaseID,
		Command:  RunCommandKind_RUN_COMMAND_KIND_ARM,
	})
	assert.NilError(t, err)
	assert.Assert(t, !stillRefused.GetAccepted())

	// Once CheckReadiness confirms both outputs ready, rearming succeeds cleanly.
	checkOK, err := client.CheckReadiness(t.Context(), &CheckReadinessRequest{
		HolderId: "op/ana",
		LeaseId:  leaseID,
	})
	assert.NilError(t, err)
	assert.Assert(t, checkOK.GetReady())
	assert.Assert(t, checkOK.GetSnapshot().GetOutputsKnown())
	assert.Assert(t, !checkOK.GetSnapshot().GetReadinessRequired())

	rearmOK, err := client.SendCommand(t.Context(), &SendCommandRequest{
		HolderId: "op/ana",
		LeaseId:  leaseID,
		Command:  RunCommandKind_RUN_COMMAND_KIND_ARM,
	})
	assert.NilError(t, err)
	assert.Assert(t, rearmOK.GetAccepted())
	assert.Equal(t, rearmOK.GetSnapshot().GetState(), TimelineRunState_TIMELINE_RUN_STATE_ARMED)
}

// TestRunServiceRestartPreservesHoldAndDisarmsLiveRun verifies Iteration 5 at
// the RunService checkpoint level: restarting during HOLDING keeps the hold
// intact with its HoldingSegmentId, while restarting during RUNNING or ARMED
// returns disarmed (STOPPED) with zero unconfirmed live motion.
func TestRunServiceRestartPreservesHoldAndDisarmsLiveRun(t *testing.T) {
	// Start service 1 with a durable MemoryCheckpointStore and advance to a gate hold.
	clk := &fakeRunClock{now: time.Unix(1_700_000_000, 0)}
	store := NewMemoryCheckpointStore()
	svc1 := NewRunService(
		sampleServiceTimeline(),
		WithRunClock(clk.Now),
		WithLeaseTTL(30*time.Second),
		WithCheckpointStore(store),
	)
	c1 := serveRunServiceClient(t, svc1)

	acq1, err := c1.AcquireControl(t.Context(), &AcquireControlRequest{
		HolderId:   "op/ana",
		HolderName: "Ana",
	})
	assert.NilError(t, err)
	lease1 := acq1.GetSnapshot().GetLease().GetLeaseId()

	_, err = c1.SendCommand(t.Context(), &SendCommandRequest{
		HolderId: "op/ana",
		LeaseId:  lease1,
		Command:  RunCommandKind_RUN_COMMAND_KIND_ARM,
	})
	assert.NilError(t, err)
	_, err = c1.SendCommand(t.Context(), &SendCommandRequest{
		HolderId: "op/ana",
		LeaseId:  lease1,
		Command:  RunCommandKind_RUN_COMMAND_KIND_PLAY,
	})
	assert.NilError(t, err)
	clk.Advance(4500 * time.Millisecond)
	assert.Assert(t, svc1.CheckDeadlines())
	assert.Equal(t, svc1.Snapshot().GetState(), TimelineRunState_TIMELINE_RUN_STATE_HOLDING)
	assert.Equal(t, svc1.Snapshot().GetHoldingSegmentId(), "seg/dancers")

	// Restart into service 2 during HOLDING: the hold is still a hold with zero motion.
	clk.Advance(60 * time.Second)
	holdOut := newFakeOutput()
	svc2 := NewRunService(
		sampleServiceTimeline(),
		WithRunClock(clk.Now),
		WithLeaseTTL(30*time.Second),
		WithCheckpointStore(store),
		WithOutput("track/drone-a", holdOut),
	)
	assert.NilError(t, svc2.Recover(t.Context()))
	holdSnap := svc2.Snapshot()
	assert.Equal(t, holdSnap.GetState(), TimelineRunState_TIMELINE_RUN_STATE_HOLDING)
	assert.Equal(t, holdSnap.GetHoldingSegmentId(), "seg/dancers")
	assert.Equal(t, holdSnap.GetHoldingGateLabel(), "Cue dancers")
	assert.Equal(t, holdSnap.GetTimelineNs(), uint64(4_000_000_000))
	assert.Assert(t, !holdSnap.GetActuatorsMoving())
	assert.Equal(t, holdSnap.GetLease().GetStatus(), ControlLeaseStatus_CONTROL_LEASE_STATUS_AVAILABLE)
	assert.Equal(t, holdOut.TotalCalls(), 0)

	// Resume from the recovered hold after acquiring a fresh lease, then restart while RUNNING.
	c2 := serveRunServiceClient(t, svc2)
	acq2, err := c2.AcquireControl(t.Context(), &AcquireControlRequest{
		HolderId:   "op/ben",
		HolderName: "Ben",
	})
	assert.NilError(t, err)
	lease2 := acq2.GetSnapshot().GetLease().GetLeaseId()
	goResp, err := c2.SendCommand(t.Context(), &SendCommandRequest{
		HolderId:      "op/ben",
		LeaseId:       lease2,
		Command:       RunCommandKind_RUN_COMMAND_KIND_GO,
		GateSegmentId: "seg/dancers",
	})
	assert.NilError(t, err)
	assert.Assert(t, goResp.GetAccepted())
	assert.Equal(t, goResp.GetSnapshot().GetState(), TimelineRunState_TIMELINE_RUN_STATE_RUNNING)

	// Restart into service 3 during RUNNING: returns disarmed with zero output calls.
	restartOut := newFakeOutput()
	svc3 := NewRunService(
		sampleServiceTimeline(),
		WithRunClock(clk.Now),
		WithLeaseTTL(30*time.Second),
		WithCheckpointStore(store),
		WithOutput("track/drone-a", restartOut),
		WithOutput("track/lights", newFakeOutput()),
	)
	assert.NilError(t, svc3.Recover(t.Context()))
	runSnap := svc3.Snapshot()
	assert.Equal(t, runSnap.GetState(), TimelineRunState_TIMELINE_RUN_STATE_STOPPED)
	assert.Assert(t, !runSnap.GetBoundsLoaded())
	assert.Assert(t, !runSnap.GetActuatorsMoving())
	assert.Assert(t, !runSnap.GetOutputsKnown())
	assert.Assert(t, runSnap.GetReadinessRequired())
	assert.Equal(t, restartOut.TotalCalls(), 0)

	// Verify rearming after a live-run restart stays refused until readiness is checked.
	c3 := serveRunServiceClient(t, svc3)
	acq3, err := c3.AcquireControl(t.Context(), &AcquireControlRequest{
		HolderId:   "op/ben",
		HolderName: "Ben",
	})
	assert.NilError(t, err)
	lease3 := acq3.GetSnapshot().GetLease().GetLeaseId()
	refused, err := c3.SendCommand(t.Context(), &SendCommandRequest{
		HolderId: "op/ben",
		LeaseId:  lease3,
		Command:  RunCommandKind_RUN_COMMAND_KIND_ARM,
	})
	assert.NilError(t, err)
	assert.Assert(t, !refused.GetAccepted())

	readyResp, err := c3.CheckReadiness(t.Context(), &CheckReadinessRequest{
		HolderId: "op/ben",
		LeaseId:  lease3,
	})
	assert.NilError(t, err)
	assert.Assert(t, readyResp.GetReady())
	armAfterCheck, err := c3.SendCommand(t.Context(), &SendCommandRequest{
		HolderId: "op/ben",
		LeaseId:  lease3,
		Command:  RunCommandKind_RUN_COMMAND_KIND_ARM,
	})
	assert.NilError(t, err)
	assert.Assert(t, armAfterCheck.GetAccepted())

	// Restart into service 4 during ARMED: also returns disarmed.
	svc4 := NewRunService(
		sampleServiceTimeline(),
		WithRunClock(clk.Now),
		WithLeaseTTL(30*time.Second),
		WithCheckpointStore(store),
	)
	assert.NilError(t, svc4.Recover(t.Context()))
	armedSnap := svc4.Snapshot()
	assert.Equal(t, armedSnap.GetState(), TimelineRunState_TIMELINE_RUN_STATE_STOPPED)
	assert.Assert(t, !armedSnap.GetBoundsLoaded())
	assert.Assert(t, armedSnap.GetReadinessRequired())
}

// TestRunServiceConcurrentPlayDuringFailingArm verifies that a failing ARM
// never exposes a transient ARMED state to concurrent PLAY callers or readers,
// rolls back already-armed outputs, sends zero PLAY commands, and leaves the
// durable checkpoint STOPPED with ReadinessRequired set.
func TestRunServiceConcurrentPlayDuringFailingArm(t *testing.T) {
	// Configure output 1 to pause mid-arm and output 2 to reject arming.
	clk := &fakeRunClock{now: time.Unix(1_700_000_000, 0)}
	store := NewMemoryCheckpointStore()
	droneOut := newFakeOutput()
	lightsOut := newFakeOutput()
	lightsOut.SetArmError(context.DeadlineExceeded)
	armEntered := make(chan struct{})
	releaseArm := make(chan struct{})
	droneOut.SetOnArm(func(_ context.Context) {
		close(armEntered)
		<-releaseArm
	})

	svc := NewRunService(
		sampleServiceTimeline(),
		WithRunClock(clk.Now),
		WithLeaseTTL(30*time.Second),
		WithCheckpointStore(store),
		WithOutput("track/drone-a", droneOut),
		WithOutput("track/lights", lightsOut),
	)
	client := serveRunServiceClient(t, svc)

	acq, err := client.AcquireControl(t.Context(), &AcquireControlRequest{
		HolderId:   "op/ana",
		HolderName: "Ana",
	})
	assert.NilError(t, err)
	leaseID := acq.GetSnapshot().GetLease().GetLeaseId()

	// Start ARM in the background and wait until output 1 is mid-arm.
	armDone := make(chan *SendCommandResponse, 1)
	go func() {
		resp, armErr := svc.SendCommand(t.Context(), &SendCommandRequest{
			HolderId: "op/ana",
			LeaseId:  leaseID,
			Command:  RunCommandKind_RUN_COMMAND_KIND_ARM,
		})
		assert.NilError(t, armErr)
		armDone <- resp
	}()
	<-armEntered

	// Verify state is still STOPPED while arming is in flight, then launch PLAY.
	assert.Equal(t, svc.Snapshot().GetState(), TimelineRunState_TIMELINE_RUN_STATE_STOPPED)
	playDone := make(chan *SendCommandResponse, 1)
	go func() {
		resp, playErr := svc.SendCommand(t.Context(), &SendCommandRequest{
			HolderId: "op/ana",
			LeaseId:  leaseID,
			Command:  RunCommandKind_RUN_COMMAND_KIND_PLAY,
		})
		assert.NilError(t, playErr)
		playDone <- resp
	}()

	// Release output 1 so output 2 fails arming and triggers rollback.
	close(releaseArm)
	armResp := <-armDone
	playResp := <-playDone

	// Confirm both ARM and PLAY were refused, zero PLAY reached outputs, and checkpoint is STOPPED.
	assert.Assert(t, !armResp.GetAccepted())
	assert.Assert(t, !playResp.GetAccepted())
	assert.Equal(t, svc.Snapshot().GetState(), TimelineRunState_TIMELINE_RUN_STATE_STOPPED)
	assert.Assert(t, svc.Snapshot().GetReadinessRequired())
	assert.DeepEqual(t, droneOut.LiveKinds(), []OutputCommandKind{OutputCommandArm})
	assert.Equal(t, len(droneOut.StopCommands()), 1)
	assert.DeepEqual(t, lightsOut.LiveKinds(), []OutputCommandKind{OutputCommandArm})

	cp, err := store.LoadCheckpoint(t.Context())
	assert.NilError(t, err)
	assert.Equal(t, cp.GetState(), TimelineRunState_TIMELINE_RUN_STATE_STOPPED)
	assert.Assert(t, cp.GetReadinessRequired())
}

// TestRunServiceCanceledCallerContextStillStopsOutputsAndPersistsCheckpoint
// verifies that canceling a caller's context on STOP/ESTOP or canceling a
// viewer's WatchRunState stream context during a deadline stop never skips
// physical StopOutput delivery, stop outcome tracking, or checkpoint writes.
func TestRunServiceCanceledCallerContextStillStopsOutputsAndPersistsCheckpoint(t *testing.T) {
	// Set up two outputs (one confirming, one silent) and a checkpoint store.
	clk := &fakeRunClock{now: time.Unix(1_700_000_000, 0)}
	store := NewMemoryCheckpointStore()
	droneOut := newFakeOutput()
	lightsOut := newFakeOutput()
	lightsOut.SetConfirmStop(false, "")
	lightsOut.SetReady(true, "Ready")

	svc := NewRunService(
		sampleServiceTimeline(),
		WithRunClock(clk.Now),
		WithLeaseTTL(30*time.Second),
		WithCheckpointStore(store),
		WithOutput("track/drone-a", droneOut),
		WithOutput("track/lights", lightsOut),
	)

	acq, err := svc.AcquireControl(t.Context(), &AcquireControlRequest{
		HolderId:   "op/ana",
		HolderName: "Ana",
	})
	assert.NilError(t, err)
	leaseID := acq.GetSnapshot().GetLease().GetLeaseId()

	_, err = svc.SendCommand(t.Context(), &SendCommandRequest{
		HolderId: "op/ana",
		LeaseId:  leaseID,
		Command:  RunCommandKind_RUN_COMMAND_KIND_ARM,
	})
	assert.NilError(t, err)
	_, err = svc.SendCommand(t.Context(), &SendCommandRequest{
		HolderId: "op/ana",
		LeaseId:  leaseID,
		Command:  RunCommandKind_RUN_COMMAND_KIND_PLAY,
	})
	assert.NilError(t, err)

	// Issue STOP with an already-canceled caller context; both outputs must still stop.
	canceledCtx, cancel := context.WithCancel(t.Context())
	cancel()
	stopResp, err := svc.SendCommand(canceledCtx, &SendCommandRequest{
		HolderId: "op/ana",
		LeaseId:  leaseID,
		Command:  RunCommandKind_RUN_COMMAND_KIND_STOP,
	})
	assert.NilError(t, err)
	assert.Assert(t, stopResp.GetAccepted())
	assert.Equal(t, len(droneOut.StopCommands()), 1)
	assert.Equal(t, len(lightsOut.StopCommands()), 1)
	assert.Assert(t, !stopResp.GetSnapshot().GetOutputsKnown())
	assert.Assert(t, stopResp.GetSnapshot().GetReadinessRequired())

	cp, err := store.LoadCheckpoint(t.Context())
	assert.NilError(t, err)
	assert.Equal(t, cp.GetState(), TimelineRunState_TIMELINE_RUN_STATE_STOPPED)
	assert.Assert(t, cp.GetReadinessRequired())

	// Clear readiness, arm, play, and trigger ESTOP with an already-canceled context.
	readyResp, err := svc.CheckReadiness(t.Context(), &CheckReadinessRequest{
		HolderId: "op/ana",
		LeaseId:  leaseID,
	})
	assert.NilError(t, err)
	assert.Assert(t, readyResp.GetReady())
	lightsOut.SetConfirmStop(true, "E-stopped")
	_, err = svc.SendCommand(t.Context(), &SendCommandRequest{
		HolderId: "op/ana",
		LeaseId:  leaseID,
		Command:  RunCommandKind_RUN_COMMAND_KIND_ARM,
	})
	assert.NilError(t, err)
	_, err = svc.SendCommand(t.Context(), &SendCommandRequest{
		HolderId: "op/ana",
		LeaseId:  leaseID,
		Command:  RunCommandKind_RUN_COMMAND_KIND_PLAY,
	})
	assert.NilError(t, err)

	estopResp, err := svc.SendCommand(canceledCtx, &SendCommandRequest{
		HolderId: "op/ben",
		Command:  RunCommandKind_RUN_COMMAND_KIND_ESTOP,
		Reason:   "Hardware button",
	})
	assert.NilError(t, err)
	assert.Assert(t, estopResp.GetAccepted())
	assert.Equal(t, len(droneOut.StopCommands()), 2)
	assert.Equal(t, len(lightsOut.StopCommands()), 2)
	cpEstop, err := store.LoadCheckpoint(t.Context())
	assert.NilError(t, err)
	assert.Equal(t, cpEstop.GetState(), TimelineRunState_TIMELINE_RUN_STATE_ESTOP)

	// Clear E-stop, play again, and verify a viewer canceling WatchRunState
	// during a lease-expiry deadline does not interrupt StopOutput or checkpoint.
	_, err = svc.SendCommand(t.Context(), &SendCommandRequest{
		HolderId: "op/ana",
		LeaseId:  leaseID,
		Command:  RunCommandKind_RUN_COMMAND_KIND_CLEAR_ESTOP,
	})
	assert.NilError(t, err)
	_, err = svc.SendCommand(t.Context(), &SendCommandRequest{
		HolderId: "op/ana",
		LeaseId:  leaseID,
		Command:  RunCommandKind_RUN_COMMAND_KIND_ARM,
	})
	assert.NilError(t, err)
	_, err = svc.SendCommand(t.Context(), &SendCommandRequest{
		HolderId: "op/ana",
		LeaseId:  leaseID,
		Command:  RunCommandKind_RUN_COMMAND_KIND_PLAY,
	})
	assert.NilError(t, err)

	watchCtx, cancelWatch := context.WithCancel(t.Context())
	stopCtxWasLive := make(chan bool, 1)
	droneOut.SetOnStop(func(ctx context.Context) {
		cancelWatch()
		stopCtxWasLive <- ctx.Err() == nil
	})
	client := serveRunServiceClient(t, svc)
	clk.Advance(35 * time.Second)
	strm, err := client.WatchRunState(watchCtx, &WatchRunStateRequest{})
	assert.NilError(t, err)
	_, _ = strm.Recv()
	assert.Assert(t, <-stopCtxWasLive)
	assert.Equal(t, len(droneOut.StopCommands()), 3)
	assert.Equal(t, len(lightsOut.StopCommands()), 3)
	cpDeadline, err := store.LoadCheckpoint(t.Context())
	assert.NilError(t, err)
	assert.Equal(t, cpDeadline.GetState(), TimelineRunState_TIMELINE_RUN_STATE_STOPPED)
}

// TestRunServiceRejectedReplayInvalidLoopKeepsStoppedState verifies Finding 2:
// sending REPLAY with invalid loop bounds is refused without mutating run state
// from STOPPED to SIMULATING.
func TestRunServiceRejectedReplayInvalidLoopKeepsStoppedState(t *testing.T) {
	// Acquire control in STOPPED state.
	clk := &fakeRunClock{now: time.Unix(1_700_000_000, 0)}
	svc := NewRunService(
		sampleServiceTimeline(),
		WithRunClock(clk.Now),
		WithLeaseTTL(30*time.Second),
	)
	client := serveRunServiceClient(t, svc)

	acq, err := client.AcquireControl(t.Context(), &AcquireControlRequest{
		HolderId:   "op/ana",
		HolderName: "Ana",
	})
	assert.NilError(t, err)
	leaseID := acq.GetSnapshot().GetLease().GetLeaseId()

	// Send REPLAY with loop_end_ns < loop_start_ns; must refuse and keep STOPPED.
	badOrder, err := client.SendCommand(t.Context(), &SendCommandRequest{
		HolderId:    "op/ana",
		LeaseId:     leaseID,
		Command:     RunCommandKind_RUN_COMMAND_KIND_REPLAY,
		LoopEnabled: true,
		LoopStartNs: 5_000_000_000,
		LoopEndNs:   2_000_000_000,
	})
	assert.NilError(t, err)
	assert.Assert(t, !badOrder.GetAccepted())
	assert.Equal(t, badOrder.GetSnapshot().GetState(), TimelineRunState_TIMELINE_RUN_STATE_STOPPED)
	assert.Equal(t, svc.Run().State(), TimelineRunState_TIMELINE_RUN_STATE_STOPPED)
	assert.Assert(t, !badOrder.GetSnapshot().GetReplayMode())
	assert.Assert(t, !badOrder.GetSnapshot().GetLoopEnabled())

	// Send REPLAY with loop_end_ns == loop_start_ns; must also refuse and keep STOPPED.
	zeroSpan, err := client.SendCommand(t.Context(), &SendCommandRequest{
		HolderId:    "op/ana",
		LeaseId:     leaseID,
		Command:     RunCommandKind_RUN_COMMAND_KIND_REPLAY,
		LoopEnabled: true,
		LoopStartNs: 3_000_000_000,
		LoopEndNs:   3_000_000_000,
	})
	assert.NilError(t, err)
	assert.Assert(t, !zeroSpan.GetAccepted())
	assert.Equal(t, zeroSpan.GetSnapshot().GetState(), TimelineRunState_TIMELINE_RUN_STATE_STOPPED)
	assert.Equal(t, svc.Run().State(), TimelineRunState_TIMELINE_RUN_STATE_STOPPED)
}
