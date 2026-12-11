package s4wave_timeline_dronesim

import (
	"context"
	"fmt"
	"io"
	"math"
	"path/filepath"
	"sync"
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

// TrajectorySample records one simulated drone's 3D pose and interlock mode at
// a single simulation step for replay and verification.
type TrajectorySample struct {
	// DroneID identifies the simulated drone.
	DroneID string
	// FrameKey is the SpatialFrame World key published on track/pose.
	FrameKey string
	// TimelineNs is the timeline playhead position in nanoseconds.
	TimelineNs uint64
	// WallTimeNs is the local simulation timestamp in nanoseconds.
	WallTimeNs int64
	// Position is the drone's simulated 3D position in meters.
	Position s4wave_timeline_safety.Vec3
	// Orientation is the drone's simulated unit quaternion orientation.
	Orientation s4wave_timeline_safety.Quat
	// Mode is the drone's SafetyInterlock mode at this step.
	Mode s4wave_timeline_safety.InterlockMode
}

// TrajectoryRecorder stores recorded swarm trajectory samples and replays them
// cleanly into a callback or pose track source.
type TrajectoryRecorder struct {
	mu      sync.RWMutex
	samples []TrajectorySample
}

// NewTrajectoryRecorder constructs an empty TrajectoryRecorder.
func NewTrajectoryRecorder() *TrajectoryRecorder {
	return &TrajectoryRecorder{}
}

// Record appends samples to the trajectory log.
func (r *TrajectoryRecorder) Record(samples ...TrajectorySample) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.samples = append(r.samples, samples...)
}

// Samples returns a copy of all recorded trajectory samples in order.
func (r *TrajectoryRecorder) Samples() []TrajectorySample {
	// Snapshot the slice under the read lock.
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]TrajectorySample, len(r.samples))
	copy(out, r.samples)
	return out
}

// DroneSamples returns all recorded samples for droneID in chronological order.
func (r *TrajectoryRecorder) DroneSamples(droneID string) []TrajectorySample {
	// Copy matching entries under the read lock.
	r.mu.RLock()
	defer r.mu.RUnlock()
	var out []TrajectorySample
	for _, s := range r.samples {
		if s.DroneID == droneID {
			out = append(out, s)
		}
	}
	return out
}

// DroneCount returns the number of distinct drones present in recorded samples.
func (r *TrajectoryRecorder) DroneCount() int {
	// Count unique drone IDs across all recorded samples.
	r.mu.RLock()
	defer r.mu.RUnlock()
	seen := make(map[string]struct{})
	for _, s := range r.samples {
		seen[s.DroneID] = struct{}{}
	}
	return len(seen)
}

// Reset clears all recorded samples.
func (r *TrajectoryRecorder) Reset() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.samples = r.samples[:0]
}

// Replay invokes sink for every recorded sample in chronological order,
// stopping immediately if sink returns an error.
func (r *TrajectoryRecorder) Replay(sink func(TrajectorySample) error) error {
	samples := r.Samples()
	for _, s := range samples {
		if err := sink(s); err != nil {
			return err
		}
	}
	return nil
}

// ReplayToPoseSource publishes all recorded samples to src as Pose messages
// and returns the number of poses published.
func (r *TrajectoryRecorder) ReplayToPoseSource(src *s4wave_posetrack.Source) int {
	// Snapshot recorded samples and publish each as a track/pose Pose.
	samples := r.Samples()
	for _, s := range samples {
		src.Publish(sampleToPose(s))
	}
	return len(samples)
}

// sampleToPose converts a TrajectorySample into a posetrack.Pose protobuf.
func sampleToPose(s TrajectorySample) *s4wave_posetrack.Pose {
	return &s4wave_posetrack.Pose{
		FrameKey: s.FrameKey,
		Transform: &s4wave_scene.Transform{
			Position:    s.Position.ToProto(),
			Orientation: s.Orientation.ToProto(),
			Scale:       1,
		},
		CapturedAt: timestamppb.New(time.Unix(0, s.WallTimeNs)),
	}
}

