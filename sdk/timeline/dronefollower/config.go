// Package s4wave_timeline_dronefollower implements the drone-follower Flowgraph
// node type, a backend-agnostic FlightController driver registry with MAVLink v2
// (PX4) and in-process SITL drivers, and the SafetyInterlock-composed
// closed-loop drone follower controller.
package s4wave_timeline_dronefollower

import (
	"math"
	"time"

	"github.com/aperturerobotics/controllerbus/config"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/world"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/net/protocol"
	s4wave_timeline_safety "github.com/s4wave/spacewave/sdk/timeline/safety"
)

// ConfigID identifies the drone-follower controller configuration.
const ConfigID = "spacewave/timeline/drone-follower"

const (
	// DefaultTickIntervalMs is the default flight control loop period (50 Hz).
	DefaultTickIntervalMs uint64 = 20
	// DefaultWatchdogTimeoutMs is the default SafetyInterlock watchdog timeout
	// in milliseconds (well within the 250 ms budget).
	DefaultWatchdogTimeoutMs uint64 = 150
	// DefaultPoseTimeoutMs is the default localization pose dropout timeout in
	// milliseconds (well within the 250 ms budget).
	DefaultPoseTimeoutMs uint64 = 150
	// DefaultPoseTimeout is the default localization pose dropout timeout.
	DefaultPoseTimeout = 150 * time.Millisecond
)

// Validate checks that the drone-follower Config is well-formed.
func (c *Config) Validate() error {
	// Validate required engine, timeline, flowgraph, node, and peer identifiers.
	if c.GetEngineId() == "" {
		return world.ErrEmptyEngineID
	}
	if c.GetTimelineKey() == "" {
		return errors.Wrap(world.ErrEmptyObjectKey, "timeline")
	}
	if c.GetFlowgraphKey() == "" {
		return errors.Wrap(world.ErrEmptyObjectKey, "flowgraph")
	}
	if c.GetNodeId() == "" {
		return errors.New("node_id is empty")
	}
	if _, err := peer.IDB58Decode(c.GetLocalPeerId()); err != nil {
		return errors.Wrap(err, "local peer id")
	}

	// Validate optional upstream track inputs and telemetry output protocol.
	if err := validateTrackInput("clock", c.GetClockInput()); err != nil {
		return err
	}
	if err := validateTrackInput("localization", c.GetLocalizationInput()); err != nil {
		return err
	}
	if err := validateTrackInput("signal", c.GetSignalInput()); err != nil {
		return err
	}
	if pid := c.GetTelemetryProtocolId(); pid != "" {
		if err := protocol.ID(pid).Validate(); err != nil {
			return errors.Wrap(err, "telemetry output protocol")
		}
	}
	return nil
}

// validateTrackInput validates an optional upstream TrackInput connection.
func validateTrackInput(name string, in *TrackInput) error {
	// Allow unconnected optional inputs; validate peer and protocol when set.
	if in.SizeVT() == 0 {
		return nil
	}
	if _, err := peer.IDB58Decode(in.GetRemotePeerId()); err != nil {
		return errors.Wrapf(err, "%s input remote peer", name)
	}
	if err := protocol.ID(in.GetProtocolId()).Validate(); err != nil {
		return errors.Wrapf(err, "%s input protocol", name)
	}
	return nil
}

// TickInterval returns the control loop step period, defaulting to 20 ms.
func (c *Config) TickInterval() time.Duration {
	ms := c.GetTickIntervalMs()
	if ms == 0 {
		ms = DefaultTickIntervalMs
	}
	return time.Duration(min(ms, uint64(math.MaxInt64/time.Millisecond))) * time.Millisecond
}

// WatchdogTimeout returns the interlock watchdog timeout, capped at 250 ms.
func (c *Config) WatchdogTimeout() time.Duration {
	return clampTimeoutMs(c.GetWatchdogTimeoutMs(), DefaultWatchdogTimeoutMs)
}

// PoseTimeout returns the localization pose dropout timeout, capped at 250 ms.
func (c *Config) PoseTimeout() time.Duration {
	return clampTimeoutMs(c.GetPoseTimeoutMs(), DefaultPoseTimeoutMs)
}

// clampTimeoutMs resolves a millisecond timeout with default and 250 ms cap.
func clampTimeoutMs(ms uint64, defaultMs uint64) time.Duration {
	// Default unset values and cap at safety.MaxWatchdogTimeout (250 ms).
	if ms == 0 {
		ms = defaultMs
	}
	maxMs := uint64(s4wave_timeline_safety.MaxWatchdogTimeout / time.Millisecond)
	if ms > maxMs {
		ms = maxMs
	}
	return time.Duration(ms) * time.Millisecond
}

// GetConfigID returns the drone-follower controller configuration ID.
func (c *Config) GetConfigID() string {
	return ConfigID
}

// EqualsConfig reports whether other configures the same drone-follower node.
func (c *Config) EqualsConfig(other config.Config) bool {
	o, ok := other.(*Config)
	return ok && c.EqualVT(o)
}

// _ is a type assertion.
var _ config.Config = (*Config)(nil)
