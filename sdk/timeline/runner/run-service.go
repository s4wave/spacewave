package s4wave_timeline_runner

import (
	"cmp"
	"context"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/aperturerobotics/util/broadcast"
	"github.com/aperturerobotics/util/csync"
	"github.com/pkg/errors"
	s4wave_timeline "github.com/s4wave/spacewave/sdk/timeline"
	s4wave_timeline_safety "github.com/s4wave/spacewave/sdk/timeline/safety"
)

// defaultOutputID is the fallback tracked output identity used when a Timeline
// declares no tracks so lease loss still marks outputs unknown until reported.
const defaultOutputID = "run/outputs"

// validateRawControlBytes rejects raw ASCII control bytes before any trimming.
func validateRawControlBytes(field, raw string) error {
	for i := range len(raw) {
		b := raw[i]
		if b < 0x20 || b == 0x7f {
			return errors.Errorf("%s contains control byte 0x%02x", field, b)
		}
	}
	return nil
}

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

// WithDeviceKey labels every ControlLease snapshot with the shared Device
// World object key governed by this RunService.
func WithDeviceKey(deviceKey string) RunServiceOption {
	return func(s *RunService) {
		s.deviceKey = deviceKey
		s.lease.DeviceKey = deviceKey
	}
}

// WithOutput registers one named Output sink on the RunService. Only an armed
// live run that names id dispatches live commands to out; scrubbing, looping,
// editing, simulation, and replay never call out.
func WithOutput(id string, out Output) RunServiceOption {
	return func(s *RunService) {
		if id == "" || out == nil {
			return
		}
		s.outputHandlers[id] = out
	}
}

// WithOutputs registers a map of named Output sinks on the RunService.
func WithOutputs(outputs map[string]Output) RunServiceOption {
	return func(s *RunService) {
		for id, out := range outputs {
			if id == "" || out == nil {
				continue
			}
			s.outputHandlers[id] = out
		}
	}
}

// WithCheckpointStore attaches durable persistence so daemon restarts preserve
// HOLDING gates and safely disarm live runs.
func WithCheckpointStore(store CheckpointStore) RunServiceOption {
	return func(s *RunService) {
		s.checkpointStore = store
	}
}

// pendingSideEffect describes output commands and durable checkpoint writes to
// execute under s.opMtx outside s.bcast.
type pendingSideEffect struct {
	// kind is the live output command to dispatch, or 0 when none is needed.
	kind OutputCommandKind
	// targets names the armed outputs receiving kind.
	targets []string
	// timelineNs is the playhead offset stamped onto the output command.
	timelineNs uint64
	// segmentID is the gate segment ID stamped onto a Hold command.
	segmentID string
	// reason is the stop or E-stop reason stamped onto the output command.
	reason string
	// recordStopStatus updates s.outputs from each StopOutput confirmation when true.
	recordStopStatus bool
	// checkpoint is the durable RunCheckpoint to persist when non-nil.
	checkpoint *RunCheckpoint
}

// outputStopOutcome captures the result of one StopOutput or CheckReadiness probe.
type outputStopOutcome struct {
	// outputID identifies the probed output.
	outputID string
	// confirmed reports whether the output confirmed stop or readiness.
	confirmed bool
	// detail holds the output status detail message.
	detail string
}

// RunService owns one standing TimelineRun outside the browser, enforcing
// exclusive control leases with expiry, isolating simulation/replay from
// outputs, tracking per-output stop confirmations and readiness checks,
// persisting holds across restarts, and streaming RunSnapshots to watchers.
//
// Lock ordering invariant: s.opMtx is always acquired outside s.bcast, and
// s.bcast is held only for short in-memory state reads/writes (never across
// Output or CheckpointStore I/O). Read-only observers (GetRunState,
// WatchRunState, ClockSnapshot) read s.bcast directly whenever no deadline is
// due.
type RunService struct {
	// opMtx serializes all state mutations, deadline transitions, Output
	// dispatches, readiness probes, and CheckpointStore writes in one strict
	// monotonic order.
	opMtx csync.Mutex
	// bcast guards all in-memory run state and wakes watchers and deadlines.
	bcast broadcast.Broadcast
	// run is the underlying TimelineRun state machine.
	run *TimelineRun
	// safetyOpts holds the static SafetyBounds verification options.
	safetyOpts s4wave_timeline_safety.VerifyOptions
	// now returns the current wall clock time.
	now func() time.Time
	// defaultTTL is the control lease duration when a request omits ttl_ms.
	defaultTTL time.Duration
	// checkpointStore persists durable holds and disarmed recovery checkpoints.
	checkpointStore CheckpointStore
	// outputHandlers maps named output IDs to registered Output sinks.
	outputHandlers map[string]Output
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
	// replayMode reports whether SIMULATING is currently in non-live replay.
	replayMode bool
	// loopEnabled reports whether non-live preview loops [loopStartNs, loopEndNs).
	loopEnabled bool
	// loopStartNs is the inclusive start of the non-live preview loop range.
	loopStartNs uint64
	// loopEndNs is the exclusive end of the loop range.
	loopEndNs uint64
	// loopCount counts completed loop wraps.
	loopCount uint64
	// simHolding reports whether a simulation run is paused at a gate or hold.
	simHolding bool
	// simHoldSegmentID is the WAIT_OPERATOR segment ID held during simulation.
	simHoldSegmentID string
	// simHoldLabel is the gate or manual hold label shown during simulation.
	simHoldLabel string
	// simHoldAtNs is the timeline position where simulation is holding.
	simHoldAtNs uint64
	// simHoldReason explains why simulation is holding at a gate.
	simHoldReason GateHoldReason
	// simHoldPortName identifies the condition gate port during simulation hold.
	simHoldPortName string
	// lease holds the current exclusive control lease state.
	lease ControlLease
	// outputs records each tracked output confirmation status by output ID.
	outputs map[string]*OutputStatus
	// armedOutputIDs lists the sorted named outputs currently armed live.
	armedOutputIDs []string
	// outputsLostPending stays true after a lost lease until outputs report.
	outputsLostPending bool
	// deviceKey optionally identifies the shared Device governed by this lease.
	deviceKey string
	// boundLeaseID names the lease currently bound to an active HoldControl stream.
	boundLeaseID string
	// boundConnSeq distinguishes the latest HoldControl stream from older ones.
	boundConnSeq uint64
	// readinessRequired blocks rearming after an unconfirmed stop or restart
	// from a live run until CheckReadiness succeeds.
	readinessRequired bool
}

// NewRunService constructs a standing RunService for tl, initialized in STOPPED
// with an available control lease and confirmed outputs.
func NewRunService(tl *s4wave_timeline.Timeline, opts ...RunServiceOption) *RunService {
	// Build the service with default clock, lease TTL, and tracked outputs.
	s := &RunService{
		now:            time.Now,
		defaultTTL:     time.Duration(DefaultLeaseTTLMs) * time.Millisecond,
		outputHandlers: make(map[string]Output),
		revision:       1,
		durationNs:     computeTimelineDurationNs(tl),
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

// Recover loads the persisted RunCheckpoint from CheckpointStore after a
// daemon restart: a HOLDING gate remains HOLDING with its HoldingSegmentId,
// a latched ESTOP remains ESTOP, and any live ARMED or RUNNING run returns
// disarmed (STOPPED) with outputs marked unknown until readiness is checked.
func (s *RunService) Recover(ctx context.Context) error {
	// Skip recovery when no durable CheckpointStore is configured.
	if s.checkpointStore == nil {
		return nil
	}

	// Serialize recovery under s.opMtx before any commands can execute.
	unlock, err := s.opMtx.Lock(ctx)
	if err != nil {
		return err
	}
	defer unlock()

	// Load the latest persisted checkpoint, if any exists.
	cp, err := s.checkpointStore.LoadCheckpoint(ctx)
	if err != nil {
		return err
	}
	if cp == nil || cp.SizeVT() == 0 {
		return nil
	}

	// Apply recovery under s.bcast and persist a disarmed checkpoint if needed.
	var resaveCP *RunCheckpoint
	s.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		resaveCP = s.applyRecoveryLocked(s.now(), cp)
	})
	if resaveCP != nil {
		if err := s.checkpointStore.SaveCheckpoint(context.WithoutCancel(ctx), resaveCP); err != nil {
			return err
		}
	}

	// Publish the recovered state to all watchers.
	s.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		s.revision++
		broadcast()
	})
	return nil
}

// UpdateConditionSignal records the latest reading on a condition gate port,
// re-evaluates any active live or simulation condition hold on that port under
// the strict opMtx -> bcast lock order, and dispatches live resume or broadcasts.
func (s *RunService) UpdateConditionSignal(sig *ConditionSignal) {
	// Ignore empty signals without a port name.
	if sig.SizeVT() == 0 || sig.GetPortName() == "" {
		return
	}

	// Serialize condition-gate transitions with live commands under s.opMtx.
	unlock, err := s.opMtx.Lock(context.Background())
	if err != nil {
		return
	}
	defer unlock()

	// Record the signal and re-evaluate active live or simulation holds under s.bcast.
	var eff *pendingSideEffect
	s.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		// Evaluate live condition holds first and schedule live play if released.
		now := s.now()
		prevState := s.run.State()
		changed := s.run.SetConditionSignal(sig, now.UnixMilli())
		if changed && prevState == TimelineRunState_TIMELINE_RUN_STATE_HOLDING &&
			s.run.State() == TimelineRunState_TIMELINE_RUN_STATE_RUNNING {
			s.playheadStartedAt = now
			s.playheadRunning = true
			eff = &pendingSideEffect{
				kind:       OutputCommandPlay,
				targets:    slices.Clone(s.armedOutputIDs),
				timelineNs: s.playheadBaseNs,
				checkpoint: s.checkpointLocked(now),
			}
			return
		}

		// Re-evaluate simulation holds on the same port without touching outputs.
		if s.run.State() == TimelineRunState_TIMELINE_RUN_STATE_SIMULATING &&
			s.simHolding &&
			s.simHoldPortName == sig.GetPortName() {
			if s.refreshSimConditionHoldLocked(now) {
				changed = true
			}
		}
		if changed {
			s.revision++
			broadcast()
		}
	})

	// Run any live OutputCommandPlay and RunCheckpoint persistence outside s.bcast.
	if eff != nil {
		s.execSideEffectOp(context.Background(), eff)
	}
}

// UpdateTimeline refreshes the Timeline definition, duration, and tracked
// outputs when the run is STOPPED or SIMULATING without ever calling outputs.
func (s *RunService) UpdateTimeline(tl *s4wave_timeline.Timeline) {
	// Serialize timeline edits with live arming under s.opMtx.
	unlock, err := s.opMtx.Lock(context.Background())
	if err != nil {
		return
	}
	defer unlock()

	// Apply timeline updates only when the run is not pinned live.
	s.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		// Refresh Timeline tracks and duration while STOPPED or SIMULATING.
		if !s.run.UpdateTimeline(tl) {
			return
		}
		s.durationNs = computeTimelineDurationNs(tl)
		mergeOutputs(s.outputs, tl, s.outputsLostPending || s.readinessRequired)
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
		HoldingReason:    snap.GetHoldingReason(),
		HoldingPortName:  snap.GetHoldingPortName(),
		EStopLatched:     snap.GetEstopLatched(),
		EStopReason:      snap.GetEstopReason(),
	}
}