// Drone simulates one quadrotor agent composed with its own device-local
// SafetyInterlock.
type Drone struct {
	// ID uniquely identifies this drone in the swarm.
	ID string
	// FrameKey is the SpatialFrame World key published on track/pose.
	FrameKey string
	// TrackID is the bound spatial track ID on the Timeline.
	TrackID string
	// Interlock is the device-local SafetyInterlock guarding this drone.
	Interlock *s4wave_timeline_safety.SafetyInterlock

	// curveCache holds this drone's pre-compiled onboard Timeline curves.
	curveCache  *OnboardCurveCache
	mu          sync.Mutex
	position    s4wave_timeline_safety.Vec3
	orientation s4wave_timeline_safety.Quat
	speedMps    float64
}

// Position returns the drone's current simulated 3D position.
func (d *Drone) Position() s4wave_timeline_safety.Vec3 {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.position
}

// CurveCache returns the drone's onboard OnboardCurveCache, or nil if unset.
func (d *Drone) CurveCache() *OnboardCurveCache {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.curveCache
}

// SetCurveCache installs cache as the drone's onboard curve cache.
func (d *Drone) SetCurveCache(cache *OnboardCurveCache) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.curveCache = cache
}

// ApplyClockBroadcast applies one compact clock-only broadcast frame to this
// drone, evaluating its onboard curve cache locally without per-frame
// trajectory bytes on the radio.
func (d *Drone) ApplyClockBroadcast(frame ClockBroadcastFrame) error {
	// Handle ESTOP immediately on the local interlock.
	if frame.RunState == s4wave_timeline_runner.TimelineRunState_TIMELINE_RUN_STATE_ESTOP {
		d.Interlock.EStop("timeline-runner ESTOP")
		return nil
	}

	// Apply ARMED, active playback, or STOPPED states using the onboard cache.
	switch frame.RunState {
	case s4wave_timeline_runner.TimelineRunState_TIMELINE_RUN_STATE_ARMED:
		if err := d.Interlock.Arm(); err != nil {
			return err
		}
		d.Interlock.Heartbeat()
		return nil
	case s4wave_timeline_runner.TimelineRunState_TIMELINE_RUN_STATE_RUNNING,
		s4wave_timeline_runner.TimelineRunState_TIMELINE_RUN_STATE_SIMULATING,
		s4wave_timeline_runner.TimelineRunState_TIMELINE_RUN_STATE_HOLDING:
		if d.Interlock.Mode() != s4wave_timeline_safety.InterlockModeActive {
			if err := d.Interlock.Arm(); err != nil {
				return err
			}
		}
		if cache := d.CurveCache(); cache != nil {
			if pose, active := cache.Evaluate(frame.TimelineNs); active {
				return d.Interlock.SubmitSetpoint(s4wave_timeline_safety.Setpoint{
					TimelineNs:  frame.TimelineNs,
					Position:    pose.Position,
					Orientation: pose.Orientation,
				})
			}
		}
		d.Interlock.Heartbeat()
		return nil
	default:
		if !d.Interlock.EStopLatched() {
			d.Interlock.Heartbeat()
			_ = d.Interlock.Disarm()
		}
		return nil
	}
}

