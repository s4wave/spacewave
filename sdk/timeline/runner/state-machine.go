package s4wave_timeline_runner

import (
	"cmp"
	"maps"
	"slices"
	"time"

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
	// HoldingGateLabel is the operator prompt or hold detail for the active gate.
	HoldingGateLabel string
	// HoldingReason explains why the run is holding at the active gate.
	HoldingReason GateHoldReason
	// HoldingPortName identifies the condition gate port when held by a condition.
	HoldingPortName string
	// EStopLatched reports whether ESTOP is latched.
	EStopLatched bool
	// EStopReason records why ESTOP was latched.
	EStopReason string
}

// NewTimelineRun constructs a TimelineRun initialized in STOPPED with the
// WAIT_OPERATOR gates extracted from tl in chronological order.
func NewTimelineRun(tl *s4wave_timeline.Timeline) *TimelineRun {
	return NewTimelineRunWithSafety(tl, s4wave_timeline_safety.VerifyOptions{})
}

// NewTimelineRunWithSafety constructs a TimelineRun initialized in STOPPED
// with static SafetyBounds verification options gating STOPPED -> ARMED.
func NewTimelineRunWithSafety(tl *s4wave_timeline.Timeline, opts s4wave_timeline_safety.VerifyOptions) *TimelineRun {
	// Clone the timeline so pre-arm verification sees a stable snapshot.
	var cloned *s4wave_timeline.Timeline
	if tl.SizeVT() != 0 {
		cloned = tl.CloneVT()
	}
	return &TimelineRun{
		state:         TimelineRunState_TIMELINE_RUN_STATE_STOPPED,
		timeline:      cloned,
		safetyOpts:    opts,
		gates:         extractGates(tl),
		releasedGates: make(map[string]struct{}),
		signals:       make(map[string]*ConditionSignal),
	}
}

// extractGates returns the WAIT_OPERATOR and WAIT_CONDITION segments of tl
// sorted by start_ns and segment ID.
func extractGates(tl *s4wave_timeline.Timeline) []*s4wave_timeline.Segment {
	var gates []*s4wave_timeline.Segment
	for _, seg := range tl.GetSegments() {
		mode := seg.GetGateMode()
		if mode == s4wave_timeline.SegmentGateMode_SEGMENT_GATE_MODE_WAIT_OPERATOR ||
			mode == s4wave_timeline.SegmentGateMode_SEGMENT_GATE_MODE_WAIT_CONDITION {
			gates = append(gates, seg.CloneVT())
		}
	}
	slices.SortFunc(gates, func(a, b *s4wave_timeline.Segment) int {
		if c := cmp.Compare(a.GetStartNs(), b.GetStartNs()); c != 0 {
			return c
		}
		return cmp.Compare(a.GetId(), b.GetId())
	})
	return gates
}

// UpdateTimeline refreshes the Timeline definition and its WAIT_OPERATOR gates
// when the run is STOPPED or SIMULATING. Live runs keep their pinned revision.
func (r *TimelineRun) UpdateTimeline(tl *s4wave_timeline.Timeline) bool {
	// Reject edits while the Timeline is pinned for live execution.
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.state != TimelineRunState_TIMELINE_RUN_STATE_STOPPED &&
		r.state != TimelineRunState_TIMELINE_RUN_STATE_SIMULATING {
		return false
	}

	// Clone the updated Timeline and refresh its WAIT_OPERATOR gates.
	var cloned *s4wave_timeline.Timeline
	if tl.SizeVT() != 0 {
		cloned = tl.CloneVT()
	}
	r.timeline = cloned
	r.gates = extractGates(tl)
	return true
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

// ReleasedGateIDs returns the sorted list of WAIT_OPERATOR gate segment IDs
// released during the current run.
func (r *TimelineRun) ReleasedGateIDs() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Sorted(maps.Keys(r.releasedGates))
}

// NextUnreleasedGate returns the earliest WAIT_OPERATOR gate at or after atNs
// that has not yet been released in this run, or nil when none remains.
func (r *TimelineRun) NextUnreleasedGate(atNs uint64) *s4wave_timeline.Segment {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, gate := range r.gates {
		if _, released := r.releasedGates[gate.GetId()]; released {
			continue
		}
		if gate.GetStartNs() >= atNs {
			return gate.CloneVT()
		}
	}
	return nil
}

