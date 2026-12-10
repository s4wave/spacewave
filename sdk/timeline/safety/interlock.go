package s4wave_timeline_safety

import (
	"context"
	"math"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"

	"github.com/pkg/errors"
	s4wave_timeline "github.com/s4wave/spacewave/sdk/timeline"
)

const (
	// DefaultWatchdogTimeout is the default heartbeat timeout before the
	// interlock triggers local safe-land (well within the 250 ms budget).
	DefaultWatchdogTimeout = 150 * time.Millisecond
	// MaxWatchdogTimeout caps the effective watchdog timeout at 250 ms.
	MaxWatchdogTimeout = 250 * time.Millisecond
	// DefaultWatchdogCheckInterval is the background watchdog check cadence.
	DefaultWatchdogCheckInterval = 10 * time.Millisecond
	// DefaultSafeLandSpeedMps is the default vertical descent rate during
	// local safe-land.
	DefaultSafeLandSpeedMps = 1.5
	// DefaultLandedToleranceM is the altitude margin used to consider an agent
	// safely landed on the floor.
	DefaultLandedToleranceM = 0.05
)

var (
	// ErrInterlockEStopLatched is returned when arming or submitting setpoints
	// while the interlock is latched in ESTOP.
	ErrInterlockEStopLatched = errors.New("safety interlock is latched in ESTOP; explicit clear while safe required")
	// ErrInterlockNotSafeToClear is returned when ClearEStop is attempted while
	// the agent is not yet in a safe (landed/idle) condition.
	ErrInterlockNotSafeToClear = errors.New("cannot clear latched ESTOP while agent is not safe")
	// ErrInterlockNotActive is returned when a setpoint is submitted while the
	// interlock is idle (not armed/active).
	ErrInterlockNotActive = errors.New("safety interlock is not active")
	// ErrInterlockSetpointRejected is returned when an incoming setpoint
	// violates the locally persisted SafetyBounds.
	ErrInterlockSetpointRejected = errors.New("setpoint rejected by local safety bounds")
)

// InterlockMode is the lock-free operating state of a device-local
// SafetyInterlock.
type InterlockMode int32

const (
	// InterlockModeIdle is disarmed on the ground with no active motion.
	InterlockModeIdle InterlockMode = 0
	// InterlockModeActive tracks validated setpoints within local bounds.
	InterlockModeActive InterlockMode = 1
	// InterlockModeSafeLand executes a local vertical safe-land descent.
	InterlockModeSafeLand InterlockMode = 2
)

// String returns a human-readable label for m.
func (m InterlockMode) String() string {
	switch m {
	case InterlockModeIdle:
		return "IDLE"
	case InterlockModeActive:
		return "ACTIVE"
	case InterlockModeSafeLand:
		return "SAFE_LAND"
	default:
		return "UNKNOWN"
	}
}

// Setpoint is an immutable target pose handed off lock-free via atomic.Pointer
// from the planner/runner subscriber to the device control loop.
type Setpoint struct {
	// Seq is a monotonically increasing setpoint sequence number.
	Seq uint64
	// TimelineNs is the timeline playhead timestamp in nanoseconds.
	TimelineNs uint64
	// IssuedAtNs is the local monotonic/wall timestamp when submitted.
	IssuedAtNs int64
	// Position is the target 3D position in meters.
	Position Vec3
	// Orientation is the target unit quaternion orientation.
	Orientation Quat
	// SafeLand is true when this setpoint was synthesized by local safe-land.
	SafeLand bool
}

// LocalBounds holds an immutable, device-local snapshot of SafetyBounds and
// dynamic keep-out zones that stays enforced even if the runner disconnects.
type LocalBounds struct {
	// Bounds is the cloned protobuf SafetyBounds.
	Bounds *s4wave_timeline.SafetyBounds
	// HumanKeepOuts are locally cached keep-out zones.
	HumanKeepOuts []HumanKeepOut
	// HumanKeepOutRadiusM is the default keep-out radius in meters.
	HumanKeepOutRadiusM float64
}

