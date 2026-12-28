package s4wave_timeline_runner

import (
	"cmp"
	"context"
	"maps"
	"slices"
	"strconv"
	"time"

	"github.com/aperturerobotics/util/broadcast"
	"github.com/pkg/errors"
	s4wave_timeline "github.com/s4wave/spacewave/sdk/timeline"
	s4wave_timeline_safety "github.com/s4wave/spacewave/sdk/timeline/safety"
)

// defaultOutputID is the fallback tracked output identity used when a Timeline
// declares no tracks so lease loss still marks outputs unknown until reported.
const defaultOutputID = "run/outputs"

// RunServiceOption configures optional behavior on a RunService.
type RunServiceOption func(*RunService)

// WithRunClock overrides the wall clock used by RunService for lease expiry,
// playhead advancement, and snapshot timestamps.
func WithRunClock(now func() time.Time) RunServiceOption {
	return func(s *RunService) {
		if now != nil {
			s.now = now
		}
	}
}

// WithLeaseTTL overrides the default control lease duration used when a caller
// does not specify a custom TTL.
func WithLeaseTTL(ttl time.Duration) RunServiceOption {
	return func(s *RunService) {
		if ttl > 0 {
			s.defaultTTL = ttl
		}
	}
}

// WithSafetyOptions configures the static SafetyBounds verification options
// used when arming the TimelineRun.
func WithSafetyOptions(opts s4wave_timeline_safety.VerifyOptions) RunServiceOption {
	return func(s *RunService) {
		s.safetyOpts = opts
	}
}

// RunService owns one standing TimelineRun outside the browser, enforcing
// exclusive control leases with expiry, tracking output confirmation status
// after lease loss, advancing the playhead against WAIT_OPERATOR gates, and
// streaming authoritative RunSnapshots to every watcher.
type RunService struct {
	// bcast guards all mutable state and wakes WatchRunState and RunDeadlines.
	bcast broadcast.Broadcast
	// run is the underlying TimelineRun state machine.
	run *TimelineRun
	// safetyOpts holds the static SafetyBounds verification options.
	safetyOpts s4wave_timeline_safety.VerifyOptions
	// now returns the current wall clock time.
	now func() time.Time
	// defaultTTL is the control lease duration when a request omits ttl_ms.
	defaultTTL time.Duration
	// revision increases monotonically on every observable state change.
	revision uint64
	// leaseSeq numbers issued control leases to produce unique lease IDs.
	leaseSeq uint64
	// boundsLoaded tracks whether SafetyBounds have been loaded on arming.
	boundsLoaded bool
	// safetyVerified tracks whether safety verification or simulation passed.
	safetyVerified bool
	// durationNs is the total Timeline duration derived from segments and clips.
	durationNs uint64
	// playheadBaseNs is the playhead offset at playheadStartedAt.
	playheadBaseNs uint64
	// playheadStartedAt is the wall time when the playhead started advancing.
	playheadStartedAt time.Time
	// playheadRunning reports whether the playhead is currently advancing.
	playheadRunning bool
	// simHolding reports whether a simulation run is paused at a gate or hold.
	simHolding bool
	// simHoldSegmentID is the WAIT_OPERATOR segment ID held during simulation.
	simHoldSegmentID string
	// simHoldLabel is the gate or manual hold label shown during simulation.
	simHoldLabel string
	// simHoldAtNs is the timeline position where simulation is holding.
	simHoldAtNs uint64
	// lease holds the current exclusive control lease state.
	lease ControlLease
	// outputs records each tracked output confirmation status by output ID.
	outputs map[string]*OutputStatus
	// outputsLostPending stays true after a lost lease until outputs report.
	outputsLostPending bool
}

// NewRunService constructs a standing RunService for tl, initialized in STOPPED
// with an available control lease and confirmed outputs.
func NewRunService(tl *s4wave_timeline.Timeline, opts ...RunServiceOption) *RunService {
	// Build the service with default clock, lease TTL, and tracked outputs.
	s := &RunService{
		now:        time.Now,
		defaultTTL: time.Duration(DefaultLeaseTTLMs) * time.Millisecond,
		revision:   1,
		durationNs: computeTimelineDurationNs(tl),
		lease: ControlLease{
			Status: ControlLeaseStatus_CONTROL_LEASE_STATUS_AVAILABLE,
		},
		outputs: seedOutputs(tl),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(s)
		}
	}

	// Construct the underlying TimelineRun with the configured safety options.
	s.run = NewTimelineRunWithSafety(tl, s.safetyOpts)
	return s
}

// Run returns the underlying TimelineRun state machine, for example so the
// runner controller can serve track/clock probes from the same owner.
func (s *RunService) Run() *TimelineRun {
	return s.run
}