// Snapshot returns the current authoritative RunSnapshot after advancing any
// due lease expiry, gate hit, preview loop, or timeline-end deadline.
func (s *RunService) Snapshot() *RunSnapshot {
	// Read fast under s.bcast when no deadline is currently due.
	var snap *RunSnapshot
	var due bool
	s.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		now := s.now()
		due = s.hasDueDeadlineLocked(now)
		if !due {
			snap = s.snapshotLocked(now)
		}
	})
	if !due {
		return snap
	}

	// Advance due deadlines serially under s.opMtx, then read the fresh snapshot.
	s.CheckDeadlines()
	s.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		snap = s.snapshotLocked(s.now())
	})
	return snap
}

// CheckDeadlines evaluates lease expiry, gate hits, preview loops, and
// end-of-timeline completion at the current clock time under s.opMtx.
func (s *RunService) CheckDeadlines() bool {
	// Serialize deadline transitions with live commands under s.opMtx.
	unlock, err := s.opMtx.Lock(context.Background())
	if err != nil {
		return false
	}
	defer unlock()
	return s.advanceDeadlinesOp(context.Background())
}

// RunDeadlines waits for the next lease expiry, gate hit, preview loop wrap,
// or timeline end deadline without polling, waking immediately on any state
// change or context cancellation.
func (s *RunService) RunDeadlines(ctx context.Context) error {
	for {
		// Check whether a deadline is due or compute the next wake deadline.
		var waitCh <-chan struct{}
		var nextAt time.Time
		var hasDeadline bool
		var due bool
		s.bcast.HoldLock(func(_ func(), getWaitCh func() <-chan struct{}) {
			now := s.now()
			due = s.hasDueDeadlineLocked(now)
			if !due {
				nextAt, hasDeadline = s.nextDeadlineLocked(now)
			}
			waitCh = getWaitCh()
		})

		// Advance due deadlines serially using an uncancellable service context.
		if due {
			safeCtx := context.WithoutCancel(ctx)
			if unlock, err := s.opMtx.Lock(safeCtx); err == nil {
				s.advanceDeadlinesOp(safeCtx)
				unlock()
			}
			continue
		}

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
		// Read any unseen revision under s.bcast, or detect a due deadline.
		var snap *RunSnapshot
		var waitCh <-chan struct{}
		var due bool
		s.bcast.HoldLock(func(_ func(), getWaitCh func() <-chan struct{}) {
			now := s.now()
			due = s.hasDueDeadlineLocked(now)
			if !due && s.revision != lastRev {
				snap = s.snapshotLocked(now)
				lastRev = s.revision
			}
			waitCh = getWaitCh()
		})

		// Advance due deadlines detached from the viewer stream context so a
		// disconnecting watcher never interrupts safety stops or checkpoints.
		if due {
			s.CheckDeadlines()
			continue
		}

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
func (s *RunService) AcquireControl(ctx context.Context, req *AcquireControlRequest) (*AcquireControlResponse, error) {
	// Require a clean non-empty caller identity.
	holderID := req.GetHolderId()
	if holderID == "" {
		return nil, errors.New("holder_id is required")
	}
	if err := validateRawControlBytes("holder_id", holderID); err != nil {
		return nil, err
	}
	if err := validateRawControlBytes("holder_name", req.GetHolderName()); err != nil {
		return nil, err
	}
	holderName := cmp.Or(req.GetHolderName(), holderID)
	ttl := s.defaultTTL
	if reqTTL := req.GetTtlMs(); reqTTL > 0 {
		ttl = time.Duration(min(reqTTL, MaxLeaseTTLMs)) * time.Millisecond
	}

	// Serialize lease acquisition with deadlines and live commands under s.opMtx.
	unlock, err := s.opMtx.Lock(ctx)
	if err != nil {
		return nil, err
	}
	defer unlock()
	s.advanceDeadlinesOp(context.WithoutCancel(ctx))

	// Acquire, renew, or refuse under s.bcast.
	var resp *AcquireControlResponse
	s.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		// Refuse a second holder while another unexpired lease is active.
		now := s.now()
		if s.lease.Status == ControlLeaseStatus_CONTROL_LEASE_STATUS_HELD && s.lease.HolderId != holderID {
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

		// Record the active holder, expiry, and device identity.
		s.lease.Status = ControlLeaseStatus_CONTROL_LEASE_STATUS_HELD
		s.lease.HolderId = holderID
		s.lease.HolderName = holderName
		s.lease.ExpiresAtUnixMs = now.Add(ttl).UnixMilli()
		s.lease.LastHolderId = ""
		s.lease.LastHolderName = ""
		s.lease.DeviceKey = s.deviceKey
		s.lease.LostReason = ""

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

// HoldControl acquires a connection-bound control lease and streams
// authoritative RunSnapshots until the stream ends. If the controller drops
// its connection before a voluntary ReleaseControl, the lease transitions
// immediately to CONTROL_LEASE_STATUS_LOST, halts any armed outputs, persists
// the disarmed checkpoint, and broadcasts the lost state to every watcher.
func (s *RunService) HoldControl(req *HoldControlRequest, strm SRPCTimelineRunService_HoldControlStream) error {
	// Require a clean non-empty caller identity and resolve the requested TTL.
	holderID := req.GetHolderId()
	if holderID == "" {
		return errors.New("holder_id is required")
	}
	if err := validateRawControlBytes("holder_id", holderID); err != nil {
		return err
	}
	if err := validateRawControlBytes("holder_name", req.GetHolderName()); err != nil {
		return err
	}
	holderName := cmp.Or(req.GetHolderName(), holderID)
	ttl := s.defaultTTL
	if reqTTL := req.GetTtlMs(); reqTTL > 0 {
		ttl = time.Duration(min(reqTTL, MaxLeaseTTLMs)) * time.Millisecond
	}

	// Acquire or refuse the control lease in monotonic opMtx -> bcast order,
	// releasing s.opMtx before any stream Send.
	ctx := strm.Context()
	unlock, err := s.opMtx.Lock(ctx)
	if err != nil {
		return err
	}
	s.advanceDeadlinesOp(context.WithoutCancel(ctx))
	var (
		granted       bool
		refusedReason string
		leaseID       string
		connSeq       uint64
		initSnap      *RunSnapshot
		lastRev       uint64
	)
	s.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		// Refuse a second holder while another unexpired lease is active.
		now := s.now()
		if s.lease.Status == ControlLeaseStatus_CONTROL_LEASE_STATUS_HELD && s.lease.HolderId != holderID {
			holder := cmp.Or(s.lease.HolderName, s.lease.HolderId)
			refusedReason = "control is held by " + holder
			initSnap = s.snapshotLocked(now)
			return
		}

		// Issue a fresh lease ID and bind it to this stream connection sequence.
		if s.lease.Status != ControlLeaseStatus_CONTROL_LEASE_STATUS_HELD {
			s.leaseSeq++
			s.lease.LeaseId = "lease-" + strconv.FormatUint(s.leaseSeq, 10)
		}
		s.boundConnSeq++
		connSeq = s.boundConnSeq
		leaseID = s.lease.LeaseId
		s.boundLeaseID = leaseID

		// Record the active holder, expiry, and device identity.
		s.lease.Status = ControlLeaseStatus_CONTROL_LEASE_STATUS_HELD
		s.lease.HolderId = holderID
		s.lease.HolderName = holderName
		s.lease.ExpiresAtUnixMs = now.Add(ttl).UnixMilli()
		s.lease.LastHolderId = ""
		s.lease.LastHolderName = ""
		s.lease.DeviceKey = s.deviceKey
		s.lease.LostReason = ""

		// Advance revision, notify watchers, and snapshot the granted state.
		s.revision++
		lastRev = s.revision
		granted = true
		broadcast()
		initSnap = s.snapshotLocked(now)
	})
	unlock()

	// Report refusal once and close cleanly when another holder owns the lease.
	if !granted {
		return strm.Send(&HoldControlResponse{
			Granted:       false,
			RefusedReason: refusedReason,
			Snapshot:      initSnap,
		})
	}

	// Mark the lease lost immediately if this connection drops before release,
	// executing output stops and checkpoint writes under opMtx outside bcast.
	defer func() {
		// Detach from the canceled stream context so safety stops always run.
		safeCtx := context.WithoutCancel(ctx)
		unlockDrop, lockErr := s.opMtx.Lock(safeCtx)
		if lockErr != nil {
			return
		}
		defer unlockDrop()

		// Transition only if this exact stream still owns the active lease.
		var eff *pendingSideEffect
		s.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
			if s.lease.Status == ControlLeaseStatus_CONTROL_LEASE_STATUS_HELD &&
				s.lease.LeaseId == leaseID &&
				s.boundLeaseID == leaseID &&
				s.boundConnSeq == connSeq {
				eff = s.loseLeaseLocked(
					s.now(),
					"controller connection dropped",
					"Controller connection dropped; waiting for output report",
				)
				if eff == nil {
					broadcast()
				}
			}
		})
		if eff != nil {
			s.execSideEffectOp(safeCtx, eff)
		}
	}()

	// Send the initial grant snapshot and stream updates mirroring WatchRunState.
	if err := strm.Send(&HoldControlResponse{
		Granted:  true,
		Snapshot: initSnap,
	}); err != nil {
		return err
	}
	for {
		// Read any unseen revision under s.bcast, or detect a due deadline.
		var (
			snap      *RunSnapshot
			stillHeld bool
			due       bool
			waitCh    <-chan struct{}
		)
		s.bcast.HoldLock(func(_ func(), getWaitCh func() <-chan struct{}) {
			// Check due deadlines, lease ownership, and unseen revisions under s.bcast.
			now := s.now()
			due = s.hasDueDeadlineLocked(now)
			stillHeld = s.lease.Status == ControlLeaseStatus_CONTROL_LEASE_STATUS_HELD &&
				s.lease.LeaseId == leaseID &&
				s.boundConnSeq == connSeq
			if !due && s.revision != lastRev {
				snap = s.snapshotLocked(now)
				lastRev = s.revision
			}
			waitCh = getWaitCh()
		})

		// Advance due deadlines outside s.bcast using s.opMtx.
		if due {
			s.CheckDeadlines()
			continue
		}

		// Push the updated snapshot before waiting for the next broadcast.
		if snap != nil {
			if err := strm.Send(&HoldControlResponse{
				Granted:  stillHeld,
				Snapshot: snap,
			}); err != nil {
				return err
			}
		}
		if !stillHeld {
			return nil
		}
		select {
		case <-ctx.Done():
			return context.Cause(ctx)
		case <-waitCh:
		}
	}
}