// InterlockConfig configures a device-local SafetyInterlock.
type InterlockConfig struct {
	// AgentID identifies the device or drone guarded by this interlock.
	AgentID string
	// Bounds sets the initial SafetyBounds persisted locally on the device.
	Bounds *s4wave_timeline.SafetyBounds
	// HumanKeepOuts sets optional local human keep-out zones.
	HumanKeepOuts []HumanKeepOut
	// HumanKeepOutRadiusM sets the default human keep-out radius in meters.
	HumanKeepOutRadiusM float64
	// WatchdogTimeout sets the maximum heartbeat gap before entering safe-land.
	// Zero uses Bounds.HeartbeatTimeoutMs (capped at 250 ms) or
	// DefaultWatchdogTimeout (150 ms).
	WatchdogTimeout time.Duration
	// SafeLandAltitudeM is the target ground altitude (+Y) for local safe-land.
	// When unset, defaults to Bounds.MinPosition.Y (or 0).
	SafeLandAltitudeM *float64
	// SafeLandSpeedMps is the vertical descent speed during safe-land.
	SafeLandSpeedMps float64
	// PersistPath optionally persists SafetyBounds locally on disk using
	// protobuf binary encoding so bounds survive disconnects and restarts.
	PersistPath string
	// NowFunc optionally overrides the wall clock (nanoseconds) for testing.
	NowFunc func() int64
}

// InterlockSnapshot captures a consistent point-in-time status of a
// SafetyInterlock.
type InterlockSnapshot struct {
	// AgentID is the guarded agent identifier.
	AgentID string
	// Mode is the current InterlockMode.
	Mode InterlockMode
	// EStopLatched reports whether ESTOP is currently latched.
	EStopLatched bool
	// EStopReason records the initial reason ESTOP was latched.
	EStopReason string
	// SafeToClear reports whether the agent is currently safe for ESTOP reset.
	SafeToClear bool
	// SafeLandEnteredNs is the local timestamp when safe-land was entered (0 if none).
	SafeLandEnteredNs int64
	// LastHeartbeatNs is the local timestamp of the most recent heartbeat.
	LastHeartbeatNs int64
	// ActiveSetpoint is the latest atomically published Setpoint, if any.
	ActiveSetpoint *Setpoint
	// CurrentPosition is the latest reported agent position.
	CurrentPosition Vec3
}

// SafetyInterlock enforces device-local safety bounds, lock-free atomic
// setpoint handoff, sub-second watchdog safe-land fallback, and latched ESTOP
// recovery.
type SafetyInterlock struct {
	agentID          string
	watchdogTimeout  time.Duration
	safeLandAltM     float64
	safeLandSpeedMps float64
	persistPath      string
	nowFunc          func() int64

	mode              atomic.Int32
	estopLatched      atomic.Bool
	safeToClear       atomic.Bool
	lastHeartbeatNs   atomic.Int64
	safeLandEnteredNs atomic.Int64
	seq               atomic.Uint64

	estopReason    atomic.Pointer[string]
	bounds         atomic.Pointer[LocalBounds]
	activeSetpoint atomic.Pointer[Setpoint]
	currentPos     atomic.Pointer[Vec3]
}

// NewSafetyInterlock constructs a device-local SafetyInterlock initialized in
// InterlockModeIdle with locally persisted SafetyBounds.
func NewSafetyInterlock(cfg InterlockConfig) (*SafetyInterlock, error) {
	// Resolve defaults for clock, safe-land speed, and watchdog timeout.
	nowFn := cfg.NowFunc
	if nowFn == nil {
		nowFn = func() int64 { return time.Now().UnixNano() }
	}
	landSpeed := cfg.SafeLandSpeedMps
	if landSpeed <= 0 {
		landSpeed = DefaultSafeLandSpeedMps
	}
	timeout := resolveWatchdogTimeout(cfg.WatchdogTimeout, cfg.Bounds)

	// Load persisted bounds from disk when PersistPath exists and Bounds is unset.
	bounds := cfg.Bounds
	if bounds.SizeVT() == 0 && cfg.PersistPath != "" {
		loaded, err := LoadLocalBounds(cfg.PersistPath)
		if err == nil {
			bounds = loaded
		} else if !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
	}
	if bounds.SizeVT() != 0 {
		if err := bounds.Validate(); err != nil {
			return nil, err
		}
	}

	// Determine target safe-land floor altitude from config or geofence minimum Y.
	landAlt := 0.0
	if cfg.SafeLandAltitudeM != nil {
		landAlt = *cfg.SafeLandAltitudeM
	} else if bounds.SizeVT() != 0 && bounds.GetMinPosition().SizeVT() != 0 {
		landAlt = bounds.GetMinPosition().GetY()
	}

	// Initialize atomic state and persist local bounds.
	si := &SafetyInterlock{
		agentID:          cfg.AgentID,
		watchdogTimeout:  timeout,
		safeLandAltM:     landAlt,
		safeLandSpeedMps: landSpeed,
		persistPath:      cfg.PersistPath,
		nowFunc:          nowFn,
	}
	si.mode.Store(int32(InterlockModeIdle))
	si.safeToClear.Store(true)
	zeroPos := Vec3{Y: landAlt}
	si.currentPos.Store(&zeroPos)
	if err := si.UpdateLocalBounds(bounds, cfg.HumanKeepOuts, cfg.HumanKeepOutRadiusM); err != nil {
		return nil, err
	}
	return si, nil
}

