package s4wave_timeline_runner

import (
	"context"
	"testing"
	"time"

	s4wave_timeline "github.com/s4wave/spacewave/sdk/timeline"
	"gotest.tools/v3/assert"
)

// TestConditionGateHoldsForFalseStaleAndSourceLost verifies that a
// WAIT_CONDITION segment holds distinctly for source lost, stale signal, and
// false condition readings, and releases automatically once a fresh, connected
// signal reports true.
func TestConditionGateHoldsForFalseStaleAndSourceLost(t *testing.T) {
	// Build a Timeline containing one WAIT_CONDITION gate at 1s.
	const sec = uint64(1_000_000_000)
	const port = "safety/door_closed"
	nowMs := int64(10_000)
	now := time.UnixMilli(nowMs)
	tl := &s4wave_timeline.Timeline{
		Name:     "Condition Gate Show",
		Timebase: &s4wave_timeline.SmpteTimebase{FpsNum: 30, FpsDen: 1},
		Segments: []*s4wave_timeline.Segment{{
			Id:         "seg-door",
			Name:       "Door Check",
			StartNs:    sec,
			DurationNs: 3 * sec,
			GateMode:   s4wave_timeline.SegmentGateMode_SEGMENT_GATE_MODE_WAIT_CONDITION,
			GateLabel:  "Confirm door closed",
			ConditionGate: &s4wave_timeline.ConditionGate{
				PortName: port,
				MaxAgeNs: 500_000_000,
			},
		}},
		SafetyBounds: &s4wave_timeline.SafetyBounds{MaxLinearSpeedMps: 2, HeartbeatTimeoutMs: 500},
	}
	assert.NilError(t, tl.Validate())

	// Verify Segment.Validate rejects invalid WAIT_CONDITION combinations.
	badEmpty := tl.CloneVT()
	badEmpty.Segments[0].ConditionGate = nil
	assert.Assert(t, badEmpty.Validate() != nil)
	badAuto := tl.CloneVT()
	badAuto.Segments[0].GateMode = s4wave_timeline.SegmentGateMode_SEGMENT_GATE_MODE_AUTO
	assert.Assert(t, badAuto.Validate() != nil)

	// Case 1: no signal / disconnected source holds with SOURCE_LOST.
	svc := NewRunService(tl, WithRunClock(func() time.Time { return now }), WithLeaseTTL(time.Minute))
	lease, err := svc.AcquireControl(t.Context(), &AcquireControlRequest{HolderId: "op/a", HolderName: "Ana"})
	assert.NilError(t, err)
	leaseID := lease.GetSnapshot().GetLease().GetLeaseId()
	_, err = svc.SendCommand(t.Context(), &SendCommandRequest{HolderId: "op/a", LeaseId: leaseID, Command: RunCommandKind_RUN_COMMAND_KIND_ARM})
	assert.NilError(t, err)
	_, err = svc.SendCommand(t.Context(), &SendCommandRequest{HolderId: "op/a", LeaseId: leaseID, Command: RunCommandKind_RUN_COMMAND_KIND_PLAY})
	assert.NilError(t, err)
	now = now.Add(time.Second)
	assert.Assert(t, svc.CheckDeadlines())
	snap := svc.Snapshot()
	assert.Equal(t, snap.GetState(), TimelineRunState_TIMELINE_RUN_STATE_HOLDING)
	assert.Equal(t, snap.GetHoldingReason(), GateHoldReason_GATE_HOLD_REASON_SOURCE_LOST)
	assert.Equal(t, snap.GetHoldingPortName(), port)

	// Case 2: stale reading updates reason to SIGNAL_STALE.
	nowMs = now.UnixMilli()
	svc.UpdateConditionSignal(&ConditionSignal{
		PortName:         port,
		Value:            true,
		ObservedAtUnixMs: nowMs - 600,
		SourceConnected:  true,
	})
	snap = svc.Snapshot()
	assert.Equal(t, snap.GetState(), TimelineRunState_TIMELINE_RUN_STATE_HOLDING)
	assert.Equal(t, snap.GetHoldingReason(), GateHoldReason_GATE_HOLD_REASON_SIGNAL_STALE)
	assert.Equal(t, snap.GetHoldingPortName(), port)

	// Case 3: fresh, connected false reading updates reason to CONDITION_FALSE.
	svc.UpdateConditionSignal(&ConditionSignal{
		PortName:         port,
		Value:            false,
		ObservedAtUnixMs: nowMs - 100,
		SourceConnected:  true,
	})
	snap = svc.Snapshot()
	assert.Equal(t, snap.GetState(), TimelineRunState_TIMELINE_RUN_STATE_HOLDING)
	assert.Equal(t, snap.GetHoldingReason(), GateHoldReason_GATE_HOLD_REASON_CONDITION_FALSE)
	assert.Equal(t, snap.GetHoldingPortName(), port)

	// Case 4: fresh, connected true reading releases the gate and resumes RUNNING.
	svc.UpdateConditionSignal(&ConditionSignal{
		PortName:         port,
		Value:            true,
		ObservedAtUnixMs: nowMs - 50,
		SourceConnected:  true,
	})
	snap = svc.Snapshot()
	assert.Equal(t, snap.GetState(), TimelineRunState_TIMELINE_RUN_STATE_RUNNING)
	assert.Equal(t, snap.GetHoldingReason(), GateHoldReason_GATE_HOLD_REASON_UNKNOWN)
	assert.Equal(t, snap.GetHoldingPortName(), "")
}