// UpdateTimeline refreshes the Timeline definition, duration, and tracked
// outputs when the run is STOPPED or SIMULATING.
func (s *RunService) UpdateTimeline(tl *s4wave_timeline.Timeline) {
	s.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		// Apply timeline updates only when the run is not pinned live.
		if !s.run.UpdateTimeline(tl) {
			return
		}
		s.durationNs = computeTimelineDurationNs(tl)
		mergeOutputs(s.outputs, tl, s.outputsLostPending)
		s.revision++
		broadcast()
	})
}

// ClockSnapshot returns the current live TimelineRunSnapshot after enforcing
// lease expiry and computing the advancing playhead position, for track/clock
// synchronization streams.
func (s *RunService) ClockSnapshot() TimelineRunSnapshot {
	snap := s.Snapshot()
	return TimelineRunSnapshot{
		State:            snap.GetState(),
		TimelineNs:       snap.GetTimelineNs(),
		HoldingSegmentID: snap.GetHoldingSegmentId(),
		HoldingGateLabel: snap.GetHoldingGateLabel(),
		EStopLatched:     snap.GetEstopLatched(),
		EStopReason:      snap.GetEstopReason(),
	}
}

// Snapshot returns the current authoritative RunSnapshot after checking lease
// expiry and playhead gate or end deadlines.
func (s *RunService) Snapshot() *RunSnapshot {
	var snap *RunSnapshot
	s.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		if s.checkDeadlinesLocked(s.now()) {
			broadcast()
		}
		snap = s.snapshotLocked(s.now())
	})
	return snap
}

// CheckDeadlines evaluates lease expiry, gate hits, and end-of-timeline
// completion at the current clock time and broadcasts if the state changed.
func (s *RunService) CheckDeadlines() bool {
	var changed bool
	s.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		changed = s.checkDeadlinesLocked(s.now())
		if changed {
			broadcast()
		}
	})
	return changed
}

// RunDeadlines waits for the next lease expiry, gate hit, or timeline end
// deadline without polling, waking immediately on any state change or context
// cancellation.
func (s *RunService) RunDeadlines(ctx context.Context) error {
	for {
		// Compute the next deadline and wait channel atomically under the lock.
		var waitCh <-chan struct{}
		var nextAt time.Time
		var hasDeadline bool
		s.bcast.HoldLock(func(broadcast func(), getWaitCh func() <-chan struct{}) {
			now := s.now()
			if s.checkDeadlinesLocked(now) {
				broadcast()
			}
			nextAt, hasDeadline = s.nextDeadlineLocked(now)
			waitCh = getWaitCh()
		})

		// Wait indefinitely when no lease or running playhead has a deadline.
		if !hasDeadline {
			select {
			case <-ctx.Done():
				return context.Cause(ctx)
			case <-waitCh:
			}
			continue
		}

		// Arm one timer for the exact next deadline and cancel it on wakeup.
		waitDur := max(nextAt.Sub(s.now()), 0)
		//gostyle:timer deadline
		timer := time.NewTimer(waitDur)
		select {
		case <-ctx.Done():
			timer.Stop()
			return context.Cause(ctx)
		case <-waitCh:
			timer.Stop()
		case <-timer.C:
		}
	}
}

// GetRunState returns the current authoritative RunSnapshot.
func (s *RunService) GetRunState(_ context.Context, _ *GetRunStateRequest) (*GetRunStateResponse, error) {
	return &GetRunStateResponse{Snapshot: s.Snapshot()}, nil
}

// WatchRunState streams the initial RunSnapshot and every subsequent change
// until the caller disconnects.
func (s *RunService) WatchRunState(_ *WatchRunStateRequest, strm SRPCTimelineRunService_WatchRunStateStream) error {
	ctx := strm.Context()
	var lastRev uint64
	for {
		// Read the next unseen snapshot and subscribe to further changes.
		var snap *RunSnapshot
		var waitCh <-chan struct{}
		s.bcast.HoldLock(func(broadcast func(), getWaitCh func() <-chan struct{}) {
			now := s.now()
			if s.checkDeadlinesLocked(now) {
				broadcast()
			}
			if s.revision != lastRev {
				snap = s.snapshotLocked(now)
				lastRev = s.revision
			}
			waitCh = getWaitCh()
		})

		// Push the updated snapshot before waiting for the next broadcast.
		if snap != nil {
			if err := strm.Send(&WatchRunStateResponse{Snapshot: snap}); err != nil {
				return err
			}
			continue
		}
		select {
		case <-ctx.Done():
			return context.Cause(ctx)
		case <-waitCh:
		}
	}
}