// Step advances the drone's simulated kinematics by dtSec using its lock-free
// SafetyInterlock setpoint and watchdog state, returning the published Pose
// and TrajectorySample.
func (d *Drone) Step(nowNs int64, dtSec float64, timelineNs uint64) (*s4wave_posetrack.Pose, TrajectorySample) {
	// Evaluate the local watchdog and read the active setpoint lock-free.
	d.Interlock.EvaluateWatchdog(nowNs)
	mode := d.Interlock.Mode()
	sp := d.Interlock.ActiveSetpoint()

	// Advance simulated kinematics according to the current interlock mode.
	d.mu.Lock()
	switch mode {
	case s4wave_timeline_safety.InterlockModeSafeLand:
		d.stepSafeLandLocked(dtSec)
	case s4wave_timeline_safety.InterlockModeActive:
		d.stepActiveLocked(sp, dtSec)
	default:
		d.speedMps = 0
	}
	pos := d.position
	orient := d.orientation
	speed := d.speedMps
	d.mu.Unlock()

	// Report updated telemetry back to the local SafetyInterlock lock-free.
	d.Interlock.UpdateTelemetry(pos, speed)
	sample := TrajectorySample{
		DroneID:     d.ID,
		FrameKey:    d.FrameKey,
		TimelineNs:  timelineNs,
		WallTimeNs:  nowNs,
		Position:    pos,
		Orientation: orient,
		Mode:        mode,
	}
	return sampleToPose(sample), sample
}

// stepSafeLandLocked descends vertically toward SafeLandAltitudeM under d.mu.
func (d *Drone) stepSafeLandLocked(dtSec float64) {
	// Descend vertically at SafeLandSpeedMps until reaching the floor altitude.
	floorY := d.Interlock.SafeLandAltitudeM()
	if d.position.Y <= floorY {
		d.position.Y = floorY
		d.speedMps = 0
		return
	}
	drop := d.Interlock.SafeLandSpeedMps() * dtSec
	if d.position.Y-drop <= floorY {
		d.position.Y = floorY
		d.speedMps = 0
		return
	}
	d.position.Y -= drop
	d.speedMps = d.Interlock.SafeLandSpeedMps()
}

// stepActiveLocked tracks the active atomic setpoint under d.mu.
func (d *Drone) stepActiveLocked(sp *s4wave_timeline_safety.Setpoint, dtSec float64) {
	// Hold position when no setpoint has been published yet.
	if sp == nil || dtSec <= 0 {
		d.speedMps = 0
		return
	}

	// Move toward sp.Position, clamping by the locally persisted speed limit.
	delta := sp.Position.Sub(d.position)
	dist := delta.Norm()
	maxStep := dist
	if lb := d.Interlock.LocalBounds(); lb != nil && lb.Bounds.SizeVT() != 0 {
		if maxSpeed := lb.Bounds.GetMaxLinearSpeedMps(); maxSpeed > 0 {
			limit := maxSpeed * dtSec
			if limit < maxStep {
				maxStep = limit
			}
		}
	}
	if dist > 0 && maxStep < dist {
		d.position = d.position.Add(delta.Scale(maxStep / dist))
		d.speedMps = maxStep / dtSec
	} else {
		d.position = sp.Position
		d.speedMps = dist / dtSec
	}
	d.orientation = sp.Orientation.Normalize()
}

// SwarmConfig configures a simulated multi-drone Swarm.
type SwarmConfig struct {
	// Timeline is the spatial Timeline supplying per-drone motion curves and
	// SafetyBounds.
	Timeline *s4wave_timeline.Timeline
	// DroneCount is the number of simulated drones. Zero defaults to
	// DefaultDroneCount (20).
	DroneCount int
	// TickInterval is the simulation control loop step period. Zero defaults
	// to 20 ms.
	TickInterval time.Duration
	// WatchdogTimeout is the per-drone SafetyInterlock watchdog timeout (<=250 ms).
	WatchdogTimeout time.Duration
	// SafeLandSpeedMps overrides the safe-land descent speed in m/s.
	SafeLandSpeedMps float64
	// PoseSource optionally supplies the posetrack.Source receiving live poses.
	PoseSource *s4wave_posetrack.Source
	// BoundsPersistDir optionally persists each drone's local SafetyBounds to
	// disk in this directory.
	BoundsPersistDir string
	// NowFunc optionally overrides the wall clock (nanoseconds) for testing.
	NowFunc func() int64
}