// ReleaseControl voluntarily releases an active control lease once the run is
// STOPPED or in ESTOP.
func (s *RunService) ReleaseControl(ctx context.Context, req *ReleaseControlRequest) (*ReleaseControlResponse, error) {
	// Require a clean caller identity and lease ID.
	holderID := req.GetHolderId()
	if holderID == "" {
		return nil, errors.New("holder_id is required")
	}
	if err := validateRawControlBytes("holder_id", holderID); err != nil {
		return nil, err
	}
	if err := validateRawControlBytes("lease_id", req.GetLeaseId()); err != nil {
		return nil, err
	}

	// Serialize release with deadlines and live commands under s.opMtx.
	unlock, err := s.opMtx.Lock(ctx)
	if err != nil {
		return nil, err
	}
	defer unlock()
	s.advanceDeadlinesOp(context.WithoutCancel(ctx))

	// Verify ownership and stopped/estop phase before releasing the lease.
	var resp *ReleaseControlResponse
	s.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		// Reject release when no active lease is held or another holder owns it.
		now := s.now()
		if s.lease.Status != ControlLeaseStatus_CONTROL_LEASE_STATUS_HELD {
			resp = &ReleaseControlResponse{
				Released:      false,
				RefusedReason: "no active control lease",
				Snapshot:      s.snapshotLocked(now),
			}
			return
		}
		if s.lease.HolderId != holderID || (req.GetLeaseId() != "" && req.GetLeaseId() != s.lease.LeaseId) {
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
			resp = &ReleaseControlResponse{
				Released:      false,
				RefusedReason: "stop or disarm the run before releasing control",
				Snapshot:      s.snapshotLocked(now),
			}
			return
		}

		// Clear the lease back to AVAILABLE and detach any bound stream.
		s.boundLeaseID = ""
		s.lease = ControlLease{
			Status:    ControlLeaseStatus_CONTROL_LEASE_STATUS_AVAILABLE,
			DeviceKey: s.deviceKey,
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

// SendCommand applies one requested transition, seek, loop, replay, or
// readiness check to the service-owned run. E-stop is admitted from any caller
// during live phases; all other commands require the active control lease
// holder, and live commands execute atomically in strict order under s.opMtx.
func (s *RunService) SendCommand(ctx context.Context, req *SendCommandRequest) (*SendCommandResponse, error) {
	// Validate command kind and raw string identifiers before taking locks.
	cmd := req.GetCommand()
	if cmd == RunCommandKind_RUN_COMMAND_KIND_UNKNOWN {
		return nil, errors.New("command is required")
	}
	if err := validateRawControlBytes("holder_id", req.GetHolderId()); err != nil {
		return nil, err
	}
	if err := validateRawControlBytes("lease_id", req.GetLeaseId()); err != nil {
		return nil, err
	}
	if err := validateRawControlBytes("gate_segment_id", req.GetGateSegmentId()); err != nil {
		return nil, err
	}
	for _, id := range req.GetOutputIds() {
		if err := validateRawControlBytes("output_id", id); err != nil {
			return nil, err
		}
	}
	if cmd == RunCommandKind_RUN_COMMAND_KIND_ARM {
		return s.handleArmCommand(ctx, req)
	}
	if cmd == RunCommandKind_RUN_COMMAND_KIND_CHECK_READINESS {
		readinessResp, err := s.CheckReadiness(ctx, &CheckReadinessRequest{
			HolderId:  req.GetHolderId(),
			LeaseId:   req.GetLeaseId(),
			OutputIds: req.GetOutputIds(),
		})
		if err != nil {
			return nil, err
		}
		return &SendCommandResponse{
			Accepted:      readinessResp.GetReady(),
			RefusedReason: readinessResp.GetRefusedReason(),
			Snapshot:      readinessResp.GetSnapshot(),
		}, nil
	}

	// Acquire s.opMtx in strict order; safety stops never abort on caller cancel.
	safeCtx := context.WithoutCancel(ctx)
	lockCtx := ctx
	if cmd == RunCommandKind_RUN_COMMAND_KIND_STOP ||
		cmd == RunCommandKind_RUN_COMMAND_KIND_DISARM ||
		cmd == RunCommandKind_RUN_COMMAND_KIND_ESTOP {
		lockCtx = safeCtx
	}
	unlock, err := s.opMtx.Lock(lockCtx)
	if err != nil {
		return nil, err
	}
	defer unlock()
	s.advanceDeadlinesOp(safeCtx)

	// Apply the state transition under s.bcast and collect any off-bcast effects.
	var accepted bool
	var reason string
	var cmdEff *pendingSideEffect
	var snap *RunSnapshot
	s.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		// Apply the requested transition; broadcast immediately for non-durable
		// commands and emergency E-stop latching.
		now := s.now()
		accepted, reason, cmdEff = s.applyCommandLocked(now, req)
		if accepted && (cmdEff == nil || cmd == RunCommandKind_RUN_COMMAND_KIND_ESTOP) {
			s.revision++
			broadcast()
		}
		snap = s.snapshotLocked(now)
	})

	// Run output dispatch, stop confirmation recording, and checkpoint save under s.opMtx.
	if cmdEff != nil {
		s.execSideEffectOp(safeCtx, cmdEff)
		s.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
			snap = s.snapshotLocked(s.now())
		})
	}
	return &SendCommandResponse{
		Accepted:      accepted,
		RefusedReason: reason,
		Snapshot:      snap,
	}, nil
}

// ReportOutput records a confirmed or stopped report from one output target,
// halting live motion if an output reports unknown and clearing lost-lease
// blocking once every tracked output has reported (when readiness check is not
// separately required after an unconfirmed stop or live-run restart).
func (s *RunService) ReportOutput(ctx context.Context, req *ReportOutputRequest) (*ReportOutputResponse, error) {
	// Require a clean non-empty output identity and name.
	outputID := req.GetOutputId()
	if outputID == "" {
		return nil, errors.New("output_id is required")
	}
	if err := validateRawControlBytes("output_id", outputID); err != nil {
		return nil, err
	}
	if err := validateRawControlBytes("output name", req.GetName()); err != nil {
		return nil, err
	}

	// Serialize under s.opMtx with an uncancellable context so UNKNOWN safety halts finish.
	safeCtx := context.WithoutCancel(ctx)
	unlock, err := s.opMtx.Lock(safeCtx)
	if err != nil {
		return nil, err
	}
	defer unlock()
	s.advanceDeadlinesOp(safeCtx)

	// Record the report and halt live motion when an output reports UNKNOWN.
	var resp *ReportOutputResponse
	var eff *pendingSideEffect
	s.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		// Update or insert the output entry with the reported status.
		now := s.now()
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
			eff = s.haltLiveRunLocked(now, "Output "+name+" reported unknown")
		} else if !s.readinessRequired && s.allOutputsReportedLocked() {
			s.outputsLostPending = false
		}
		if eff == nil {
			s.revision++
			broadcast()
		}
		resp = &ReportOutputResponse{
			Snapshot: s.snapshotLocked(now),
		}
	})

	// Execute any safety stop dispatch and checkpoint persistence under s.opMtx.
	if eff != nil {
		s.execSideEffectOp(safeCtx, eff)
		s.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
			resp.Snapshot = s.snapshotLocked(s.now())
		})
	}
	return resp, nil
}

// CheckReadiness probes tracked outputs and clears unknown and
// readiness-required blocks once every output confirms ready.
func (s *RunService) CheckReadiness(ctx context.Context, req *CheckReadinessRequest) (*CheckReadinessResponse, error) {
	// Reject control bytes on caller and output identifiers before locking.
	if err := validateRawControlBytes("holder_id", req.GetHolderId()); err != nil {
		return nil, err
	}
	if err := validateRawControlBytes("lease_id", req.GetLeaseId()); err != nil {
		return nil, err
	}
	for _, id := range req.GetOutputIds() {
		if err := validateRawControlBytes("output_id", id); err != nil {
			return nil, err
		}
	}

	// Serialize readiness probes with live output commands under s.opMtx.
	unlock, err := s.opMtx.Lock(ctx)
	if err != nil {
		return nil, err
	}
	defer unlock()
	safeCtx := context.WithoutCancel(ctx)
	s.advanceDeadlinesOp(safeCtx)

	// Validate lease authority and non-live phase, and select outputs to probe.
	var refused string
	var probeIDs []string
	var snap *RunSnapshot
	s.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		// Check control lease ownership before probing outputs.
		now := s.now()
		if reason := s.checkLeaseAuthorityLocked(req.GetHolderId(), req.GetLeaseId()); reason != "" {
			refused = reason
			snap = s.snapshotLocked(now)
			return
		}

		// Require the run to be STOPPED or in ESTOP before probing readiness.
		state := s.run.State()
		if state != TimelineRunState_TIMELINE_RUN_STATE_STOPPED &&
			state != TimelineRunState_TIMELINE_RUN_STATE_ESTOP {
			refused = "stop or disarm the run before checking readiness"
			snap = s.snapshotLocked(now)
			return
		}

		// Select requested outputs or every tracked output for probing.
		if len(req.GetOutputIds()) > 0 {
			probeIDs = dedupeSortedIDs(req.GetOutputIds())
		} else {
			probeIDs = slices.Sorted(maps.Keys(s.outputs))
		}
	})
	if refused != "" {
		return &CheckReadinessResponse{
			Ready:         false,
			RefusedReason: refused,
			Snapshot:      snap,
		}, nil
	}

	// Probe every registered Output handler outside s.bcast while holding s.opMtx.
	outcomes := make([]outputStopOutcome, 0, len(probeIDs))
	for _, id := range probeIDs {
		handler, ok := s.outputHandlers[id]
		if !ok {
			continue
		}
		res, probeErr := handler.CheckReadiness(ctx, id)
		detail := res.Detail
		if probeErr != nil && detail == "" {
			detail = probeErr.Error()
		}
		outcomes = append(outcomes, outputStopOutcome{
			outputID:  id,
			confirmed: probeErr == nil && res.Confirmed,
			detail:    detail,
		})
	}

	// Apply probe results under s.bcast and clear readiness blocking when all report ready.
	var ready bool
	var cp *RunCheckpoint
	s.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		// Record each registered Output handler readiness result.
		now := s.now()
		probed := make(map[string]struct{}, len(outcomes))
		for _, out := range outcomes {
			probed[out.outputID] = struct{}{}
			entry := s.ensureOutputEntryLocked(out.outputID)
			if out.confirmed {
				entry.Status = OutputReportStatus_OUTPUT_REPORT_STATUS_CONFIRMED
				entry.Detail = cmp.Or(out.detail, "Ready")
				entry.ReportedAtUnixMs = now.UnixMilli()
			} else {
				entry.Status = OutputReportStatus_OUTPUT_REPORT_STATUS_UNKNOWN
				entry.Detail = cmp.Or(out.detail, "Readiness check unconfirmed")
				entry.ReportedAtUnixMs = 0
			}
		}

		// Promote already-stopped outputs without in-process handlers to confirmed ready.
		for _, id := range probeIDs {
			if _, ok := probed[id]; ok {
				continue
			}
			entry := s.outputs[id]
			if entry == nil {
				continue
			}
			if entry.GetStatus() == OutputReportStatus_OUTPUT_REPORT_STATUS_STOPPED {
				entry.Status = OutputReportStatus_OUTPUT_REPORT_STATUS_CONFIRMED
				entry.Detail = "Ready"
				entry.ReportedAtUnixMs = now.UnixMilli()
			}
		}

		// Clear readinessRequired and outputsLostPending only when every output is known.
		if s.allOutputsReportedLocked() {
			s.readinessRequired = false
			s.outputsLostPending = false
			ready = true
		} else {
			s.readinessRequired = true
			refused = s.unknownOutputsRefusalLocked("readiness check failed")
		}
		cp = s.checkpointLocked(now)
	})

	// Persist updated readiness status under s.opMtx, then broadcast to watchers.
	s.saveCheckpointOp(safeCtx, cp)
	s.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		s.revision++
		broadcast()
		snap = s.snapshotLocked(s.now())
	})
	return &CheckReadinessResponse{
		Ready:         ready,
		RefusedReason: refused,
		Snapshot:      snap,
	}, nil
}