// UpdateLocalBounds atomically replaces the locally persisted SafetyBounds and
// writes them to PersistPath when configured.
func (si *SafetyInterlock) UpdateLocalBounds(
	bounds *s4wave_timeline.SafetyBounds,
	humanKeepOuts []HumanKeepOut,
	defaultKeepOutRadiusM float64,
) error {
	// Validate and clone bounds so external mutations cannot bypass the device copy.
	var cloned *s4wave_timeline.SafetyBounds
	if bounds.SizeVT() != 0 {
		if err := bounds.Validate(); err != nil {
			return err
		}
		cloned = bounds.CloneVT()
	}
	keepOuts := make([]HumanKeepOut, len(humanKeepOuts))
	copy(keepOuts, humanKeepOuts)
	lb := &LocalBounds{
		Bounds:              cloned,
		HumanKeepOuts:       keepOuts,
		HumanKeepOutRadiusM: defaultKeepOutRadiusM,
	}

	// Persist to disk when configured, then publish atomically in memory.
	if si.persistPath != "" && cloned.SizeVT() != 0 {
		if err := SaveLocalBounds(si.persistPath, cloned); err != nil {
			return err
		}
	}
	si.bounds.Store(lb)
	return nil
}

// LocalBounds returns the current locally persisted bounds snapshot lock-free.
func (si *SafetyInterlock) LocalBounds() *LocalBounds {
	return si.bounds.Load()
}

// WatchdogTimeout returns the configured heartbeat timeout duration.
func (si *SafetyInterlock) WatchdogTimeout() time.Duration {
	return si.watchdogTimeout
}

// SafeLandAltitudeM returns the target floor altitude (+Y) used during safe-land.
func (si *SafetyInterlock) SafeLandAltitudeM() float64 {
	return si.safeLandAltM
}

// SafeLandSpeedMps returns the vertical descent speed used during safe-land.
func (si *SafetyInterlock) SafeLandSpeedMps() float64 {
	return si.safeLandSpeedMps
}

// Mode returns the current InterlockMode lock-free.
func (si *SafetyInterlock) Mode() InterlockMode {
	return InterlockMode(si.mode.Load())
}

// EStopLatched reports whether ESTOP is currently latched lock-free.
func (si *SafetyInterlock) EStopLatched() bool {
	return si.estopLatched.Load()
}

// ActiveSetpoint returns the latest atomically published Setpoint lock-free.
func (si *SafetyInterlock) ActiveSetpoint() *Setpoint {
	return si.activeSetpoint.Load()
}

// Arm transitions InterlockModeIdle -> InterlockModeActive and primes the
// watchdog heartbeat. Refuses if ESTOP is latched.
func (si *SafetyInterlock) Arm() error {
	// Refuse arming while ESTOP is latched.
	if si.estopLatched.Load() {
		return ErrInterlockEStopLatched
	}

	// Transition IDLE -> ACTIVE via atomic CAS and prime the heartbeat clock.
	now := si.nowFunc()
	si.lastHeartbeatNs.Store(now)
	if si.mode.CompareAndSwap(int32(InterlockModeIdle), int32(InterlockModeActive)) {
		return nil
	}
	if si.Mode() == InterlockModeActive {
		return nil
	}
	return ErrInterlockEStopLatched
}