// Swarm manages a fleet of simulated drones (default 20), each composed with
// its own device-local SafetyInterlock, subscribed to track/clock, publishing
// live poses on track/pose, and recording trajectories.
type Swarm struct {
	timeline     *s4wave_timeline.Timeline
	tracksByID   map[string]*s4wave_timeline.Track
	drones       []*Drone
	poseSource   *s4wave_posetrack.Source
	recorder     *TrajectoryRecorder
	estimator    *s4wave_timeline_runner.ClockSyncEstimator
	tickInterval time.Duration
	nowFunc      func() int64

	lastTimelineNs atomic.Uint64
	clockConnected atomic.Bool
}

// NewSwarm constructs a simulated swarm of DroneCount (default 20) drones,
// binding each drone to its spatial track on Timeline and initializing a
// device-local SafetyInterlock per drone.
func NewSwarm(cfg SwarmConfig) (*Swarm, error) {
	// Resolve defaults for drone count, clock, tick interval, and pose source.
	count := cfg.DroneCount
	if count <= 0 {
		count = int(DefaultDroneCount)
	}
	tickInterval := cfg.TickInterval
	if tickInterval <= 0 {
		tickInterval = time.Duration(DefaultTickIntervalMs) * time.Millisecond
	}
	nowFn := cfg.NowFunc
	if nowFn == nil {
		nowFn = func() int64 { return time.Now().UnixNano() }
	}
	poseSrc := cfg.PoseSource
	if poseSrc == nil {
		poseSrc = s4wave_posetrack.NewSource(s4wave_posetrack.KeyframeInterval)
	}

	// Collect spatial tracks from the Timeline to assign to the drones.
	var spatialTracks []*s4wave_timeline.Track
	tracksByID := make(map[string]*s4wave_timeline.Track)
	if cfg.Timeline.SizeVT() != 0 {
		for _, trk := range cfg.Timeline.GetTracks() {
			if trk.GetKind() == s4wave_timeline.TrackKind_TRACK_KIND_SPATIAL && !trk.GetMuted() {
				spatialTracks = append(spatialTracks, trk)
				tracksByID[trk.GetId()] = trk
			}
		}
	}

	// Build each drone with its own device-local SafetyInterlock and initial pose.
	drones := make([]*Drone, 0, count)
	var bounds *s4wave_timeline.SafetyBounds
	if cfg.Timeline.SizeVT() != 0 {
		bounds = cfg.Timeline.GetSafetyBounds()
	}
	for i := range count {
		drone, err := buildSimDrone(i, spatialTracks, bounds, cfg, nowFn)
		if err != nil {
			return nil, err
		}
		drones = append(drones, drone)
	}
	return &Swarm{
		timeline:     cfg.Timeline,
		tracksByID:   tracksByID,
		drones:       drones,
		poseSource:   poseSrc,
		recorder:     NewTrajectoryRecorder(),
		estimator:    s4wave_timeline_runner.NewClockSyncEstimator(s4wave_timeline_runner.DefaultClockSyncWindow),
		tickInterval: tickInterval,
		nowFunc:      nowFn,
	}, nil
}