// AcquireControl grants or renews the single control lease. If another holder
// already owns an unexpired lease, the request is refused and the response
// includes the current holder in Snapshot.Lease.
func (s *RunService) AcquireControl(_ context.Context, req *AcquireControlRequest) (*AcquireControlResponse, error) {
	// Require a non-empty caller identity.
	holderID := req.GetHolderId()
	if holderID == "" {
		return nil, errors.New("holder_id is required")
	}
	holderName := cmp.Or(req.GetHolderName(), holderID)
	ttl := s.defaultTTL
	if reqTTL := req.GetTtlMs(); reqTTL > 0 {
		ttl = time.Duration(min(reqTTL, MaxLeaseTTLMs)) * time.Millisecond
	}

	// Acquire, renew, or refuse under the service lock.
	var resp *AcquireControlResponse
	s.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		// Refuse a second holder while another unexpired lease is active.
		now := s.now()
		changed := s.checkDeadlinesLocked(now)
		if s.lease.Status == ControlLeaseStatus_CONTROL_LEASE_STATUS_HELD && s.lease.HolderId != holderID {
			if changed {
				broadcast()
			}
			holder := cmp.Or(s.lease.HolderName, s.lease.HolderId)
			resp = &AcquireControlResponse{
				Granted:       false,
				RefusedReason: "control is held by " + holder,
				Snapshot:      s.snapshotLocked(now),
			}
			return
		}

		// Issue a fresh lease ID when taking an unheld or lost lease.
		if s.lease.Status != ControlLeaseStatus_CONTROL_LEASE_STATUS_HELD {
			s.leaseSeq++
			s.lease.LeaseId = "lease-" + strconv.FormatUint(s.leaseSeq, 10)
		}

		// Record the active holder and lease expiry timestamp.
		s.lease.Status = ControlLeaseStatus_CONTROL_LEASE_STATUS_HELD
		s.lease.HolderId = holderID
		s.lease.HolderName = holderName
		s.lease.ExpiresAtUnixMs = now.Add(ttl).UnixMilli()
		s.lease.LastHolderId = ""
		s.lease.LastHolderName = ""

		// Advance revision, notify watchers, and return the granted snapshot.
		s.revision++
		broadcast()
		resp = &AcquireControlResponse{
			Granted:  true,
			Snapshot: s.snapshotLocked(now),
		}
	})
	return resp, nil
}

// ReleaseControl voluntarily releases an active control lease once the run is
// STOPPED or in ESTOP.
func (s *RunService) ReleaseControl(_ context.Context, req *ReleaseControlRequest) (*ReleaseControlResponse, error) {
	// Require a caller identity.
	holderID := req.GetHolderId()
	if holderID == "" {
		return nil, errors.New("holder_id is required")
	}

	// Verify ownership and stopped/estop phase before releasing the lease.
	var resp *ReleaseControlResponse
	s.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		// Reject release when no active lease is held or another holder owns it.
		now := s.now()
		changed := s.checkDeadlinesLocked(now)
		if s.lease.Status != ControlLeaseStatus_CONTROL_LEASE_STATUS_HELD {
			if changed {
				broadcast()
			}
			resp = &ReleaseControlResponse{
				Released:      false,
				RefusedReason: "no active control lease",
				Snapshot:      s.snapshotLocked(now),
			}
			return
		}
		if s.lease.HolderId != holderID || (req.GetLeaseId() != "" && req.GetLeaseId() != s.lease.LeaseId) {
			if changed {
				broadcast()
			}
			holder := cmp.Or(s.lease.HolderName, s.lease.HolderId)
			resp = &ReleaseControlResponse{
				Released:      false,
				RefusedReason: "control is held by " + holder,
				Snapshot:      s.snapshotLocked(now),
			}
			return
		}

		// Refuse voluntary release while a simulation or live run is active.
		state := s.run.State()
		if state != TimelineRunState_TIMELINE_RUN_STATE_STOPPED &&
			state != TimelineRunState_TIMELINE_RUN_STATE_ESTOP {
			if changed {
				broadcast()
			}
			resp = &ReleaseControlResponse{
				Released:      false,
				RefusedReason: "stop or disarm the run before releasing control",
				Snapshot:      s.snapshotLocked(now),
			}
			return
		}

		// Clear the lease back to AVAILABLE and broadcast.
		s.lease = ControlLease{
			Status: ControlLeaseStatus_CONTROL_LEASE_STATUS_AVAILABLE,
		}
		s.revision++
		broadcast()
		resp = &ReleaseControlResponse{
			Released: true,
			Snapshot: s.snapshotLocked(now),
		}
	})
	return resp, nil
}

// SendCommand applies one requested transition or seek to the service-owned
// run. E-stop is admitted from any caller during live phases; all other
// commands require the active control lease holder, and live commands require
// confirmed outputs after a lost lease.
func (s *RunService) SendCommand(_ context.Context, req *SendCommandRequest) (*SendCommandResponse, error) {
	if req.GetCommand() == RunCommandKind_RUN_COMMAND_KIND_UNKNOWN {
		return nil, errors.New("command is required")
	}

	var resp *SendCommandResponse
	s.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		// Enforce pending deadlines before evaluating the requested command.
		now := s.now()
		changed := s.checkDeadlinesLocked(now)
		accepted, reason := s.applyCommandLocked(now, req)
		if accepted || changed {
			if accepted {
				s.revision++
			}
			broadcast()
		}
		resp = &SendCommandResponse{
			Accepted:      accepted,
			RefusedReason: reason,
			Snapshot:      s.snapshotLocked(now),
		}
	})
	return resp, nil
}