// TestRunServiceLiveIntervalLoop verifies that enabling a [1s, 2s] loop wraps
// a live RUNNING playhead back to 1s without stopping, increments LoopCount,
// and lets the run finish cleanly once looping is disabled.
func TestRunServiceLiveIntervalLoop(t *testing.T) {
	// Build a 4-second Timeline with valid SafetyBounds.
	const sec = uint64(1_000_000_000)
	now := time.UnixMilli(20_000)
	tl := &s4wave_timeline.Timeline{
		Name:     "Loop Show",
		Timebase: &s4wave_timeline.SmpteTimebase{FpsNum: 30, FpsDen: 1},
		Segments: []*s4wave_timeline.Segment{{
			Id:         "seg-main",
			Name:       "Main",
			StartNs:    0,
			DurationNs: 4 * sec,
			GateMode:   s4wave_timeline.SegmentGateMode_SEGMENT_GATE_MODE_AUTO,
		}},
		SafetyBounds: &s4wave_timeline.SafetyBounds{MaxLinearSpeedMps: 2, HeartbeatTimeoutMs: 500},
	}
	svc := NewRunService(tl, WithRunClock(func() time.Time { return now }), WithLeaseTTL(time.Minute))
	lease, err := svc.AcquireControl(t.Context(), &AcquireControlRequest{HolderId: "op/a", HolderName: "Ana"})
	assert.NilError(t, err)
	leaseID := lease.GetSnapshot().GetLease().GetLeaseId()

	// Enable loop [1s, 2s], arm, and start live playback.
	resp, err := svc.SendCommand(t.Context(), &SendCommandRequest{
		HolderId:    "op/a",
		LeaseId:     leaseID,
		Command:     RunCommandKind_RUN_COMMAND_KIND_SET_LOOP,
		LoopEnabled: true,
		LoopStartNs: sec,
		LoopEndNs:   2 * sec,
	})
	assert.NilError(t, err)
	assert.Assert(t, resp.GetAccepted())
	_, err = svc.SendCommand(t.Context(), &SendCommandRequest{HolderId: "op/a", LeaseId: leaseID, Command: RunCommandKind_RUN_COMMAND_KIND_ARM})
	assert.NilError(t, err)
	_, err = svc.SendCommand(t.Context(), &SendCommandRequest{HolderId: "op/a", LeaseId: leaseID, Command: RunCommandKind_RUN_COMMAND_KIND_PLAY})
	assert.NilError(t, err)

	// Advance past 2s and confirm the live playhead wraps back to 1s.
	now = now.Add(2 * time.Second)
	assert.Assert(t, svc.CheckDeadlines())
	snap := svc.Snapshot()
	assert.Equal(t, snap.GetState(), TimelineRunState_TIMELINE_RUN_STATE_RUNNING)
	assert.Assert(t, snap.GetLoopEnabled())
	assert.Equal(t, snap.GetLoopCount(), uint64(1))
	assert.Equal(t, snap.GetTimelineNs(), sec)

	// Advance another 1s and confirm a second lap wraps cleanly.
	now = now.Add(time.Second)
	assert.Assert(t, svc.CheckDeadlines())
	snap = svc.Snapshot()
	assert.Equal(t, snap.GetState(), TimelineRunState_TIMELINE_RUN_STATE_RUNNING)
	assert.Equal(t, snap.GetLoopCount(), uint64(2))
	assert.Equal(t, snap.GetTimelineNs(), sec)

	// Disable loop and let the live run finish past 4s.
	resp, err = svc.SendCommand(t.Context(), &SendCommandRequest{
		HolderId:    "op/a",
		LeaseId:     leaseID,
		Command:     RunCommandKind_RUN_COMMAND_KIND_SET_LOOP,
		LoopEnabled: false,
	})
	assert.NilError(t, err)
	assert.Assert(t, resp.GetAccepted())
	now = now.Add(3 * time.Second)
	assert.Assert(t, svc.CheckDeadlines())
	snap = svc.Snapshot()
	assert.Equal(t, snap.GetState(), TimelineRunState_TIMELINE_RUN_STATE_STOPPED)
	assert.Assert(t, !snap.GetLoopEnabled())
	assert.Equal(t, snap.GetTimelineNs(), uint64(0))
}