// buildSimDrone creates one simulated Drone and its device-local SafetyInterlock.
func buildSimDrone(
	idx int,
	spatialTracks []*s4wave_timeline.Track,
	bounds *s4wave_timeline.SafetyBounds,
	cfg SwarmConfig,
	nowFn func() int64,
) (*Drone, error) {
	// Derive drone ID, FrameKey, and initial ground position.
	droneID := fmt.Sprintf("drone-%02d", idx+1)
	frameKey := fmt.Sprintf("spatial/drone-%02d", idx+1)
	trackID := ""
	initPos := s4wave_timeline_safety.Vec3{X: float64(idx%5) * 2.0, Y: 0, Z: float64(idx/5) * 2.0}
	var cache *OnboardCurveCache
	if idx < len(spatialTracks) {
		trk := spatialTracks[idx]
		trackID = trk.GetId()
		if trk.GetId() != "" {
			droneID = trk.GetId()
		}
		if trk.GetTargetObjectKey() != "" {
			frameKey = trk.GetTargetObjectKey()
		}
		compiled, err := CompileOnboardCurveCache(trk)
		if err != nil {
			return nil, errors.Wrapf(err, "compile curve cache for %s", droneID)
		}
		cache = compiled
		if sample, ok := compiled.Evaluate(0); ok {
			initPos = sample.Position
			if sample.FrameKey != "" {
				frameKey = sample.FrameKey
			}
		}
	}

	// Construct the device-local SafetyInterlock with optional local disk persistence.
	persistPath := ""
	if cfg.BoundsPersistDir != "" {
		persistPath = filepath.Join(cfg.BoundsPersistDir, droneID+".bounds.pb")
	}
	interlock, err := s4wave_timeline_safety.NewSafetyInterlock(s4wave_timeline_safety.InterlockConfig{
		AgentID:          droneID,
		Bounds:           bounds,
		WatchdogTimeout:  cfg.WatchdogTimeout,
		SafeLandSpeedMps: cfg.SafeLandSpeedMps,
		PersistPath:      persistPath,
		NowFunc:          nowFn,
	})
	if err != nil {
		return nil, errors.Wrapf(err, "init interlock for %s", droneID)
	}
	interlock.UpdateTelemetry(initPos, 0)
	return &Drone{
		ID:          droneID,
		FrameKey:    frameKey,
		TrackID:     trackID,
		Interlock:   interlock,
		curveCache:  cache,
		position:    initPos,
		orientation: s4wave_timeline_safety.IdentityQuat(),
	}, nil
}

// Drones returns the slice of simulated drones in the swarm.
func (s *Swarm) Drones() []*Drone {
	return s.drones
}

// PoseSource returns the track/pose Source publishing live drone poses.
func (s *Swarm) PoseSource() *s4wave_posetrack.Source {
	return s.poseSource
}

// Recorder returns the TrajectoryRecorder capturing swarm trajectory samples.
func (s *Swarm) Recorder() *TrajectoryRecorder {
	return s.recorder
}

// Estimator returns the RTT ClockSyncEstimator fed by track/clock probes.
func (s *Swarm) Estimator() *s4wave_timeline_runner.ClockSyncEstimator {
	return s.estimator
}

// ApplyClockSample applies one track/clock ClockSyncSample from timeline-runner
// to all drones in the swarm, forwarding setpoints, heartbeats, or E-Stop.
func (s *Swarm) ApplyClockSample(sample s4wave_timeline_runner.ClockSyncSample) error {
	// Record the RTT sample and update playhead state.
	s.estimator.Record(sample)
	s.lastTimelineNs.Store(sample.TimelineNs)

	// Handle ESTOP immediately across all drones.
	if sample.RunState == s4wave_timeline_runner.TimelineRunState_TIMELINE_RUN_STATE_ESTOP {
		s.EStopAll("timeline-runner ESTOP")
		return nil
	}

	// Apply ARMED, RUNNING, SIMULATING, HOLDING, or STOPPED state to every drone.
	for _, d := range s.drones {
		if err := s.applySampleToDrone(d, sample); err != nil {
			return err
		}
	}
	return nil
}