// ReportOutput records a confirmed or stopped report from one output target,
// clearing unknown-output blocking once every tracked output has reported.
func (s *RunService) ReportOutput(_ context.Context, req *ReportOutputRequest) (*ReportOutputResponse, error) {
	// Require a non-empty output identity.
	outputID := req.GetOutputId()
	if outputID == "" {
		return nil, errors.New("output_id is required")
	}

	// Record the report and clear lost-lease output blocking when all report.
	var resp *ReportOutputResponse
	s.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		// Enforce pending lease expiry before recording the output report.
		now := s.now()
		s.checkDeadlinesLocked(now)

		// Update or insert the output entry with the reported status.
		existing := s.outputs[outputID]
		name := req.GetName()
		if name == "" && existing != nil {
			name = existing.GetName()
		}
		if name == "" {
			name = outputID
		}
		reportedAt := now.UnixMilli()
		if req.GetStatus() == OutputReportStatus_OUTPUT_REPORT_STATUS_UNKNOWN {
			reportedAt = 0
		}
		s.outputs[outputID] = &OutputStatus{
			OutputId:         outputID,
			Name:             name,
			Status:           req.GetStatus(),
			Detail:           req.GetDetail(),
			ReportedAtUnixMs: reportedAt,
		}

		// Halt any live phase when an output reports unknown so
		// UnknownOutputsUntilReported holds unconditionally.
		if req.GetStatus() == OutputReportStatus_OUTPUT_REPORT_STATUS_UNKNOWN {
			s.outputsLostPending = true
			s.haltLiveRunLocked()
		} else if s.allOutputsReportedLocked() {
			s.outputsLostPending = false
		}
		s.revision++
		broadcast()
		resp = &ReportOutputResponse{
			Snapshot: s.snapshotLocked(now),
		}
	})
	return resp, nil
}

// applyCommandLocked validates authority, output confirmation, and state
// transitions for req under s.bcast.
func (s *RunService) applyCommandLocked(now time.Time, req *SendCommandRequest) (bool, string) {
	// E-stop bypasses control lease checks during live phases.
	if req.GetCommand() == RunCommandKind_RUN_COMMAND_KIND_ESTOP {
		return s.applyEStopLocked(now, req.GetReason())
	}

	// Enforce exclusive control lease ownership for all other commands.
	if reason := s.checkLeaseAuthorityLocked(req.GetHolderId(), req.GetLeaseId()); reason != "" {
		return false, reason
	}

	// Dispatch each command against the TimelineRun state machine.
	switch req.GetCommand() {
	case RunCommandKind_RUN_COMMAND_KIND_SIMULATE:
		return s.applySimulateLocked(now)
	case RunCommandKind_RUN_COMMAND_KIND_ARM:
		return s.applyArmLocked()
	case RunCommandKind_RUN_COMMAND_KIND_DISARM:
		return s.applyDisarmLocked()
	case RunCommandKind_RUN_COMMAND_KIND_PLAY:
		return s.applyPlayLocked(now)
	case RunCommandKind_RUN_COMMAND_KIND_HOLD:
		return s.applyHoldLocked(now, req.GetGateSegmentId(), req.GetGateLabel(), req.GetTimelineNs())
	case RunCommandKind_RUN_COMMAND_KIND_GO:
		return s.applyGoLocked(now, req.GetGateSegmentId())
	case RunCommandKind_RUN_COMMAND_KIND_STOP:
		return s.applyStopLocked()
	case RunCommandKind_RUN_COMMAND_KIND_CLEAR_ESTOP:
		return s.applyClearEStopLocked()
	case RunCommandKind_RUN_COMMAND_KIND_SEEK:
		return s.applySeekLocked(now, req.GetTimelineNs())
	default:
		return false, "unknown run command"
	}
}

// checkLeaseAuthorityLocked returns an empty string when holderID and leaseID
// hold the active control lease, or a refusal reason otherwise.
func (s *RunService) checkLeaseAuthorityLocked(holderID, leaseID string) string {
	switch s.lease.Status {
	case ControlLeaseStatus_CONTROL_LEASE_STATUS_LOST:
		return "control lease lost; acquire control and wait for outputs to report"
	case ControlLeaseStatus_CONTROL_LEASE_STATUS_HELD:
		if holderID == "" || holderID != s.lease.HolderId {
			holder := cmp.Or(s.lease.HolderName, s.lease.HolderId)
			return "control is held by " + holder
		}
		if leaseID != "" && leaseID != s.lease.LeaseId {
			return "control lease expired or superseded"
		}
		return ""
	default:
		return "control lease required"
	}
}

