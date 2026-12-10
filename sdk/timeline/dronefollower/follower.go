package s4wave_timeline_dronefollower

import (
	"context"
	"io"
	"sync/atomic"
	"time"

	"github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/pkg/errors"
	s4wave_scene "github.com/s4wave/spacewave/sdk/scene"
	s4wave_posetrack "github.com/s4wave/spacewave/sdk/scene/posetrack"
	s4wave_timeline "github.com/s4wave/spacewave/sdk/timeline"
	s4wave_timeline_runner "github.com/s4wave/spacewave/sdk/timeline/runner"
	s4wave_timeline_safety "github.com/s4wave/spacewave/sdk/timeline/safety"
)

// SignalKindEStop is the SignalEvent.Kind carried on track/signal for a
// physical or hardware emergency stop trigger.
const SignalKindEStop = "estop"

// SignalEvent represents one discrete event delivered on a track/signal input
// port (such as a physical E-Stop button press).
type SignalEvent struct {
	// Kind identifies the discrete signal type (e.g. SignalKindEStop).
	Kind string
	// Active reports whether the signal is asserted.
	Active bool
	// Reason optionally describes why the signal was asserted.
	Reason string
	// TimestampNs is the local timestamp when the signal was observed.
	TimestampNs int64
}

// FollowerConfig configures a closed-loop drone-follower controller composing
// a device-local SafetyInterlock and a FlightController.
type FollowerConfig struct {
	// AgentID identifies the guarded drone agent (defaults to TrackID or "drone-1").
	AgentID string
	// TrackID selects the spatial Track ID on Timeline to follow. When empty,
	// the first unmuted spatial track on Timeline is selected.
	TrackID string
	// FrameKey is the SpatialFrame World key identifying the drone on track/pose.
	// When empty, defaults to the selected track's TargetObjectKey.
	FrameKey string
	// Timeline supplies the authored 3D motion curve and SafetyBounds.
	Timeline *s4wave_timeline.Timeline
	// Controller is the underlying FlightController (MAVLink/PX4, SITL, or a
	// custom backend such as a future ROS 2 adapter). When nil, an in-process
	// SITLController is constructed automatically.
	Controller FlightController
	// TickInterval is the flight control loop step period (default 20 ms).
	TickInterval time.Duration
	// WatchdogTimeout is the runner clock heartbeat timeout (capped at 250 ms).
	WatchdogTimeout time.Duration
	// PoseTimeout is the localization pose dropout timeout (capped at 250 ms).
	PoseTimeout time.Duration
	// SafeLandSpeedMps overrides the vertical safe-land descent speed in m/s.
	SafeLandSpeedMps float64
	// TelemetrySource optionally supplies the track/pose Source for live drone
	// telemetry output.
	TelemetrySource *s4wave_posetrack.Source
	// BoundsPersistPath optionally persists local SafetyBounds on disk.
	BoundsPersistPath string
	// NowFunc optionally overrides the local clock (nanoseconds) for tests.
	NowFunc func() int64
}

// obsPoseSample stores the latest localization pose observed on track/pose.
type obsPoseSample struct {
	pos        s4wave_timeline_safety.Vec3
	orient     s4wave_timeline_safety.Quat
	observedNs int64
}

// Follower runs the drone-follower control loop: subscribing to track/clock
// (timeline-runner), track/pose (apriltag-detector or mocap localization), and
// track/signal (physical E-Stop), validating setpoints through a device-local
// SafetyInterlock with lock-free atomic.Pointer handoff, commanding a
// FlightController, and publishing live drone telemetry on track/pose.
type Follower struct {
	agentID         string
	track           *s4wave_timeline.Track
	frameKey        string
	interlock       *s4wave_timeline_safety.SafetyInterlock
	fc              FlightController
	telemetrySource *s4wave_posetrack.Source
	estimator       *s4wave_timeline_runner.ClockSyncEstimator
	tickInterval    time.Duration
	poseTimeout     time.Duration
	nowFunc         func() int64

	lastTimelineNs atomic.Uint64
	lastPoseNs     atomic.Int64
	lastCapturedNs atomic.Int64
	emergencySent  atomic.Bool
	clockConnected atomic.Bool
	lastObs        atomic.Pointer[obsPoseSample]
}