// TestConditionGateSimulatingHoldUpdatesAndAutoReleases verifies that a
// WAIT_CONDITION hold during SIMULATING updates its reason and label on signal
// changes, transitions to SIGNAL_STALE on max_age_ns expiry, and auto-releases
// once a fresh true signal arrives.
func TestConditionGateSimulatingHoldUpdatesAndAutoReleases(t *testing.T) {
	// Build a Timeline with one WAIT_CONDITION gate at 1s and start SIMULATING.
	const sec = uint64(1_000_000_000)
	const port = "safety/door_closed"
	clk := &fakeRunClock{now: time.UnixMilli(30_000)}
	tl := &s4wave_timeline.Timeline{
		Name:     "Sim Condition Gate Show",
		Timebase: &s4wave_timeline.SmpteTimebase{FpsNum: 30, FpsDen: 1},
		Segments: []*s4wave_timeline.Segment{{
			Id:         "seg-door",
			Name:       "Door Check",
			StartNs:    sec,
			DurationNs: 3 * sec,
			GateMode:   s4wave_timeline.SegmentGateMode_SEGMENT_GATE_MODE_WAIT_CONDITION,
			GateLabel:  "Confirm door closed",
			ConditionGate: &s4wave_timeline.ConditionGate{
				PortName: port,
				MaxAgeNs: 500_000_000,
			},
		}},
		SafetyBounds: &s4wave_timeline.SafetyBounds{MaxLinearSpeedMps: 2, HeartbeatTimeoutMs: 500},
	}
	svc := NewRunService(tl, WithRunClock(clk.Now), WithLeaseTTL(time.Minute))
	client := serveRunServiceClient(t, svc)
	watchCtx, cancelWatch := context.WithCancel(t.Context())
	defer cancelWatch()
	strm, err := client.WatchRunState(watchCtx, &WatchRunStateRequest{})
	assert.NilError(t, err)
	_, err = strm.Recv()
	assert.NilError(t, err)

	acq, err := client.AcquireControl(t.Context(), &AcquireControlRequest{HolderId: "op/a", HolderName: "Ana"})
	assert.NilError(t, err)
	leaseID := acq.GetSnapshot().GetLease().GetLeaseId()
	simResp, err := client.SendCommand(t.Context(), &SendCommandRequest{
		HolderId: "op/a",
		LeaseId:  leaseID,
		Command:  RunCommandKind_RUN_COMMAND_KIND_SIMULATE,
	})
	assert.NilError(t, err)
	assert.Assert(t, simResp.GetAccepted())

	// Advance to the gate at 1s and confirm SIMULATING holds with SOURCE_LOST.
	clk.Advance(time.Second)
	assert.Assert(t, svc.CheckDeadlines())
	snap := svc.Snapshot()
	assert.Equal(t, snap.GetState(), TimelineRunState_TIMELINE_RUN_STATE_SIMULATING)
	assert.Assert(t, snap.GetHasGateHold())
	assert.Assert(t, !snap.GetPlayheadRunning())
	assert.Equal(t, snap.GetHoldingReason(), GateHoldReason_GATE_HOLD_REASON_SOURCE_LOST)
	assert.Equal(t, snap.GetHoldingPortName(), port)

	// Confirm ClockSnapshot preserves HoldingReason and HoldingPortName.
	clockSnap := svc.ClockSnapshot()
	assert.Equal(t, clockSnap.HoldingReason, GateHoldReason_GATE_HOLD_REASON_SOURCE_LOST)
	assert.Equal(t, clockSnap.HoldingPortName, port)

	// Update with a fresh false reading and confirm reason switches to CONDITION_FALSE.
	obsMs := clk.Now().UnixMilli()
	svc.UpdateConditionSignal(&ConditionSignal{
		PortName:         port,
		Value:            false,
		ObservedAtUnixMs: obsMs,
		SourceConnected:  true,
	})
	snap = svc.Snapshot()
	assert.Equal(t, snap.GetState(), TimelineRunState_TIMELINE_RUN_STATE_SIMULATING)
	assert.Assert(t, snap.GetHasGateHold())
	assert.Equal(t, snap.GetHoldingReason(), GateHoldReason_GATE_HOLD_REASON_CONDITION_FALSE)
	assert.Equal(t, snap.GetHoldingPortName(), port)

	// Advance past max_age_ns (500ms) and confirm sim hold transitions to SIGNAL_STALE.
	clk.Advance(501 * time.Millisecond)
	assert.Assert(t, svc.CheckDeadlines())
	snap = svc.Snapshot()
	assert.Assert(t, snap.GetHasGateHold())
	assert.Equal(t, snap.GetHoldingReason(), GateHoldReason_GATE_HOLD_REASON_SIGNAL_STALE)

	// Deliver a fresh true signal and confirm SIMULATING auto-releases and resumes.
	svc.UpdateConditionSignal(&ConditionSignal{
		PortName:         port,
		Value:            true,
		ObservedAtUnixMs: clk.Now().UnixMilli(),
		SourceConnected:  true,
	})
	snap = svc.Snapshot()
	assert.Equal(t, snap.GetState(), TimelineRunState_TIMELINE_RUN_STATE_SIMULATING)
	assert.Assert(t, !snap.GetHasGateHold())
	assert.Assert(t, snap.GetPlayheadRunning())
	assert.Equal(t, snap.GetHoldingReason(), GateHoldReason_GATE_HOLD_REASON_UNKNOWN)
	assert.Equal(t, snap.GetHoldingPortName(), "")
	assert.DeepEqual(t, snap.GetReleasedGateIds(), []string{"seg-door"})

	// Advance 1s after release and confirm the simulation playhead resumed past the gate.
	clk.Advance(time.Second)
	assert.Equal(t, svc.Snapshot().GetTimelineNs(), 2*sec)
}