// Disarm transitions InterlockModeActive -> InterlockModeIdle when not latched.
func (si *SafetyInterlock) Disarm() error {
	if si.estopLatched.Load() {
		return ErrInterlockEStopLatched
	}
	si.mode.CompareAndSwap(int32(InterlockModeActive), int32(InterlockModeIdle))
	return nil
}

// Heartbeat refreshes the watchdog timestamp lock-free without altering the
// active setpoint.
func (si *SafetyInterlock) Heartbeat() {
	si.lastHeartbeatNs.Store(si.nowFunc())
}

// UpdateTelemetry updates the device's observed position and safety status
// lock-free for safe-land setpoint generation and ESTOP clear gating.
func (si *SafetyInterlock) UpdateTelemetry(pos Vec3, speedMps float64) {
	// Store the latest observed position atomically.
	p := pos
	si.currentPos.Store(&p)

	// Mark the agent safe to clear only when near the floor altitude and stationary.
	onGround := pos.Y <= si.safeLandAltM+DefaultLandedToleranceM
	stopped := math.Abs(speedMps) <= 0.1
	si.safeToClear.Store(onGround && stopped)
}

// SetSafeToClear explicitly overrides the safe-to-clear predicate (for
// hardware safety switches or unit tests).
func (si *SafetyInterlock) SetSafeToClear(safe bool) {
	si.safeToClear.Store(safe)
}

// SubmitSetpoint validates sp against the locally persisted SafetyBounds and
// publishes it lock-free via atomic.Pointer. Returns an error if ESTOP is
// latched, the interlock is idle, or sp violates local bounds.
func (si *SafetyInterlock) SubmitSetpoint(sp Setpoint) error {
	// Reject setpoints when ESTOP is latched or not active.
	if si.estopLatched.Load() {
		return ErrInterlockEStopLatched
	}
	if si.Mode() != InterlockModeActive {
		return ErrInterlockNotActive
	}

	// Validate position and kinematics against the locally persisted bounds.
	now := si.nowFunc()
	if err := si.validateSetpointLockedFree(sp, now); err != nil {
		return err
	}

	// Stamp sequence and publish atomically, refreshing the watchdog heartbeat.
	copySP := sp
	copySP.Seq = si.seq.Add(1)
	copySP.IssuedAtNs = now
	copySP.Orientation = sp.Orientation.Normalize()
	copySP.SafeLand = false
	si.activeSetpoint.Store(&copySP)
	si.lastHeartbeatNs.Store(now)
	return nil
}

// EStop latches ESTOP immediately and enters local safe-land, publishing a
// vertical safe-land setpoint lock-free.
func (si *SafetyInterlock) EStop(reason string) {
	if reason == "" {
		reason = "explicit E-Stop"
	}
	si.triggerSafeLand(reason, si.nowFunc())
}

// EvaluateWatchdog checks whether the heartbeat has exceeded WatchdogTimeout
// at nowNs (or si.nowFunc() when nowNs == 0). If timed out while active, it
// latches ESTOP and enters local safe-land lock-free, returning true.
func (si *SafetyInterlock) EvaluateWatchdog(nowNs int64) bool {
	// Only enforce the watchdog while actively tracking setpoints.
	if si.Mode() != InterlockModeActive {
		return false
	}
	if nowNs == 0 {
		nowNs = si.nowFunc()
	}
	last := si.lastHeartbeatNs.Load()
	if last == 0 {
		return false
	}
	elapsed := time.Duration(nowNs - last)
	if elapsed < si.watchdogTimeout {
		return false
	}

	// Watchdog expired: latch ESTOP and transition immediately into safe-land.
	si.triggerSafeLand("watchdog timeout: timeline-runner disconnected", nowNs)
	return true
}

// RunWatchdog monitors the heartbeat in the background until ctx is canceled,
// ensuring local safe-land engages within WatchdogTimeout even if no control
// tick calls EvaluateWatchdog.
func (si *SafetyInterlock) RunWatchdog(ctx context.Context, checkInterval time.Duration) {
	// Default check interval to 10 ms for sub-250 ms reaction.
	if checkInterval <= 0 {
		checkInterval = DefaultWatchdogCheckInterval
	}
	//gostyle:timer deadline
	ticker := time.NewTicker(checkInterval)
	defer ticker.Stop()

	// Evaluate the watchdog on each tick until canceled.
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			si.EvaluateWatchdog(0)
		}
	}
}