// handleArmCommand validates authority, readiness, named target outputs, and
// SafetyBounds, dispatches OutputCommandArm only to the named targets while
// keeping state STOPPED until every output confirms arming, and atomically
// rolls back already-armed outputs on any failure.
func (s *RunService) handleArmCommand(ctx context.Context, req *SendCommandRequest) (*SendCommandResponse, error) {
	// Serialize arming with every other live command and deadline under s.opMtx.
	unlock, err := s.opMtx.Lock(ctx)
	if err != nil {
		return nil, err
	}
	defer unlock()
	safeCtx := context.WithoutCancel(ctx)
	s.advanceDeadlinesOp(safeCtx)

	// Validate lease, readiness, and target outputs.
	var refused string
	var targets []string
	var snap *RunSnapshot
	s.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		// Enforce lease authority and output readiness first.
		now := s.now()
		if reason := s.checkLeaseAuthorityLocked(req.GetHolderId(), req.GetLeaseId()); reason != "" {
			refused = reason
			snap = s.snapshotLocked(now)
			return
		}
		if s.readinessRequired || !s.outputsKnownLocked() {
			refused = s.unknownOutputsRefusalLocked("readiness check required before rearming")
			snap = s.snapshotLocked(now)
			return
		}

		// Resolve the named arm targets.
		resolved, targetErr := s.resolveArmTargetsLocked(req.GetOutputIds())
		if targetErr != nil {
			refused = targetErr.Error()
			snap = s.snapshotLocked(now)
			return
		}
		targets = slices.Clone(resolved)
	})

	// Verify static SafetyBounds outside s.bcast, so watchers keep reading while it
	// samples the whole timeline. s.opMtx keeps the run unchanged meanwhile.
	if refused == "" {
		if verifyErr := s.run.VerifyArm(); verifyErr != nil {
			refused = verifyErr.Error()
			s.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
				snap = s.snapshotLocked(s.now())
			})
		}
	}
	if refused != "" {
		return &SendCommandResponse{
			Accepted:      false,
			RefusedReason: refused,
			Snapshot:      snap,
		}, nil
	}

	// Dispatch OutputCommandArm exclusively to the named target handlers while
	// run state remains STOPPED and s.opMtx blocks concurrent commands.
	armedSoFar := make([]string, 0, len(targets))
	var failedID string
	var armErr error
	for _, id := range targets {
		handler, ok := s.outputHandlers[id]
		if !ok {
			continue
		}
		if err := handler.SendLiveCommand(ctx, OutputCommand{
			OutputID:   id,
			Kind:       OutputCommandArm,
			TimelineNs: 0,
		}); err != nil {
			failedID = id
			armErr = err
			break
		}
		armedSoFar = append(armedSoFar, id)
	}

	// Every named output armed cleanly; now transition STOPPED -> ARMED.
	var cp *RunCheckpoint
	if armErr == nil {
		s.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
			// Transition the verified timeline into ARMED and clear replay mode.
			if armErr = s.run.armVerified(); armErr != nil {
				return
			}
			s.replayMode = false
			s.loopCount = 0

			// Clear simulation hold state and reset the playhead at zero.
			s.clearSimHoldLocked()
			s.playheadBaseNs = 0
			s.playheadRunning = false

			// Commit safety verification flags, named armed targets, and checkpoint.
			s.boundsLoaded = true
			s.safetyVerified = true
			s.armedOutputIDs = slices.Clone(targets)
			cp = s.checkpointLocked(s.now())
		})
	}

	// Roll back already-armed outputs using an uncancellable context on failure.
	if armErr != nil {
		outcomes := make([]outputStopOutcome, 0, len(armedSoFar)+1)
		if failedID != "" {
			outcomes = append(outcomes, outputStopOutcome{
				outputID:  failedID,
				confirmed: false,
				detail:    "Arm failed: " + armErr.Error(),
			})
		}
		for _, id := range armedSoFar {
			handler := s.outputHandlers[id]
			res, stopErr := handler.StopOutput(safeCtx, OutputCommand{
				OutputID: id,
				Kind:     OutputCommandStop,
				Reason:   "Arm rollback",
			})
			detail := res.Detail
			if stopErr != nil && detail == "" {
				detail = stopErr.Error()
			}
			outcomes = append(outcomes, outputStopOutcome{
				outputID:  id,
				confirmed: stopErr == nil && res.Confirmed,
				detail:    detail,
			})
		}

		// Record rollback outcomes requiring readiness, persist STOPPED, then broadcast.
		var rollbackCP *RunCheckpoint
		s.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
			// Reset armed state and record rollback outcomes requiring readiness.
			now := s.now()
			s.boundsLoaded = false
			s.armedOutputIDs = nil
			s.playheadBaseNs = 0
			s.playheadRunning = false
			s.applyStopOutcomesLocked(now, outcomes, true)
			rollbackCP = s.checkpointLocked(now)
		})
		s.saveCheckpointOp(safeCtx, rollbackCP)
		s.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
			s.revision++
			broadcast()
			snap = s.snapshotLocked(s.now())
		})
		return &SendCommandResponse{
			Accepted:      false,
			RefusedReason: armErr.Error(),
			Snapshot:      snap,
		}, nil
	}

	// Persist the armed checkpoint, then broadcast it.
	s.saveCheckpointOp(safeCtx, cp)
	s.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		s.revision++
		broadcast()
		snap = s.snapshotLocked(s.now())
	})
	return &SendCommandResponse{
		Accepted: true,
		Snapshot: snap,
	}, nil
}