// HoldingReason returns the reason the run is currently holding at a gate.
func (r *TimelineRun) HoldingReason() GateHoldReason {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.holdingReason
}

// HoldingPortName returns the port name of the active condition gate hold.
func (r *TimelineRun) HoldingPortName() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.holdingPortName
}

// MarkGateReleased records gateID as released for the current run.
func (r *TimelineRun) MarkGateReleased(gateID string) {
	if gateID == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.releasedGates[gateID] = struct{}{}
}

// ReopenGatesFrom clears released gates at or after atNs while STOPPED or
// SIMULATING so scrubbing backward in preview re-evaluates upcoming gates.
func (r *TimelineRun) ReopenGatesFrom(atNs uint64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.state != TimelineRunState_TIMELINE_RUN_STATE_STOPPED &&
		r.state != TimelineRunState_TIMELINE_RUN_STATE_SIMULATING {
		return
	}
	for _, gate := range r.gates {
		if gate.GetStartNs() >= atNs {
			delete(r.releasedGates, gate.GetId())
		}
	}
}

// WrapTo moves the playhead to timelineNs while RUNNING or SIMULATING during a
// loop wrap and clears released gates at or after reopenFromNs so gates inside
// the loop interval are re-evaluated on each lap.
func (r *TimelineRun) WrapTo(timelineNs, reopenFromNs uint64) {
	// Ignore wrap calls outside active playback or simulation.
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.state != TimelineRunState_TIMELINE_RUN_STATE_RUNNING &&
		r.state != TimelineRunState_TIMELINE_RUN_STATE_SIMULATING {
		return
	}

	// Rewind the playhead and reopen gates at or after the loop start.
	r.timelineNs = timelineNs
	for _, gate := range r.gates {
		if gate.GetStartNs() >= reopenFromNs {
			delete(r.releasedGates, gate.GetId())
		}
	}
}

// ConditionSignal returns the latest cloned ConditionSignal stored for portName.
func (r *TimelineRun) ConditionSignal(portName string) *ConditionSignal {
	// Return a cloned reading so callers cannot mutate runner state.
	r.mu.Lock()
	defer r.mu.Unlock()
	sig := r.signals[portName]
	if sig.SizeVT() == 0 {
		return nil
	}
	return sig.CloneVT()
}

