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