// applyEStopLocked latches ESTOP during live phases and halts the playhead.
func (s *RunService) applyEStopLocked(now time.Time, reason string) (bool, string) {
	switch s.run.State() {
	case TimelineRunState_TIMELINE_RUN_STATE_ARMED,
		TimelineRunState_TIMELINE_RUN_STATE_RUNNING,
		TimelineRunState_TIMELINE_RUN_STATE_HOLDING:
		s.playheadBaseNs = s.currentTimelineNsLocked(now)
		s.playheadRunning = false
		s.clearSimHoldLocked()
		s.run.EStop(cmp.Or(reason, "E-stop pressed"))
		return true, ""
	default:
		return false, "E-stop applies only while armed, running, or holding"
	}
}

// applySimulateLocked starts dry-run simulation from STOPPED.
func (s *RunService) applySimulateLocked(now time.Time) (bool, string) {
	// Transition the state machine into SIMULATING.
	if err := s.run.Simulate(); err != nil {
		return false, err.Error()
	}

	// Start the simulation playhead from zero without arming hardware.
	s.safetyVerified = true
	s.clearSimHoldLocked()
	s.playheadBaseNs = 0
	s.playheadStartedAt = now
	s.playheadRunning = s.durationNs > 0
	return true, ""
}

// applyArmLocked verifies outputs and SafetyBounds before entering ARMED.
func (s *RunService) applyArmLocked() (bool, string) {
	// Refuse arming while outputs remain unknown or SafetyBounds fail.
	if !s.outputsKnownLocked() {
		return false, "outputs are unknown after lease loss; wait for outputs to report"
	}
	if err := s.run.Arm(); err != nil {
		return false, err.Error()
	}

	// Mark SafetyBounds loaded and reset the playhead at zero.
	s.boundsLoaded = true
	s.safetyVerified = true
	s.clearSimHoldLocked()
	s.playheadBaseNs = 0
	s.playheadRunning = false
	return true, ""
}

// applyDisarmLocked disarms an ARMED run back to STOPPED.
func (s *RunService) applyDisarmLocked() (bool, string) {
	// Require ARMED state and transition back to STOPPED.
	if s.run.State() != TimelineRunState_TIMELINE_RUN_STATE_ARMED {
		return false, "run is not armed"
	}
	if err := s.run.Stop(); err != nil {
		return false, err.Error()
	}

	// Clear any hold state and rewind the playhead to zero.
	s.clearSimHoldLocked()
	s.playheadBaseNs = 0
	s.playheadRunning = false
	return true, ""
}

// applyPlayLocked transitions ARMED -> RUNNING once outputs are confirmed.
func (s *RunService) applyPlayLocked(now time.Time) (bool, string) {
	// Require confirmed outputs and transition ARMED -> RUNNING.
	if !s.outputsKnownLocked() {
		return false, "outputs are unknown after lease loss; wait for outputs to report"
	}
	if err := s.run.Start(); err != nil {
		return false, err.Error()
	}

	// Start advancing the live playhead from the current run offset.
	s.clearSimHoldLocked()
	s.playheadBaseNs = s.run.Snapshot().TimelineNs
	s.playheadStartedAt = now
	s.playheadRunning = true
	return true, ""
}

// applyHoldLocked pauses a RUNNING or SIMULATING run at a gate or manual hold.
func (s *RunService) applyHoldLocked(now time.Time, segmentID, label string, atNs uint64) (bool, string) {
	// Resolve the hold position from the live playhead unless explicitly passed.
	posNs := s.currentTimelineNsLocked(now)
	if atNs > 0 {
		posNs = min(atNs, s.durationNs)
	}
	holdLabel := cmp.Or(label, "Operator hold")

	// Handle simulation rehearsal hold without moving actuators.
	if s.run.State() == TimelineRunState_TIMELINE_RUN_STATE_SIMULATING {
		if s.simHolding {
			return false, "simulation is already holding"
		}
		s.playheadBaseNs = posNs
		s.playheadRunning = false
		s.simHolding = true
		s.simHoldSegmentID = segmentID
		s.simHoldLabel = holdLabel
		s.simHoldAtNs = posNs
		_ = s.run.Seek(posNs)
		return true, ""
	}

	// Hold a live RUNNING timeline at a named gate or manual operator hold.
	if segmentID != "" {
		if err := s.run.HoldAtGate(segmentID, holdLabel); err != nil {
			return false, err.Error()
		}
	} else if err := s.run.HoldManual(holdLabel, posNs); err != nil {
		return false, err.Error()
	}
	s.playheadBaseNs = posNs
	s.playheadRunning = false
	return true, ""
}

// applyGoLocked releases a live gate hold or simulation rehearsal hold.
func (s *RunService) applyGoLocked(now time.Time, segmentID string) (bool, string) {
	// Resume a paused simulation rehearsal.
	if s.run.State() == TimelineRunState_TIMELINE_RUN_STATE_SIMULATING {
		if !s.simHolding {
			return false, "simulation is not holding at a gate"
		}
		if segmentID != "" && segmentID != s.simHoldSegmentID {
			return false, "holding at another gate"
		}
		s.run.MarkGateReleased(s.simHoldSegmentID)
		s.clearSimHoldLocked()
		s.playheadStartedAt = now
		s.playheadRunning = s.durationNs > 0
		return true, ""
	}

	// Resume a live HOLDING run only while outputs are confirmed.
	if !s.outputsKnownLocked() {
		return false, "outputs are unknown after lease loss; wait for outputs to report"
	}
	if err := s.run.Go(segmentID); err != nil {
		return false, err.Error()
	}
	s.playheadStartedAt = now
	s.playheadRunning = true
	return true, ""
}