// applyCommandLocked validates authority, output confirmation, and state
// transitions for req under s.bcast, returning any off-bcast side effect.
func (s *RunService) applyCommandLocked(now time.Time, req *SendCommandRequest) (bool, string, *pendingSideEffect) {
	// E-stop bypasses control lease checks during live phases.
	if req.GetCommand() == RunCommandKind_RUN_COMMAND_KIND_ESTOP {
		return s.applyEStopLocked(now, req.GetReason())
	}

	// Enforce exclusive control lease ownership for all other commands.
	if reason := s.checkLeaseAuthorityLocked(req.GetHolderId(), req.GetLeaseId()); reason != "" {
		return false, reason, nil
	}

	// Dispatch each command against the TimelineRun state machine.
	switch req.GetCommand() {
	case RunCommandKind_RUN_COMMAND_KIND_SIMULATE:
		ok, reason := s.applySimulateLocked(now)
		return ok, reason, nil
	case RunCommandKind_RUN_COMMAND_KIND_REPLAY:
		ok, reason := s.applyReplayLocked(now, req)
		return ok, reason, nil
	case RunCommandKind_RUN_COMMAND_KIND_SET_LOOP:
		ok, reason := s.applySetLoopLocked(now, req)
		return ok, reason, nil
	case RunCommandKind_RUN_COMMAND_KIND_DISARM:
		return s.applyDisarmLocked(now)
	case RunCommandKind_RUN_COMMAND_KIND_PLAY:
		return s.applyPlayLocked(now)
	case RunCommandKind_RUN_COMMAND_KIND_HOLD:
		return s.applyHoldLocked(now, req.GetGateSegmentId(), req.GetGateLabel(), req.GetTimelineNs())
	case RunCommandKind_RUN_COMMAND_KIND_GO:
		return s.applyGoLocked(now, req.GetGateSegmentId())
	case RunCommandKind_RUN_COMMAND_KIND_STOP:
		return s.applyStopLocked(now)
	case RunCommandKind_RUN_COMMAND_KIND_CLEAR_ESTOP:
		return s.applyClearEStopLocked(now)
	case RunCommandKind_RUN_COMMAND_KIND_SEEK:
		ok, reason := s.applySeekLocked(now, req.GetTimelineNs())
		return ok, reason, nil
	default:
		return false, "unknown run command", nil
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

// applyEStopLocked latches ESTOP during live phases, halts the playhead, and
// schedules emergency stops for all armed outputs plus checkpoint persistence.
func (s *RunService) applyEStopLocked(now time.Time, reason string) (bool, string, *pendingSideEffect) {
	switch s.run.State() {
	case TimelineRunState_TIMELINE_RUN_STATE_ARMED,
		TimelineRunState_TIMELINE_RUN_STATE_RUNNING,
		TimelineRunState_TIMELINE_RUN_STATE_HOLDING:
		posNs := s.currentTimelineNsLocked(now)
		targets := slices.Clone(s.armedOutputIDs)
		stopReason := cmp.Or(reason, "E-stop pressed")
		s.playheadBaseNs = posNs
		s.playheadRunning = false
		s.armedOutputIDs = nil
		s.clearSimHoldLocked()
		s.run.EStop(stopReason)
		return true, "", &pendingSideEffect{
			kind:             OutputCommandEStop,
			targets:          targets,
			timelineNs:       posNs,
			reason:           stopReason,
			recordStopStatus: true,
			checkpoint:       s.checkpointLocked(now),
		}
	default:
		return false, "E-stop applies only while armed, running, or holding", nil
	}
}

// applySimulateLocked starts dry-run simulation from STOPPED with zero output calls.
func (s *RunService) applySimulateLocked(now time.Time) (bool, string) {
	// Transition the state machine into SIMULATING.
	if err := s.run.Simulate(); err != nil {
		return false, err.Error()
	}

	// Clear live target state without touching any output.
	s.safetyVerified = true
	s.replayMode = false
	s.armedOutputIDs = nil
	s.clearSimHoldLocked()

	// Start the simulation playhead at zero or the active loop start.
	startNs := uint64(0)
	if s.loopEnabled && s.loopEndNs > s.loopStartNs {
		startNs = s.loopStartNs
		_ = s.run.Seek(startNs)
	}
	s.playheadBaseNs = startNs
	s.playheadStartedAt = now
	s.playheadRunning = s.durationNs > 0
	return true, ""
}

// applyReplayLocked enters non-live recording replay from STOPPED or
// SIMULATING without ever arming or reaching any output. All validation runs
// before mutating state so a refused REPLAY leaves STOPPED intact.
func (s *RunService) applyReplayLocked(now time.Time, req *SendCommandRequest) (bool, string) {
	// Validate current state and optional loop bounds before mutating TimelineRun.
	state := s.run.State()
	if state != TimelineRunState_TIMELINE_RUN_STATE_STOPPED &&
		state != TimelineRunState_TIMELINE_RUN_STATE_SIMULATING {
		return false, "replay is only allowed while stopped or simulating"
	}
	var loopStart, loopEnd uint64
	if req.GetLoopEnabled() {
		var err error
		loopStart, loopEnd, err = s.validateLoopRangeLocked(req.GetLoopStartNs(), req.GetLoopEndNs())
		if err != nil {
			return false, err.Error()
		}
	}

	// Transition STOPPED -> SIMULATING only after all inputs are validated.
	if state == TimelineRunState_TIMELINE_RUN_STATE_STOPPED {
		if err := s.run.Simulate(); err != nil {
			return false, err.Error()
		}
	}
	if req.GetLoopEnabled() {
		s.loopEnabled = true
		s.loopStartNs = loopStart
		s.loopEndNs = loopEnd
	}

	// Clamp the replay playhead to the timeline or active loop window.
	startNs := req.GetTimelineNs()
	if s.durationNs > 0 {
		startNs = min(startNs, s.durationNs)
	}
	if s.loopEnabled && (startNs < s.loopStartNs || startNs >= s.loopEndNs) {
		startNs = s.loopStartNs
	}
	_ = s.run.Seek(startNs)

	// Enter disarmed replay mode and advance the playhead with zero output calls.
	s.safetyVerified = true
	s.replayMode = true
	s.armedOutputIDs = nil
	s.clearSimHoldLocked()
	s.playheadBaseNs = startNs
	s.playheadStartedAt = now
	s.playheadRunning = s.durationNs > 0
	return true, ""
}

// applySetLoopLocked configures or clears the preview or live loop range
// without touching outputs; refused only while ESTOP is latched.
func (s *RunService) applySetLoopLocked(now time.Time, req *SendCommandRequest) (bool, string) {
	// Refuse loop changes while ESTOP is latched.
	state := s.run.State()
	if state == TimelineRunState_TIMELINE_RUN_STATE_ESTOP {
		return false, "cannot configure loop while E-stop is latched"
	}
	if err := s.setLoopRangeLocked(req.GetLoopEnabled(), req.GetLoopStartNs(), req.GetLoopEndNs()); err != nil {
		return false, err.Error()
	}

	// Rebase an active simulation/replay playhead inside the new loop window.
	if s.loopEnabled && state == TimelineRunState_TIMELINE_RUN_STATE_SIMULATING {
		posNs := s.currentTimelineNsLocked(now)
		if posNs < s.loopStartNs || posNs >= s.loopEndNs {
			s.playheadBaseNs = s.loopStartNs
			s.playheadStartedAt = now
			_ = s.run.Seek(s.loopStartNs)
		}
	}
	return true, ""
}

// validateLoopRangeLocked clamps endNs to timeline duration and verifies a
// positive span without mutating loop fields.
func (s *RunService) validateLoopRangeLocked(startNs, endNs uint64) (uint64, uint64, error) {
	// Default zero endNs to durationNs and clamp to the timeline end.
	if endNs == 0 && s.durationNs > startNs {
		endNs = s.durationNs
	}
	if s.durationNs > 0 {
		endNs = min(endNs, s.durationNs)
	}
	if endNs <= startNs {
		return 0, 0, errors.New("loop_end_ns must be greater than loop_start_ns")
	}
	return startNs, endNs, nil
}

// setLoopRangeLocked validates and stores the loop range under s.bcast.
func (s *RunService) setLoopRangeLocked(enabled bool, startNs, endNs uint64) error {
	// Clear the loop range when disabling looping.
	if !enabled {
		s.loopEnabled = false
		s.loopStartNs = 0
		s.loopEndNs = 0
		s.loopCount = 0
		return nil
	}

	// Validate and store the active loop window.
	validStart, validEnd, err := s.validateLoopRangeLocked(startNs, endNs)
	if err != nil {
		return err
	}
	if s.loopStartNs != validStart || s.loopEndNs != validEnd {
		s.loopCount = 0
	}
	s.loopEnabled = true
	s.loopStartNs = validStart
	s.loopEndNs = validEnd
	return nil
}

// applyDisarmLocked disarms an ARMED run back to STOPPED and commands safe stop
// on every armed output.
func (s *RunService) applyDisarmLocked(now time.Time) (bool, string, *pendingSideEffect) {
	// Require ARMED state and transition back to STOPPED.
	if s.run.State() != TimelineRunState_TIMELINE_RUN_STATE_ARMED {
		return false, "run is not armed", nil
	}
	targets := slices.Clone(s.armedOutputIDs)
	if err := s.run.Stop(); err != nil {
		return false, err.Error(), nil
	}

	// Clear armed outputs and rewind the playhead to zero.
	s.boundsLoaded = false
	s.armedOutputIDs = nil
	s.clearSimHoldLocked()
	s.playheadBaseNs = 0
	s.playheadRunning = false
	return true, "", &pendingSideEffect{
		kind:             OutputCommandStop,
		targets:          targets,
		timelineNs:       0,
		reason:           "Disarmed",
		recordStopStatus: true,
		checkpoint:       s.checkpointLocked(now),
	}
}

// applyPlayLocked transitions ARMED -> RUNNING once outputs are confirmed and
// schedules OutputCommandPlay only on the named armed outputs.
func (s *RunService) applyPlayLocked(now time.Time) (bool, string, *pendingSideEffect) {
	// Require confirmed outputs and no pending readiness check.
	if s.readinessRequired || !s.outputsKnownLocked() {
		return false, s.unknownOutputsRefusalLocked("readiness check required before playing"), nil
	}
	if err := s.run.Start(); err != nil {
		return false, err.Error(), nil
	}

	// Start advancing the live playhead and schedule live play on armed outputs.
	s.clearSimHoldLocked()
	s.playheadBaseNs = s.run.Snapshot().TimelineNs
	s.playheadStartedAt = now
	s.playheadRunning = true
	return true, "", &pendingSideEffect{
		kind:       OutputCommandPlay,
		targets:    slices.Clone(s.armedOutputIDs),
		timelineNs: s.playheadBaseNs,
		checkpoint: s.checkpointLocked(now),
	}
}

// applyHoldLocked pauses a RUNNING or SIMULATING run at a gate or manual hold.
func (s *RunService) applyHoldLocked(now time.Time, segmentID, label string, atNs uint64) (bool, string, *pendingSideEffect) {
	// Resolve the hold position from the live playhead unless explicitly passed.
	posNs := s.currentTimelineNsLocked(now)
	if atNs > 0 {
		posNs = min(atNs, s.durationNs)
	}
	holdLabel := cmp.Or(label, "Operator hold")

	// Handle simulation rehearsal hold without touching outputs or checkpoints.
	if s.run.State() == TimelineRunState_TIMELINE_RUN_STATE_SIMULATING {
		if s.simHolding {
			return false, "simulation is already holding", nil
		}
		s.playheadBaseNs = posNs
		s.playheadRunning = false
		s.simHolding = true
		s.simHoldSegmentID = segmentID
		s.simHoldLabel = holdLabel
		s.simHoldAtNs = posNs
		_ = s.run.Seek(posNs)
		return true, "", nil
	}

	// Hold a live RUNNING timeline at a named gate or manual operator hold.
	if segmentID != "" {
		if err := s.run.HoldAtGate(segmentID, holdLabel); err != nil {
			return false, err.Error(), nil
		}
	} else if err := s.run.HoldManual(holdLabel, posNs); err != nil {
		return false, err.Error(), nil
	}
	s.playheadBaseNs = posNs
	s.playheadRunning = false
	return true, "", &pendingSideEffect{
		kind:       OutputCommandHold,
		targets:    slices.Clone(s.armedOutputIDs),
		timelineNs: posNs,
		segmentID:  segmentID,
		checkpoint: s.checkpointLocked(now),
	}
}

// applyGoLocked releases a live gate hold or simulation rehearsal hold.
func (s *RunService) applyGoLocked(now time.Time, segmentID string) (bool, string, *pendingSideEffect) {
	// Resume a paused simulation rehearsal without touching outputs.
	if s.run.State() == TimelineRunState_TIMELINE_RUN_STATE_SIMULATING {
		if !s.simHolding {
			return false, "simulation is not holding at a gate", nil
		}
		if segmentID != "" && segmentID != s.simHoldSegmentID {
			return false, "holding at another gate", nil
		}
		s.run.MarkGateReleased(s.simHoldSegmentID)
		s.clearSimHoldLocked()
		s.playheadStartedAt = now
		s.playheadRunning = s.durationNs > 0
		return true, "", nil
	}

	// Resume a live HOLDING run only while outputs are confirmed and ready.
	if s.readinessRequired || !s.outputsKnownLocked() {
		return false, s.unknownOutputsRefusalLocked("readiness check required before resuming"), nil
	}
	if err := s.run.Go(segmentID); err != nil {
		return false, err.Error(), nil
	}
	s.playheadStartedAt = now
	s.playheadRunning = true
	return true, "", &pendingSideEffect{
		kind:       OutputCommandPlay,
		targets:    slices.Clone(s.armedOutputIDs),
		timelineNs: s.playheadBaseNs,
		checkpoint: s.checkpointLocked(now),
	}
}

// applyStopLocked stops simulation/replay without output calls, or stops a
// live RUNNING/HOLDING run and commands stop confirmation from armed outputs.
func (s *RunService) applyStopLocked(now time.Time) (bool, string, *pendingSideEffect) {
	// Require Disarm when ARMED; capture live status before stopping.
	prevState := s.run.State()
	if prevState == TimelineRunState_TIMELINE_RUN_STATE_ARMED {
		return false, "disarm an armed run to stop", nil
	}
	posNs := s.currentTimelineNsLocked(now)
	targets := slices.Clone(s.armedOutputIDs)
	if err := s.run.Stop(); err != nil {
		return false, err.Error(), nil
	}

	// Reset playhead, replay flag, and armed outputs to stopped.
	s.clearSimHoldLocked()
	s.replayMode = false
	s.playheadBaseNs = 0
	s.playheadRunning = false
	s.armedOutputIDs = nil
	if prevState == TimelineRunState_TIMELINE_RUN_STATE_SIMULATING {
		return true, "", nil
	}
	s.boundsLoaded = false
	return true, "", &pendingSideEffect{
		kind:             OutputCommandStop,
		targets:          targets,
		timelineNs:       posNs,
		reason:           "Stopped",
		recordStopStatus: true,
		checkpoint:       s.checkpointLocked(now),
	}
}

// applyClearEStopLocked clears a latched ESTOP once outputs are confirmed.
func (s *RunService) applyClearEStopLocked(now time.Time) (bool, string, *pendingSideEffect) {
	// Require confirmed outputs and no pending readiness check before clearing.
	if s.readinessRequired || !s.outputsKnownLocked() {
		return false, s.unknownOutputsRefusalLocked("readiness check required before clearing E-stop"), nil
	}
	if err := s.run.ResetEStop(); err != nil {
		return false, err.Error(), nil
	}

	// Reset playhead, disarm bounds, and persist the clean STOPPED checkpoint.
	s.boundsLoaded = false
	s.armedOutputIDs = nil
	s.clearSimHoldLocked()
	s.playheadBaseNs = 0
	s.playheadRunning = false
	return true, "", &pendingSideEffect{
		checkpoint: s.checkpointLocked(now),
	}
}

// applySeekLocked moves the playhead while STOPPED or SIMULATING without
// reaching any output.
func (s *RunService) applySeekLocked(now time.Time, atNs uint64) (bool, string) {
	// Clamp the requested offset to the Timeline duration and seek the run.
	clamped := atNs
	if s.durationNs > 0 {
		clamped = min(atNs, s.durationNs)
	}
	if err := s.run.Seek(clamped); err != nil {
		return false, err.Error()
	}

	// Clear any stale simulation gate hold and reopen gates at or after clamped.
	s.clearSimHoldLocked()
	s.run.ReopenGatesFrom(clamped)
	s.playheadBaseNs = clamped
	s.playheadStartedAt = now
	return true, ""
}

// advanceDeadlinesOp evaluates due deadlines under s.opMtx, runs any resulting
// output stops or holds and checkpoint saves atomically, and broadcasts.
func (s *RunService) advanceDeadlinesOp(ctx context.Context) bool {
	// Advance deadlines under s.bcast and capture any off-bcast side effect.
	var changed bool
	var eff *pendingSideEffect
	s.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		changed, eff = s.checkDeadlinesLocked(s.now())
		if changed && eff == nil {
			broadcast()
		}
	})

	// Run any output dispatch and checkpoint persistence under s.opMtx.
	if eff != nil {
		s.execSideEffectOp(context.WithoutCancel(ctx), eff)
	}
	return changed
}

