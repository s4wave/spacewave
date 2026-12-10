package s4wave_timeline_runner

import (
	"cmp"
	"slices"
	"sync"

	"github.com/pkg/errors"
	s4wave_timeline "github.com/s4wave/spacewave/sdk/timeline"
	s4wave_timeline_safety "github.com/s4wave/spacewave/sdk/timeline/safety"
)

// ErrEStopLatched is returned when a state transition is attempted while the
// runner is latched in ESTOP.
var ErrEStopLatched = errors.New("timeline run is latched in ESTOP; explicit reset required")

// ErrInvalidTransition is returned when a command is not valid in the current
// TimelineRunState.
var ErrInvalidTransition = errors.New("invalid timeline run state transition")

// TimelineRunSnapshot captures a consistent point-in-time view of a
// TimelineRun.
type TimelineRunSnapshot struct {
	// State is the current TimelineRunState.
	State TimelineRunState
	// TimelineNs is the current playhead position in nanoseconds.
	TimelineNs uint64
	// HoldingSegmentID is the segment ID holding at a WAIT_OPERATOR gate.
	HoldingSegmentID string
	// HoldingGateLabel is the operator prompt for the active gate.
	HoldingGateLabel string
	// EStopLatched reports whether ESTOP is latched.
	EStopLatched bool
	// EStopReason records why ESTOP was latched.
	EStopReason string
}

// TimelineRun manages the explicit state machine (STOPPED, SIMULATING, ARMED,
// RUNNING, HOLDING, ESTOP) and WAIT_OPERATOR segment gates for one Timeline.
type TimelineRun struct {
	mu               sync.Mutex
	state            TimelineRunState
	timeline         *s4wave_timeline.Timeline
	safetyOpts       s4wave_timeline_safety.VerifyOptions
	lastReport       *s4wave_timeline_safety.VerificationReport
	timelineNs       uint64
	gates            []*s4wave_timeline.Segment
	releasedGates    map[string]struct{}
	holdingSegmentID string
	holdingGateLabel string
	estopLatched     bool
	estopReason      string
}

// NewTimelineRun constructs a TimelineRun initialized in STOPPED with the
// WAIT_OPERATOR gates extracted from tl in chronological order.
func NewTimelineRun(tl *s4wave_timeline.Timeline) *TimelineRun {
	return NewTimelineRunWithSafety(tl, s4wave_timeline_safety.VerifyOptions{})
}

// NewTimelineRunWithSafety constructs a TimelineRun initialized in STOPPED
// with static SafetyBounds verification options gating STOPPED -> ARMED.
func NewTimelineRunWithSafety(tl *s4wave_timeline.Timeline, opts s4wave_timeline_safety.VerifyOptions) *TimelineRun {
	// Extract and sort WAIT_OPERATOR segments by start_ns, then id.
	var gates []*s4wave_timeline.Segment
	for _, seg := range tl.GetSegments() {
		if seg.GetGateMode() == s4wave_timeline.SegmentGateMode_SEGMENT_GATE_MODE_WAIT_OPERATOR {
			gates = append(gates, seg.CloneVT())
		}
	}
	slices.SortFunc(gates, func(a, b *s4wave_timeline.Segment) int {
		// Order gates by start_ns, breaking ties by segment ID.
		if c := cmp.Compare(a.GetStartNs(), b.GetStartNs()); c != 0 {
			return c
		}
		return cmp.Compare(a.GetId(), b.GetId())
	})

	// Clone the timeline so pre-arm verification sees a stable snapshot.
	var cloned *s4wave_timeline.Timeline
	if tl.SizeVT() != 0 {
		cloned = tl.CloneVT()
	}
	return &TimelineRun{
		state:         TimelineRunState_TIMELINE_RUN_STATE_STOPPED,
		timeline:      cloned,
		safetyOpts:    opts,
		gates:         gates,
		releasedGates: make(map[string]struct{}),
	}
}

// SetSafetyOptions updates the default static verification options used by Arm.
func (r *TimelineRun) SetSafetyOptions(opts s4wave_timeline_safety.VerifyOptions) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.safetyOpts = opts
}

// LastVerificationReport returns the VerificationReport from the most recent
// pre-arm safety check, or nil if Arm has not been attempted yet.
func (r *TimelineRun) LastVerificationReport() *s4wave_timeline_safety.VerificationReport {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.lastReport
}

// State returns the current TimelineRunState.
func (r *TimelineRun) State() TimelineRunState {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.state
}