// ConditionGateBySegmentID returns a cloned ConditionGate for a WAIT_CONDITION
// segment matching segmentID, or nil when no such gate exists.
func (r *TimelineRun) ConditionGateBySegmentID(segmentID string) *s4wave_timeline.ConditionGate {
	// Look up and clone the matching WAIT_CONDITION gate under r.mu.
	if segmentID == "" {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	gate := r.gateByIDLocked(segmentID)
	if gate == nil || gate.GetGateMode() != s4wave_timeline.SegmentGateMode_SEGMENT_GATE_MODE_WAIT_CONDITION {
		return nil
	}
	return gate.GetConditionGate().CloneVT()
}

// SetConditionSignal stores sig and re-evaluates an active WAIT_CONDITION hold
// on the same port. It returns true when the hold state or detail changed.
func (r *TimelineRun) SetConditionSignal(sig *ConditionSignal, nowUnixMs int64) bool {
	// Reject empty signals without a port name.
	if sig.SizeVT() == 0 || sig.GetPortName() == "" {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.signals == nil {
		r.signals = make(map[string]*ConditionSignal)
	}
	port := sig.GetPortName()
	cloned := sig.CloneVT()
	r.signals[port] = cloned

	// Re-evaluate only when holding on a WAIT_CONDITION gate for this port.
	if r.state != TimelineRunState_TIMELINE_RUN_STATE_HOLDING ||
		r.holdingPortName != port ||
		r.holdingSegmentID == "" {
		return false
	}
	gate := r.gateByIDLocked(r.holdingSegmentID)
	if gate == nil || gate.GetGateMode() != s4wave_timeline.SegmentGateMode_SEGMENT_GATE_MODE_WAIT_CONDITION {
		return false
	}
	return r.evaluateHeldConditionLocked(gate, cloned, nowUnixMs)
}

// RefreshConditionHold re-evaluates an active WAIT_CONDITION hold at nowUnixMs
// so fresh-false readings transition to SIGNAL_STALE once max_age_ns elapses.
// It returns true when the hold state or detail changed.
func (r *TimelineRun) RefreshConditionHold(nowUnixMs int64) bool {
	// Re-evaluate only an active WAIT_CONDITION hold under r.mu.
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.state != TimelineRunState_TIMELINE_RUN_STATE_HOLDING ||
		r.holdingSegmentID == "" ||
		r.holdingPortName == "" {
		return false
	}
	gate := r.gateByIDLocked(r.holdingSegmentID)
	if gate == nil || gate.GetGateMode() != s4wave_timeline.SegmentGateMode_SEGMENT_GATE_MODE_WAIT_CONDITION {
		return false
	}
	return r.evaluateHeldConditionLocked(gate, r.signals[r.holdingPortName], nowUnixMs)
}

// gateByIDLocked returns the extracted gate segment with segmentID under r.mu.
func (r *TimelineRun) gateByIDLocked(segmentID string) *s4wave_timeline.Segment {
	for _, g := range r.gates {
		if g.GetId() == segmentID {
			return g
		}
	}
	return nil
}

// evaluateHeldConditionLocked re-evaluates the held WAIT_CONDITION gate under
// r.mu and releases or updates the hold reason and label if changed.
func (r *TimelineRun) evaluateHeldConditionLocked(
	gate *s4wave_timeline.Segment,
	sig *ConditionSignal,
	nowUnixMs int64,
) bool {
	// Release the gate and resume RUNNING when satisfied; otherwise refresh the reason.
	ok, reason, msg := EvaluateConditionGate(gate.GetConditionGate(), sig, nowUnixMs)
	if ok {
		r.releasedGates[r.holdingSegmentID] = struct{}{}
		r.holdingSegmentID = ""
		r.holdingGateLabel = ""
		r.holdingReason = GateHoldReason_GATE_HOLD_REASON_UNKNOWN
		r.holdingPortName = ""
		r.state = TimelineRunState_TIMELINE_RUN_STATE_RUNNING
		return true
	}
	changed := r.holdingReason != reason || r.holdingGateLabel != msg
	r.holdingReason = reason
	r.holdingGateLabel = msg
	return changed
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

// VerifyArm statically verifies SafetyBounds on the Timeline while STOPPED
// without transitioning state to ARMED, so RunService can arm external outputs
// before exposing ARMED.
func (r *TimelineRun) VerifyArm() error {
	r.mu.Lock()
	opts := r.safetyOpts
	r.mu.Unlock()
	return r.verifyArm(opts)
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
	if err := r.verifyArm(opts); err != nil {
		return err
	}
	return r.armVerified()
}

// verifyArm checks that the run can arm and verifies its Timeline with opts. The
// verification samples the whole Timeline, so it runs outside r.mu.
func (r *TimelineRun) verifyArm(opts s4wave_timeline_safety.VerifyOptions) error {
	// Pin the Timeline, which is replaced but never changed in place.
	r.mu.Lock()
	err := r.checkArmLocked()
	timeline := r.timeline
	r.mu.Unlock()
	if err != nil {
		return err
	}

	// Verify it, then record the report and the Timeline that passed.
	report := s4wave_timeline_safety.VerifyTimeline(timeline, opts)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.lastReport = report
	r.verifiedTimeline = nil
	if report.Passed {
		r.verifiedTimeline = timeline
	}
	return report.Err()
}

// armVerified transitions STOPPED -> ARMED when the current Timeline is the one
// that verifyArm passed.
func (r *TimelineRun) armVerified() error {
	// Refuse a run that changed after its verification.
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.checkArmLocked(); err != nil {
		return err
	}
	if r.verifiedTimeline != r.timeline {
		return errors.Wrap(ErrInvalidTransition, "cannot arm a timeline changed after its safety verification")
	}

	// Reset playhead and enter ARMED.
	r.resetPlayheadLocked()
	r.state = TimelineRunState_TIMELINE_RUN_STATE_ARMED
	return nil
}

// checkArmLocked refuses arming under a latched ESTOP and from any state other
// than STOPPED. The caller holds r.mu.
func (r *TimelineRun) checkArmLocked() error {
	if r.estopLatched {
		return ErrEStopLatched
	}
	if r.state != TimelineRunState_TIMELINE_RUN_STATE_STOPPED {
		return errors.Wrapf(ErrInvalidTransition, "cannot arm from %s", r.state.String())
	}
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

// Seek sets the playhead position while STOPPED or SIMULATING.
func (r *TimelineRun) Seek(timelineNs uint64) error {
	// Allow playhead seeks only while STOPPED or SIMULATING and E-stop clear.
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.estopLatched {
		return ErrEStopLatched
	}
	if r.state != TimelineRunState_TIMELINE_RUN_STATE_STOPPED &&
		r.state != TimelineRunState_TIMELINE_RUN_STATE_SIMULATING {
		return errors.Wrapf(ErrInvalidTransition, "cannot seek in %s", r.state.String())
	}

	// Record the new playhead offset.
	r.timelineNs = timelineNs
	return nil
}

// Advance updates the timeline playhead to timelineNs while RUNNING or
// SIMULATING. When RUNNING reaches an unreleased WAIT_OPERATOR gate, Advance
// clamps timelineNs to the gate's start_ns and transitions RUNNING -> HOLDING.
func (r *TimelineRun) Advance(timelineNs uint64) (TimelineRunSnapshot, error) {
	return r.AdvanceAt(timelineNs, time.Now().UnixMilli())
}

// AdvanceAt updates the timeline playhead using nowUnixMs for condition gate
// freshness checks. Satisfied WAIT_CONDITION gates release automatically and
// keep RUNNING; unsatisfied gates clamp timelineNs and transition to HOLDING.
func (r *TimelineRun) AdvanceAt(timelineNs uint64, nowUnixMs int64) (TimelineRunSnapshot, error) {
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

	// Check unreleased gates reached by timelineNs in chronological order.
	for _, gate := range r.gates {
		if _, released := r.releasedGates[gate.GetId()]; released {
			continue
		}
		if timelineNs < gate.GetStartNs() {
			continue
		}
		if gate.GetGateMode() == s4wave_timeline.SegmentGateMode_SEGMENT_GATE_MODE_WAIT_CONDITION {
			cg := gate.GetConditionGate()
			port := cg.GetPortName()
			ok, reason, msg := EvaluateConditionGate(cg, r.signals[port], nowUnixMs)
			if ok {
				r.releasedGates[gate.GetId()] = struct{}{}
				continue
			}
			r.timelineNs = gate.GetStartNs()
			r.holdingSegmentID = gate.GetId()
			r.holdingGateLabel = msg
			r.holdingReason = reason
			r.holdingPortName = port
			r.state = TimelineRunState_TIMELINE_RUN_STATE_HOLDING
			return r.snapshotLocked(), nil
		}
		r.timelineNs = gate.GetStartNs()
		r.holdingSegmentID = gate.GetId()
		r.holdingGateLabel = gate.GetGateLabel()
		r.holdingReason = GateHoldReason_GATE_HOLD_REASON_OPERATOR
		r.holdingPortName = ""
		r.state = TimelineRunState_TIMELINE_RUN_STATE_HOLDING
		return r.snapshotLocked(), nil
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
	r.holdingReason = GateHoldReason_GATE_HOLD_REASON_OPERATOR
	r.holdingPortName = ""
	r.state = TimelineRunState_TIMELINE_RUN_STATE_HOLDING
	return nil
}

// HoldManual transitions RUNNING -> HOLDING at atNs for an operator-initiated
// hold that does not consume a WAIT_OPERATOR segment gate.
func (r *TimelineRun) HoldManual(label string, atNs uint64) error {
	// Require RUNNING state and clear of latched ESTOP.
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.estopLatched {
		return ErrEStopLatched
	}
	if r.state != TimelineRunState_TIMELINE_RUN_STATE_RUNNING {
		return errors.Wrapf(ErrInvalidTransition, "cannot hold from %s", r.state.String())
	}

	// Record the manual hold details and enter HOLDING.
	r.timelineNs = atNs
	r.holdingSegmentID = ""
	r.holdingGateLabel = cmp.Or(label, "Operator hold")
	r.holdingReason = GateHoldReason_GATE_HOLD_REASON_OPERATOR
	r.holdingPortName = ""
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
	r.holdingReason = GateHoldReason_GATE_HOLD_REASON_UNKNOWN
	r.holdingPortName = ""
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

	// Clear any active gate hold.
	r.holdingSegmentID = ""
	r.holdingGateLabel = ""
	r.holdingReason = GateHoldReason_GATE_HOLD_REASON_UNKNOWN
	r.holdingPortName = ""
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

// ActiveTrackIDs returns the sorted IDs of all non-muted tracks declared on
// the controlled Timeline.
func (r *TimelineRun) ActiveTrackIDs() []string {
	// Collect every non-muted track ID from the controlled Timeline.
	r.mu.Lock()
	defer r.mu.Unlock()
	var ids []string
	for _, track := range r.timeline.GetTracks() {
		if track.GetId() == "" || track.GetMuted() {
			continue
		}
		ids = append(ids, track.GetId())
	}

	// Sort and deduplicate the active track IDs for deterministic arming.
	slices.Sort(ids)
	return slices.Compact(ids)
}

// RestoreHold restores a persisted HOLDING state after a daemon restart,
// preserving the held segment, operator prompt, playhead offset, and released
// gates without starting live motion.
func (r *TimelineRun) RestoreHold(timelineNs uint64, segmentID, label string, releasedGateIDs []string) {
	// Replace the state machine fields under r.mu so recovery is atomic.
	r.mu.Lock()
	defer r.mu.Unlock()
	r.estopLatched = false
	r.estopReason = ""
	r.state = TimelineRunState_TIMELINE_RUN_STATE_HOLDING
	r.timelineNs = timelineNs

	// Restore active hold metadata, preserving condition-gate port bindings.
	r.holdingSegmentID = segmentID
	r.holdingGateLabel = cmp.Or(label, "Operator hold")
	r.holdingReason = GateHoldReason_GATE_HOLD_REASON_OPERATOR
	r.holdingPortName = ""
	if gate := r.gateByIDLocked(segmentID); gate != nil &&
		gate.GetGateMode() == s4wave_timeline.SegmentGateMode_SEGMENT_GATE_MODE_WAIT_CONDITION {
		r.holdingReason = GateHoldReason_GATE_HOLD_REASON_SOURCE_LOST
		r.holdingPortName = gate.GetConditionGate().GetPortName()
	}

	// Restore every previously released gate ID.
	clear(r.releasedGates)
	for _, id := range releasedGateIDs {
		if id != "" {
			r.releasedGates[id] = struct{}{}
		}
	}
}

// RestoreEStop restores a persisted latched ESTOP state after a daemon restart.
func (r *TimelineRun) RestoreEStop(timelineNs uint64, reason string) {
	// Latch ESTOP at timelineNs under r.mu.
	r.mu.Lock()
	defer r.mu.Unlock()
	r.state = TimelineRunState_TIMELINE_RUN_STATE_ESTOP
	r.timelineNs = timelineNs
	r.estopLatched = true
	r.estopReason = cmp.Or(reason, "E-stop latched")

	// Clear any active gate hold metadata.
	r.holdingSegmentID = ""
	r.holdingGateLabel = ""
	r.holdingReason = GateHoldReason_GATE_HOLD_REASON_UNKNOWN
	r.holdingPortName = ""
}

// resetPlayheadLocked clears playhead and gate state under r.mu.
func (r *TimelineRun) resetPlayheadLocked() {
	// Clear playhead position, active hold metadata, and released gates.
	r.timelineNs = 0
	r.holdingSegmentID = ""
	r.holdingGateLabel = ""
	r.holdingReason = GateHoldReason_GATE_HOLD_REASON_UNKNOWN
	r.holdingPortName = ""
	clear(r.releasedGates)
}

// snapshotLocked constructs a TimelineRunSnapshot under r.mu.
func (r *TimelineRun) snapshotLocked() TimelineRunSnapshot {
	return TimelineRunSnapshot{
		State:            r.state,
		TimelineNs:       r.timelineNs,
		HoldingSegmentID: r.holdingSegmentID,
		HoldingGateLabel: r.holdingGateLabel,
		HoldingReason:    r.holdingReason,
		HoldingPortName:  r.holdingPortName,
		EStopLatched:     r.estopLatched,
		EStopReason:      r.estopReason,
	}
}
