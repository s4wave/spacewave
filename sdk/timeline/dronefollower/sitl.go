package s4wave_timeline_dronefollower

import (
	"context"
	"math"
	"sync"
	"time"

	s4wave_timeline_safety "github.com/s4wave/spacewave/sdk/timeline/safety"
)

// DefaultSITLMaxSpeedMps is the default kinematic speed cap for the in-process
// SITL quadrotor when no tighter bound is configured.
const DefaultSITLMaxSpeedMps = 5.0

// SITLConfig configures an in-process deterministic SITLController.
type SITLConfig struct {
	// InitialPosition is the starting 3D position in meters (+Y up).
	InitialPosition s4wave_timeline_safety.Vec3
	// FloorAltitudeM is the ground floor altitude (+Y) in meters.
	FloorAltitudeM float64
	// MaxSpeedMps caps horizontal/vertical tracking speed in m/s.
	MaxSpeedMps float64
	// NowFunc optionally overrides the local clock (nanoseconds).
	NowFunc func() int64
}

// SITLController is a deterministic in-process Software-In-The-Loop
// FlightController modeling a quadrotor's arming, closed-loop position/yaw
// tracking, and controlled vertical emergency landing.
type SITLController struct {
	maxSpeedMps float64
	nowFunc     func() int64

	mu              sync.Mutex
	state           TelemetryState
	floorAltM       float64
	descentSpeedMps float64
	hasTarget       bool
	targetPos       s4wave_timeline_safety.Vec3
	targetYaw       float64
	setpointCount   int
	emergencyCount  int
}

// NewSITLController constructs a deterministic SITLController initialized on
// the ground in a disarmed state.
func NewSITLController(cfg SITLConfig) *SITLController {
	// Apply defaults for kinematic speed cap and clock.
	maxSpeed := cfg.MaxSpeedMps
	if maxSpeed <= 0 {
		maxSpeed = DefaultSITLMaxSpeedMps
	}
	nowFn := cfg.NowFunc
	if nowFn == nil {
		nowFn = func() int64 { return time.Now().UnixNano() }
	}
	pos := cfg.InitialPosition
	if pos.Y < cfg.FloorAltitudeM {
		pos.Y = cfg.FloorAltitudeM
	}
	return &SITLController{
		maxSpeedMps:     maxSpeed,
		nowFunc:         nowFn,
		floorAltM:       cfg.FloorAltitudeM,
		descentSpeedMps: s4wave_timeline_safety.DefaultSafeLandSpeedMps,
		state: TelemetryState{
			Armed:       false,
			Landed:      pos.Y <= cfg.FloorAltitudeM+s4wave_timeline_safety.DefaultLandedToleranceM,
			Position:    pos,
			UpdatedAtNs: nowFn(),
		},
	}
}

// Arm enables the simulated vehicle's motors and clears any prior landing latch.
func (s *SITLController) Arm(ctx context.Context) error {
	// Respect context cancellation before arming simulated motors.
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	s.state.Armed = true
	s.state.EmergencyLanding = false
	s.state.UpdatedAtNs = s.nowFunc()
	s.mu.Unlock()
	return nil
}

// Disarm cuts the simulated vehicle's motors and clears its active setpoint.
func (s *SITLController) Disarm(ctx context.Context) error {
	// Respect context cancellation before disarming simulated motors.
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	s.state.Armed = false
	s.state.SpeedMps = 0
	s.hasTarget = false
	s.state.UpdatedAtNs = s.nowFunc()
	s.mu.Unlock()
	return nil
}

// SendPositionYawSetpoint updates the simulated vehicle's active position and
// yaw target when armed and not in emergency safe-land.
func (s *SITLController) SendPositionYawSetpoint(ctx context.Context, sp PositionYawSetpoint) error {
	// Reject setpoints when canceled, emergency landing, or disarmed.
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state.EmergencyLanding {
		return ErrControllerEmergencyLanding
	}
	if !s.state.Armed {
		return ErrControllerNotArmed
	}

	// Store the target position and yaw for the next kinematic Step.
	s.targetPos = sp.Position
	s.targetYaw = sp.YawRad
	s.hasTarget = true
	s.setpointCount++
	s.state.UpdatedAtNs = s.nowFunc()
	return nil
}