// Snapshot returns a consistent snapshot of the runner state.
func (r *TimelineRun) Snapshot() TimelineRunSnapshot {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.snapshotLocked()
}

// Simulate transitions STOPPED -> SIMULATING for dry-run playback without
// arming live outputs.
func (r *TimelineRun) Simulate() error {
	// Guard against latched ESTOP and states other than STOPPED.
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.estopLatched {
		return ErrEStopLatched
	}
	if r.state != TimelineRunState_TIMELINE_RUN_STATE_STOPPED {
		return errors.Wrapf(ErrInvalidTransition, "cannot simulate from %s", r.state.String())
	}

	// Reset playhead and enter SIMULATING.
	r.resetPlayheadLocked()
	r.state = TimelineRunState_TIMELINE_RUN_STATE_SIMULATING
	return nil
}

// Arm statically verifies SafetyBounds on the Timeline and transitions
// STOPPED -> ARMED only when verification passes.
func (r *TimelineRun) Arm() error {
	// Snapshot the configured safety options and delegate to ArmWithOptions.
	r.mu.Lock()
	opts := r.safetyOpts
	r.mu.Unlock()
	return r.ArmWithOptions(opts)
}

// ArmWithOptions statically verifies SafetyBounds using opts and transitions
// STOPPED -> ARMED only when zero geofence, separation, keep-out, or kinematic
// violations are present.
func (r *TimelineRun) ArmWithOptions(opts s4wave_timeline_safety.VerifyOptions) error {
	// Guard against latched ESTOP and states other than STOPPED.
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.estopLatched {
		return ErrEStopLatched
	}
	if r.state != TimelineRunState_TIMELINE_RUN_STATE_STOPPED {
		return errors.Wrapf(ErrInvalidTransition, "cannot arm from %s", r.state.String())
	}

	// Run static SafetyBounds verification before allowing STOPPED -> ARMED.
	report := s4wave_timeline_safety.VerifyTimeline(r.timeline, opts)
	r.lastReport = report
	if err := report.Err(); err != nil {
		return err
	}

	// Reset playhead and enter ARMED.
	r.resetPlayheadLocked()
	r.state = TimelineRunState_TIMELINE_RUN_STATE_ARMED
	return nil
}

// Start transitions ARMED -> RUNNING to begin live execution.
func (r *TimelineRun) Start() error {
	// Guard against latched ESTOP and states other than ARMED.
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.estopLatched {
		return ErrEStopLatched
	}
	if r.state != TimelineRunState_TIMELINE_RUN_STATE_ARMED {
		return errors.Wrapf(ErrInvalidTransition, "cannot start from %s", r.state.String())
	}

	// Enter RUNNING.
	r.state = TimelineRunState_TIMELINE_RUN_STATE_RUNNING
	return nil
}

// Advance updates the timeline playhead to timelineNs while RUNNING or
// SIMULATING. When RUNNING reaches an unreleased WAIT_OPERATOR gate, Advance
// clamps timelineNs to the gate's start_ns and transitions RUNNING -> HOLDING.
func (r *TimelineRun) Advance(timelineNs uint64) (TimelineRunSnapshot, error) {
	// Reject advances when latched in ESTOP or outside RUNNING/SIMULATING.
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.estopLatched {
		return r.snapshotLocked(), ErrEStopLatched
	}
	switch r.state {
	case TimelineRunState_TIMELINE_RUN_STATE_SIMULATING:
		r.timelineNs = timelineNs
		return r.snapshotLocked(), nil
	case TimelineRunState_TIMELINE_RUN_STATE_RUNNING:
	default:
		return r.snapshotLocked(), errors.Wrapf(ErrInvalidTransition, "cannot advance playhead in %s", r.state.String())
	}

	// Check for the earliest unreleased WAIT_OPERATOR gate reached by timelineNs.
	for _, gate := range r.gates {
		if _, released := r.releasedGates[gate.GetId()]; released {
			continue
		}
		if timelineNs >= gate.GetStartNs() {
			r.timelineNs = gate.GetStartNs()
			r.holdingSegmentID = gate.GetId()
			r.holdingGateLabel = gate.GetGateLabel()
			r.state = TimelineRunState_TIMELINE_RUN_STATE_HOLDING
			return r.snapshotLocked(), nil
		}
	}
	r.timelineNs = timelineNs
	return r.snapshotLocked(), nil
}

