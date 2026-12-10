package s4wave_timeline_dronefollower

import (
	"context"
	"math"

	"github.com/pkg/errors"
	s4wave_timeline_safety "github.com/s4wave/spacewave/sdk/timeline/safety"
)

var (
	// ErrControllerNotArmed is returned when a setpoint is sent to a disarmed
	// FlightController.
	ErrControllerNotArmed = errors.New("flight controller is not armed")
	// ErrControllerEmergencyLanding is returned when a normal setpoint is sent
	// while the FlightController is executing an emergency safe-land.
	ErrControllerEmergencyLanding = errors.New("flight controller is executing emergency safe-land")
	// ErrUnknownDriver is returned when no DriverFactory is registered for a
	// requested DriverKind.
	ErrUnknownDriver = errors.New("unknown flight controller driver")
)

// TelemetryState captures a FlightController's current armed/flight state and
// observed vehicle pose and speed in Spacewave's canonical +Y-up frame.
type TelemetryState struct {
	// Armed reports whether the vehicle motors are armed.
	Armed bool
	// EmergencyLanding reports whether an emergency safe-land is active.
	EmergencyLanding bool
	// Landed reports whether the vehicle is safely on the ground and stationary.
	Landed bool
	// Position is the vehicle's current 3D position in meters (+Y up).
	Position s4wave_timeline_safety.Vec3
	// YawRad is the vehicle's current yaw angle in radians about +Y.
	YawRad float64
	// SpeedMps is the vehicle's current scalar linear speed in m/s.
	SpeedMps float64
	// UpdatedAtNs is the local timestamp in nanoseconds of this snapshot.
	UpdatedAtNs int64
}

// PositionYawSetpoint is a position and yaw target sent to a FlightController.
// Position uses Spacewave's canonical +Y-up coordinate frame; backend drivers
// (such as MAVLink Local NED or future ROS 2 adapters) convert into their
// native wire frame at the driver boundary.
type PositionYawSetpoint struct {
	// Position is the target 3D position in meters (+Y up).
	Position s4wave_timeline_safety.Vec3
	// YawRad is the target yaw angle in radians about +Y.
	YawRad float64
	// TimestampNs is the local command timestamp in nanoseconds.
	TimestampNs int64
}

// FlightController abstracts a drone flight controller backend (MAVLink v2,
// in-process SITL, or future middleware adapters such as ROS 2).
type FlightController interface {
	// Arm enables motors and prepares the vehicle for offboard setpoints.
	Arm(ctx context.Context) error
	// Disarm disables motors and returns the vehicle to idle.
	Disarm(ctx context.Context) error
	// SendPositionYawSetpoint commands the vehicle to track sp.
	SendPositionYawSetpoint(ctx context.Context, sp PositionYawSetpoint) error
	// EmergencyLand commands an immediate vertical safe-land descent to
	// floorAltitudeM at descentSpeedMps.
	EmergencyLand(ctx context.Context, floorAltitudeM float64, descentSpeedMps float64) error
	// Telemetry returns the flight controller's latest TelemetryState.
	Telemetry() TelemetryState
}

// DriverBuildOptions carries backend-agnostic inputs passed to a DriverFactory
// when constructing a FlightController for a drone-follower node.
type DriverBuildOptions struct {
	// FloorAltitudeM is the local safe-land floor altitude (+Y) in meters.
	FloorAltitudeM float64
	// NowFunc optionally overrides the local clock (nanoseconds).
	NowFunc func() int64
	// MAVLinkTransport optionally supplies the wire transport for DRIVER_KIND_MAVLINK.
	MAVLinkTransport MAVLinkTransport
}

// DriverFactory constructs a FlightController for a specific DriverKind.
// Future backends (such as ROS 2) register their own DriverFactory without
// modifying Follower or SafetyInterlock.
type DriverFactory func(opts DriverBuildOptions) (FlightController, error)

// DriverRegistry maps DriverKind values to FlightController factories.
type DriverRegistry struct {
	factories map[DriverKind]DriverFactory
}

// NewDefaultDriverRegistry returns a DriverRegistry pre-populated with the
// built-in SITL and MAVLink (PX4) flight controller drivers.
func NewDefaultDriverRegistry() *DriverRegistry {
	// Register built-in SITL and MAVLink factories; UNSPECIFIED defaults to SITL.
	r := &DriverRegistry{
		factories: make(map[DriverKind]DriverFactory),
	}
	sitlFactory := func(opts DriverBuildOptions) (FlightController, error) {
		return NewSITLController(SITLConfig{
			InitialPosition: s4wave_timeline_safety.Vec3{Y: opts.FloorAltitudeM},
			FloorAltitudeM:  opts.FloorAltitudeM,
			NowFunc:         opts.NowFunc,
		}), nil
	}
	r.Register(DriverKind_DRIVER_KIND_UNSPECIFIED, sitlFactory)
	r.Register(DriverKind_DRIVER_KIND_SITL, sitlFactory)
	r.Register(DriverKind_DRIVER_KIND_MAVLINK, func(opts DriverBuildOptions) (FlightController, error) {
		return NewPX4Controller(PX4Config{
			Transport: opts.MAVLinkTransport,
			NowFunc:   opts.NowFunc,
		})
	})
	return r
}

// Register binds factory to kind in the registry.
func (r *DriverRegistry) Register(kind DriverKind, factory DriverFactory) {
	if r.factories == nil {
		r.factories = make(map[DriverKind]DriverFactory)
	}
	r.factories[kind] = factory
}

// Build constructs a FlightController for kind using its registered factory.
func (r *DriverRegistry) Build(kind DriverKind, opts DriverBuildOptions) (FlightController, error) {
	factory, ok := r.factories[kind]
	if !ok || factory == nil {
		return nil, errors.Wrapf(ErrUnknownDriver, "driver kind %v", kind)
	}
	return factory(opts)
}

// YawFromQuat extracts the yaw angle in radians about +Y from a unit quaternion.
func YawFromQuat(q s4wave_timeline_safety.Quat) float64 {
	// Normalize q and extract Tait-Bryan yaw about the +Y vertical axis.
	q = q.Normalize()
	siny := 2 * (q.W*q.Y + q.X*q.Z)
	cosy := 1 - 2*(q.Y*q.Y+q.Z*q.Z)
	return math.Atan2(siny, cosy)
}

// QuatFromYaw constructs a unit quaternion representing a rotation of yawRad
// radians about the +Y vertical axis.
func QuatFromYaw(yawRad float64) s4wave_timeline_safety.Quat {
	half := yawRad * 0.5
	return s4wave_timeline_safety.Quat{
		Y: math.Sin(half),
		W: math.Cos(half),
	}.Normalize()
}