// NewFollower constructs a Follower bound to a spatial track on cfg.Timeline
// and guarded by a device-local SafetyInterlock.
func NewFollower(cfg FollowerConfig) (*Follower, error) {
	// Resolve clock, tick interval, pose timeout, and target spatial track.
	nowFn := cfg.NowFunc
	if nowFn == nil {
		nowFn = func() int64 { return time.Now().UnixNano() }
	}
	tickInterval := cfg.TickInterval
	if tickInterval <= 0 {
		tickInterval = time.Duration(DefaultTickIntervalMs) * time.Millisecond
	}
	poseTimeout := resolveBoundedTimeout(cfg.PoseTimeout, DefaultPoseTimeout)
	trk := selectSpatialTrack(cfg.Timeline, cfg.TrackID)

	// Resolve agent ID, frame key, initial position, and local SafetyBounds.
	agentID, frameKey := resolveIdentity(cfg, trk)
	var bounds *s4wave_timeline.SafetyBounds
	if cfg.Timeline.SizeVT() != 0 {
		bounds = cfg.Timeline.GetSafetyBounds()
	}
	interlock, err := s4wave_timeline_safety.NewSafetyInterlock(s4wave_timeline_safety.InterlockConfig{
		AgentID:          agentID,
		Bounds:           bounds,
		WatchdogTimeout:  cfg.WatchdogTimeout,
		SafeLandSpeedMps: cfg.SafeLandSpeedMps,
		PersistPath:      cfg.BoundsPersistPath,
		NowFunc:          nowFn,
	})
	if err != nil {
		return nil, errors.Wrap(err, "init drone-follower safety interlock")
	}

	// Build default SITL flight controller and telemetry pose source when unset.
	fc := cfg.Controller
	if fc == nil {
		fc = NewSITLController(SITLConfig{
			InitialPosition: s4wave_timeline_safety.Vec3{Y: interlock.SafeLandAltitudeM()},
			FloorAltitudeM:  interlock.SafeLandAltitudeM(),
			NowFunc:         nowFn,
		})
	}
	telSrc := cfg.TelemetrySource
	if telSrc == nil {
		telSrc = s4wave_posetrack.NewSource(s4wave_posetrack.KeyframeInterval)
	}
	tel := fc.Telemetry()
	interlock.UpdateTelemetry(tel.Position, tel.SpeedMps)

	return &Follower{
		agentID:         agentID,
		track:           trk,
		frameKey:        frameKey,
		interlock:       interlock,
		fc:              fc,
		telemetrySource: telSrc,
		estimator:       s4wave_timeline_runner.NewClockSyncEstimator(s4wave_timeline_runner.DefaultClockSyncWindow),
		tickInterval:    tickInterval,
		poseTimeout:     poseTimeout,
		nowFunc:         nowFn,
	}, nil
}

// resolveBoundedTimeout returns explicit clamped to MaxWatchdogTimeout, or
// fallback when explicit <= 0.
func resolveBoundedTimeout(explicit time.Duration, fallback time.Duration) time.Duration {
	if explicit <= 0 {
		explicit = fallback
	}
	if explicit > s4wave_timeline_safety.MaxWatchdogTimeout {
		return s4wave_timeline_safety.MaxWatchdogTimeout
	}
	return explicit
}

// selectSpatialTrack picks the matching spatial track by trackID, or the first
// unmuted spatial track when trackID is empty.
func selectSpatialTrack(tl *s4wave_timeline.Timeline, trackID string) *s4wave_timeline.Track {
	// Return nil when no timeline is provided.
	if tl.SizeVT() == 0 {
		return nil
	}
	for _, trk := range tl.GetTracks() {
		if trk.GetMuted() || trk.GetKind() != s4wave_timeline.TrackKind_TRACK_KIND_SPATIAL {
			continue
		}
		if trackID == "" || trk.GetId() == trackID {
			return trk
		}
	}
	return nil
}