// hasDueDeadlineLocked reports whether a lease expiry, gate hit, loop wrap, or
// timeline end is due at now under s.bcast.
func (s *RunService) hasDueDeadlineLocked(now time.Time) bool {
	nextAt, has := s.nextDeadlineLocked(now)
	return has && !now.Before(nextAt)
}

// checkDeadlinesLocked enforces control lease expiry, refreshes condition-gate
// staleness even while paused, and advances a running playhead across any
// reached gate, loop end, or timeline end.
func (s *RunService) checkDeadlinesLocked(now time.Time) (bool, *pendingSideEffect) {
	// Expire an overdue control lease first: stops commands and marks outputs unknown.
	if s.lease.Status == ControlLeaseStatus_CONTROL_LEASE_STATUS_HELD &&
		now.UnixMilli() >= s.lease.ExpiresAtUnixMs {
		return true, s.expireLeaseLocked(now)
	}

	// Refresh active WAIT_CONDITION holds even while the playhead is paused so
	// fresh-false readings transition to SIGNAL_STALE once max_age_ns elapses.
	if s.run.RefreshConditionHold(now.UnixMilli()) {
		if s.run.State() == TimelineRunState_TIMELINE_RUN_STATE_RUNNING {
			s.playheadStartedAt = now
			s.playheadRunning = true
			return true, &pendingSideEffect{
				kind:       OutputCommandPlay,
				targets:    slices.Clone(s.armedOutputIDs),
				timelineNs: s.playheadBaseNs,
				checkpoint: s.checkpointLocked(now),
			}
		}
		s.revision++
		return true, nil
	}
	if s.run.State() == TimelineRunState_TIMELINE_RUN_STATE_SIMULATING &&
		s.simHolding &&
		s.simHoldPortName != "" &&
		s.refreshSimConditionHoldLocked(now) {
		s.revision++
		return true, nil
	}

	// Advance a running playhead to any reached gate, loop end, or timeline end.
	if !s.playheadRunning {
		return false, nil
	}
	return s.advancePlayheadDeadlinesLocked(now)
}

// refreshSimConditionHoldLocked re-evaluates an active SIMULATING condition
// hold against the latest stored signal at now under s.bcast.
func (s *RunService) refreshSimConditionHoldLocked(now time.Time) bool {
	// Look up the held simulation condition gate and re-evaluate it against the latest signal.
	cg := s.run.ConditionGateBySegmentID(s.simHoldSegmentID)
	if cg == nil {
		return false
	}
	ok, reason, msg := EvaluateConditionGate(cg, s.run.ConditionSignal(s.simHoldPortName), now.UnixMilli())
	if ok {
		s.run.MarkGateReleased(s.simHoldSegmentID)
		s.clearSimHoldLocked()
		s.playheadStartedAt = now
		s.playheadRunning = true
		return true
	}
	changed := s.simHoldReason != reason || s.simHoldLabel != msg
	s.simHoldReason = reason
	s.simHoldLabel = msg
	return changed
}

// expireLeaseLocked transitions an expired lease into LOST.
func (s *RunService) expireLeaseLocked(now time.Time) *pendingSideEffect {
	return s.loseLeaseLocked(
		now,
		"control lease expired",
		"Control lease lost; waiting for output report",
	)
}

// loseLeaseLocked transitions the active lease into LOST with lostReason,
// halts any active simulation or live run, marks tracked outputs unknown until
// reported, and returns any off-bcast stop and checkpoint side effect.
func (s *RunService) loseLeaseLocked(now time.Time, lostReason, outputDetail string) *pendingSideEffect {
	// Record the lost holder and clear active lease ownership.
	s.boundLeaseID = ""
	s.lease = ControlLease{
		Status:         ControlLeaseStatus_CONTROL_LEASE_STATUS_LOST,
		LastHolderId:   s.lease.HolderId,
		LastHolderName: s.lease.HolderName,
		DeviceKey:      s.deviceKey,
		LostReason:     lostReason,
	}

	// Stop active commands and motion immediately while preserving latched ESTOP.
	prevState := s.run.State()
	posNs := s.currentTimelineNsLocked(now)
	targets := slices.Clone(s.armedOutputIDs)
	s.playheadRunning = false
	s.replayMode = false
	s.armedOutputIDs = nil
	s.clearSimHoldLocked()
	switch prevState {
	case TimelineRunState_TIMELINE_RUN_STATE_SIMULATING,
		TimelineRunState_TIMELINE_RUN_STATE_ARMED,
		TimelineRunState_TIMELINE_RUN_STATE_RUNNING,
		TimelineRunState_TIMELINE_RUN_STATE_HOLDING:
		_ = s.run.Stop()
		s.boundsLoaded = false
		s.playheadBaseNs = 0
	}

	// Mark every tracked output unknown until it reports back.
	s.outputsLostPending = true
	for _, out := range s.outputs {
		out.Status = OutputReportStatus_OUTPUT_REPORT_STATUS_UNKNOWN
		out.Detail = outputDetail
		out.ReportedAtUnixMs = 0
	}

	// Stop any previously armed outputs and persist the disarmed state when live.
	if len(targets) == 0 && prevState != TimelineRunState_TIMELINE_RUN_STATE_ARMED &&
		prevState != TimelineRunState_TIMELINE_RUN_STATE_RUNNING &&
		prevState != TimelineRunState_TIMELINE_RUN_STATE_HOLDING {
		s.revision++
		return nil
	}
	return &pendingSideEffect{
		kind:             OutputCommandStop,
		targets:          targets,
		timelineNs:       posNs,
		reason:           "Control lease lost",
		recordStopStatus: false,
		checkpoint:       s.checkpointLocked(now),
	}
}

// advancePlayheadDeadlinesLocked transitions a running or simulating playhead
// when it reaches an unreleased WAIT_OPERATOR gate, a non-live loop end, or
// the end of the timeline.
func (s *RunService) advancePlayheadDeadlinesLocked(now time.Time) (bool, *pendingSideEffect) {
	// Compute raw elapsed position before clamping to check loop and end bounds.
	state := s.run.State()
	if state != TimelineRunState_TIMELINE_RUN_STATE_RUNNING &&
		state != TimelineRunState_TIMELINE_RUN_STATE_SIMULATING {
		s.playheadRunning = false
		return false, nil
	}
	rawPosNs := s.rawTimelineNsLocked(now)

	// Check for the next unreleased gate unless in recording replay or at/past
	// the exclusive loopEndNs boundary.
	if state != TimelineRunState_TIMELINE_RUN_STATE_SIMULATING || !s.replayMode {
		nextGate := s.run.NextUnreleasedGate(s.playheadBaseNs)
		if nextGate != nil && rawPosNs >= nextGate.GetStartNs() &&
			(!s.loopEnabled || nextGate.GetStartNs() < s.loopEndNs) {
			gateNs := nextGate.GetStartNs()
			gateLabel := cmp.Or(nextGate.GetGateLabel(), nextGate.GetName(), "Gate")
			if state == TimelineRunState_TIMELINE_RUN_STATE_SIMULATING {
				reason := GateHoldReason_GATE_HOLD_REASON_OPERATOR
				port := ""
				if nextGate.GetGateMode() == s4wave_timeline.SegmentGateMode_SEGMENT_GATE_MODE_WAIT_CONDITION {
					cg := nextGate.GetConditionGate()
					port = cg.GetPortName()
					ok, rsn, msg := EvaluateConditionGate(cg, s.run.ConditionSignal(port), now.UnixMilli())
					if ok {
						s.run.MarkGateReleased(nextGate.GetId())
						s.revision++
						return true, nil
					}
					reason = rsn
					gateLabel = msg
				}
				s.playheadBaseNs = gateNs
				s.playheadRunning = false
				s.simHolding = true
				s.simHoldSegmentID = nextGate.GetId()
				s.simHoldLabel = gateLabel
				s.simHoldAtNs = gateNs
				s.simHoldReason = reason
				s.simHoldPortName = port
				_ = s.run.Seek(gateNs)
				s.revision++
				return true, nil
			}
			snap, _ := s.run.AdvanceAt(gateNs, now.UnixMilli())
			if snap.State == TimelineRunState_TIMELINE_RUN_STATE_HOLDING {
				s.playheadBaseNs = gateNs
				s.playheadRunning = false
				return true, &pendingSideEffect{
					kind:       OutputCommandHold,
					targets:    slices.Clone(s.armedOutputIDs),
					timelineNs: gateNs,
					segmentID:  nextGate.GetId(),
					checkpoint: s.checkpointLocked(now),
				}
			}
			s.revision++
			return true, nil
		}
	}

	// Wrap simulation/replay or live playback loops across [loopStartNs, loopEndNs).
	if s.loopEnabled && s.loopEndNs > s.loopStartNs && rawPosNs >= s.loopEndNs {
		if state == TimelineRunState_TIMELINE_RUN_STATE_SIMULATING {
			span := s.loopEndNs - s.loopStartNs
			laps := (rawPosNs - s.loopStartNs) / span
			wrapped := s.loopStartNs + (rawPosNs-s.loopStartNs)%span
			s.playheadBaseNs = wrapped
			s.playheadStartedAt = now
			s.loopCount += laps
			s.run.WrapTo(wrapped, s.loopStartNs)
			s.revision++
			return true, nil
		}
		s.playheadBaseNs = s.loopStartNs
		s.playheadStartedAt = now
		s.playheadRunning = true
		s.loopCount++
		s.run.WrapTo(s.loopStartNs, s.loopStartNs)
		s.revision++
		return true, nil
	}

	// Finish the run when the playhead reaches the end of the timeline.
	if s.durationNs > 0 && rawPosNs >= s.durationNs {
		targets := slices.Clone(s.armedOutputIDs)
		_ = s.run.Stop()
		s.clearSimHoldLocked()
		s.replayMode = false
		s.playheadBaseNs = 0
		s.playheadRunning = false
		s.armedOutputIDs = nil
		if state == TimelineRunState_TIMELINE_RUN_STATE_SIMULATING {
			s.revision++
			return true, nil
		}
		s.boundsLoaded = false
		return true, &pendingSideEffect{
			kind:             OutputCommandStop,
			targets:          targets,
			timelineNs:       s.durationNs,
			reason:           "Timeline finished",
			recordStopStatus: true,
			checkpoint:       s.checkpointLocked(now),
		}
	}
	return false, nil
}