// ClearEStop clears the latched ESTOP state and returns to InterlockModeIdle
// only when the agent is currently safe (landed and stationary).
func (si *SafetyInterlock) ClearEStop() error {
	// Require ESTOP to be latched and the agent to be in a safe condition.
	if !si.estopLatched.Load() {
		return nil
	}
	if !si.safeToClear.Load() {
		return ErrInterlockNotSafeToClear
	}

	// Unlatch ESTOP, clear reason, and transition back to IDLE.
	si.estopReason.Store(nil)
	si.safeLandEnteredNs.Store(0)
	si.mode.Store(int32(InterlockModeIdle))
	si.estopLatched.Store(false)
	return nil
}

// Snapshot returns a point-in-time InterlockSnapshot using lock-free loads.
func (si *SafetyInterlock) Snapshot() InterlockSnapshot {
	// Read all atomic state without taking any lock.
	var reason string
	if p := si.estopReason.Load(); p != nil {
		reason = *p
	}
	var pos Vec3
	if p := si.currentPos.Load(); p != nil {
		pos = *p
	}
	var spCopy *Setpoint
	if sp := si.activeSetpoint.Load(); sp != nil {
		c := *sp
		spCopy = &c
	}
	return InterlockSnapshot{
		AgentID:           si.agentID,
		Mode:              si.Mode(),
		EStopLatched:      si.estopLatched.Load(),
		EStopReason:       reason,
		SafeToClear:       si.safeToClear.Load(),
		SafeLandEnteredNs: si.safeLandEnteredNs.Load(),
		LastHeartbeatNs:   si.lastHeartbeatNs.Load(),
		ActiveSetpoint:    spCopy,
		CurrentPosition:   pos,
	}
}

// triggerSafeLand latches ESTOP, records the reason and timestamp, switches to
// InterlockModeSafeLand, and atomically publishes a vertical safe-land setpoint.
func (si *SafetyInterlock) triggerSafeLand(reason string, nowNs int64) {
	// Latch ESTOP and preserve the initial triggering reason.
	si.estopLatched.Store(true)
	r := reason
	si.estopReason.CompareAndSwap(nil, &r)
	si.safeLandEnteredNs.CompareAndSwap(0, nowNs)
	si.mode.Store(int32(InterlockModeSafeLand))

	// Hold current X/Z and command vertical descent to safeLandAltM.
	cur := Vec3{Y: si.safeLandAltM}
	if p := si.currentPos.Load(); p != nil {
		cur = *p
	}
	landSP := Setpoint{
		Seq:         si.seq.Add(1),
		IssuedAtNs:  nowNs,
		Position:    Vec3{X: cur.X, Y: si.safeLandAltM, Z: cur.Z},
		Orientation: IdentityQuat(),
		SafeLand:    true,
	}
	si.activeSetpoint.Store(&landSP)
}