// HoldAtGate explicitly transitions RUNNING -> HOLDING at the named segment
// gate.
func (r *TimelineRun) HoldAtGate(segmentID, label string) error {
	// Require RUNNING state and a non-empty gate segment ID.
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.estopLatched {
		return ErrEStopLatched
	}
	if r.state != TimelineRunState_TIMELINE_RUN_STATE_RUNNING {
		return errors.Wrapf(ErrInvalidTransition, "cannot hold at gate from %s", r.state.String())
	}
	if segmentID == "" {
		return errors.New("gate segment id is empty")
	}

	// Record the gate details and enter HOLDING.
	r.holdingSegmentID = segmentID
	r.holdingGateLabel = label
	r.state = TimelineRunState_TIMELINE_RUN_STATE_HOLDING
	return nil
}

// Go releases the active WAIT_OPERATOR gate and transitions HOLDING ->
// RUNNING. When expectedSegmentID is non-empty, it must match the currently
// held segment ID.
func (r *TimelineRun) Go(expectedSegmentID string) error {
	// Require HOLDING state and match expectedSegmentID when specified.
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.estopLatched {
		return ErrEStopLatched
	}
	if r.state != TimelineRunState_TIMELINE_RUN_STATE_HOLDING {
		return errors.Wrapf(ErrInvalidTransition, "cannot issue GO from %s", r.state.String())
	}
	if expectedSegmentID != "" && expectedSegmentID != r.holdingSegmentID {
		return errors.Errorf("holding at gate %q, not %q", r.holdingSegmentID, expectedSegmentID)
	}

	// Mark the gate released for this run and resume RUNNING.
	if r.holdingSegmentID != "" {
		r.releasedGates[r.holdingSegmentID] = struct{}{}
	}
	r.holdingSegmentID = ""
	r.holdingGateLabel = ""
	r.state = TimelineRunState_TIMELINE_RUN_STATE_RUNNING
	return nil
}

// Stop transitions SIMULATING, ARMED, RUNNING, or HOLDING -> STOPPED. It is
// refused in ESTOP (which requires ResetEStop) and when already STOPPED.
func (r *TimelineRun) Stop() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.estopLatched {
		return ErrEStopLatched
	}
	switch r.state {
	case TimelineRunState_TIMELINE_RUN_STATE_SIMULATING,
		TimelineRunState_TIMELINE_RUN_STATE_ARMED,
		TimelineRunState_TIMELINE_RUN_STATE_RUNNING,
		TimelineRunState_TIMELINE_RUN_STATE_HOLDING:
		r.resetPlayheadLocked()
		r.state = TimelineRunState_TIMELINE_RUN_STATE_STOPPED
		return nil
	default:
		return errors.Wrapf(ErrInvalidTransition, "cannot stop from %s", r.state.String())
	}
}

// EStop latches the runner in ESTOP from any state and records reason.
func (r *TimelineRun) EStop(reason string) {
	// Latch ESTOP and preserve the initial triggering reason.
	r.mu.Lock()
	defer r.mu.Unlock()
	r.state = TimelineRunState_TIMELINE_RUN_STATE_ESTOP
	r.estopLatched = true
	if r.estopReason == "" {
		r.estopReason = reason
	}

	// Clear any active operator gate hold.
	r.holdingSegmentID = ""
	r.holdingGateLabel = ""
}

// ResetEStop clears the latched ESTOP state and transitions ESTOP -> STOPPED.
func (r *TimelineRun) ResetEStop() error {
	// Require the runner to be latched in ESTOP.
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.estopLatched || r.state != TimelineRunState_TIMELINE_RUN_STATE_ESTOP {
		return errors.Wrapf(ErrInvalidTransition, "cannot reset ESTOP from %s", r.state.String())
	}

	// Unlatch ESTOP, reset playhead state, and return to STOPPED.
	r.estopLatched = false
	r.estopReason = ""
	r.resetPlayheadLocked()
	r.state = TimelineRunState_TIMELINE_RUN_STATE_STOPPED
	return nil
}

// resetPlayheadLocked clears playhead and gate state under r.mu.
func (r *TimelineRun) resetPlayheadLocked() {
	r.timelineNs = 0
	r.holdingSegmentID = ""
	r.holdingGateLabel = ""
	clear(r.releasedGates)
}

// snapshotLocked constructs a TimelineRunSnapshot under r.mu.
func (r *TimelineRun) snapshotLocked() TimelineRunSnapshot {
	return TimelineRunSnapshot{
		State:            r.state,
		TimelineNs:       r.timelineNs,
		HoldingSegmentID: r.holdingSegmentID,
		HoldingGateLabel: r.holdingGateLabel,
		EStopLatched:     r.estopLatched,
		EStopReason:      r.estopReason,
	}
}