// resolveIdentity determines the agent ID and SpatialFrame key for Follower.
func resolveIdentity(cfg FollowerConfig, trk *s4wave_timeline.Track) (string, string) {
	// Fall back from explicit config to the bound track, then defaults.
	agentID := cfg.AgentID
	if agentID == "" && trk != nil {
		agentID = trk.GetId()
	}
	if agentID == "" {
		agentID = "drone-1"
	}
	frameKey := cfg.FrameKey
	if frameKey == "" && trk != nil {
		frameKey = trk.GetTargetObjectKey()
	}
	if frameKey == "" {
		frameKey = "frame/" + agentID
	}
	return agentID, frameKey
}

// Interlock returns the device-local SafetyInterlock guarding this Follower.
func (f *Follower) Interlock() *s4wave_timeline_safety.SafetyInterlock {
	return f.interlock
}

// Controller returns the underlying FlightController driver.
func (f *Follower) Controller() FlightController {
	return f.fc
}

// TelemetrySource returns the track/pose Source publishing live drone poses.
func (f *Follower) TelemetrySource() *s4wave_posetrack.Source {
	return f.telemetrySource
}

// Estimator returns the RTT ClockSyncEstimator fed by track/clock probes.
func (f *Follower) Estimator() *s4wave_timeline_runner.ClockSyncEstimator {
	return f.estimator
}

// FrameKey returns the SpatialFrame key tracked on localization and telemetry.
func (f *Follower) FrameKey() string {
	return f.frameKey
}

// PoseTimeout returns the configured localization pose dropout timeout (<=250 ms).
func (f *Follower) PoseTimeout() time.Duration {
	return f.poseTimeout
}

// Arm arms the SafetyInterlock and FlightController. Refuses if ESTOP is
// latched on the SafetyInterlock.
func (f *Follower) Arm(ctx context.Context) error {
	// Gate arming on the device-local SafetyInterlock first.
	if err := f.interlock.Arm(); err != nil {
		return err
	}
	if f.lastPoseNs.Load() == 0 {
		f.lastPoseNs.Store(f.nowFunc())
	}
	f.emergencySent.Store(false)
	return f.fc.Arm(ctx)
}

// Disarm disarms the SafetyInterlock and FlightController when not latched.
func (f *Follower) Disarm(ctx context.Context) error {
	if err := f.interlock.Disarm(); err != nil {
		return err
	}
	return f.fc.Disarm(ctx)
}

// ClearEStop clears a latched ESTOP on the SafetyInterlock only once the drone
// is safely landed and stationary.
func (f *Follower) ClearEStop() error {
	// Delegate safe-to-clear gating to SafetyInterlock before resetting latch.
	if err := f.interlock.ClearEStop(); err != nil {
		return err
	}
	f.emergencySent.Store(false)
	return nil
}

// TriggerEStop latches ESTOP on the SafetyInterlock and immediately commands
// the FlightController to execute a vertical safe-land.
func (f *Follower) TriggerEStop(ctx context.Context, reason string) {
	f.interlock.EStop(reason)
	f.ensureEmergencyLand(ctx)
}

// HandleSignal processes one discrete SignalEvent from the track/signal input.
// An asserted SignalKindEStop triggers immediate E-Stop and safe-land.
func (f *Follower) HandleSignal(ctx context.Context, ev SignalEvent) {
	// Trigger immediate E-Stop when a physical E-Stop signal is asserted.
	if ev.Kind != SignalKindEStop || !ev.Active {
		return
	}
	reason := ev.Reason
	if reason == "" {
		reason = "physical E-Stop on track/signal"
	}
	f.TriggerEStop(ctx, reason)
}