// applySampleToDrone forwards one clock sample to a single drone's interlock.
func (s *Swarm) applySampleToDrone(d *Drone, sample s4wave_timeline_runner.ClockSyncSample) error {
	// Refuse any active command while the drone's interlock is latched in ESTOP.
	switch sample.RunState {
	case s4wave_timeline_runner.TimelineRunState_TIMELINE_RUN_STATE_ARMED:
		if err := d.Interlock.Arm(); err != nil {
			return err
		}
		d.Interlock.Heartbeat()
		return nil
	case s4wave_timeline_runner.TimelineRunState_TIMELINE_RUN_STATE_RUNNING,
		s4wave_timeline_runner.TimelineRunState_TIMELINE_RUN_STATE_SIMULATING,
		s4wave_timeline_runner.TimelineRunState_TIMELINE_RUN_STATE_HOLDING:
		if d.Interlock.Mode() != s4wave_timeline_safety.InterlockModeActive {
			if err := d.Interlock.Arm(); err != nil {
				return err
			}
		}
		if cache := d.CurveCache(); cache != nil {
			if pose, active := cache.Evaluate(sample.TimelineNs); active {
				return d.Interlock.SubmitSetpoint(s4wave_timeline_safety.Setpoint{
					TimelineNs:  sample.TimelineNs,
					Position:    pose.Position,
					Orientation: pose.Orientation,
				})
			}
		} else if trk, ok := s.tracksByID[d.TrackID]; ok {
			if pose, active := s4wave_timeline_safety.EvaluateTrack(trk, sample.TimelineNs); active {
				return d.Interlock.SubmitSetpoint(s4wave_timeline_safety.Setpoint{
					TimelineNs:  sample.TimelineNs,
					Position:    pose.Position,
					Orientation: pose.Orientation,
				})
			}
		}
		d.Interlock.Heartbeat()
		return nil
	default:
		if !d.Interlock.EStopLatched() {
			d.Interlock.Heartbeat()
			_ = d.Interlock.Disarm()
		}
		return nil
	}
}

// StepAll advances all drones by dtSec, publishes their live poses to
// PoseSource, and records their trajectory samples.
func (s *Swarm) StepAll(nowNs int64, dtSec float64, timelineNs uint64) {
	// Step every drone and collect its live pose and trajectory sample.
	poses := make([]*s4wave_posetrack.Pose, 0, len(s.drones))
	samples := make([]TrajectorySample, 0, len(s.drones))
	for _, d := range s.drones {
		pose, sample := d.Step(nowNs, dtSec, timelineNs)
		poses = append(poses, pose)
		samples = append(samples, sample)
	}

	// Publish all live poses atomically and append trajectory samples.
	s.poseSource.Publish(poses...)
	s.recorder.Record(samples...)
}

// RunClockSubscription subscribes to timeline-runner over rw (track/clock),
// probing at probeInterval while stepping the 20-drone simulation loop at
// TickInterval until ctx is canceled. If rw closes or errors (simulated
// timeline-runner disconnect), probes stop while the control loop continues
// stepping so every drone's local watchdog triggers safe-land within <=250 ms.
func (s *Swarm) RunClockSubscription(ctx context.Context, rw io.ReadWriter, probeInterval time.Duration) error {
	// Start the track/clock probe goroutine.
	if probeInterval <= 0 {
		probeInterval = s.tickInterval
	}
	s.clockConnected.Store(true)
	probeCtx, cancelProbe := context.WithCancel(ctx)
	defer cancelProbe()
	go s.runClockProbeLoop(probeCtx, rw, probeInterval)

	// Step the 20-drone simulation loop until ctx is canceled.
	//gostyle:timer external
	ticker := time.NewTicker(s.tickInterval)
	defer ticker.Stop()
	dtSec := s.tickInterval.Seconds()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
			s.StepAll(s.nowFunc(), dtSec, s.lastTimelineNs.Load())
		}
	}
}