// nextDeadlineLocked returns the earliest upcoming lease expiry, gate hit,
// preview loop wrap, or timeline end deadline under s.bcast.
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
	if staleAt, ok := s.conditionStaleDeadlineLocked(); ok {
		consider(staleAt)
	}

	// Consider the next gate, loop wrap, or end-of-timeline when running.
	if s.playheadRunning {
		posNs := s.rawTimelineNsLocked(now)
		state := s.run.State()
		var stopNs uint64
		hasStop := false
		if state != TimelineRunState_TIMELINE_RUN_STATE_SIMULATING || !s.replayMode {
			if gate := s.run.NextUnreleasedGate(s.playheadBaseNs); gate != nil &&
				(!s.loopEnabled || gate.GetStartNs() < s.loopEndNs) {
				stopNs = gate.GetStartNs()
				hasStop = true
			}
		}
		if !hasStop && s.loopEnabled && s.loopEndNs > s.loopStartNs {
			stopNs = s.loopEndNs
			hasStop = true
		} else if !hasStop && s.durationNs > 0 {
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

// conditionStaleDeadlineLocked returns the wall time when an active fresh-false
// WAIT_CONDITION hold transitions to SIGNAL_STALE under s.bcast.
func (s *RunService) conditionStaleDeadlineLocked() (time.Time, bool) {
	// Identify the held WAIT_CONDITION segment and port for live or sim holds.
	core := s.run.Snapshot()
	var segID, port string
	if core.State == TimelineRunState_TIMELINE_RUN_STATE_HOLDING &&
		core.HoldingReason == GateHoldReason_GATE_HOLD_REASON_CONDITION_FALSE {
		segID = core.HoldingSegmentID
		port = core.HoldingPortName
	} else if core.State == TimelineRunState_TIMELINE_RUN_STATE_SIMULATING &&
		s.simHolding &&
		s.simHoldReason == GateHoldReason_GATE_HOLD_REASON_CONDITION_FALSE {
		segID = s.simHoldSegmentID
		port = s.simHoldPortName
	}
	if segID == "" || port == "" {
		return time.Time{}, false
	}

	// Compute the first millisecond where nowUnixMs - observedAt > maxAgeMs.
	cg := s.run.ConditionGateBySegmentID(segID)
	sig := s.run.ConditionSignal(port)
	if cg == nil || sig.SizeVT() == 0 || sig.GetObservedAtUnixMs() <= 0 {
		return time.Time{}, false
	}
	maxAgeMs := cg.GetMaxAgeNs() / nsPerMs
	return time.UnixMilli(sig.GetObservedAtUnixMs() + maxAgeMs + 1), true
}

// rawTimelineNsLocked computes the unclamped advancing playhead offset at now.
func (s *RunService) rawTimelineNsLocked(now time.Time) uint64 {
	if !s.playheadRunning {
		return s.playheadBaseNs
	}
	elapsed := now.Sub(s.playheadStartedAt)
	if elapsed <= 0 {
		return s.playheadBaseNs
	}
	return s.playheadBaseNs + uint64(elapsed)
}

// currentTimelineNsLocked computes the current playhead position in nanoseconds
// at now under s.bcast, wrapping preview loops and clamping to Timeline duration.
func (s *RunService) currentTimelineNsLocked(now time.Time) uint64 {
	raw := s.rawTimelineNsLocked(now)
	if s.playheadRunning &&
		s.run.State() == TimelineRunState_TIMELINE_RUN_STATE_SIMULATING &&
		s.loopEnabled && s.loopEndNs > s.loopStartNs && raw >= s.loopEndNs {
		span := s.loopEndNs - s.loopStartNs
		return s.loopStartNs + (raw-s.loopStartNs)%span
	}
	if s.durationNs > 0 {
		return min(raw, s.durationNs)
	}
	return raw
}

// execSideEffectOp executes Output dispatch, stop confirmation updates,
// durable RunCheckpoint persistence, and revision broadcast while the caller
// holds s.opMtx (never holding s.bcast across I/O).
func (s *RunService) execSideEffectOp(ctx context.Context, eff *pendingSideEffect) {
	// Skip when no off-bcast side effect is scheduled.
	if eff == nil {
		return
	}

	// Dispatch live output commands and record stop confirmations using an
	// uncancellable context so caller disconnect never skips safety stops.
	safeCtx := context.WithoutCancel(ctx)
	cpToPersist := eff.checkpoint
	if eff.kind != 0 && len(eff.targets) > 0 {
		outcomes := s.dispatchOutputCommand(safeCtx, eff)
		if eff.recordStopStatus && len(outcomes) > 0 {
			s.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
				// Record per-output stop confirmations and refresh the checkpoint.
				now := s.now()
				s.applyStopOutcomesLocked(now, outcomes, false)
				cpToPersist = s.checkpointLocked(now)
			})
		}
	}

	// Persist the durable RunCheckpoint before publishing the revision to watchers.
	s.saveCheckpointOp(safeCtx, cpToPersist)
	s.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		s.revision++
		broadcast()
	})
}

// dispatchOutputCommand delivers eff.kind only to registered Output handlers
// listed in eff.targets, collecting StopOutput outcomes when stopping.
func (s *RunService) dispatchOutputCommand(ctx context.Context, eff *pendingSideEffect) []outputStopOutcome {
	// Deliver live arm/play/hold commands without requesting stop confirmation.
	if eff.kind != OutputCommandStop && eff.kind != OutputCommandEStop {
		for _, id := range eff.targets {
			handler, ok := s.outputHandlers[id]
			if !ok {
				continue
			}
			_ = handler.SendLiveCommand(ctx, OutputCommand{
				OutputID:   id,
				Kind:       eff.kind,
				TimelineNs: eff.timelineNs,
				SegmentID:  eff.segmentID,
				Reason:     eff.reason,
			})
		}
		return nil
	}

	// Deliver stop or E-stop commands and collect each output's confirmation.
	outcomes := make([]outputStopOutcome, 0, len(eff.targets))
	for _, id := range eff.targets {
		handler, ok := s.outputHandlers[id]
		if !ok {
			continue
		}
		res, err := handler.StopOutput(ctx, OutputCommand{
			OutputID:   id,
			Kind:       eff.kind,
			TimelineNs: eff.timelineNs,
			Reason:     eff.reason,
		})
		detail := res.Detail
		if err != nil && detail == "" {
			detail = err.Error()
		}
		outcomes = append(outcomes, outputStopOutcome{
			outputID:  id,
			confirmed: err == nil && res.Confirmed,
			detail:    detail,
		})
	}
	return outcomes
}

// applyStopOutcomesLocked updates per-output confirmation status under s.bcast,
// marking any silent or errored output UNKNOWN and requiring a readiness check
// before rearming.
func (s *RunService) applyStopOutcomesLocked(now time.Time, outcomes []outputStopOutcome, forceReadiness bool) {
	anyUnconfirmed := forceReadiness
	for _, out := range outcomes {
		entry := s.ensureOutputEntryLocked(out.outputID)
		if out.confirmed {
			entry.Status = OutputReportStatus_OUTPUT_REPORT_STATUS_STOPPED
			entry.Detail = cmp.Or(out.detail, "Stopped")
			entry.ReportedAtUnixMs = now.UnixMilli()
		} else {
			entry.Status = OutputReportStatus_OUTPUT_REPORT_STATUS_UNKNOWN
			entry.Detail = cmp.Or(out.detail, "Stop unconfirmed; readiness check required")
			entry.ReportedAtUnixMs = 0
			anyUnconfirmed = true
		}
	}
	if anyUnconfirmed {
		s.readinessRequired = true
		s.outputsLostPending = true
	}
}

// saveCheckpointOp persists cp while the caller holds s.opMtx.
func (s *RunService) saveCheckpointOp(ctx context.Context, cp *RunCheckpoint) {
	if s.checkpointStore == nil || cp == nil {
		return
	}
	_ = s.checkpointStore.SaveCheckpoint(ctx, cp)
}

// applyRecoveryLocked restores the persisted RunCheckpoint under s.bcast,
// returning a new RunCheckpoint to persist if a live run was disarmed.
func (s *RunService) applyRecoveryLocked(now time.Time, cp *RunCheckpoint) *RunCheckpoint {
	// Reset process-local lease and preview timers on every daemon restart.
	s.lease = ControlLease{
		Status:    ControlLeaseStatus_CONTROL_LEASE_STATUS_AVAILABLE,
		DeviceKey: s.deviceKey,
	}
	s.playheadRunning = false
	s.replayMode = false
	s.loopEnabled = false
	s.loopStartNs = 0
	s.loopEndNs = 0
	s.loopCount = 0
	s.clearSimHoldLocked()

	// Restore any previously recorded per-output status entries.
	for _, saved := range cp.GetOutputs() {
		id := saved.GetOutputId()
		if id == "" {
			continue
		}
		entry := s.ensureOutputEntryLocked(id)
		entry.Name = cmp.Or(saved.GetName(), entry.Name, id)
		entry.Status = saved.GetStatus()
		entry.Detail = saved.GetDetail()
		entry.ReportedAtUnixMs = saved.GetReportedAtUnixMs()
	}

	// Recover according to the persisted pre-restart phase.
	switch cp.GetState() {
	case TimelineRunState_TIMELINE_RUN_STATE_HOLDING:
		// Preserve the hold with its segment, label, position, and armed outputs.
		s.run.RestoreHold(
			cp.GetTimelineNs(),
			cp.GetHoldingSegmentId(),
			cp.GetHoldingGateLabel(),
			cp.GetReleasedGateIds(),
		)
		s.playheadBaseNs = cp.GetTimelineNs()
		s.boundsLoaded = true
		s.safetyVerified = true
		s.armedOutputIDs = dedupeSortedIDs(cp.GetArmedOutputIds())
		s.readinessRequired = false
		s.outputsLostPending = false
		return nil

	case TimelineRunState_TIMELINE_RUN_STATE_ARMED,
		TimelineRunState_TIMELINE_RUN_STATE_RUNNING:
		// Disarm any live run on restart and mark its outputs unknown until checked.
		_ = s.run.Stop()
		s.playheadBaseNs = 0
		s.boundsLoaded = false
		s.safetyVerified = cp.GetSafetyVerified()
		s.armedOutputIDs = nil
		targets := cp.GetArmedOutputIds()
		if len(targets) == 0 {
			targets = slices.Sorted(maps.Keys(s.outputs))
		}
		for _, id := range targets {
			entry := s.ensureOutputEntryLocked(id)
			entry.Status = OutputReportStatus_OUTPUT_REPORT_STATUS_UNKNOWN
			entry.Detail = "Daemon restarted during live run; readiness check required"
			entry.ReportedAtUnixMs = 0
		}
		s.readinessRequired = true
		s.outputsLostPending = true
		return s.checkpointLocked(now)

	case TimelineRunState_TIMELINE_RUN_STATE_ESTOP:
		// Keep a latched E-stop latched across restart.
		s.run.RestoreEStop(cp.GetTimelineNs(), cp.GetEstopReason())
		s.playheadBaseNs = cp.GetTimelineNs()
		s.boundsLoaded = cp.GetBoundsLoaded()
		s.safetyVerified = cp.GetSafetyVerified()
		s.armedOutputIDs = nil
		s.readinessRequired = cp.GetReadinessRequired()
		s.outputsLostPending = cp.GetReadinessRequired() || !s.allOutputsReportedLocked()
		return nil

	default:
		// Stopped or ephemeral simulation always resumes disarmed in STOPPED.
		_ = s.run.Stop()
		s.playheadBaseNs = 0
		s.boundsLoaded = false
		s.safetyVerified = cp.GetSafetyVerified()
		s.armedOutputIDs = nil
		s.readinessRequired = cp.GetReadinessRequired()
		s.outputsLostPending = cp.GetReadinessRequired() || !s.allOutputsReportedLocked()
		return nil
	}
}