// TestConditionGateFreshFalseTransitionsToStaleOnMaxAge verifies that a live
// CONDITION_FALSE hold automatically transitions to SIGNAL_STALE via
// RunDeadlines once max_age_ns elapses without another signal update.
func TestConditionGateFreshFalseTransitionsToStaleOnMaxAge(t *testing.T) {
	// Build a Timeline with a 60ms max_age_ns WAIT_CONDITION gate at 0ns.
	const sec = uint64(1_000_000_000)
	const port = "safety/interlock"
	tl := &s4wave_timeline.Timeline{
		Name:     "Stale Transition Show",
		Timebase: &s4wave_timeline.SmpteTimebase{FpsNum: 30, FpsDen: 1},
		Segments: []*s4wave_timeline.Segment{{
			Id:         "seg-interlock",
			Name:       "Interlock",
			StartNs:    0,
			DurationNs: 2 * sec,
			GateMode:   s4wave_timeline.SegmentGateMode_SEGMENT_GATE_MODE_WAIT_CONDITION,
			GateLabel:  "Interlock closed",
			ConditionGate: &s4wave_timeline.ConditionGate{
				PortName: port,
				MaxAgeNs: 60_000_000,
			},
		}},
		SafetyBounds: &s4wave_timeline.SafetyBounds{MaxLinearSpeedMps: 2, HeartbeatTimeoutMs: 500},
	}

	// Start the real-clock deadline loop and an SRPC watcher.
	svc := NewRunService(tl, WithLeaseTTL(time.Minute))
	runCtx, cancelRun := context.WithCancel(t.Context())
	defer cancelRun()
	done := make(chan error, 1)
	go func() { done <- svc.RunDeadlines(runCtx) }()

	client := serveRunServiceClient(t, svc)
	watchCtx, cancelWatch := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancelWatch()
	strm, err := client.WatchRunState(watchCtx, &WatchRunStateRequest{})
	assert.NilError(t, err)
	_, err = strm.Recv()
	assert.NilError(t, err)

	// Seed a fresh false reading, arm, and start live playback so it holds with CONDITION_FALSE.
	svc.UpdateConditionSignal(&ConditionSignal{
		PortName:         port,
		Value:            false,
		ObservedAtUnixMs: time.Now().UnixMilli(),
		SourceConnected:  true,
	})
	acq, err := client.AcquireControl(t.Context(), &AcquireControlRequest{HolderId: "op/a", HolderName: "Ana"})
	assert.NilError(t, err)
	leaseID := acq.GetSnapshot().GetLease().GetLeaseId()
	_, err = client.SendCommand(t.Context(), &SendCommandRequest{
		HolderId: "op/a",
		LeaseId:  leaseID,
		Command:  RunCommandKind_RUN_COMMAND_KIND_ARM,
	})
	assert.NilError(t, err)
	_, err = client.SendCommand(t.Context(), &SendCommandRequest{
		HolderId: "op/a",
		LeaseId:  leaseID,
		Command:  RunCommandKind_RUN_COMMAND_KIND_PLAY,
	})
	assert.NilError(t, err)

	// Wait for the watcher to observe CONDITION_FALSE followed automatically by SIGNAL_STALE.
	sawFalse := false
	for {
		msg, recvErr := strm.Recv()
		assert.NilError(t, recvErr)
		snap := msg.GetSnapshot()
		if snap.GetState() != TimelineRunState_TIMELINE_RUN_STATE_HOLDING {
			continue
		}
		if snap.GetHoldingReason() == GateHoldReason_GATE_HOLD_REASON_CONDITION_FALSE {
			sawFalse = true
			continue
		}
		if snap.GetHoldingReason() == GateHoldReason_GATE_HOLD_REASON_SIGNAL_STALE {
			assert.Assert(t, sawFalse)
			assert.Equal(t, snap.GetHoldingPortName(), port)
			break
		}
	}

	cancelRun()
	assert.Assert(t, <-done != nil)
}