// applyStopLocked stops simulation or finishes a live run back to STOPPED.
func (s *RunService) applyStopLocked() (bool, string) {
	// Require Disarm when ARMED; otherwise stop the active run.
	if s.run.State() == TimelineRunState_TIMELINE_RUN_STATE_ARMED {
		return false, "disarm an armed run to stop"
	}
	if err := s.run.Stop(); err != nil {
		return false, err.Error()
	}

	// Reset playhead and simulation hold state to zero.
	s.clearSimHoldLocked()
	s.playheadBaseNs = 0
	s.playheadRunning = false
	return true, ""
}

// applyClearEStopLocked clears a latched ESTOP once outputs are confirmed.
func (s *RunService) applyClearEStopLocked() (bool, string) {
	// Require confirmed outputs before clearing latched ESTOP.
	if !s.outputsKnownLocked() {
		return false, "outputs are unknown after lease loss; wait for outputs to report"
	}
	if err := s.run.ResetEStop(); err != nil {
		return false, err.Error()
	}

	// Reset playhead and return to STOPPED.
	s.clearSimHoldLocked()
	s.playheadBaseNs = 0
	s.playheadRunning = false
	return true, ""
}

// applySeekLocked moves the playhead while STOPPED or SIMULATING.
func (s *RunService) applySeekLocked(now time.Time, atNs uint64) (bool, string) {
	// Clamp the requested offset to the Timeline duration and seek the run.
	clamped := atNs
	if s.durationNs > 0 {
		clamped = min(atNs, s.durationNs)
	}
	if err := s.run.Seek(clamped); err != nil {
		return false, err.Error()
	}

	// Rebase the playhead clock to the sought position.
	s.playheadBaseNs = clamped
	s.playheadStartedAt = now
	return true, ""
}

// checkDeadlinesLocked enforces control lease expiry and advances a running
// playhead across any reached WAIT_OPERATOR gate or the timeline end.
func (s *RunService) checkDeadlinesLocked(now time.Time) bool {
	// Expire an overdue control lease first: stops commands and marks outputs unknown.
	if s.lease.Status == ControlLeaseStatus_CONTROL_LEASE_STATUS_HELD &&
		now.UnixMilli() >= s.lease.ExpiresAtUnixMs {
		s.expireLeaseLocked()
		return true
	}

	// Advance a running playhead to any reached gate or the timeline end.
	if !s.playheadRunning {
		return false
	}
	return s.advancePlayheadDeadlinesLocked(now)
}

// expireLeaseLocked transitions an expired lease into LOST, halts any active
// simulation or live run, and marks all tracked outputs unknown until reported.
func (s *RunService) expireLeaseLocked() {
	// Record the lost holder and clear active lease ownership.
	s.lease = ControlLease{
		Status:         ControlLeaseStatus_CONTROL_LEASE_STATUS_LOST,
		LastHolderId:   s.lease.HolderId,
		LastHolderName: s.lease.HolderName,
	}

	// Stop active commands and motion immediately while preserving latched ESTOP.
	s.playheadRunning = false
	s.clearSimHoldLocked()
	switch s.run.State() {
	case TimelineRunState_TIMELINE_RUN_STATE_SIMULATING,
		TimelineRunState_TIMELINE_RUN_STATE_ARMED,
		TimelineRunState_TIMELINE_RUN_STATE_RUNNING,
		TimelineRunState_TIMELINE_RUN_STATE_HOLDING:
		_ = s.run.Stop()
		s.playheadBaseNs = 0
	}

	// Mark every tracked output unknown until it reports back.
	s.outputsLostPending = true
	for _, out := range s.outputs {
		out.Status = OutputReportStatus_OUTPUT_REPORT_STATUS_UNKNOWN
		out.Detail = "Control lease lost; waiting for output report"
		out.ReportedAtUnixMs = 0
	}
	s.revision++
}