// HandleLocalizationPose ingests one 6DoF pose observation from track/pose
// (such as apriltag-detector or optical mocap), ignoring poses for other frames
// or stale keyframe re-emissions whose CapturedAt has not advanced.
func (f *Follower) HandleLocalizationPose(pose *s4wave_posetrack.Pose) bool {
	// Filter by frame key and require a valid transform.
	if pose.SizeVT() == 0 || pose.GetTransform().SizeVT() == 0 {
		return false
	}
	if f.frameKey != "" && pose.GetFrameKey() != f.frameKey {
		return false
	}

	// Reject stale keyframe re-emissions whose capture timestamp did not advance.
	var capturedNs int64
	if ts := pose.GetCapturedAt(); ts.SizeVT() != 0 {
		capturedNs = ts.AsTime().UnixNano()
		if prevCap := f.lastCapturedNs.Load(); capturedNs > 0 && capturedNs <= prevCap {
			return false
		}
		f.lastCapturedNs.Store(capturedNs)
	}

	// Extract position, orientation, and estimated speed from the pose observation.
	now := f.nowFunc()
	pos := s4wave_timeline_safety.Vec3FromProto(pose.GetTransform().GetPosition())
	orient := s4wave_timeline_safety.QuatFromProto(pose.GetTransform().GetOrientation())
	speed := f.estimateObservedSpeed(pos, now)

	// Store the fresh observation atomically and report telemetry to SafetyInterlock.
	f.lastObs.Store(&obsPoseSample{pos: pos, orient: orient, observedNs: now})
	f.lastPoseNs.Store(now)
	f.interlock.UpdateTelemetry(pos, speed)
	return true
}

// estimateObservedSpeed computes scalar linear speed from the prior pose sample.
func (f *Follower) estimateObservedSpeed(pos s4wave_timeline_safety.Vec3, nowNs int64) float64 {
	// Fall back to flight controller speed on the first observation.
	prev := f.lastObs.Load()
	if prev == nil || nowNs <= prev.observedNs {
		return f.fc.Telemetry().SpeedMps
	}
	dtSec := float64(nowNs-prev.observedNs) / 1e9
	if dtSec <= 0 {
		return 0
	}
	return pos.Distance(prev.pos) / dtSec
}

// ApplyClockSample applies one track/clock ClockSyncSample from timeline-runner,
// evaluating the bound Timeline curve and submitting validated setpoints into
// the SafetyInterlock lock-free.
func (f *Follower) ApplyClockSample(ctx context.Context, sample s4wave_timeline_runner.ClockSyncSample) error {
	// Record the RTT sample and playhead timestamp.
	f.estimator.Record(sample)
	f.lastTimelineNs.Store(sample.TimelineNs)

	// Handle runner-side ESTOP immediately.
	if sample.RunState == s4wave_timeline_runner.TimelineRunState_TIMELINE_RUN_STATE_ESTOP {
		f.TriggerEStop(ctx, "timeline-runner ESTOP")
		return nil
	}

	// Forward ARMED, RUNNING, SIMULATING, HOLDING, or STOPPED transitions.
	switch sample.RunState {
	case s4wave_timeline_runner.TimelineRunState_TIMELINE_RUN_STATE_ARMED:
		if err := f.Arm(ctx); err != nil {
			return err
		}
		f.interlock.Heartbeat()
		return nil
	case s4wave_timeline_runner.TimelineRunState_TIMELINE_RUN_STATE_RUNNING,
		s4wave_timeline_runner.TimelineRunState_TIMELINE_RUN_STATE_SIMULATING,
		s4wave_timeline_runner.TimelineRunState_TIMELINE_RUN_STATE_HOLDING:
		return f.applyActiveClockSample(ctx, sample)
	default:
		if !f.interlock.EStopLatched() {
			f.interlock.Heartbeat()
			_ = f.Disarm(ctx)
		}
		return nil
	}
}