// TestRunServiceLoopBoundaryInLoopGateAndGateAtLoopEnd verifies that a live
// loop [1s, 2s) stops at an in-loop gate at 1.5s without wrapping past it, and
// wraps cleanly without stopping when a gate sits exactly at loopEndNs (2s).
func TestRunServiceLoopBoundaryInLoopGateAndGateAtLoopEnd(t *testing.T) {
	const sec = uint64(1_000_000_000)

	t.Run("in-loop gate stops before wrap", func(t *testing.T) {
		// Build a 4s Timeline with an operator gate at 1.5s inside loop [1s, 2s).
		clk := &fakeRunClock{now: time.UnixMilli(40_000)}
		tl := &s4wave_timeline.Timeline{
			Name:     "In-Loop Gate Show",
			Timebase: &s4wave_timeline.SmpteTimebase{FpsNum: 30, FpsDen: 1},
			Segments: []*s4wave_timeline.Segment{
				{
					Id:         "seg-intro",
					Name:       "Intro",
					StartNs:    0,
					DurationNs: 1_500_000_000,
					GateMode:   s4wave_timeline.SegmentGateMode_SEGMENT_GATE_MODE_AUTO,
				},
				{
					Id:         "seg-mid",
					Name:       "Mid Gate",
					StartNs:    1_500_000_000,
					DurationNs: 2_500_000_000,
					GateMode:   s4wave_timeline.SegmentGateMode_SEGMENT_GATE_MODE_WAIT_OPERATOR,
					GateLabel:  "Mid cue",
				},
			},
			SafetyBounds: &s4wave_timeline.SafetyBounds{MaxLinearSpeedMps: 2, HeartbeatTimeoutMs: 500},
		}
		svc := NewRunService(tl, WithRunClock(clk.Now), WithLeaseTTL(time.Minute))
		acq, err := svc.AcquireControl(t.Context(), &AcquireControlRequest{HolderId: "op/a", HolderName: "Ana"})
		assert.NilError(t, err)
		leaseID := acq.GetSnapshot().GetLease().GetLeaseId()
		_, err = svc.SendCommand(t.Context(), &SendCommandRequest{
			HolderId:    "op/a",
			LeaseId:     leaseID,
			Command:     RunCommandKind_RUN_COMMAND_KIND_SET_LOOP,
			LoopEnabled: true,
			LoopStartNs: sec,
			LoopEndNs:   2 * sec,
		})
		assert.NilError(t, err)
		_, err = svc.SendCommand(t.Context(), &SendCommandRequest{HolderId: "op/a", LeaseId: leaseID, Command: RunCommandKind_RUN_COMMAND_KIND_ARM})
		assert.NilError(t, err)
		_, err = svc.SendCommand(t.Context(), &SendCommandRequest{HolderId: "op/a", LeaseId: leaseID, Command: RunCommandKind_RUN_COMMAND_KIND_PLAY})
		assert.NilError(t, err)

		// Jump past both 1.5s and loopEndNs (2s); runner must hold at 1.5s without wrapping.
		clk.Advance(2500 * time.Millisecond)
		assert.Assert(t, svc.CheckDeadlines())
		snap := svc.Snapshot()
		assert.Equal(t, snap.GetState(), TimelineRunState_TIMELINE_RUN_STATE_HOLDING)
		assert.Equal(t, snap.GetHoldingSegmentId(), "seg-mid")
		assert.Equal(t, snap.GetTimelineNs(), uint64(1_500_000_000))
		assert.Equal(t, snap.GetLoopCount(), uint64(0))

		// Release the gate, wrap past 2s, and confirm the gate reopens on lap 2.
		_, err = svc.SendCommand(t.Context(), &SendCommandRequest{HolderId: "op/a", LeaseId: leaseID, Command: RunCommandKind_RUN_COMMAND_KIND_GO})
		assert.NilError(t, err)
		clk.Advance(600 * time.Millisecond)
		assert.Assert(t, svc.CheckDeadlines())
		snap = svc.Snapshot()
		assert.Equal(t, snap.GetState(), TimelineRunState_TIMELINE_RUN_STATE_RUNNING)
		assert.Equal(t, snap.GetLoopCount(), uint64(1))
		assert.Equal(t, snap.GetTimelineNs(), sec)

		clk.Advance(600 * time.Millisecond)
		assert.Assert(t, svc.CheckDeadlines())
		snap = svc.Snapshot()
		assert.Equal(t, snap.GetState(), TimelineRunState_TIMELINE_RUN_STATE_HOLDING)
		assert.Equal(t, snap.GetHoldingSegmentId(), "seg-mid")
	})

	t.Run("gate at loopEndNs wraps without holding", func(t *testing.T) {
		// Build a 4s Timeline with an operator gate exactly at loopEndNs (2s).
		clk := &fakeRunClock{now: time.UnixMilli(50_000)}
		tl := &s4wave_timeline.Timeline{
			Name:     "Boundary Gate Show",
			Timebase: &s4wave_timeline.SmpteTimebase{FpsNum: 30, FpsDen: 1},
			Segments: []*s4wave_timeline.Segment{
				{
					Id:         "seg-a",
					Name:       "Loop Part",
					StartNs:    0,
					DurationNs: 2 * sec,
					GateMode:   s4wave_timeline.SegmentGateMode_SEGMENT_GATE_MODE_AUTO,
				},
				{
					Id:         "seg-boundary",
					Name:       "Boundary Gate",
					StartNs:    2 * sec,
					DurationNs: 2 * sec,
					GateMode:   s4wave_timeline.SegmentGateMode_SEGMENT_GATE_MODE_WAIT_OPERATOR,
					GateLabel:  "After loop",
				},
			},
			SafetyBounds: &s4wave_timeline.SafetyBounds{MaxLinearSpeedMps: 2, HeartbeatTimeoutMs: 500},
		}
		svc := NewRunService(tl, WithRunClock(clk.Now), WithLeaseTTL(time.Minute))
		acq, err := svc.AcquireControl(t.Context(), &AcquireControlRequest{HolderId: "op/a", HolderName: "Ana"})
		assert.NilError(t, err)
		leaseID := acq.GetSnapshot().GetLease().GetLeaseId()
		_, err = svc.SendCommand(t.Context(), &SendCommandRequest{
			HolderId:    "op/a",
			LeaseId:     leaseID,
			Command:     RunCommandKind_RUN_COMMAND_KIND_SET_LOOP,
			LoopEnabled: true,
			LoopStartNs: sec,
			LoopEndNs:   2 * sec,
		})
		assert.NilError(t, err)
		_, err = svc.SendCommand(t.Context(), &SendCommandRequest{HolderId: "op/a", LeaseId: leaseID, Command: RunCommandKind_RUN_COMMAND_KIND_ARM})
		assert.NilError(t, err)
		_, err = svc.SendCommand(t.Context(), &SendCommandRequest{HolderId: "op/a", LeaseId: leaseID, Command: RunCommandKind_RUN_COMMAND_KIND_PLAY})
		assert.NilError(t, err)

		// Advance past 2s and confirm the loop wraps to 1s instead of holding at 2s.
		clk.Advance(2500 * time.Millisecond)
		assert.Assert(t, svc.CheckDeadlines())
		snap := svc.Snapshot()
		assert.Equal(t, snap.GetState(), TimelineRunState_TIMELINE_RUN_STATE_RUNNING)
		assert.Equal(t, snap.GetLoopCount(), uint64(1))
		assert.Equal(t, snap.GetTimelineNs(), sec)

		// Disable looping and confirm advancing to 2s now holds at the boundary gate.
		_, err = svc.SendCommand(t.Context(), &SendCommandRequest{
			HolderId:    "op/a",
			LeaseId:     leaseID,
			Command:     RunCommandKind_RUN_COMMAND_KIND_SET_LOOP,
			LoopEnabled: false,
		})
		assert.NilError(t, err)
		clk.Advance(1500 * time.Millisecond)
		assert.Assert(t, svc.CheckDeadlines())
		snap = svc.Snapshot()
		assert.Equal(t, snap.GetState(), TimelineRunState_TIMELINE_RUN_STATE_HOLDING)
		assert.Equal(t, snap.GetHoldingSegmentId(), "seg-boundary")
		assert.Equal(t, snap.GetTimelineNs(), 2*sec)
	})
}