// resolveArmTargetsLocked validates and returns the sorted named outputs to
// arm under s.bcast. When requested is empty, it selects active non-muted
// Timeline tracks (or tracked outputs when the Timeline declares no tracks).
func (s *RunService) resolveArmTargetsLocked(requested []string) ([]string, error) {
	// Resolve default active outputs when no explicit output subset is named.
	if len(requested) == 0 {
		targets := s.run.ActiveTrackIDs()
		if len(targets) == 0 {
			targets = slices.Sorted(maps.Keys(s.outputs))
		}
		if len(targets) == 0 {
			return nil, errors.New("at least one output is required to arm")
		}
		return targets, nil
	}

	// Validate every explicitly named output exists and is known.
	targets := dedupeSortedIDs(requested)
	if len(targets) == 0 {
		return nil, errors.New("at least one non-empty output_id is required")
	}
	for _, id := range targets {
		_, tracked := s.outputs[id]
		_, registered := s.outputHandlers[id]
		if !tracked && !registered {
			return nil, errors.Errorf("unknown output %q", id)
		}
		entry := s.ensureOutputEntryLocked(id)
		if entry.GetStatus() == OutputReportStatus_OUTPUT_REPORT_STATUS_UNKNOWN {
			return nil, errors.Errorf("output %q is unknown; check readiness before arming", entry.GetName())
		}
	}
	return targets, nil
}

// ensureOutputEntryLocked returns the tracked OutputStatus entry for id,
// creating a confirmed entry if id was registered via WithOutput.
func (s *RunService) ensureOutputEntryLocked(id string) *OutputStatus {
	if existing, ok := s.outputs[id]; ok {
		return existing
	}
	entry := &OutputStatus{
		OutputId: id,
		Name:     id,
		Status:   OutputReportStatus_OUTPUT_REPORT_STATUS_CONFIRMED,
		Detail:   "Ready",
	}
	s.outputs[id] = entry
	return entry
}

// unknownOutputsRefusalLocked builds a clear refusal message naming unknown outputs.
func (s *RunService) unknownOutputsRefusalLocked(fallback string) string {
	var unknown []string
	for _, id := range slices.Sorted(maps.Keys(s.outputs)) {
		out := s.outputs[id]
		if out.GetStatus() == OutputReportStatus_OUTPUT_REPORT_STATUS_UNKNOWN {
			unknown = append(unknown, cmp.Or(out.GetName(), id))
		}
	}
	if len(unknown) > 0 {
		return fallback + ": outputs unknown (" + strings.Join(unknown, ", ") + ")"
	}
	return fallback
}

// outputsKnownLocked reports whether all tracked outputs have confirmed state
// and neither lost-lease confirmation nor a readiness check is pending.
func (s *RunService) outputsKnownLocked() bool {
	if s.outputsLostPending || s.readinessRequired {
		return false
	}
	return s.allOutputsReportedLocked()
}

// allOutputsReportedLocked reports whether every tracked output entry has
// CONFIRMED or STOPPED status.
func (s *RunService) allOutputsReportedLocked() bool {
	if len(s.outputs) == 0 {
		return !s.outputsLostPending && !s.readinessRequired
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
func (s *RunService) haltLiveRunLocked(now time.Time, reason string) *pendingSideEffect {
	switch s.run.State() {
	case TimelineRunState_TIMELINE_RUN_STATE_ARMED,
		TimelineRunState_TIMELINE_RUN_STATE_RUNNING,
		TimelineRunState_TIMELINE_RUN_STATE_HOLDING:
		posNs := s.currentTimelineNsLocked(now)
		targets := slices.Clone(s.armedOutputIDs)
		_ = s.run.Stop()
		s.boundsLoaded = false
		s.armedOutputIDs = nil
		s.clearSimHoldLocked()
		s.playheadBaseNs = 0
		s.playheadRunning = false
		return &pendingSideEffect{
			kind:             OutputCommandStop,
			targets:          targets,
			timelineNs:       posNs,
			reason:           reason,
			recordStopStatus: false,
			checkpoint:       s.checkpointLocked(now),
		}
	default:
		return nil
	}
}

// clearSimHoldLocked resets simulation rehearsal gate state under s.bcast.
func (s *RunService) clearSimHoldLocked() {
	// Clear active simulation hold flags, label, reason, and port.
	s.simHolding = false
	s.simHoldSegmentID = ""
	s.simHoldLabel = ""
	s.simHoldAtNs = 0
	s.simHoldReason = GateHoldReason_GATE_HOLD_REASON_UNKNOWN
	s.simHoldPortName = ""
}

// checkpointLocked builds the minimal durable RunCheckpoint under s.bcast.
func (s *RunService) checkpointLocked(now time.Time) *RunCheckpoint {
	// Capture current state machine fields and sorted output statuses.
	core := s.run.Snapshot()
	posNs := s.currentTimelineNsLocked(now)
	outputIDs := slices.Sorted(maps.Keys(s.outputs))
	outputs := make([]*OutputStatus, 0, len(outputIDs))
	for _, id := range outputIDs {
		outputs = append(outputs, s.outputs[id].CloneVT())
	}

	// Build the durable RunCheckpoint message.
	return &RunCheckpoint{
		State:             core.State,
		TimelineNs:        posNs,
		HoldingSegmentId:  core.HoldingSegmentID,
		HoldingGateLabel:  core.HoldingGateLabel,
		HoldingAtNs:       posNs,
		ReleasedGateIds:   s.run.ReleasedGateIDs(),
		ArmedOutputIds:    slices.Clone(s.armedOutputIDs),
		BoundsLoaded:      s.boundsLoaded,
		SafetyVerified:    s.safetyVerified,
		EstopLatched:      core.EStopLatched,
		EstopReason:       core.EStopReason,
		ReadinessRequired: s.readinessRequired,
		Outputs:           outputs,
		SavedAtUnixMs:     now.UnixMilli(),
	}
}

// snapshotLocked materializes a full RunSnapshot proto under s.bcast.
func (s *RunService) snapshotLocked(now time.Time) *RunSnapshot {
	// Capture core TimelineRun state and current playhead position.
	core := s.run.Snapshot()
	posNs := s.currentTimelineNsLocked(now)
	hasGateHold := core.State == TimelineRunState_TIMELINE_RUN_STATE_HOLDING
	holdingSegID := core.HoldingSegmentID
	holdingLabel := core.HoldingGateLabel

	// Overlay simulation hold metadata when rehearsal is paused at a gate.
	holdingAtNs := posNs
	holdingReason := core.HoldingReason
	holdingPortName := core.HoldingPortName
	if core.State == TimelineRunState_TIMELINE_RUN_STATE_SIMULATING && s.simHolding {
		hasGateHold = true
		holdingSegID = s.simHoldSegmentID
		holdingLabel = s.simHoldLabel
		holdingAtNs = s.simHoldAtNs
		holdingReason = s.simHoldReason
		holdingPortName = s.simHoldPortName
	}

	// Copy tracked outputs in deterministic ID order.
	outputIDs := slices.Sorted(maps.Keys(s.outputs))
	outputs := make([]*OutputStatus, 0, len(outputIDs))
	for _, id := range outputIDs {
		outputs = append(outputs, s.outputs[id].CloneVT())
	}

	// Build the complete authoritative RunSnapshot.
	return &RunSnapshot{
		Revision:          s.revision,
		State:             core.State,
		BoundsLoaded:      s.boundsLoaded,
		SafetyVerified:    s.safetyVerified,
		ActuatorsMoving:   core.State == TimelineRunState_TIMELINE_RUN_STATE_RUNNING,
		EstopLatched:      core.EStopLatched,
		EstopReason:       core.EStopReason,
		TimelineNs:        posNs,
		PlayheadRunning:   s.playheadRunning,
		HoldingSegmentId:  holdingSegID,
		HoldingGateLabel:  holdingLabel,
		HoldingAtNs:       holdingAtNs,
		HasGateHold:       hasGateHold,
		ReleasedGateIds:   s.run.ReleasedGateIDs(),
		Lease:             s.lease.CloneVT(),
		OutputsKnown:      s.outputsKnownLocked(),
		Outputs:           outputs,
		UpdatedAtUnixMs:   now.UnixMilli(),
		ArmedOutputIds:    slices.Clone(s.armedOutputIDs),
		ReadinessRequired: s.readinessRequired,
		ReplayMode:        s.replayMode,
		LoopEnabled:       s.loopEnabled,
		LoopStartNs:       s.loopStartNs,
		LoopEndNs:         s.loopEndNs,
		HoldingReason:     holdingReason,
		HoldingPortName:   holdingPortName,
		LoopCount:         s.loopCount,
	}
}

// dedupeSortedIDs returns a sorted slice of unique non-empty identifiers.
func dedupeSortedIDs(ids []string) []string {
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		if id != "" {
			out = append(out, id)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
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
// without clearing an active unknown-output requirement.
func mergeOutputs(outputs map[string]*OutputStatus, tl *s4wave_timeline.Timeline, unknownPending bool) {
	// Select the initial confirmation status for newly discovered tracks.
	status := OutputReportStatus_OUTPUT_REPORT_STATUS_CONFIRMED
	detail := "Ready"
	if unknownPending {
		status = OutputReportStatus_OUTPUT_REPORT_STATUS_UNKNOWN
		detail = "Waiting for output readiness report"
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