// advancePlayheadDeadlinesLocked transitions a running or simulating playhead
// when it reaches an unreleased WAIT_OPERATOR gate or the end of the timeline.
func (s *RunService) advancePlayheadDeadlinesLocked(now time.Time) bool {
	// Compute current playhead position and check for the next gate.
	posNs := s.currentTimelineNsLocked(now)
	state := s.run.State()
	if state != TimelineRunState_TIMELINE_RUN_STATE_RUNNING &&
		state != TimelineRunState_TIMELINE_RUN_STATE_SIMULATING {
		s.playheadRunning = false
		return false
	}
	nextGate := s.run.NextUnreleasedGate(s.playheadBaseNs)
	if nextGate != nil && posNs >= nextGate.GetStartNs() {
		gateNs := nextGate.GetStartNs()
		gateLabel := cmp.Or(nextGate.GetGateLabel(), nextGate.GetName(), "Gate")
		if state == TimelineRunState_TIMELINE_RUN_STATE_SIMULATING {
			s.playheadBaseNs = gateNs
			s.playheadRunning = false
			s.simHolding = true
			s.simHoldSegmentID = nextGate.GetId()
			s.simHoldLabel = gateLabel
			s.simHoldAtNs = gateNs
			_ = s.run.Seek(gateNs)
		} else {
			_, _ = s.run.Advance(gateNs)
			s.playheadBaseNs = gateNs
			s.playheadRunning = false
		}
		s.revision++
		return true
	}

	// Finish the run when the playhead reaches the end of the timeline.
	if s.durationNs > 0 && posNs >= s.durationNs {
		_ = s.run.Stop()
		s.clearSimHoldLocked()
		s.playheadBaseNs = 0
		s.playheadRunning = false
		s.revision++
		return true
	}
	return false
}

// nextDeadlineLocked returns the earliest upcoming lease expiry, gate hit, or
// timeline end deadline under s.bcast.
func (s *RunService) nextDeadlineLocked(now time.Time) (time.Time, bool) {
	// Start with the active control lease expiry deadline if held.
	var earliest time.Time
	has := false
	consider := func(t time.Time) {
		if !has || t.Before(earliest) {
			earliest = t
			has = true
		}
	}
	if s.lease.Status == ControlLeaseStatus_CONTROL_LEASE_STATUS_HELD && s.lease.ExpiresAtUnixMs > 0 {
		consider(time.UnixMilli(s.lease.ExpiresAtUnixMs))
	}

	// Consider the next gate or end-of-timeline when the playhead is running.
	if s.playheadRunning {
		posNs := s.currentTimelineNsLocked(now)
		var stopNs uint64
		hasStop := false
		if gate := s.run.NextUnreleasedGate(s.playheadBaseNs); gate != nil {
			stopNs = gate.GetStartNs()
			hasStop = true
		} else if s.durationNs > 0 {
			stopNs = s.durationNs
			hasStop = true
		}
		if hasStop {
			if stopNs <= posNs {
				consider(now)
			} else {
				delta := time.Duration(stopNs - posNs)
				consider(now.Add(delta))
			}
		}
	}
	return earliest, has
}

// currentTimelineNsLocked computes the current playhead position in nanoseconds
// at now under s.bcast.
func (s *RunService) currentTimelineNsLocked(now time.Time) uint64 {
	// Return the static base offset when paused or before elapsed time advances.
	if !s.playheadRunning {
		return s.playheadBaseNs
	}
	elapsed := now.Sub(s.playheadStartedAt)
	if elapsed <= 0 {
		return s.playheadBaseNs
	}

	// Advance linearly and clamp to the Timeline duration when bounded.
	pos := s.playheadBaseNs + uint64(elapsed)
	if s.durationNs > 0 {
		pos = min(pos, s.durationNs)
	}
	return pos
}

// outputsKnownLocked reports whether all tracked outputs have confirmed state
// and no lost-lease confirmation is pending.
func (s *RunService) outputsKnownLocked() bool {
	if s.outputsLostPending {
		return false
	}
	return s.allOutputsReportedLocked()
}

// allOutputsReportedLocked reports whether every tracked output entry has
// CONFIRMED or STOPPED status.
func (s *RunService) allOutputsReportedLocked() bool {
	if len(s.outputs) == 0 {
		return !s.outputsLostPending
	}
	for _, out := range s.outputs {
		if out.GetStatus() != OutputReportStatus_OUTPUT_REPORT_STATUS_CONFIRMED &&
			out.GetStatus() != OutputReportStatus_OUTPUT_REPORT_STATUS_STOPPED {
			return false
		}
	}
	return true
}

// haltLiveRunLocked stops any ARMED, RUNNING, or HOLDING run immediately
// without clearing a latched ESTOP so actuators never remain live with unknown
// outputs.
func (s *RunService) haltLiveRunLocked() {
	switch s.run.State() {
	case TimelineRunState_TIMELINE_RUN_STATE_ARMED,
		TimelineRunState_TIMELINE_RUN_STATE_RUNNING,
		TimelineRunState_TIMELINE_RUN_STATE_HOLDING:
		_ = s.run.Stop()
		s.clearSimHoldLocked()
		s.playheadBaseNs = 0
		s.playheadRunning = false
	}
}

// clearSimHoldLocked resets simulation rehearsal gate state under s.bcast.
func (s *RunService) clearSimHoldLocked() {
	s.simHolding = false
	s.simHoldSegmentID = ""
	s.simHoldLabel = ""
	s.simHoldAtNs = 0
}