// applyActiveClockSample ensures the interlock is armed and submits the curve
// setpoint at sample.TimelineNs to the SafetyInterlock.
func (f *Follower) applyActiveClockSample(ctx context.Context, sample s4wave_timeline_runner.ClockSyncSample) error {
	// Arm if currently idle; refuse if ESTOP is latched.
	if f.interlock.Mode() != s4wave_timeline_safety.InterlockModeActive {
		if err := f.Arm(ctx); err != nil {
			return err
		}
	}

	// Evaluate the bound spatial track and submit the setpoint lock-free.
	if f.track != nil {
		if pose, active := s4wave_timeline_safety.EvaluateTrack(f.track, sample.TimelineNs); active {
			return f.interlock.SubmitSetpoint(s4wave_timeline_safety.Setpoint{
				TimelineNs:  sample.TimelineNs,
				Position:    pose.Position,
				Orientation: pose.Orientation,
			})
		}
	}
	f.interlock.Heartbeat()
	return nil
}

// Step executes one flight control tick at nowNs: checking both the runner
// clock watchdog and localization pose dropout watchdog, reading the lock-free
// atomic.Pointer setpoint from SafetyInterlock, commanding the FlightController,
// and publishing live telemetry on track/pose.
func (f *Follower) Step(ctx context.Context, nowNs int64) *s4wave_posetrack.Pose {
	// Resolve current timestamp and evaluate runner clock and pose watchdogs.
	if nowNs == 0 {
		nowNs = f.nowFunc()
	}
	if f.interlock.EvaluateWatchdog(nowNs) {
		f.ensureEmergencyLand(ctx)
	}
	f.evaluatePoseWatchdog(ctx, nowNs)

	// Read interlock mode and active setpoint lock-free via atomic.Pointer.
	mode := f.interlock.Mode()
	sp := f.interlock.ActiveSetpoint()
	switch mode {
	case s4wave_timeline_safety.InterlockModeSafeLand:
		f.ensureEmergencyLand(ctx)
		tel := f.fc.Telemetry()
		f.interlock.UpdateTelemetry(tel.Position, tel.SpeedMps)
	case s4wave_timeline_safety.InterlockModeActive:
		if sp != nil && !sp.SafeLand {
			_ = f.fc.SendPositionYawSetpoint(ctx, PositionYawSetpoint{
				Position:    sp.Position,
				YawRad:      YawFromQuat(sp.Orientation),
				TimestampNs: nowNs,
			})
		}
	}

	// Publish live vehicle telemetry pose onto the track/pose output source.
	tel := f.fc.Telemetry()
	pose := telemetryToPose(f.frameKey, tel, nowNs)
	f.telemetrySource.Publish(pose)
	return pose
}

// evaluatePoseWatchdog triggers local safe-land if localization poses have
// dropped out for >= poseTimeout while actively flying.
func (f *Follower) evaluatePoseWatchdog(ctx context.Context, nowNs int64) {
	// Only enforce localization dropout while actively tracking setpoints.
	if f.interlock.Mode() != s4wave_timeline_safety.InterlockModeActive {
		return
	}
	last := f.lastPoseNs.Load()
	if last == 0 {
		return
	}
	if time.Duration(nowNs-last) >= f.poseTimeout {
		f.TriggerEStop(ctx, "localization pose dropout")
	}
}

// ensureEmergencyLand invokes fc.EmergencyLand once per safe-land entry.
func (f *Follower) ensureEmergencyLand(ctx context.Context) {
	if !f.emergencySent.CompareAndSwap(false, true) {
		return
	}
	landCtx := context.WithoutCancel(ctx)
	_ = f.fc.EmergencyLand(landCtx, f.interlock.SafeLandAltitudeM(), f.interlock.SafeLandSpeedMps())
}