// EmergencyLand commands the simulated vehicle into an immediate vertical
// safe-land descent to floorAltitudeM at descentSpeedMps.
func (s *SITLController) EmergencyLand(ctx context.Context, floorAltitudeM float64, descentSpeedMps float64) error {
	// Respect context cancellation and resolve default descent speed.
	if err := ctx.Err(); err != nil {
		return err
	}
	if descentSpeedMps <= 0 {
		descentSpeedMps = s4wave_timeline_safety.DefaultSafeLandSpeedMps
	}

	// Latch emergency landing parameters under mutex.
	s.mu.Lock()
	defer s.mu.Unlock()
	s.state.EmergencyLanding = true
	s.floorAltM = floorAltitudeM
	s.descentSpeedMps = descentSpeedMps

	// Clear any active setpoint and record the emergency land command.
	s.hasTarget = false
	s.emergencyCount++
	s.state.UpdatedAtNs = s.nowFunc()
	return nil
}

// Step advances the simulated quadrotor's 3D kinematics by dtSec seconds and
// returns the updated TelemetryState.
func (s *SITLController) Step(nowNs int64, dtSec float64) TelemetryState {
	// Advance vertical safe-land or active setpoint tracking under mutex.
	s.mu.Lock()
	defer s.mu.Unlock()
	if nowNs == 0 {
		nowNs = s.nowFunc()
	}
	switch {
	case s.state.EmergencyLanding:
		s.stepEmergencyLandLocked(dtSec)
	case s.state.Armed && s.hasTarget && dtSec > 0:
		s.stepTrackTargetLocked(dtSec)
	default:
		s.state.SpeedMps = 0
	}
	s.state.Landed = s.state.Position.Y <= s.floorAltM+s4wave_timeline_safety.DefaultLandedToleranceM &&
		math.Abs(s.state.SpeedMps) <= 0.1
	s.state.UpdatedAtNs = nowNs
	return s.state
}

// stepEmergencyLandLocked descends vertically toward floorAltM and disarms on touchdown.
func (s *SITLController) stepEmergencyLandLocked(dtSec float64) {
	// Descend at descentSpeedMps until touching down on floorAltM.
	if s.state.Position.Y <= s.floorAltM || dtSec <= 0 {
		s.state.Position.Y = s.floorAltM
		s.state.SpeedMps = 0
		s.state.Armed = false
		return
	}
	drop := s.descentSpeedMps * dtSec
	if s.state.Position.Y-drop <= s.floorAltM {
		s.state.Position.Y = s.floorAltM
		s.state.SpeedMps = 0
		s.state.Armed = false
		return
	}
	s.state.Position.Y -= drop
	s.state.SpeedMps = s.descentSpeedMps
}

// stepTrackTargetLocked moves toward targetPos clamped by maxSpeedMps * dtSec.
func (s *SITLController) stepTrackTargetLocked(dtSec float64) {
	// Move along the vector to targetPos while respecting maxSpeedMps.
	delta := s.targetPos.Sub(s.state.Position)
	dist := delta.Norm()
	maxStep := s.maxSpeedMps * dtSec
	if dist > 0 && maxStep < dist {
		s.state.Position = s.state.Position.Add(delta.Scale(maxStep / dist))
		s.state.SpeedMps = s.maxSpeedMps
	} else {
		s.state.Position = s.targetPos
		s.state.SpeedMps = dist / dtSec
	}
	s.state.YawRad = s.targetYaw
}

// Telemetry returns a copy of the simulated vehicle's current TelemetryState.
func (s *SITLController) Telemetry() TelemetryState {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state
}

// SetpointCount returns the number of accepted position/yaw setpoints.
func (s *SITLController) SetpointCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.setpointCount
}

// EmergencyLandCount returns the number of EmergencyLand commands received.
func (s *SITLController) EmergencyLandCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.emergencyCount
}

// _ is a type assertion.
var _ FlightController = (*SITLController)(nil)