// snapshotLocked materializes a full RunSnapshot proto under s.bcast.
func (s *RunService) snapshotLocked(now time.Time) *RunSnapshot {
	// Capture core TimelineRun state and current playhead position.
	core := s.run.Snapshot()
	posNs := s.currentTimelineNsLocked(now)
	hasGateHold := core.State == TimelineRunState_TIMELINE_RUN_STATE_HOLDING
	holdingSegID := core.HoldingSegmentID
	holdingLabel := core.HoldingGateLabel
	holdingAtNs := posNs
	if core.State == TimelineRunState_TIMELINE_RUN_STATE_SIMULATING && s.simHolding {
		hasGateHold = true
		holdingSegID = s.simHoldSegmentID
		holdingLabel = s.simHoldLabel
		holdingAtNs = s.simHoldAtNs
	}

	// Copy tracked outputs in deterministic ID order.
	outputIDs := slices.Sorted(maps.Keys(s.outputs))
	outputs := make([]*OutputStatus, 0, len(outputIDs))
	for _, id := range outputIDs {
		outputs = append(outputs, s.outputs[id].CloneVT())
	}

	// Build the complete authoritative RunSnapshot.
	return &RunSnapshot{
		Revision:         s.revision,
		State:            core.State,
		BoundsLoaded:     s.boundsLoaded,
		SafetyVerified:   s.safetyVerified,
		ActuatorsMoving:  core.State == TimelineRunState_TIMELINE_RUN_STATE_RUNNING,
		EstopLatched:     core.EStopLatched,
		EstopReason:      core.EStopReason,
		TimelineNs:       posNs,
		PlayheadRunning:  s.playheadRunning,
		HoldingSegmentId: holdingSegID,
		HoldingGateLabel: holdingLabel,
		HoldingAtNs:      holdingAtNs,
		HasGateHold:      hasGateHold,
		ReleasedGateIds:  s.run.ReleasedGateIDs(),
		Lease:            s.lease.CloneVT(),
		OutputsKnown:     s.outputsKnownLocked(),
		Outputs:          outputs,
		UpdatedAtUnixMs:  now.UnixMilli(),
	}
}

// computeTimelineDurationNs returns the furthest end timestamp across all
// segments and clips of tl.
func computeTimelineDurationNs(tl *s4wave_timeline.Timeline) uint64 {
	var duration uint64
	for _, seg := range tl.GetSegments() {
		duration = max(duration, seg.GetStartNs()+seg.GetDurationNs())
	}
	for _, track := range tl.GetTracks() {
		for _, clip := range track.GetClips() {
			duration = max(duration, clip.GetStartNs()+clip.GetDurationNs())
		}
	}
	return duration
}

// seedOutputs initializes the tracked output map from the Timeline tracks,
// or a single default output when the Timeline has no tracks.
func seedOutputs(tl *s4wave_timeline.Timeline) map[string]*OutputStatus {
	outputs := make(map[string]*OutputStatus)
	for _, track := range tl.GetTracks() {
		id := track.GetId()
		if id == "" {
			continue
		}
		outputs[id] = &OutputStatus{
			OutputId: id,
			Name:     cmp.Or(track.GetName(), id),
			Status:   OutputReportStatus_OUTPUT_REPORT_STATUS_CONFIRMED,
			Detail:   "Ready",
		}
	}
	if len(outputs) == 0 {
		outputs[defaultOutputID] = &OutputStatus{
			OutputId: defaultOutputID,
			Name:     "Run outputs",
			Status:   OutputReportStatus_OUTPUT_REPORT_STATUS_CONFIRMED,
			Detail:   "Ready",
		}
	}
	return outputs
}

// mergeOutputs updates existing output labels and adds newly authored tracks
// without clearing an active unknown-output requirement after lease loss.
func mergeOutputs(outputs map[string]*OutputStatus, tl *s4wave_timeline.Timeline, lostPending bool) {
	// Select the initial confirmation status for newly discovered tracks.
	status := OutputReportStatus_OUTPUT_REPORT_STATUS_CONFIRMED
	detail := "Ready"
	if lostPending {
		status = OutputReportStatus_OUTPUT_REPORT_STATUS_UNKNOWN
		detail = "Control lease lost; waiting for output report"
	}

	// Merge each authored track and retire the fallback placeholder once tracks exist.
	hasExplicit := false
	for _, track := range tl.GetTracks() {
		id := track.GetId()
		if id == "" {
			continue
		}
		hasExplicit = true
		if existing, ok := outputs[id]; ok {
			existing.Name = cmp.Or(track.GetName(), id)
			continue
		}
		outputs[id] = &OutputStatus{
			OutputId: id,
			Name:     cmp.Or(track.GetName(), id),
			Status:   status,
			Detail:   detail,
		}
	}
	if hasExplicit {
		delete(outputs, defaultOutputID)
	}
}

// _ is a type assertion.
var _ SRPCTimelineRunServiceServer = (*RunService)(nil)