// Run runs the full drone-follower loop: probing clockRW on track/clock,
// reading localization poses from locSource on track/pose, listening for
// physical E-Stop triggers on signalCh (track/signal), and stepping the flight
// control loop at TickInterval until ctx is canceled.
func (f *Follower) Run(
	ctx context.Context,
	clockRW io.ReadWriter,
	locSource *s4wave_posetrack.Source,
	signalCh <-chan SignalEvent,
	probeInterval time.Duration,
) error {
	// Start upstream track/clock, track/pose, and track/signal reader loops.
	if probeInterval <= 0 {
		probeInterval = f.tickInterval
	}
	subCtx, cancelSub := context.WithCancel(ctx)
	defer cancelSub()
	if clockRW != nil {
		f.clockConnected.Store(true)
		go f.runClockProbeLoop(subCtx, clockRW, probeInterval)
	}
	if locSource != nil {
		go f.runLocalizationLoop(subCtx, locSource)
	}
	if signalCh != nil {
		go f.runSignalLoop(subCtx, signalCh)
	}

	// Step the flight control loop at TickInterval until ctx is canceled.
	//gostyle:timer external
	ticker := time.NewTicker(f.tickInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
			f.Step(ctx, f.nowFunc())
		}
	}
}

// runClockProbeLoop probes clockRW on probeInterval until disconnect or cancel.
func (f *Follower) runClockProbeLoop(ctx context.Context, rw io.ReadWriter, probeInterval time.Duration) {
	// Probe immediately once, then on every probeInterval tick.
	defer f.clockConnected.Store(false)
	var seq uint64
	probeOnce := func() bool {
		// Probe timeline-runner over track/clock and apply the resulting sample.
		seq++
		sample, err := s4wave_timeline_runner.ProbeClockSync(rw, seq, f.nowFunc)
		if err != nil {
			return false
		}
		_ = f.ApplyClockSample(ctx, sample)
		return true
	}
	if !probeOnce() {
		return
	}

	// Continue probing until rw disconnects or ctx is canceled.
	//gostyle:timer external
	ticker := time.NewTicker(probeInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if !probeOnce() {
				return
			}
		}
	}
}

// runLocalizationLoop reads track/pose frames from locSource and feeds poses
// into HandleLocalizationPose until locSource closes or ctx is canceled.
func (f *Follower) runLocalizationLoop(ctx context.Context, locSource *s4wave_posetrack.Source) {
	for {
		// Read the next pose track frame from the localization source.
		_, frame, err := locSource.ReadFrame(ctx)
		if err != nil {
			return
		}
		if frame.SizeVT() == 0 || len(frame.GetData()) == 0 {
			continue
		}

		// Unmarshal the Poses batch and ingest matching observations.
		poses := &s4wave_posetrack.Poses{}
		if err := poses.UnmarshalVT(frame.GetData()); err != nil {
			continue
		}
		for _, p := range poses.GetPoses() {
			f.HandleLocalizationPose(p)
		}
	}
}

// runSignalLoop listens on signalCh and forwards discrete signals immediately.
func (f *Follower) runSignalLoop(ctx context.Context, signalCh <-chan SignalEvent) {
	for {
		select {
		case <-ctx.Done():
			return
		case ev, ok := <-signalCh:
			if !ok {
				return
			}
			f.HandleSignal(ctx, ev)
		}
	}
}

// telemetryToPose converts a FlightController TelemetryState into a track/pose
// Pose message for publication on TelemetrySource.
func telemetryToPose(frameKey string, tel TelemetryState, nowNs int64) *s4wave_posetrack.Pose {
	// Stamp with telemetry timestamp when available, otherwise nowNs.
	ts := tel.UpdatedAtNs
	if ts == 0 {
		ts = nowNs
	}
	return &s4wave_posetrack.Pose{
		FrameKey: frameKey,
		Transform: &s4wave_scene.Transform{
			Position:    tel.Position.ToProto(),
			Orientation: QuatFromYaw(tel.YawRad).ToProto(),
			Scale:       1,
		},
		CapturedAt: timestamppb.New(time.Unix(0, ts)),
	}
}

// ObservedPosition returns the latest localization position received on
// track/pose and true if at least one observation has arrived.
func (f *Follower) ObservedPosition() (s4wave_timeline_safety.Vec3, bool) {
	obs := f.lastObs.Load()
	if obs == nil {
		return s4wave_timeline_safety.Vec3{}, false
	}
	return obs.pos, true
}

// ClockConnected reports whether the track/clock probe loop is currently active.
func (f *Follower) ClockConnected() bool {
	return f.clockConnected.Load()
}