// runClockProbeLoop probes rw on probeInterval and applies each ClockSyncSample
// until rw disconnects or ctx is canceled.
func (s *Swarm) runClockProbeLoop(ctx context.Context, rw io.ReadWriter, probeInterval time.Duration) {
	// Probe immediately once, then on every probeInterval tick.
	defer s.clockConnected.Store(false)
	var seq uint64
	probeOnce := func() bool {
		// Probe timeline-runner over track/clock and apply the sample.
		seq++
		sample, err := s4wave_timeline_runner.ProbeClockSync(rw, seq, s.nowFunc)
		if err != nil {
			return false
		}

		// Drop a sample that completes after cancellation so an ended
		// subscription cannot latch or arm drones a newer one now owns.
		if ctx.Err() != nil {
			return false
		}
		_ = s.ApplyClockSample(sample)
		return true
	}
	if !probeOnce() {
		return
	}

	// Continue probing on probeInterval until disconnect or cancellation.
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

// EStopAll latches ESTOP and triggers immediate local safe-land on all drones.
func (s *Swarm) EStopAll(reason string) {
	for _, d := range s.drones {
		d.Interlock.EStop(reason)
	}
}

// ClearAllEStop clears latched ESTOP on all drones. Returns an error if any
// drone is not yet safe to clear.
func (s *Swarm) ClearAllEStop() error {
	for _, d := range s.drones {
		if err := d.Interlock.ClearEStop(); err != nil {
			return errors.Wrapf(err, "drone %s", d.ID)
		}
	}
	return nil
}

// AllInMode reports whether every drone in the swarm is in mode.
func (s *Swarm) AllInMode(mode s4wave_timeline_safety.InterlockMode) bool {
	for _, d := range s.drones {
		if d.Interlock.Mode() != mode {
			return false
		}
	}
	return len(s.drones) > 0
}

// AllEStopLatched reports whether every drone in the swarm has ESTOP latched.
func (s *Swarm) AllEStopLatched() bool {
	for _, d := range s.drones {
		if !d.Interlock.EStopLatched() {
			return false
		}
	}
	return len(s.drones) > 0
}

// LoadCurveCaches compiles and loads each drone's OnboardCurveCache from its
// assigned spatial track, returning the total one-time serialized curve bytes
// loaded across the swarm.
func (s *Swarm) LoadCurveCaches() (int, error) {
	// Compile and install the onboard curve cache for each drone's track.
	totalBytes := 0
	for _, d := range s.drones {
		trk, ok := s.tracksByID[d.TrackID]
		if !ok {
			continue
		}
		cache, err := CompileOnboardCurveCache(trk)
		if err != nil {
			return totalBytes, errors.Wrapf(err, "compile curve cache for %s", d.ID)
		}
		d.SetCurveCache(cache)
		totalBytes += cache.LoadedBytes()
	}
	return totalBytes, nil
}

// ApplyClockBroadcast delivers one compact clock-only broadcast frame to every
// drone in the swarm so each drone evaluates its onboard curve cache locally.
func (s *Swarm) ApplyClockBroadcast(frame ClockBroadcastFrame) error {
	// Update the swarm's last known timeline playhead and propagate the frame.
	s.lastTimelineNs.Store(frame.TimelineNs)
	for _, d := range s.drones {
		if err := d.ApplyClockBroadcast(frame); err != nil {
			return err
		}
	}
	return nil
}

// MinPairwiseSeparation computes the minimum Euclidean distance in meters
// between any two distinct drones in the swarm at their current positions.
func (s *Swarm) MinPairwiseSeparation() float64 {
	// Return +Inf when fewer than two drones exist.
	n := len(s.drones)
	if n < 2 {
		return math.Inf(1)
	}

	// Snapshot positions and compute the minimum pairwise distance.
	positions := make([]s4wave_timeline_safety.Vec3, n)
	for i, d := range s.drones {
		positions[i] = d.Position()
	}
	minDist := math.Inf(1)
	for i := range n {
		for j := i + 1; j < n; j++ {
			dist := positions[i].Distance(positions[j])
			if dist < minDist {
				minDist = dist
			}
		}
	}
	return minDist
}

// AllSafeToClear reports whether every drone in the swarm is safely landed and
// ready for ESTOP clear.
func (s *Swarm) AllSafeToClear() bool {
	for _, d := range s.drones {
		if !d.Interlock.Snapshot().SafeToClear {
			return false
		}
	}
	return len(s.drones) > 0
}