// validateSetpointLockedFree enforces the locally persisted geofence, human
// keep-out zones, and linear speed cap against sp without acquiring any mutex.
func (si *SafetyInterlock) validateSetpointLockedFree(sp Setpoint, nowNs int64) error {
	// Load the immutable local bounds snapshot.
	lb := si.bounds.Load()
	if lb == nil {
		return nil
	}
	bounds := lb.Bounds

	// Check 3D keep-in geofence.
	if bounds.SizeVT() != 0 && !bounds.ContainsPosition(sp.Position.ToProto()) {
		return errors.Wrapf(
			ErrInterlockSetpointRejected,
			"agent %q position (%.2f, %.2f, %.2f) outside local geofence",
			si.agentID, sp.Position.X, sp.Position.Y, sp.Position.Z,
		)
	}

	// Check locally persisted human keep-out zones.
	for i, h := range lb.HumanKeepOuts {
		radius := h.RadiusM
		if radius == 0 {
			radius = lb.HumanKeepOutRadiusM
		}
		if radius <= 0 {
			continue
		}
		hPos, ok := h.positionAt(sp.TimelineNs)
		if !ok {
			continue
		}
		if dist := sp.Position.Distance(hPos); dist+kinematicEpsilon < radius {
			return errors.Wrapf(
				ErrInterlockSetpointRejected,
				"agent %q distance %.2fm to human %d (%q) < keep-out %.2fm",
				si.agentID, dist, i+1, h.ID, radius,
			)
		}
	}

	// Check implied linear speed against the prior setpoint when timestamps advance.
	if bounds.SizeVT() != 0 && bounds.GetMaxLinearSpeedMps() > 0 {
		if prev := si.activeSetpoint.Load(); prev != nil && !prev.SafeLand {
			var dtSec float64
			if sp.TimelineNs > prev.TimelineNs {
				dtSec = float64(sp.TimelineNs-prev.TimelineNs) / 1e9
			} else if nowNs > prev.IssuedAtNs {
				dtSec = float64(nowNs-prev.IssuedAtNs) / 1e9
			}
			if dtSec > 0 {
				speed := sp.Position.Distance(prev.Position) / dtSec
				if speed > bounds.GetMaxLinearSpeedMps()+kinematicEpsilon {
					return errors.Wrapf(
						ErrInterlockSetpointRejected,
						"agent %q speed %.2fm/s exceeds local limit %.2fm/s",
						si.agentID, speed, bounds.GetMaxLinearSpeedMps(),
					)
				}
			}
		}
	}
	return nil
}

// resolveWatchdogTimeout computes the effective watchdog timeout, clamping it
// to MaxWatchdogTimeout (250 ms) so safe-land always triggers sub-second.
func resolveWatchdogTimeout(explicit time.Duration, bounds *s4wave_timeline.SafetyBounds) time.Duration {
	// Prefer explicit timeout, then SafetyBounds.HeartbeatTimeoutMs, then default.
	timeout := explicit
	if timeout <= 0 && bounds.SizeVT() != 0 && bounds.GetHeartbeatTimeoutMs() > 0 {
		ms := bounds.GetHeartbeatTimeoutMs()
		if ms > uint64(MaxWatchdogTimeout/time.Millisecond) {
			ms = uint64(MaxWatchdogTimeout / time.Millisecond)
		}
		timeout = time.Duration(ms) * time.Millisecond
	}
	if timeout <= 0 {
		timeout = DefaultWatchdogTimeout
	}
	if timeout > MaxWatchdogTimeout {
		timeout = MaxWatchdogTimeout
	}
	return timeout
}

// SaveLocalBounds atomically writes bounds in protobuf binary form to path so
// device-local bounds persist across disconnects and restarts.
func SaveLocalBounds(path string, bounds *s4wave_timeline.SafetyBounds) error {
	// Validate inputs and marshal bounds to protobuf binary bytes.
	cleanPath := filepath.Clean(path)
	if cleanPath == "" || cleanPath == "." {
		return errors.New("local bounds path is empty")
	}
	if err := bounds.Validate(); err != nil {
		return err
	}
	data, err := bounds.MarshalVT()
	if err != nil {
		return errors.Wrap(err, "marshal local safety bounds")
	}

	// Write to a sibling temp file and rename atomically with 0600 permissions.
	if err := os.MkdirAll(filepath.Dir(cleanPath), 0o750); err != nil {
		return err
	}
	tmpPath := cleanPath + ".tmp"
	if err := os.WriteFile(tmpPath, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmpPath, cleanPath)
}

// LoadLocalBounds reads and validates locally persisted SafetyBounds from path.
func LoadLocalBounds(path string) (*s4wave_timeline.SafetyBounds, error) {
	// Read the protobuf binary bytes from the cleaned local path.
	cleanPath := filepath.Clean(path)
	if cleanPath == "" || cleanPath == "." {
		return nil, errors.New("local bounds path is empty")
	}
	data, err := os.ReadFile(cleanPath)
	if err != nil {
		return nil, err
	}

	// Unmarshal and validate the loaded SafetyBounds.
	bounds := &s4wave_timeline.SafetyBounds{}
	if err := bounds.UnmarshalVT(data); err != nil {
		return nil, errors.Wrap(err, "unmarshal local safety bounds")
	}
	if err := bounds.Validate(); err != nil {
		return nil, err
	}
	return bounds, nil
}
